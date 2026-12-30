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

// Package install is the one-shot bootstrap an add-on runs against its own
// workspace, with a kubeconfig of one of its authors: the APIResourceSchemas,
// the APIExport, and the APIExportEndpointSlice the add-on's controllers watch
// the export through. The schemas and the export are files the add-on ships
// (Options.Files) and are applied as they stand.
//
// An add-on that defines kinds of its own in its workspace passes them as
// Options.PrivateCRDs, and writes objects of them in Options.BeforeExport.
//
// Every step is idempotent. What an earlier run wrote that the add-on no
// longer ships is pruned: an APIResourceSchema the files and the APIExport no
// longer name. The bindings of the add-ons it requires are the hub's, made
// for the Addon's spec.requires (BindRequirements).
//
// The schemas, the APIExport, the endpoint slice, the self-binding and the
// bindings of required add-ons are owned by the workspace's Addon
// (addonOwner). Deleting that Addon, or the workspace's binding of the
// extensions API that serves it, therefore has kcp's garbage collector delete
// them all, and with the APIExport every tenant's binding of the add-on stops
// serving: nothing of the platform deletes an Addon (the hub creates it, its
// authors may not delete it), so that is a kcp administrator's deliberate
// act. The private CRDs are not owned: they hold the add-on's own state, and
// a CRD's deletion takes every object of its kind with it.
package install

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

var (
	apiResourceSchemaGVR = schema.GroupVersionResource{
		Group: "apis.kcp.io", Version: "v1alpha1", Resource: "apiresourceschemas",
	}
	// APIExport is v1alpha2 (matches the hub provisioner and Enable flow).
	apiExportGVR = schema.GroupVersionResource{
		Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apiexports",
	}
	apiExportEndpointSliceGVR = schema.GroupVersionResource{
		Group: "apis.kcp.io", Version: "v1alpha1", Resource: "apiexportendpointslices",
	}
	apiBindingGVR = schema.GroupVersionResource{
		Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apibindings",
	}
)

// Options bundles everything a provider's init needs.
type Options struct {
	// PrivateCRDs are kinds the add-on defines in its own workspace that are
	// not part of its APIExport, such as the EndpointSlice its verbs name.
	PrivateCRDs []*unstructured.Unstructured
	// Config is a rest.Config for the add-on's workspace, of one of its authors
	// (its Host already targets it, e.g. .../clusters/root:railgrid:system:addons:code).
	Config *rest.Config
	// ExportName is the add-on's APIExport name (also the endpoint slice's),
	// e.g. "code.providers.railgrid.ai".
	ExportName string
	// Files holds the APIExport and its APIResourceSchemas, as the add-on
	// ships them (its assets/kcp, embedded in the binary):
	//
	//   apiexport.yaml   the APIExport: claims and verbs hand-written, schema
	//                    names written by codegen
	//   *.yaml           the APIResourceSchemas apigen generated
	//                    (apiresourceschema-<resource>.<group>.yaml)
	//
	// Required.
	Files fs.FS

	// Requires is the add-ons this one requires: its Addon's spec.requires.
	// The hub binds their exports in the add-on's workspace once the Addon
	// says so, and the claims of the APIExport on their API groups get their
	// identities (BindRequirements).
	Requires []extensionsv1alpha1.AddonRequirement

	// BeforeExport runs after the schemas and the private CRDs are in place and
	// before the APIExport is applied. An export with verbs of its own names,
	// on each, the object that says where kcp forwards them; that object is of
	// a kind the add-on defines, and it has to exist first.
	BeforeExport func(ctx context.Context, client dynamic.Interface) error
}

