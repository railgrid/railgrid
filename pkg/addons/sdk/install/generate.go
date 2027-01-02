/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package install

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	apisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/yaml"
)

// ReadOnlyVerbsAnnotation lists custom "<resource>/<verb>" subresources on an
// add-on's APIExport that are safe to include in railgrid:workspace-access as
// read-only query actions ("create" verb in kcp).
const ReadOnlyVerbsAnnotation = "extensions.railgrid.ai/read-only-verbs"

// generatedExportAnnotations are the annotations Generate may write on the
// APIExport, which ApplyAPIExport keeps in step on an existing one: added,
// changed, and removed when Generate no longer writes them.
var generatedExportAnnotations = []string{ReadOnlyVerbsAnnotation, MemberRulesAnnotation}

// Verb is a verb an add-on serves on the objects of one of its resources:
// the custom subresource "<Resource>/<Name>" of its APIExport.
type Verb struct {
	// Resource is the plural of the kind the verb is on, which must be
	// cluster-scoped.
	Resource string
	// Name is the verb, a DNS label.
	Name string
	// ReadOnly marks the verb as safe for workspace-access identities
	// (for example read/query MCP or subresource actions). Mutating verbs
	// leave this false.
	ReadOnly bool
}

// Claim is a permission claim of an add-on's APIExport: what it needs in a
// workspace that binds it, beyond its own kinds.
type Claim struct {
	Group    string
	Resource string
	Verbs    []string
	// MatchLabels narrows the claim to the objects carrying these labels. A
	// claim on core secrets must set it (ValidateClaimScopes).
	MatchLabels map[string]string
}

// GenerateOptions is an add-on as its author writes it down: the
// CustomResourceDefinitions of its kinds and the verbs it serves on them.
type GenerateOptions struct {
	// ExportName is the APIExport's name.
	ExportName string
	// Group and Version are the API the add-on's verbs are served in.
	Group, Version string
	// CRDs holds the CustomResourceDefinitions of the exported kinds, one
	// YAML file each, as controller-gen writes them. Subdirectories are not
	// read.
	CRDs fs.FS
	// Verbs are the verbs served, each on a resource CRDs defines.
	Verbs []Verb
	// MCP exports the workspace resource MCPResource in Group: the add-on's
	// MCP endpoint in every workspace that binds it, which kcp forwards to
	// the add-on like a verb and the hub folds into the workspace's own.
	MCP bool
	// UI exports the workspace resource UIResource in Group: the add-on's
	// micro-frontend, each object one of its files, which kcp forwards to the
	// add-on like a verb and the hub reads from the add-on's own workspace.
	UI bool
	// Endpoints export a workspace resource in Group for each name: the
	// add-on's backend endpoints, which kcp forwards to the add-on like its
	// MCP endpoint, with or without the name of one object
	// (.../<group>/<version>/<endpoint>[/<name>]). A name is a DNS label that
	// is no other resource of Group.
	Endpoints []string
	// Endpoint names the EndpointSlice of Group that says where kcp forwards
	// the verbs, the MCP endpoint and the micro-frontend (PublishEndpoint).
	// Required when there is any of them.
	Endpoint string
	// Claims are added to the two every add-on with a server makes: creating
	// tokenreviews and subjectaccessreviews, by which it asks kcp who a
	// caller is and what they may do.
	Claims []Claim
	// MemberRules narrows what an ordinary member of a workspace that binds
	// the add-on may do with its API (MemberRulesAnnotation). Nil, members
	// hold every verb on every resource of the export. Not nil, even empty,
	// they hold these rules and the export's mcp and ui resources, and the
	// workspace's admins hold everything. Each resource must be one the
	// export has in Group.
	MemberRules *[]MemberRule
}

// ReadCRDs reads the CustomResourceDefinitions in fsys, one YAML file each
// (.yaml or .yml), in file name order. Subdirectories are not read. A file
// that is not a CustomResourceDefinition is an error.
func ReadCRDs(fsys fs.FS) ([]*apiextensionsv1.CustomResourceDefinition, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("reading the CustomResourceDefinitions: %w", err)
	}
	var crds []*apiextensionsv1.CustomResourceDefinition
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || (!strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml")) {
			continue
		}
		raw, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, err
		}
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := yaml.Unmarshal(raw, crd); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if crd.Kind != "CustomResourceDefinition" || crd.Spec.Names.Plural == "" {
			return nil, fmt.Errorf("%s is not a CustomResourceDefinition", name)
		}
		if crd.Name == "" {
			crd.Name = name
		}
		crds = append(crds, crd)
	}
	return crds, nil
}

