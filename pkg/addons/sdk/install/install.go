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
// Every step is idempotent.
package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"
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
)

// Options bundles everything a provider's init needs.
type Options struct {
	// PrivateCRDs are provider-owned runtime types that are not themselves
	// APIExport schemas. Platform providers apply them from init; organization
	// providers include the declarations in the authenticated Hub bootstrap,
	// which validates them and applies both the CRDs and their exact runtime
	// object permissions.
	PrivateCRDs []*unstructured.Unstructured
	// Config is the workspace-admin rest.Config (its Host already targets the
	// provider workspace cluster, e.g. .../clusters/root:railgrid:providers:code).
	Config *rest.Config
	// ExportName is the provider's APIExport name (also the slice name by
	// convention), e.g. "code.providers.railgrid.ai".
	ExportName string
	// WorkspacePath is the logical-cluster path the APIExport lives in, e.g.
	// "root:railgrid:providers:code".
	//
	// OPTIONAL, and normally best left empty: empty means "the workspace Config
	// targets", which is where the endpoint slice and the export both live. It
	// is resolved at install time from that workspace's LogicalCluster and
	// written to the slice explicitly (see EnsureAPIExportEndpointSlice).
	//
	// Leaving it empty is what makes a provider chart workspace-agnostic: the
	// same chart bootstraps correctly whether its kubeconfig points at
	// root:railgrid:providers/<name> or at an org's own
	// root:railgrid:tenants/<org>/providers/<name>. Hardcoding a platform path
	// here instead would publish endpoints for an export that does not exist at
	// that path when the provider is self-hosted by an organization.
	//
	// Set it only to reference an export in a DIFFERENT workspace than the one
	// Config targets.
	WorkspacePath string
	// APIExportEndpointSliceAliases asks the installer to create additional
	// APIExportEndpointSlices pointing to the same export. A small number of
	// existing provider controllers use a stable slice name independent of the
	// APIExport name.
	APIExportEndpointSliceAliases []string
	// KCPDir is the directory holding the generated APIExport and its
	// APIResourceSchemas, exactly as codegen wrote them:
	//
	//   apiexport.yaml   the generated APIExport (name + permission claims
	//                    from manifest.yaml, resources from kcp apigen)
	//   *.yaml           the APIResourceSchemas, either directly in KCPDir
	//                    (apiresourceschema-<resource>.<group>.yaml, as
	//                    config/kcp/ names them) or in a schemas/
	//                    subdirectory (the chart's flat
	//                    <resource>.<group>.yaml names)
	//
	// The chart's deploy/chart/files/ IS this directory: it is baked into the
	// image at /etc/railgrid/kcp and pointed at by RAILGRID_KCP_DIR. Required.
	Files fs.FS
	// PrivateCRDs are optional runtime types not generated from the APIExport.
	// Platform providers apply them before the export; organization providers
	// submit them for Hub validation and application.

	// BeforeExport runs after the schemas and the private CRDs are in place and
	// before the APIExport is applied. An export with verbs of its own names,
	// on each, the object that says where kcp forwards them; that object is of
	// a kind the add-on defines, and it has to exist first.
	BeforeExport func(ctx context.Context, client dynamic.Interface) error

	// VirtualStorage resolves runtime catalog projections before publishing the
	// export. Referenced endpoint slices must already exist. This avoids briefly
	// exposing empty tenant-local CRD storage on every provider restart.
	VirtualStorage map[schema.GroupResource]corev1.TypedLocalObjectReference
}

// Bootstrap runs the full provider workspace bootstrap idempotently:
// private CRDs → schemas → BeforeExport → APIExport → APIExportEndpointSlice.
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
	// The export the provider ships and the export the rest of init wires up
	// (endpoint slice, bind grant) must be the same object. They are written
	// down in two places — manifest.yaml, which generates the file, and the
	// provider's own apiExportName constant — so check rather than assume: a
	// mismatch would otherwise surface as a slice for an export that does not
	// exist, which kcp reports as a bind-permission error.
	if name := export.GetName(); name != opts.ExportName {
		return fmt.Errorf("install: %s declares APIExport %q but init was configured for %q; re-run codegen", APIExportFileName, name, opts.ExportName)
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
	if err := ApplySchemas(ctx, cl, opts.Files); err != nil {
		return fmt.Errorf("install: apply schemas: %w", err)
	}
	if err := ValidateClaimScopes(export); err != nil {
		return fmt.Errorf("install: %w", err)
	}
	if opts.BeforeExport != nil {
		if err := opts.BeforeExport(ctx, cl); err != nil {
			return fmt.Errorf("install: %w", err)
		}
	}
	if err := configureVirtualStorage(export, opts.VirtualStorage); err != nil {
		return err
	}
	if err := ApplyAPIExport(ctx, cl, export); err != nil {
		return fmt.Errorf("install: apply APIExport: %w", err)
	}
	if err := EnsureAPIExportEndpointSlice(ctx, cl, opts.ExportName, opts.ExportName, opts.WorkspacePath); err != nil {
		return fmt.Errorf("install: ensure APIExportEndpointSlice: %w", err)
	}
	aliases, err := validatedEndpointSliceAliases(opts.ExportName, opts.APIExportEndpointSliceAliases)
	if err != nil {
		return fmt.Errorf("install: %w", err)
	}
	for _, alias := range aliases {
		if err := EnsureAPIExportEndpointSlice(ctx, cl, alias, opts.ExportName, opts.WorkspacePath); err != nil {
			return fmt.Errorf("install: ensure APIExportEndpointSlice alias %s: %w", alias, err)
		}
	}
	return nil
}