// Bootstrap runs the full provider workspace bootstrap idempotently:
// private CRDs → schemas → the exports of the required add-ons, bound by the
// hub →
// BeforeExport → APIExport → schemas no longer used, pruned →
// APIExportEndpointSlice → the add-on's workspace binding its own export.
// Safe to re-run.
func Bootstrap(ctx context.Context, opts Options) error {
	if opts.Config == nil {
		return fmt.Errorf("install: Config is required")
	}
	if opts.ExportName == "" {
		return fmt.Errorf("install: ExportName is required")
	}
	cl, err := dynamic.NewForConfig(opts.Config)
	if err != nil {
		return fmt.Errorf("install: dynamic client: %w", err)
	}

	if opts.Files == nil {
		return fmt.Errorf("install: Files is required")
	}
	export, err := LoadAPIExport(opts.Files)
	if err != nil {
		return fmt.Errorf("install: %w", err)
	}
	// The export the add-on ships and the export the rest of init wires up
	// (the endpoint slice) must be the same object. They are written down in
	// two places, apiexport.yaml and the add-on's APIExportName constant, so
	// check rather than assume: a mismatch would surface as a slice for an
	// export that does not exist.
	if name := export.GetName(); name != opts.ExportName {
		return fmt.Errorf("install: %s declares APIExport %q but init was configured for %q; re-run codegen", APIExportFileName, name, opts.ExportName)
	}
	// Everything from here on talks to kcp. Wait for it to answer first:
	// init's pod is fresh, and the first dial may be refused for reasons
	// that pass in seconds (waitReachable).
	if err := waitReachable(ctx, opts.Config); err != nil {
		return fmt.Errorf("install: %w", err)
	}
	owner, err := addonOwner(ctx, cl)
	if err != nil {
		return fmt.Errorf("install: %w", err)
	}
	for _, crd := range opts.PrivateCRDs {
		if crd == nil || crd.GetName() == "" {
			return fmt.Errorf("install: private CRDs must be named objects")
		}
		if err := applyUnstructured(ctx, cl, crdGVR, crd); err != nil {
			return fmt.Errorf("install: apply private CRD %s: %w", crd.GetName(), err)
		}
		// Established, not just created: kcp replicates an object an export
		// references through the kind's own API, and an export applied before
		// the kind is served is never routed anywhere.
		if err := waitForCRDEstablished(ctx, cl, crd.GetName()); err != nil {
			return fmt.Errorf("install: private CRD %s: %w", crd.GetName(), err)
		}
	}
	if err := ApplySchemas(ctx, cl, opts.Files, owner); err != nil {
		return fmt.Errorf("install: apply schemas: %w", err)
	}
	if err := BindRequirements(ctx, cl, export, opts.Requires); err != nil {
		return fmt.Errorf("install: %w", err)
	}
	if err := ValidateClaimScopes(export); err != nil {
		return fmt.Errorf("install: %w", err)
	}
	if opts.BeforeExport != nil {
		if err := opts.BeforeExport(ctx, cl); err != nil {
			return fmt.Errorf("install: %w", err)
		}
	}
	if err := ApplyAPIExport(ctx, cl, export, owner); err != nil {
		return fmt.Errorf("install: apply APIExport: %w", err)
	}
	if err := PruneSchemas(ctx, cl, opts.Files, opts.ExportName, owner); err != nil {
		return fmt.Errorf("install: prune schemas: %w", err)
	}
	if err := EnsureAPIExportEndpointSlice(ctx, cl, opts.ExportName, opts.ExportName, "", owner); err != nil {
		return fmt.Errorf("install: ensure APIExportEndpointSlice: %w", err)
	}
	if err := EnsureSelfBinding(ctx, cl, export, owner); err != nil {
		return fmt.Errorf("install: %w", err)
	}
	return nil
}