// MCPResource is the workspace resource an add-on's MCP endpoint is
// exported as: POST /clusters/<cluster>/apis/<group>/<version>/mcp. The hub
// finds an add-on's tools by this name among the resources a binding serves.
const MCPResource = "mcp"

// UIResource is the workspace resource an add-on's micro-frontend is
// exported as: GET /clusters/<cluster>/apis/<group>/<version>/ui/main.js.
// It is virtualworkspace.UIResource, which serves it.
const UIResource = "ui"

// uiDescription is the schema description of UIResource's kind, the one the
// core add-ons' exports carry.
const uiDescription = `UIRequest is the kind of the "ui" resource: the add-on's micro-frontend,
each object one of its files (main.js). The add-on's server answers a GET
with the file; the console reads it through kcp from the add-on's own
workspace, which binds the export for that.`

// Generate writes what Bootstrap installs, out of an add-on's
// CustomResourceDefinitions: an APIResourceSchema for each kind and for each
// verb's request, and the APIExport naming them. It is what kcp's apigen and
// a hand-written apiexport.yaml are for an add-on in this repository, done at
// init, so that an add-on built elsewhere needs neither.
//
// A schema is named after its content, so a kind that changes gets a new
// schema and Bootstrap prunes the one it replaces. kcp keeps a schema
// immutable.
func Generate(opts GenerateOptions) (fs.FS, error) {
	if opts.ExportName == "" || opts.Group == "" || opts.Version == "" {
		return nil, fmt.Errorf("generate: ExportName, Group and Version are required")
	}
	if (len(opts.Verbs) > 0 || opts.MCP || opts.UI || len(opts.Endpoints) > 0) && opts.Endpoint == "" {
		return nil, fmt.Errorf("generate: verbs, an MCP endpoint, backend endpoints and a micro-frontend need the EndpointSlice that says where they are served")
	}
	out := memFS{}
	var resources []any
	// exported are the cluster-scoped kinds of Group, which verbs may be on;
	// plurals are all of Group's, which the MCP endpoint must not shadow.
	exported, plurals := map[string]bool{}, map[string]bool{}

	if opts.CRDs != nil {
		crds, err := ReadCRDs(opts.CRDs)
		if err != nil {
			return nil, fmt.Errorf("generate: %w", err)
		}
		for _, crd := range crds {
			name := crd.Name
			if crd.Spec.Names.Kind == EndpointSliceKind {
				// Where the server is: of the add-on's workspace, not of its API.
				continue
			}
			schema, err := apisv1alpha1.CRDToAPIResourceSchema(crd, "v0")
			if err != nil {
				return nil, fmt.Errorf("generate: %s: %w", name, err)
			}
			spec, err := toMap(schema.Spec)
			if err != nil {
				return nil, fmt.Errorf("generate: %s: %w", name, err)
			}
			schemaName, err := out.addSchema(crd.Spec.Names.Plural, crd.Spec.Group, spec)
			if err != nil {
				return nil, err
			}
			resources = append(resources, map[string]any{
				"group": crd.Spec.Group, "name": crd.Spec.Names.Plural, "schema": schemaName,
				"storage": map[string]any{"crd": map[string]any{}},
			})
			if crd.Spec.Group == opts.Group {
				plurals[crd.Spec.Names.Plural] = true
				exported[crd.Spec.Names.Plural] = crd.Spec.Scope == apiextensionsv1.ClusterScoped
			}
		}
	}

	// A verb's request, and the MCP endpoint's, is a schema of its own that
	// kcp serves no object of: its kind only names what is forwarded.
	requests := map[string]string{}
	request := func(plural string) (string, error) {
		if name, ok := requests[plural]; ok {
			return name, nil
		}
		kind := requestKind(plural)
		name, err := out.addSchema(plural, opts.Group, map[string]any{
			"group": opts.Group,
			"names": map[string]any{"kind": kind, "listKind": kind + "List", "plural": plural, "singular": strings.ToLower(kind)},
			"scope": "Cluster",
			"versions": []any{map[string]any{
				"name": opts.Version, "served": true, "storage": true,
				"schema": map[string]any{"type": "object", "x-kubernetes-preserve-unknown-fields": true},
			}},
		})
		if err != nil {
			return "", err
		}
		requests[plural] = name
		return name, nil
	}
	virtual := map[string]any{"virtual": map[string]any{"reference": map[string]any{
		"apiGroup": opts.Group, "kind": EndpointSliceKind, "name": opts.Endpoint,
	}}}
	readOnlySet := map[string]bool{}
	var readOnlyVerbs []string
	// memberResources are the resources of Group a member rule may name.
	memberResources := map[string]bool{}
	for plural := range plurals {
		memberResources[plural] = true
	}
	for _, verb := range opts.Verbs {
		if problems := validation.IsDNS1123Label(verb.Name); len(problems) > 0 {
			return nil, fmt.Errorf("generate: verb %q: %s", verb.Name, strings.Join(problems, "; "))
		}
		if !exported[verb.Resource] {
			return nil, fmt.Errorf("generate: verb %s/%s: %s is not a cluster-scoped kind of %s among the CustomResourceDefinitions", verb.Resource, verb.Name, verb.Resource, opts.Group)
		}
		if plurals[verb.Name] {
			return nil, fmt.Errorf("generate: verb %s/%s: %s is also a resource of %s", verb.Resource, verb.Name, verb.Name, opts.Group)
		}
		schemaName, err := request(verb.Name)
		if err != nil {
			return nil, err
		}
		subresource := verb.Resource + "/" + verb.Name
		resources = append(resources, map[string]any{
			"group": opts.Group, "name": subresource, "schema": schemaName, "storage": virtual,
		})
		memberResources[subresource] = true
		if verb.ReadOnly && !readOnlySet[subresource] {
			readOnlySet[subresource] = true
			readOnlyVerbs = append(readOnlyVerbs, subresource)
		}
	}
	sort.Strings(readOnlyVerbs)
	if opts.MCP {
		if plurals[MCPResource] {
			return nil, fmt.Errorf("generate: the MCP endpoint is the resource %s of %s, which a CustomResourceDefinition defines too", MCPResource, opts.Group)
		}
		schemaName, err := request(MCPResource)
		if err != nil {
			return nil, err
		}
		resources = append(resources, map[string]any{
			"group": opts.Group, "name": MCPResource, "schema": schemaName, "storage": virtual,
		})
		memberResources[MCPResource] = true
	}
	if opts.UI {
		if plurals[UIResource] {
			return nil, fmt.Errorf("generate: the micro-frontend is the resource %s of %s, which a CustomResourceDefinition defines too", UIResource, opts.Group)
		}
		schemaName, err := out.addSchema(UIResource, opts.Group, uiSchema(opts.Group, opts.Version))
		if err != nil {
			return nil, err
		}
		resources = append(resources, map[string]any{
			"group": opts.Group, "name": UIResource, "schema": schemaName, "storage": virtual,
		})
		memberResources[UIResource] = true
	}
	endpoints := map[string]bool{}
	for _, name := range opts.Endpoints {
		if problems := validation.IsDNS1123Label(name); len(problems) > 0 {
			return nil, fmt.Errorf("generate: endpoint %q: %s", name, strings.Join(problems, "; "))
		}
		if plurals[name] || name == MCPResource || name == UIResource || endpoints[name] {
			return nil, fmt.Errorf("generate: endpoint %s: %s is another resource of %s already", name, name, opts.Group)
		}
		endpoints[name] = true
		memberResources[name] = true
		schemaName, err := request(name)
		if err != nil {
			return nil, err
		}
		resources = append(resources, map[string]any{
			"group": opts.Group, "name": name, "schema": schemaName, "storage": virtual,
		})
	}
	if len(resources) == 0 {
		return nil, fmt.Errorf("generate: the add-on exports nothing: no CustomResourceDefinition was found")
	}

	claims := []any{
		map[string]any{"group": "authentication.k8s.io", "resource": "tokenreviews", "verbs": []any{"create"}},
		map[string]any{"group": "authorization.k8s.io", "resource": "subjectaccessreviews", "verbs": []any{"create"}},
	}
	for _, claim := range opts.Claims {
		entry := map[string]any{"resource": claim.Resource, "verbs": toAny(claim.Verbs)}
		if claim.Group != "" {
			entry["group"] = claim.Group
		}
		if len(claim.MatchLabels) > 0 {
			labels := map[string]any{}
			for k, v := range claim.MatchLabels {
				labels[k] = v
			}
			entry["defaultSelector"] = map[string]any{"matchLabels": labels}
		}
		claims = append(claims, entry)
	}
	metadata := map[string]any{"name": opts.ExportName}
	annotations := map[string]any{}
	if len(readOnlyVerbs) > 0 {
		annotations[ReadOnlyVerbsAnnotation] = strings.Join(readOnlyVerbs, ",")
	}
	if opts.MemberRules != nil {
		if err := validateMemberRules(*opts.MemberRules, opts.Group, memberResources); err != nil {
			return nil, fmt.Errorf("generate: %w", err)
		}
		value, err := RenderMemberRules(*opts.MemberRules)
		if err != nil {
			return nil, fmt.Errorf("generate: %w", err)
		}
		annotations[MemberRulesAnnotation] = value
	}
	if len(annotations) > 0 {
		metadata["annotations"] = annotations
	}
	export, err := yaml.Marshal(map[string]any{
		"apiVersion": "apis.kcp.io/v1alpha2",
		"kind":       "APIExport",
		"metadata":   metadata,
		"spec":       map[string]any{"permissionClaims": claims, "resources": resources},
	})
	if err != nil {
		return nil, err
	}
	out[APIExportFileName] = export
	return out, nil
}

