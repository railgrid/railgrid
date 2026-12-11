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

// Package readtools is the read tools every add-on's MCP endpoint offers for
// the kinds of its API: list_<plural> and get_<singular> for each, so an
// assistant in a workspace can see every object there, with its status
// conditions, without the add-on writing a tool for it. An add-on that does
// write one of that name keeps its own.
//
// The tools read, and nothing else: a list is a summary of each object (its
// name, age, phase, Ready and conditions), a get the whole object less its
// managed fields. Who may read is kcp's decision. An add-on that reads as
// the caller (a client with the caller's bearer) needs nothing more; one that
// reads as itself asks kcp about the caller first (Allowed).
package readtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/yaml"

	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
)

// Kind is one kind of an add-on's API, as its tools name it.
type Kind struct {
	Group, Version string
	// Plural and Singular are the kind's resource names: list_<Plural> and
	// get_<Singular>.
	Plural, Singular string
	// Kind is the object kind, for the tools' descriptions.
	Kind string
	// Namespaced kinds take a namespace argument.
	Namespaced bool
}

// GVR is the kind's resource.
func (k Kind) GVR() schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: k.Group, Version: k.Version, Resource: k.Plural}
}

// ListToolName and GetToolName are the names of a kind's tools.
func (k Kind) ListToolName() string { return "list_" + toolName(k.Plural) }
func (k Kind) GetToolName() string  { return "get_" + toolName(k.Singular) }

// toolName makes a resource name a tool-name segment: letters, digits, '_'
// and '-' only.
func toolName(resource string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			return r
		}
		return '_'
	}, resource)
}

// KindsFromCRDs is the kinds the CustomResourceDefinitions in fsys define in
// group, sorted by plural, the EndpointSlice left out. version is the
// version the tools read them at.
func KindsFromCRDs(fsys fs.FS, group, version string) ([]Kind, error) {
	if fsys == nil {
		return nil, nil
	}
	crds, err := install.ReadCRDs(fsys)
	if err != nil {
		return nil, err
	}
	var kinds []Kind
	for _, crd := range crds {
		if crd.Spec.Group != group || crd.Spec.Names.Kind == install.EndpointSliceKind {
			continue
		}
		kinds = append(kinds, Kind{
			Group: group, Version: version, Plural: crd.Spec.Names.Plural, Singular: singularOf(crd.Spec.Names.Singular, crd.Spec.Names.Plural),
			Kind: crd.Spec.Names.Kind, Namespaced: crd.Spec.Scope == "Namespaced",
		})
	}
	sort.Slice(kinds, func(i, j int) bool { return kinds[i].Plural < kinds[j].Plural })
	return kinds, nil
}