// EnsureSelfBinding binds export in the workspace it is in, with every
// permission claim accepted within the selector the export proposes, as a
// workspace that binds the add-on does. That makes the add-on's workspace one
// the add-on serves, so its workspace resources can be read there through kcp:
// the hub reads the micro-frontend (ui) that way. The binding is named after
// the export, and owned by owner. Its claims follow the export's on every run.
//
// It is the only writer of the binding's claims: nothing of anybody else's is
// lost by bringing them to the export's. kcp keeps an accepted claim's
// selector immutable, though, so a claim whose selector the export changed is
// dropped in one write and accepted anew in a second, and a binding whose
// claims are as the export says is not written at all.
func EnsureSelfBinding(ctx context.Context, cl dynamic.Interface, export *unstructured.Unstructured, owner *metav1.OwnerReference) error {
	name := export.GetName()
	exportClaims, _, err := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	if err != nil {
		return fmt.Errorf("reading the permission claims of APIExport %s: %w", name, err)
	}
	claims := make([]any, 0, len(exportClaims))
	for _, raw := range exportClaims {
		claim, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("APIExport %s: a permission claim is not a mapping", name)
		}
		accepted := map[string]any{"state": "Accepted", "selector": map[string]any{"matchAll": true}}
		for _, key := range []string{"group", "resource", "verbs", "identityHash"} {
			if value, ok := claim[key]; ok {
				accepted[key] = value
			}
		}
		if selector, ok := claim["defaultSelector"]; ok {
			accepted["selector"] = selector
		}
		claims = append(claims, accepted)
	}
	desired := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiBindingGVR.GroupVersion().String(),
		"kind":       "APIBinding",
		"metadata":   map[string]any{"name": name},
		"spec": map[string]any{
			"reference":        map[string]any{"export": map[string]any{"name": name}},
			"permissionClaims": claims,
		},
	}}
	withOwner(desired, owner)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		existing, err := cl.Resource(apiBindingGVR).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			if _, err := cl.Resource(apiBindingGVR).Create(ctx, desired, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
				return fmt.Errorf("binding APIExport %s in its own workspace: %w", name, err)
			}
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading APIBinding %s: %w", name, err)
		}

		current, _, err := unstructured.NestedSlice(existing.Object, "spec", "permissionClaims")
		if err != nil {
			return fmt.Errorf("reading the permission claims of APIBinding %s: %w", name, err)
		}
		same, reselected := compareClaims(current, claims)
		if same && owns(owner, existing) == (owner != nil) {
			return nil
		}
		write := func(claims []any) error {
			if err := unstructured.SetNestedSlice(existing.Object, claims, "spec", "permissionClaims"); err != nil {
				return err
			}
			withOwner(existing, owner)
			updated, err := cl.Resource(apiBindingGVR).Update(ctx, existing, metav1.UpdateOptions{})
			if err != nil {
				return err
			}
			existing = updated
			return nil
		}
		if len(reselected) > 0 {
			kept := make([]any, 0, len(current))
			for _, claim := range current {
				if !reselected[claimKeyOf(claim)] {
					kept = append(kept, claim)
				}
			}
			if err := write(kept); err != nil {
				return fmt.Errorf("dropping the claims of APIBinding %s whose selector changed: %w", name, err)
			}
		}
		if err := write(claims); err != nil {
			return fmt.Errorf("updating APIBinding %s: %w", name, err)
		}
		return nil
	})
}

// claimKey is what kcp keys a binding's claims by.
type claimKey struct{ group, resource, identityHash string }

func claimKeyOf(raw any) claimKey {
	claim, _ := raw.(map[string]any)
	group, _ := claim["group"].(string)
	resource, _ := claim["resource"].(string)
	identity, _ := claim["identityHash"].(string)
	return claimKey{group, resource, identity}
}

// compareClaims says whether a binding's claims current are desired, and
// which of desired's claims current has with another selector.
func compareClaims(current, desired []any) (same bool, reselected map[claimKey]bool) {
	have := map[claimKey]any{}
	for _, claim := range current {
		have[claimKeyOf(claim)] = claim
	}
	same = len(current) == len(desired)
	reselected = map[claimKey]bool{}
	for _, claim := range desired {
		key := claimKeyOf(claim)
		old, ok := have[key]
		if !ok || !equality.Semantic.DeepEqual(old, claim) {
			same = false
		}
		if ok {
			oldClaim, _ := old.(map[string]any)
			newClaim, _ := claim.(map[string]any)
			if !equality.Semantic.DeepEqual(oldClaim["selector"], newClaim["selector"]) {
				reselected[key] = true
			}
		}
	}
	return same, reselected
}

// APIExportFileName is the generated APIExport inside KCPDir. One fixed name,
// because the file is an output: the provider's codegen writes it and init
// applies it verbatim.
const APIExportFileName = "apiexport.yaml"

// schemaFiles returns the APIResourceSchema files in a KCPDir, sorted for
// determinism. Two layouts are accepted, because two directories in the tree
// legitimately hold schemas:
//
//   - config/kcp/, where apigen writes apiresourceschema-<resource>.<group>.yaml
//     next to the generated apiexport;
//   - the chart's files/, where the schemas sit in a schemas/ subdirectory
//     under their flat <resource>.<group>.yaml names, beside apiexport.yaml.
//
// Anything named apiexport* is the export, not a schema, and is skipped.
func schemaFiles(files fs.FS) ([]string, error) {
	var names []string
	collect := func(from string, required bool) error {
		entries, err := fs.ReadDir(files, from)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && !required {
				return nil
			}
			return fmt.Errorf("reading %s: %w", from, err)
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if !strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml") {
				continue
			}
			if strings.HasPrefix(name, "apiexport") {
				continue
			}
			names = append(names, path.Join(from, name))
		}
		return nil
	}
	if err := collect(".", true); err != nil {
		return nil, err
	}
	if err := collect("schemas", false); err != nil {
		return nil, err
	}
	sort.Strings(names)
	return names, nil
}