// addSchema adds the APIResourceSchema of plural in group with spec, named
// after spec, and returns its name.
func (m memFS) addSchema(plural, group string, spec map[string]any) (string, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	name := "v" + hex.EncodeToString(sum[:])[:10] + "." + plural + "." + group
	file, err := yaml.Marshal(map[string]any{
		"apiVersion": "apis.kcp.io/v1alpha1",
		"kind":       "APIResourceSchema",
		"metadata":   map[string]any{"name": name},
		"spec":       spec,
	})
	if err != nil {
		return "", err
	}
	m["apiresourceschema-"+plural+"."+group+".yaml"] = file
	return name, nil
}

// uiSchema is the spec of UIResource's APIResourceSchema, as apigen writes
// it for the core add-ons: a kind kcp serves no object of, which only names
// what is forwarded.
func uiSchema(group, version string) map[string]any {
	return map[string]any{
		"group": group,
		"names": map[string]any{"kind": "UIRequest", "listKind": "UIRequestList", "plural": UIResource, "singular": "uirequest"},
		"scope": "Cluster",
		"versions": []any{map[string]any{
			"name": version, "served": true, "storage": true, "subresources": map[string]any{},
			"schema": map[string]any{
				"description": uiDescription,
				"type":        "object",
				"properties": map[string]any{
					"apiVersion": map[string]any{"type": "string", "description": "APIVersion defines the versioned schema of this representation of an object.\nServers should convert recognized schemas to the latest internal value, and\nmay reject unrecognized values.\nMore info: https://git.k8s.io/community/contributors/devel/sig-architecture/api-conventions.md#resources"},
					"kind":       map[string]any{"type": "string", "description": "Kind is a string value representing the REST resource this object represents.\nServers may infer this from the endpoint the client submits requests to.\nCannot be updated.\nIn CamelCase.\nMore info: https://git.k8s.io/community/contributors/devel/sig-architecture/api-conventions.md#types-kinds"},
					"metadata":   map[string]any{"type": "object"},
				},
			},
		}},
	}
}