// KindsFromExport is the stored kinds of the APIExport at exportPath in
// fsys, in group: its resources with crd storage, named by the
// APIResourceSchemas beside it (apiresourceschema-*.yaml in the same
// directory). It is for an add-on whose export is written by hand, whose
// kinds are what it exports and not a CustomResourceDefinition it embeds.
func KindsFromExport(fsys fs.FS, exportPath, group, version string) ([]Kind, error) {
	raw, err := fs.ReadFile(fsys, exportPath)
	if err != nil {
		return nil, err
	}
	var export struct {
		Spec struct {
			Resources []struct {
				Group   string `json:"group"`
				Name    string `json:"name"`
				Schema  string `json:"schema"`
				Storage struct {
					CRD *struct{} `json:"crd"`
				} `json:"storage"`
			} `json:"resources"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal(raw, &export); err != nil {
		return nil, fmt.Errorf("%s: %w", exportPath, err)
	}
	dir := "."
	if i := strings.LastIndex(exportPath, "/"); i >= 0 {
		dir = exportPath[:i]
	}
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return nil, err
	}
	type names struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Spec struct {
			Names struct {
				Plural, Singular, Kind string
			} `json:"names"`
			Scope string `json:"scope"`
		} `json:"spec"`
	}
	schemas := map[string]names{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "apiresourceschema-") {
			continue
		}
		raw, err := fs.ReadFile(fsys, strings.TrimPrefix(dir+"/"+entry.Name(), "./"))
		if err != nil {
			return nil, err
		}
		var s names
		if err := yaml.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name(), err)
		}
		schemas[s.Metadata.Name] = s
	}
	var kinds []Kind
	for _, r := range export.Spec.Resources {
		if r.Group != group || r.Storage.CRD == nil || strings.Contains(r.Name, "/") {
			continue
		}
		s, ok := schemas[r.Schema]
		if !ok {
			return nil, fmt.Errorf("%s: resource %s names schema %s, which is not beside it", exportPath, r.Name, r.Schema)
		}
		kinds = append(kinds, Kind{
			Group: group, Version: version, Plural: r.Name, Singular: singularOf(s.Spec.Names.Singular, r.Name),
			Kind: s.Spec.Names.Kind, Namespaced: s.Spec.Scope == "Namespaced",
		})
	}
	sort.Slice(kinds, func(i, j int) bool { return kinds[i].Plural < kinds[j].Plural })
	return kinds, nil
}

func singularOf(singular, plural string) string {
	if singular != "" {
		return singular
	}
	return strings.TrimSuffix(plural, "s")
}

// Allowed asks whether the caller may do attrs. An add-on that reads as the
// caller passes nil: kcp decides on the read itself.
type Allowed func(ctx context.Context, attrs authorizationv1.ResourceAttributes) (bool, error)

// Reader is what the tools read with for one call.
type Reader struct {
	Client  dynamic.Interface
	Allowed Allowed
}

// ListInput is list_<plural>'s arguments.
type ListInput struct {
	Namespace     string `json:"namespace,omitempty"`
	LabelSelector string `json:"labelSelector,omitempty"`
	Limit         int64  `json:"limit,omitempty"`
}

// GetInput is get_<singular>'s arguments.
type GetInput struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
}

// A list is cut at MaxLimit objects, DefaultLimit when the call says nothing:
// a tool's result has to fit a model's context.
const (
	DefaultLimit = 50
	MaxLimit     = 200
	// messageMax is how many runes of a condition's message a summary keeps.
	messageMax = 400
)

// Summary is what list_<plural> says about one object.
type Summary struct {
	Name               string      `json:"name"`
	Namespace          string      `json:"namespace,omitempty"`
	Created            string      `json:"created,omitempty"`
	Deleting           bool        `json:"deleting,omitempty"`
	Generation         int64       `json:"generation,omitempty"`
	ObservedGeneration int64       `json:"observedGeneration,omitempty"`
	Phase              string      `json:"phase,omitempty"`
	Ready              string      `json:"ready,omitempty"`
	Conditions         []Condition `json:"conditions,omitempty"`
}

// Condition is one status condition, as a summary carries it.
type Condition struct {
	Type               string `json:"type"`
	Status             string `json:"status"`
	Reason             string `json:"reason,omitempty"`
	Message            string `json:"message,omitempty"`
	LastTransitionTime string `json:"lastTransitionTime,omitempty"`
}

// ListOutput is list_<plural>'s result.
type ListOutput struct {
	Items []Summary `json:"items"`
	// Truncated says the workspace has more than the limit allowed.
	Truncated bool `json:"truncated,omitempty"`
}

// ListSchema and GetSchema are the tools' input schemas.
func ListSchema(k Kind) map[string]any {
	properties := map[string]any{
		"labelSelector": map[string]any{"type": "string", "description": "only objects matching this label selector, e.g. app=web"},
		"limit":         map[string]any{"type": "integer", "description": fmt.Sprintf("at most this many objects (default %d, at most %d)", DefaultLimit, MaxLimit)},
	}
	if k.Namespaced {
		properties["namespace"] = map[string]any{"type": "string", "description": "only objects of this namespace; all namespaces when empty"}
	}
	return map[string]any{"type": "object", "properties": properties}
}

func GetSchema(k Kind) map[string]any {
	properties := map[string]any{
		"name": map[string]any{"type": "string", "description": "the object's name, from " + k.ListToolName()},
	}
	if k.Namespaced {
		properties["namespace"] = map[string]any{"type": "string", "description": "the object's namespace"}
	}
	return map[string]any{"type": "object", "properties": properties, "required": []string{"name"}}
}

// ListDescription and GetDescription are the tools' descriptions.
func ListDescription(k Kind) string {
	return fmt.Sprintf("List the %s objects (%s) of this workspace: each one's name, age, phase, whether it is Ready, and its status conditions with their reasons and messages. "+
		"Use it to see what exists and what needs attention; %s reads one in full.", k.Kind, k.Group, k.GetToolName())
}

func GetDescription(k Kind) string {
	return fmt.Sprintf("Read one %s object (%s) of this workspace in full: its spec and its status, as kcp holds it.", k.Kind, k.Group)
}

// List is list_<plural>: the summaries of the kind's objects the reader may
// list.
func List(ctx context.Context, r Reader, k Kind, arguments json.RawMessage) (ListOutput, error) {
	out, _, err := listWithSources(ctx, r, k, arguments)
	return out, err
}

func listWithSources(ctx context.Context, r Reader, k Kind, arguments json.RawMessage) (ListOutput, []mcpsources.Reference, error) {
	var in ListInput
	if len(arguments) > 0 {
		if err := json.Unmarshal(arguments, &in); err != nil {
			return ListOutput{}, nil, fmt.Errorf("arguments: %w", err)
		}
	}
	if !k.Namespaced {
		in.Namespace = ""
	}
	if err := allowed(ctx, r, k, "list", "", in.Namespace); err != nil {
		return ListOutput{}, nil, err
	}
	limit := in.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	var resource dynamic.ResourceInterface = r.Client.Resource(k.GVR())
	if in.Namespace != "" {
		resource = r.Client.Resource(k.GVR()).Namespace(in.Namespace)
	}
	list, err := resource.List(ctx, metav1.ListOptions{Limit: limit, LabelSelector: in.LabelSelector})
	if err != nil {
		return ListOutput{}, nil, readError(err, k, "list", "")
	}
	out := ListOutput{Items: make([]Summary, 0, len(list.Items)), Truncated: list.GetContinue() != ""}
	if int64(len(list.Items)) > limit {
		// A server that ignored the limit: the cut is made here.
		list.Items, out.Truncated = list.Items[:limit], true
	}
	refs := make([]mcpsources.Reference, 0, len(list.Items))
	for i := range list.Items {
		out.Items = append(out.Items, Summarize(&list.Items[i]))
		refs = append(refs, sourceRef(k, &list.Items[i]))
	}
	return out, refs, nil
}

// Get is get_<singular>: the object, less its managed fields.
func Get(ctx context.Context, r Reader, k Kind, arguments json.RawMessage) (map[string]any, error) {
	obj, _, err := getWithSources(ctx, r, k, arguments)
	return obj, err
}

func getWithSources(ctx context.Context, r Reader, k Kind, arguments json.RawMessage) (map[string]any, []mcpsources.Reference, error) {
	var in GetInput
	if len(arguments) > 0 {
		if err := json.Unmarshal(arguments, &in); err != nil {
			return nil, nil, fmt.Errorf("arguments: %w", err)
		}
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return nil, nil, errors.New("name is required")
	}
	if !k.Namespaced {
		in.Namespace = ""
	} else if in.Namespace == "" {
		return nil, nil, fmt.Errorf("namespace is required: %s objects are namespaced", k.Kind)
	}
	if err := allowed(ctx, r, k, "get", in.Name, in.Namespace); err != nil {
		return nil, nil, err
	}
	var resource dynamic.ResourceInterface = r.Client.Resource(k.GVR())
	if in.Namespace != "" {
		resource = r.Client.Resource(k.GVR()).Namespace(in.Namespace)
	}
	obj, err := resource.Get(ctx, in.Name, metav1.GetOptions{})
	if err != nil {
		return nil, nil, readError(err, k, "get", in.Name)
	}
	ref := sourceRef(k, obj)
	unstructured.RemoveNestedField(obj.Object, "metadata", "managedFields")
	return obj.Object, []mcpsources.Reference{ref}, nil
}

func sourceRef(k Kind, obj *unstructured.Unstructured) mcpsources.Reference {
	ref := mcpsources.Get(mcpsources.Object{
		Group:     k.Group,
		Version:   k.Version,
		Resource:  k.Plural,
		Namespace: obj.GetNamespace(),
		Name:      obj.GetName(),
		UID:       string(obj.GetUID()),
	})
	if displayName, ok, _ := unstructured.NestedString(obj.Object, "spec", "displayName"); ok && strings.TrimSpace(displayName) != "" {
		ref.Label = strings.TrimSpace(displayName)
	}
	return ref
}

// allowed asks r.Allowed, when there is one, whether the caller may verb the
// kind, and refuses in its words when not.
func allowed(ctx context.Context, r Reader, k Kind, verb, name, namespace string) error {
	if r.Allowed == nil {
		return nil
	}
	ok, err := r.Allowed(ctx, authorizationv1.ResourceAttributes{Group: k.Group, Resource: k.Plural, Verb: verb, Name: name, Namespace: namespace})
	if err != nil {
		return fmt.Errorf("asking whether you may %s %s: %w", verb, k.Plural, err)
	}
	if !ok {
		return forbidden(k, verb, name)
	}
	return nil
}

func forbidden(k Kind, verb, name string) error {
	what := k.Plural + " of " + k.Group
	if name != "" {
		what = k.Kind + " " + name
	}
	return fmt.Errorf("you may not %s %s in this workspace: its people have not granted your identity that", verb, what)
}

// readError is a read's failure as the model is told it.
func readError(err error, k Kind, verb, name string) error {
	switch {
	case apierrors.IsForbidden(err):
		return forbidden(k, verb, name)
	case apierrors.IsNotFound(err) && name != "":
		return fmt.Errorf("there is no %s named %s in this workspace", k.Kind, name)
	}
	return fmt.Errorf("%s %s: %w", verb, k.Plural, err)
}

// Summarize is one object's summary: its identity, its phase and its
// conditions, and nothing of its spec.
func Summarize(obj *unstructured.Unstructured) Summary {
	s := Summary{
		Name:       obj.GetName(),
		Namespace:  obj.GetNamespace(),
		Generation: obj.GetGeneration(),
		Deleting:   obj.GetDeletionTimestamp() != nil,
	}
	if created := obj.GetCreationTimestamp(); !created.IsZero() {
		s.Created = created.UTC().Format("2006-01-02T15:04:05Z")
	}
	if observed, ok, _ := unstructured.NestedInt64(obj.Object, "status", "observedGeneration"); ok {
		s.ObservedGeneration = observed
	}
	s.Phase, _, _ = unstructured.NestedString(obj.Object, "status", "phase")
	conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, raw := range conditions {
		c, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		str := func(key string) string { v, _ := c[key].(string); return v }
		condition := Condition{Type: str("type"), Status: str("status"), Reason: str("reason"), Message: truncateRunes(str("message"), messageMax), LastTransitionTime: str("lastTransitionTime")}
		if condition.Type == "Ready" {
			s.Ready = condition.Status
		}
		s.Conditions = append(s.Conditions, condition)
	}
	return s
}

func truncateRunes(s string, maxRunes int) string {
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i] + "…"
		}
		count++
	}
	return s
}

// Register adds the read tools of kinds to srv, reading with the Reader
// reader builds for each call. An add-on adds its own tools after: one of the
// same name replaces the generated one.
func Register(srv *mcp.Server, kinds []Kind, reader func(ctx context.Context) (Reader, error)) {
	for _, k := range kinds {
		k := k
		srv.AddTool(&mcp.Tool{Name: k.ListToolName(), Description: ListDescription(k), InputSchema: ListSchema(k),
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
			func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				r, err := reader(ctx)
				if err != nil {
					return result(ListOutput{}, nil, err)
				}
				return result(listWithSources(ctx, r, k, req.Params.Arguments))
			})
		srv.AddTool(&mcp.Tool{Name: k.GetToolName(), Description: GetDescription(k), InputSchema: GetSchema(k),
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
			func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				r, err := reader(ctx)
				if err != nil {
					return result(map[string]any(nil), nil, err)
				}
				return result(getWithSources(ctx, r, k, req.Params.Arguments))
			})
	}
}

// result is a tool's answer: the value as JSON text (with provenance sources
// attached when present), or the error as a failed call the model sees.
func result[T any](value T, refs []mcpsources.Reference, err error) (*mcp.CallToolResult, error) {
	if err != nil {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}, nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("the tool's result is not JSON: %w", err)
	}
	return &mcp.CallToolResult{Meta: mcpsources.Attach(nil, refs...), Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}, nil
}