// ApplySchemas applies every APIResourceSchema in files, in sorted
// order for determinism, owned by owner. APIResourceSchemas are immutable in
// kcp, so re-applying the same name only makes sure owner owns it; a body
// change must come with a new version-prefixed name, which hack/apigen.sh
// mints, and PruneSchemas removes the one it replaces.
func ApplySchemas(ctx context.Context, cl dynamic.Interface, files fs.FS, owner *metav1.OwnerReference) error {
	names, err := schemaFiles(files)
	if err != nil {
		return err
	}
	existingByName := map[string]*unstructured.Unstructured{}
	if existingList, err := cl.Resource(apiResourceSchemaGVR).List(ctx, metav1.ListOptions{}); err == nil {
		for i := range existingList.Items {
			item := &existingList.Items[i]
			existingByName[item.GetName()] = item
		}
	}
	for _, name := range names {
		u, err := readSchema(files, name)
		if err != nil {
			return err
		}
		if existing, ok := existingByName[u.GetName()]; ok {
			if owner == nil || owns(owner, existing) {
				continue
			}
			if err := mark(ctx, cl, apiResourceSchemaGVR, existing, owner, nil); err != nil {
				return fmt.Errorf("marking schema %s: %w", u.GetName(), err)
			}
			continue
		}
		withOwner(u, owner)
		_, err = cl.Resource(apiResourceSchemaGVR).Create(ctx, u, metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) && owner != nil {
			existing, getErr := cl.Resource(apiResourceSchemaGVR).Get(ctx, u.GetName(), metav1.GetOptions{})
			if getErr != nil {
				return fmt.Errorf("reading schema %s: %w", u.GetName(), getErr)
			}
			err = mark(ctx, cl, apiResourceSchemaGVR, existing, owner, nil)
		}
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("creating schema %s: %w", u.GetName(), err)
		}
	}
	return nil
}

// PruneSchemas deletes the APIResourceSchemas owner owns that the add-on no
// longer ships: not in files, and not named by the APIExport exportName as it
// is now (whose resources of other writers' groups keep theirs). It runs
// after the APIExport is applied, which is what stops naming a replaced
// schema. Without an owner nothing is known to be the add-on's, and nothing
// is pruned.
func PruneSchemas(ctx context.Context, cl dynamic.Interface, files fs.FS, exportName string, owner *metav1.OwnerReference) error {
	if owner == nil {
		return nil
	}
	shipped := map[string]bool{}
	names, err := schemaFiles(files)
	if err != nil {
		return err
	}
	for _, name := range names {
		u, err := readSchema(files, name)
		if err != nil {
			return err
		}
		shipped[u.GetName()] = true
	}
	export, err := cl.Resource(apiExportGVR).Get(ctx, exportName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("reading APIExport %s: %w", exportName, err)
	}
	resources, _, err := unstructured.NestedSlice(export.Object, "spec", "resources")
	if err != nil {
		return fmt.Errorf("reading spec.resources on APIExport %s: %w", exportName, err)
	}
	for _, raw := range resources {
		if entry, ok := raw.(map[string]any); ok {
			if name, _ := entry["schema"].(string); name != "" {
				shipped[name] = true
			}
		}
	}

	schemas, err := cl.Resource(apiResourceSchemaGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing APIResourceSchemas: %w", err)
	}
	for i := range schemas.Items {
		schema := &schemas.Items[i]
		if shipped[schema.GetName()] || !owns(owner, schema) {
			continue
		}
		if err := cl.Resource(apiResourceSchemaGVR).Delete(ctx, schema.GetName(), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting APIResourceSchema %s, which the add-on no longer ships: %w", schema.GetName(), err)
		}
	}
	return nil
}

func readSchema(files fs.FS, path string) (*unstructured.Unstructured, error) {
	raw, err := fs.ReadFile(files, path)
	if err != nil {
		return nil, fmt.Errorf("reading schema file %s: %w", path, err)
	}
	u := &unstructured.Unstructured{}
	if err := yaml.Unmarshal(raw, &u.Object); err != nil {
		return nil, fmt.Errorf("parsing schema file %s: %w", path, err)
	}
	if u.GetAPIVersion() != "apis.kcp.io/v1alpha1" || u.GetKind() != "APIResourceSchema" {
		return nil, fmt.Errorf("schema file %s: expected APIResourceSchema apis.kcp.io/v1alpha1, got %s/%s", path, u.GetAPIVersion(), u.GetKind())
	}
	if u.GetName() == "" {
		return nil, fmt.Errorf("schema file %s: metadata.name is required", path)
	}
	return u, nil
}