// requestKind is the kind of a verb's request: "mint-token" is
// MintTokenRequest, and a verb that lists, named "<kind>-list", is
// <Kind>ListRequest ("issue-list" is IssueListRequest).
func requestKind(verb string) string {
	var kind strings.Builder
	for _, part := range strings.Split(verb, "-") {
		if part != "" {
			kind.WriteString(strings.ToUpper(part[:1]) + part[1:])
		}
	}
	return kind.String() + "Request"
}

func toMap(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	return out, json.Unmarshal(raw, &out)
}

func toAny(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

// memFS is a flat directory of files held in memory.
type memFS map[string][]byte

func (m memFS) Open(name string) (fs.File, error) {
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
}

func (m memFS) ReadFile(name string) ([]byte, error) {
	data, ok := m[name]
	if !ok {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
	}
	return data, nil
}

func (m memFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name != "." {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	entries := make([]fs.DirEntry, len(names))
	for i, name := range names {
		entries[i] = memEntry{name: name, size: int64(len(m[name]))}
	}
	return entries, nil
}

type memEntry struct {
	name string
	size int64
}

func (e memEntry) Name() string               { return e.name }
func (e memEntry) IsDir() bool                { return false }
func (e memEntry) Type() fs.FileMode          { return 0 }
func (e memEntry) Info() (fs.FileInfo, error) { return e, nil }
func (e memEntry) Size() int64                { return e.size }
func (e memEntry) Mode() fs.FileMode          { return 0o444 }
func (e memEntry) ModTime() time.Time         { return time.Time{} }
func (e memEntry) Sys() any                   { return nil }