func validatedEndpointSliceAliases(exportName string, aliases []string) ([]string, error) {
	seen := map[string]bool{exportName: true}
	out := make([]string, 0, len(aliases))
	for _, alias := range aliases {
		if len(validation.IsDNS1123Label(alias)) != 0 || seen[alias] {
			return nil, fmt.Errorf("APIExport endpoint slice alias %q is invalid or duplicated", alias)
		}
		seen[alias] = true
		out = append(out, alias)
	}
	return out, nil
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
// order for determinism. APIResourceSchemas are immutable in kcp, so
// re-applying the same name is a no-op (AlreadyExists tolerated); a body change
// must come with a new version-prefixed name, which hack/apigen.sh mints.
func ApplySchemas(ctx context.Context, cl dynamic.Interface, files fs.FS) error {
	names, err := schemaFiles(files)
	if err != nil {
		return err
	}
	for _, name := range names {
		u, err := readSchema(files, name)
		if err != nil {
			return err
		}
		if _, err := cl.Resource(apiResourceSchemaGVR).Create(ctx, u, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("creating schema %s: %w", u.GetName(), err)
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

// LoadAPIExport reads the generated APIExport from path. The file is written by
// provider-sdk/cmd/apiexportgen out of manifest.yaml (name + permission claims)
// and kcp apigen (resources), so init applies a declaration a reviewer can read
// in the diff rather than one assembled from Go literals at runtime.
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
// The generated file is an output of the manifest, so the fix is always the
// same — add spec.requires[].resources[].selector.matchLabels to manifest.yaml
// and re-run codegen.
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
		matchLabels, _, _ := unstructured.NestedStringMap(entry, "defaultSelector", "matchLabels")
		if len(matchLabels) == 0 {
			return fmt.Errorf("APIExport %s claims the core resource %q with no defaultSelector.matchLabels: a claim on %s must be narrowed to the objects this provider owns (add spec.requires[].resources[].selector.matchLabels to manifest.yaml and re-run codegen)", export.GetName(), resource, resource)
		}
	}
	return nil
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
// resources) pruned. Entries in other groups are preserved untouched.
func ApplyAPIExport(ctx context.Context, cl dynamic.Interface, export *unstructured.Unstructured) error {
	exportName := export.GetName()
	if exportName == "" {
		return fmt.Errorf("APIExport has no metadata.name")
	}
	resources, _, err := unstructured.NestedSlice(export.Object, "spec", "resources")
	if err != nil {
		return fmt.Errorf("reading spec.resources on APIExport %s: %w", exportName, err)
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
		if name == "" {
			continue // a virtual-storage entry references no APIResourceSchema
		}
		if err := waitForResourceExists(ctx, cl, apiResourceSchemaGVR, name); err != nil {
			return fmt.Errorf("APIExport %s references APIResourceSchema %s, which is not in this workspace: %w", exportName, name, err)
		}
	}

	desired := export.DeepCopy()
	desired.SetResourceVersion("")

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
// spec.export is immutable, so a pre-existing slice with a different path —
// including a path-less one written by an older SDK — is deleted and recreated.
// That happens once per slice; recreation makes every shard re-evaluate it, and
// the multicluster provider re-engages its endpoints when the slice reappears.
func EnsureAPIExportEndpointSlice(ctx context.Context, cl dynamic.Interface, sliceName, exportName, workspacePath string) error {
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
	existingPath, _, _ := unstructured.NestedString(existing.Object, "spec", "export", "path")
	if existingPath == workspacePath {
		return nil
	}
	if err := cl.Resource(apiExportEndpointSliceGVR).Delete(ctx, sliceName, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting stale APIExportEndpointSlice %s: %w", sliceName, err)
	}
	if _, err = cl.Resource(apiExportEndpointSliceGVR).Create(ctx, want, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("recreating APIExportEndpointSlice %s: %w", sliceName, err)
	}
	return nil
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

// toUnstructured is retained for callers that build typed objects elsewhere.
func toUnstructured(v any) (*unstructured.Unstructured, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	out := &unstructured.Unstructured{}
	if err := json.Unmarshal(data, &out.Object); err != nil {
		return nil, err
	}
	return out, nil
}

var _ = toUnstructured

func configureVirtualStorage(export *unstructured.Unstructured, overrides map[schema.GroupResource]corev1.TypedLocalObjectReference) error {
	if len(overrides) == 0 {
		return nil
	}
	resources, _, err := unstructured.NestedSlice(export.Object, "spec", "resources")
	if err != nil {
		return err
	}
	for resource, reference := range overrides {
		if reference.APIGroup == nil || *reference.APIGroup == "" || reference.Kind == "" || reference.Name == "" {
			return fmt.Errorf("incomplete virtual storage reference for %s", resource)
		}
		found := false
		for _, raw := range resources {
			entry, ok := raw.(map[string]any)
			if !ok || entry["group"] != resource.Group || entry["name"] != resource.Resource {
				continue
			}
			entry["storage"] = map[string]any{"virtual": map[string]any{"reference": map[string]any{
				"apiGroup": *reference.APIGroup, "kind": reference.Kind, "name": reference.Name,
			}}}
			found = true
		}
		if !found {
			return fmt.Errorf("virtual storage resource %s is absent from generated APIExport", resource)
		}
	}
	return unstructured.SetNestedSlice(export.Object, resources, "spec", "resources")
}