// LoadAPIExport reads the APIExport from files. It is a file the add-on ships,
// so init applies a declaration a reviewer can read in the diff rather than
// one assembled from Go literals at runtime.
func LoadAPIExport(files fs.FS) (*unstructured.Unstructured, error) {
	const path = APIExportFileName
	raw, err := fs.ReadFile(files, path)
	if err != nil {
		return nil, fmt.Errorf("reading APIExport file %s: %w", path, err)
	}
	u := &unstructured.Unstructured{}
	if err := yaml.Unmarshal(raw, &u.Object); err != nil {
		return nil, fmt.Errorf("parsing APIExport file %s: %w", path, err)
	}
	if u.GetAPIVersion() != "apis.kcp.io/v1alpha2" || u.GetKind() != "APIExport" {
		return nil, fmt.Errorf("APIExport file %s: expected APIExport apis.kcp.io/v1alpha2, got %s/%s", path, u.GetAPIVersion(), u.GetKind())
	}
	if u.GetName() == "" {
		return nil, fmt.Errorf("APIExport file %s: metadata.name is required", path)
	}
	return u, nil
}

// ScopedCoreResources are the core-group (built-in Kubernetes) resources a
// provider may only claim with a defaultSelector.
//
// Secrets are the whole list for a reason. A blanket `secrets` claim is the
// credential side-door every cross-provider hand-off used to go through
// (docs/cross-provider-simplification.md, mechanism M3): it hands the
// provider's ServiceAccount read-write access to EVERY Secret in EVERY tenant
// workspace that enables it, including credentials written by the tenant and by
// other providers. Narrowing it to a label the provider stamps on its own
// Secrets is X-4 of that document.
var ScopedCoreResources = map[string]bool{"secrets": true}

// ValidateClaimScopes refuses an APIExport that claims a core-group resource in
// ScopedCoreResources without a defaultSelector.
//
// It runs at init, before the export is applied, because kcp will not refuse it
// for us: an unscoped claim is perfectly valid to kcp and simply grants more
// than the provider needs, silently, in every workspace that binds the export.
// The fix is always the same: add a defaultSelector to the claim in the
// add-on's apiexport.yaml.
func ValidateClaimScopes(export *unstructured.Unstructured) error {
	claims, found, err := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	if err != nil {
		return fmt.Errorf("reading spec.permissionClaims on APIExport %s: %w", export.GetName(), err)
	}
	if !found {
		return nil
	}
	for _, claim := range claims {
		entry, ok := claim.(map[string]any)
		if !ok {
			return fmt.Errorf("APIExport %s: spec.permissionClaims entry is not a mapping", export.GetName())
		}
		group, _ := entry["group"].(string)
		resource, _ := entry["resource"].(string)
		if group != "" || !ScopedCoreResources[resource] {
			continue
		}
		if !narrowed(entry) {
			return fmt.Errorf("APIExport %s claims the core resource %q with no defaultSelector narrowing it: a claim on %s must select the objects this add-on owns, with matchLabels or with matchExpressions that are all `In` a list of values", export.GetName(), resource, resource)
		}
	}
	return nil
}

// narrowed reports whether a claim's defaultSelector names the objects it
// reaches: matchLabels, or matchExpressions each of which is `In` a list of
// values (a label taking one of a few owners). NotIn, Exists and
// DoesNotExist reach objects nobody listed, so they do not narrow.
func narrowed(claim map[string]any) bool {
	matchLabels, _, _ := unstructured.NestedStringMap(claim, "defaultSelector", "matchLabels")
	expressions, _, _ := unstructured.NestedSlice(claim, "defaultSelector", "matchExpressions")
	if len(matchLabels) == 0 && len(expressions) == 0 {
		return false
	}
	for _, raw := range expressions {
		expression, _ := raw.(map[string]any)
		operator, _ := expression["operator"].(string)
		values, _, _ := unstructured.NestedStringSlice(expression, "values")
		if key, _ := expression["key"].(string); key == "" || operator != "In" || len(values) == 0 {
			return false
		}
	}
	return true
}

// ApplyAPIExport applies the provider's generated APIExport: the object read
// from KCPDir/apiexport.yaml, as codegen wrote it. Nothing
// about it is assembled here — the name, the claims and the resources are all
// decided at codegen time and reviewed in the diff.
//
// Before applying, every APIResourceSchema the export references must exist in
// the workspace. A missing one means the chart's apiexport.yaml is newer than
// its schemas (a partial codegen, or a half-built image); kcp would accept the
// export and then serve a kind with no schema behind it.
//
// Merge, don't clobber: spec.resources has multiple writers (this init step,
// plus any runtime controller that mints per-object entries, e.g. the
// infrastructure templates virtual storage). Entries in the API groups this
// step owns are fully reconciled — upserted, and stale ones (renamed/removed
// resources) pruned. Entries in other groups are preserved untouched. The
// export is owned by owner, besides the owners it has.
func ApplyAPIExport(ctx context.Context, cl dynamic.Interface, export *unstructured.Unstructured, owner *metav1.OwnerReference) error {
	exportName := export.GetName()
	if exportName == "" {
		return fmt.Errorf("APIExport has no metadata.name")
	}
	resources, _, err := unstructured.NestedSlice(export.Object, "spec", "resources")
	if err != nil {
		return fmt.Errorf("reading spec.resources on APIExport %s: %w", exportName, err)
	}
	existingSchemas := map[string]bool{}
	if existingList, listErr := cl.Resource(apiResourceSchemaGVR).List(ctx, metav1.ListOptions{}); listErr == nil {
		for i := range existingList.Items {
			existingSchemas[existingList.Items[i].GetName()] = true
		}
	}
	for _, resource := range resources {
		entry, ok := resource.(map[string]any)
		if !ok {
			return fmt.Errorf("APIExport %s: spec.resources entry is not a mapping", exportName)
		}
		// A custom subresource entry names a schema too: the "<Verb>Request"
		// kind's, shipped beside the stored kinds' so that a claimer's virtual
		// workspace can resolve it (kcp-dev/kcp#4388). It is waited for like
		// any other; an export whose verb schema is missing is a half-run
		// codegen.
		name, _ := entry["schema"].(string)
		if name == "" || existingSchemas[name] {
			continue // a virtual-storage entry references no APIResourceSchema, or already observed
		}
		if err := waitForResourceExists(ctx, cl, apiResourceSchemaGVR, name); err != nil {
			return fmt.Errorf("APIExport %s references APIResourceSchema %s, which is not in this workspace: %w", exportName, name, err)
		}
	}

	desired := export.DeepCopy()
	desired.SetResourceVersion("")
	withOwner(desired, owner)

	existing, err := cl.Resource(apiExportGVR).Get(ctx, exportName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if _, err = cl.Resource(apiExportGVR).Create(ctx, desired, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("creating APIExport %s: %w", exportName, err)
		}
		// Read-after-write: when the provider workspace is still being
		// (re)provisioned, the Create can report success without the object
		// durably landing (the write races the workspace bootstrap). Poll until
		// the export is observable so a lost write fails LOUDLY here — where the
		// init retries — instead of surfacing later as the misleading
		// "no permission to bind to export" from APIExportEndpointSlice admission,
		// which reports a *missing* export as a bind-permission error.
		if err := waitForResourceExists(ctx, cl, apiExportGVR, exportName); err != nil {
			return fmt.Errorf("APIExport %s not observable after create (workspace may still be provisioning): %w", exportName, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("getting existing APIExport %s: %w", exportName, err)
	}

	existingResources, _, err := unstructured.NestedSlice(existing.Object, "spec", "resources")
	if err != nil {
		return fmt.Errorf("reading existing spec.resources on APIExport %s: %w", exportName, err)
	}
	if err := unstructured.SetNestedSlice(desired.Object, mergeAPIExportResources(existingResources, resources), "spec", "resources"); err != nil {
		return fmt.Errorf("merging spec.resources for APIExport %s: %w", exportName, err)
	}
	desired.SetResourceVersion(existing.GetResourceVersion())
	desired.SetOwnerReferences(existing.GetOwnerReferences())
	withOwner(desired, owner)
	annotations := map[string]string{}
	for k, v := range existing.GetAnnotations() {
		annotations[k] = v
	}
	// The annotations Generate writes are the add-on's to say: each follows
	// what was generated, and one it no longer writes goes.
	for _, key := range generatedExportAnnotations {
		if val, ok := export.GetAnnotations()[key]; ok && val != "" {
			annotations[key] = val
		} else {
			delete(annotations, key)
		}
	}
	if len(annotations) == 0 {
		desired.SetAnnotations(nil)
	} else {
		desired.SetAnnotations(annotations)
	}
	if equality.Semantic.DeepEqual(existing.Object["spec"], desired.Object["spec"]) &&
		equality.Semantic.DeepEqual(existing.GetOwnerReferences(), desired.GetOwnerReferences()) &&
		equality.Semantic.DeepEqual(existing.GetAnnotations(), desired.GetAnnotations()) {
		return nil
	}
	if _, err := cl.Resource(apiExportGVR).Update(ctx, desired, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("updating APIExport %s: %w", exportName, err)
	}
	return nil
}

// waitForResourceExists polls until a cluster-scoped resource is observable via
// Get, or the deadline passes. It guards create-then-vanish races: when a
// provider workspace is being (re)provisioned concurrently, a Create can return
// success without the object durably landing. Returns nil once the object is
// readable, or the last error / a timeout otherwise.
func waitForResourceExists(ctx context.Context, cl dynamic.Interface, gvr schema.GroupVersionResource, name string) error {
	return wait.PollUntilContextTimeout(ctx, 500*time.Millisecond, 15*time.Second, true, func(ctx context.Context) (bool, error) {
		if _, err := cl.Resource(gvr).Get(ctx, name, metav1.GetOptions{}); err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}
		return true, nil
	})
}

// EnsureAPIExportEndpointSlice ensures an APIExportEndpointSlice referencing the
// provider's APIExport exists in the workspace cl targets.
//
// workspacePath is the canonical path of the workspace the APIExport lives in.
// Empty means "the workspace cl targets": the path is resolved from that
// workspace's LogicalCluster, so callers stay workspace-agnostic (platform and
// org-hosted providers alike), and it is always written to spec.export.path.
//
// The slice must never be path-less. kcp does resolve an unset path to the
// slice's own logical cluster when serving, but each shard's endpoint-URL
// publisher finds the slices affected by an APIBinding through the binding's
// export reference, which is a canonical path; a path-less slice is indexed only
// under its logical-cluster name, so the lookup misses it. The first binding of
// the export on a shard other than the export's own then never makes that shard
// publish its virtual-workspace URL, and the provider silently reconciles
// nothing in tenant workspaces there until something else touches the slice.
// kcp versions that resolve the export in that lookup are not affected; writing
// the path keeps every version working.
//
// spec.export is immutable, so a slice cannot be brought to another path in
// place. A path-less slice of this export (kcp itself writes one when the
// export has no kcp.io/path annotation yet, and so did older SDKs) is deleted
// and created again with the path: kcp offers no way without the moment in
// between, and a failure there is repaired by the next run. A slice of
// another export, or with another path, is reported instead: it is not one
// this step can tell is safe to replace. The slice is owned by owner.
func EnsureAPIExportEndpointSlice(ctx context.Context, cl dynamic.Interface, sliceName, exportName, workspacePath string, owner *metav1.OwnerReference) error {
	if workspacePath == "" {
		resolved, err := workspacePathOf(ctx, cl)
		if err != nil {
			return fmt.Errorf("resolving workspace path for APIExportEndpointSlice %s: %w", sliceName, err)
		}
		workspacePath = resolved
	}
	want := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apis.kcp.io/v1alpha1",
		"kind":       "APIExportEndpointSlice",
		"metadata":   map[string]any{"name": sliceName},
		"spec": map[string]any{"export": map[string]any{
			"name": exportName,
			"path": workspacePath,
		}},
	}}
	withOwner(want, owner)

	existing, err := cl.Resource(apiExportEndpointSliceGVR).Get(ctx, sliceName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if _, err = cl.Resource(apiExportEndpointSliceGVR).Create(ctx, want, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("creating APIExportEndpointSlice %s: %w", sliceName, err)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("getting APIExportEndpointSlice %s: %w", sliceName, err)
	}
	existingName, _, _ := unstructured.NestedString(existing.Object, "spec", "export", "name")
	existingPath, _, _ := unstructured.NestedString(existing.Object, "spec", "export", "path")
	if existingName == exportName && existingPath == "" {
		if err := cl.Resource(apiExportEndpointSliceGVR).Delete(ctx, sliceName, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: ptr.To(existing.GetUID())},
		}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting path-less APIExportEndpointSlice %s: %w", sliceName, err)
		}
		if _, err = cl.Resource(apiExportEndpointSliceGVR).Create(ctx, want, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("recreating APIExportEndpointSlice %s with its path: %w", sliceName, err)
		}
		return nil
	}
	if existingName != exportName || existingPath != workspacePath {
		return fmt.Errorf("APIExportEndpointSlice %s is of APIExport %q in %q, not %q in %q, and spec.export cannot be changed: delete the slice to have it made again",
			sliceName, existingName, existingPath, exportName, workspacePath)
	}
	return mark(ctx, cl, apiExportEndpointSliceGVR, existing, owner, nil)
}

// logicalClusterGVR is kcp's per-workspace singleton, named "cluster", whose
// kcp.io/path annotation is the workspace's canonical path.
var logicalClusterGVR = schema.GroupVersionResource{
	Group: "core.kcp.io", Version: "v1alpha1", Resource: "logicalclusters",
}

// workspacePathOf returns the canonical path of the workspace cl is scoped to.
func workspacePathOf(ctx context.Context, cl dynamic.Interface) (string, error) {
	lc, err := cl.Resource(logicalClusterGVR).Get(ctx, "cluster", metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("getting LogicalCluster: %w", err)
	}
	path := lc.GetAnnotations()["kcp.io/path"]
	if path == "" {
		return "", fmt.Errorf("LogicalCluster carries no kcp.io/path annotation")
	}
	return path, nil
}

// applyUnstructured is a create-or-update helper for cluster-scoped resources.
func applyUnstructured(ctx context.Context, cl dynamic.Interface, gvr schema.GroupVersionResource, desired *unstructured.Unstructured) error {
	existing, err := cl.Resource(gvr).Get(ctx, desired.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = cl.Resource(gvr).Create(ctx, desired, metav1.CreateOptions{})
		return err
	}
	if err != nil {
		return err
	}
	// This is a replace, so metadata written by others must be carried over:
	// kcp stamps internal.kcp.io/replicate on bind ClusterRoles, and its
	// reserved-metadata admission rejects an update that drops that key from a
	// non-system identity. Keys the desired object sets win.
	labels := existing.GetLabels()
	for k, v := range desired.GetLabels() {
		if labels == nil {
			labels = map[string]string{}
		}
		labels[k] = v
	}
	annotations := existing.GetAnnotations()
	for k, v := range desired.GetAnnotations() {
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[k] = v
	}
	desired.SetLabels(labels)
	desired.SetAnnotations(annotations)
	owners := existing.GetOwnerReferences()
	for _, ref := range desired.GetOwnerReferences() {
		if !owns(&ref, existing) {
			owners = append(owners, ref)
		}
	}
	desired.SetOwnerReferences(owners)
	desired.SetResourceVersion(existing.GetResourceVersion())
	_, err = cl.Resource(gvr).Update(ctx, desired, metav1.UpdateOptions{})
	return err
}

// mergeAPIExportResources upserts the owned entries (keyed by group+name) into
// existing. Owned entries win and come first for deterministic output.
//
// Within the API groups init owns (the groups its schema files declare), the
// owned set is authoritative: a pre-existing entry in an owned group whose
// name is no longer owned is a leftover from a renamed/removed resource
// (e.g. agentruns → runs) and is pruned. Entries in foreign groups are
// preserved — those belong to runtime writers (e.g. the infrastructure
// templates controller minting per-template entries in per-template groups).
func mergeAPIExportResources(existing, owned []any) []any {
	parse := func(r any) (group, name string, ok bool) {
		m, ok := r.(map[string]any)
		if !ok {
			return "", "", false
		}
		group, _ = m["group"].(string)
		name, _ = m["name"].(string)
		return group, name, true
	}
	ownedKeys := make(map[string]struct{}, len(owned))
	ownedGroups := make(map[string]struct{}, len(owned))
	for _, r := range owned {
		if group, name, ok := parse(r); ok {
			ownedKeys[group+"/"+name] = struct{}{}
			ownedGroups[group] = struct{}{}
		}
	}
	out := make([]any, 0, len(owned)+len(existing))
	out = append(out, owned...)
	for _, r := range existing {
		group, name, ok := parse(r)
		if !ok {
			out = append(out, r)
			continue
		}
		if _, isOwned := ownedKeys[group+"/"+name]; isOwned {
			continue
		}
		if _, groupOwned := ownedGroups[group]; groupOwned {
			// Stale entry in an init-owned group — prune.
			continue
		}
		out = append(out, r)
	}
	return out
}
