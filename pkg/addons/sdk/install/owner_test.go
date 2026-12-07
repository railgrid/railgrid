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
	"context"
	"os"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

var testOwner = &metav1.OwnerReference{APIVersion: "extensions.railgrid.ai/v1alpha1", Kind: "Addon", Name: "code", UID: types.UID("addon-uid")}

// workspaceClient is a fake client of the add-on workspace
// root:railgrid:system:addons:code, holding seed.
func workspaceClient(t *testing.T, seed ...*unstructured.Unstructured) *dynamicfake.FakeDynamicClient {
	t.Helper()
	objs := []runtime.Object{&unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "core.kcp.io/v1alpha1",
		"kind":       "LogicalCluster",
		"metadata": map[string]any{
			"name":        "cluster",
			"annotations": map[string]any{"kcp.io/path": "root:railgrid:system:addons:code"},
		},
	}}}
	for _, o := range seed {
		objs = append(objs, o)
	}
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			logicalClusterGVR:         "LogicalClusterList",
			addonGVR:                  "AddonList",
			apiExportGVR:              "APIExportList",
			apiResourceSchemaGVR:      "APIResourceSchemaList",
			apiBindingGVR:             "APIBindingList",
			apiExportEndpointSliceGVR: "APIExportEndpointSliceList",
		}, objs...)
}

func object(gvr schema.GroupVersionResource, kind, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(gvr.GroupVersion().String())
	u.SetKind(kind)
	u.SetName(name)
	return u
}

func get(t *testing.T, cl *dynamicfake.FakeDynamicClient, gvr schema.GroupVersionResource, name string) *unstructured.Unstructured {
	t.Helper()
	u, err := cl.Resource(gvr).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get %s %s: %v", gvr.Resource, name, err)
	}
	return u
}

func TestAddonOwner(t *testing.T) {
	addon := object(addonGVR, "Addon", "code")
	addon.SetUID("addon-uid")
	owner, err := addonOwner(context.Background(), workspaceClient(t, addon))
	if err != nil {
		t.Fatal(err)
	}
	if owner == nil || owner.Name != "code" || owner.UID != "addon-uid" || owner.Kind != "Addon" || owner.APIVersion != extensionsv1alpha1.SchemeGroupVersion.String() {
		t.Fatalf("owner = %+v", owner)
	}

	// A workspace without an Addon owns nothing.
	if owner, err := addonOwner(context.Background(), workspaceClient(t)); err != nil || owner != nil {
		t.Fatalf("without an Addon: %+v, %v", owner, err)
	}
}

// TestSchemasAreOwnedAndPruned checks that the schemas the add-on ships are
// its Addon's, those it no longer ships are deleted once the export no longer
// names them, and nobody else's are.
func TestSchemasAreOwnedAndPruned(t *testing.T) {
	ctx := context.Background()
	old := seedSchema("v0.connections.code.railgrid.ai")
	old.SetOwnerReferences([]metav1.OwnerReference{*testOwner})
	theirs := seedSchema("v1.templates.other.railgrid.ai")
	// The shipped one was there before owners were written.
	cl := workspaceClient(t, old, theirs, seedSchema("v1.connections.code.railgrid.ai"))

	files := os.DirFS(writeKCPDir(t, testExportYAML, map[string]string{"v1.connections.code.railgrid.ai.yaml": schemaYAML("v1.connections.code.railgrid.ai")}))
	if err := ApplySchemas(ctx, cl, files, testOwner); err != nil {
		t.Fatal(err)
	}
	if !owns(testOwner, get(t, cl, apiResourceSchemaGVR, "v1.connections.code.railgrid.ai")) {
		t.Fatal("a schema that was there already did not become the Addon's")
	}

	export, err := LoadAPIExport(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyAPIExport(ctx, cl, export, testOwner); err != nil {
		t.Fatal(err)
	}
	if !owns(testOwner, get(t, cl, apiExportGVR, "code.providers.railgrid.ai")) {
		t.Fatal("the APIExport is not the Addon's")
	}
	if err := PruneSchemas(ctx, cl, files, "code.providers.railgrid.ai", testOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Resource(apiResourceSchemaGVR).Get(ctx, "v0.connections.code.railgrid.ai", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("a schema the add-on no longer ships was kept: %v", err)
	}
	for _, kept := range []string{"v1.connections.code.railgrid.ai", "v1.templates.other.railgrid.ai"} {
		get(t, cl, apiResourceSchemaGVR, kept)
	}

	// Without an owner nothing is known to be the add-on's.
	stale := seedSchema("v0.stale.code.railgrid.ai")
	stale.SetOwnerReferences([]metav1.OwnerReference{*testOwner})
	cl = workspaceClient(t, stale)
	if err := PruneSchemas(ctx, cl, files, "code.providers.railgrid.ai", nil); err != nil {
		t.Fatal(err)
	}
	get(t, cl, apiResourceSchemaGVR, "v0.stale.code.railgrid.ai")
}

// TestRequirementBindingsArePruned checks that the binding of an add-on that
// is no longer required goes, and the others stay, labelled and owned.
func TestRequirementBindingsArePruned(t *testing.T) {
	ctx := context.Background()
	binding := func(name string, labelled bool) *unstructured.Unstructured {
		b := object(apiBindingGVR, "APIBinding", name)
		if labelled {
			b.SetLabels(map[string]string{RequiredAddonLabel: name})
		}
		b.Object["status"] = map[string]any{"boundResources": []any{
			map[string]any{"group": name + ".railgrid.ai", "resource": "things", "schema": map[string]any{"identityHash": name + "-id"}},
		}}
		return b
	}
	// edges was bound by an SDK that did not label its bindings yet, ai is
	// no longer required, and the self-binding is not a requirement's.
	cl := workspaceClient(t, binding("edges", false), binding("ai", true), object(apiBindingGVR, "APIBinding", "code.providers.railgrid.ai"))
	export, err := LoadAPIExport(os.DirFS(writeKCPDir(t, testExportYAML, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := BindRequirements(ctx, nil, cl, export, []extensionsv1alpha1.AddonRequirement{{Name: "edges"}}, testOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Resource(apiBindingGVR).Get(ctx, "ai", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the binding of an add-on no longer required was kept: %v", err)
	}
	edges := get(t, cl, apiBindingGVR, "edges")
	if edges.GetLabels()[RequiredAddonLabel] != "edges" || !owns(testOwner, edges) {
		t.Fatalf("the binding of a required add-on is %v, owners %v", edges.GetLabels(), edges.GetOwnerReferences())
	}
	get(t, cl, apiBindingGVR, "code.providers.railgrid.ai")

	// No requirement left: every binding of one goes.
	if err := BindRequirements(ctx, nil, cl, export, nil, testOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := cl.Resource(apiBindingGVR).Get(ctx, "edges", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the binding of edges outlived the requirement: %v", err)
	}
}

// TestSelfBindingFollowsTheExportInPlace checks that the self-binding is not
// written when its claims are the export's, and that a claim whose selector
// changed is dropped and accepted again, since kcp does not let an accepted
// selector change.
func TestSelfBindingFollowsTheExportInPlace(t *testing.T) {
	ctx := context.Background()
	cl := workspaceClient(t)
	export := func(claims string) *unstructured.Unstructured {
		t.Helper()
		e, err := LoadAPIExport(os.DirFS(writeKCPDir(t, strings.Replace(testExportYAML, "  permissionClaims:\n  - resource: secrets\n    verbs:\n    - get\n", claims, 1), nil)))
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	selected := func(owner string) string {
		return "  permissionClaims:\n  - resource: secrets\n    verbs:\n    - get\n    defaultSelector:\n      matchLabels:\n        railgrid.ai/owner: " + owner + "\n" +
			"  - group: authentication.k8s.io\n    resource: tokenreviews\n    verbs:\n    - create\n"
	}
	updates := func() int {
		n := 0
		for _, a := range cl.Actions() {
			if a.GetResource() == apiBindingGVR && a.GetVerb() == "update" {
				n++
			}
		}
		return n
	}

	if err := EnsureSelfBinding(ctx, cl, export(selected("code")), testOwner); err != nil {
		t.Fatal(err)
	}
	if !owns(testOwner, get(t, cl, apiBindingGVR, "code.providers.railgrid.ai")) {
		t.Fatal("the self-binding is not the Addon's")
	}
	if err := EnsureSelfBinding(ctx, cl, export(selected("code")), testOwner); err != nil {
		t.Fatal(err)
	}
	if n := updates(); n != 0 {
		t.Fatalf("a binding with the export's claims was written %d times", n)
	}

	if err := EnsureSelfBinding(ctx, cl, export(selected("code-v2")), testOwner); err != nil {
		t.Fatal(err)
	}
	if n := updates(); n != 2 {
		t.Fatalf("a changed selector took %d writes, want 2: drop, then accept", n)
	}
	claims, _, _ := unstructured.NestedSlice(get(t, cl, apiBindingGVR, "code.providers.railgrid.ai").Object, "spec", "permissionClaims")
	if len(claims) != 2 {
		t.Fatalf("claims = %v", claims)
	}
	if label, _, _ := unstructured.NestedString(claims[0].(map[string]any), "selector", "matchLabels", "railgrid.ai/owner"); label != "code-v2" {
		t.Fatalf("claims = %v", claims)
	}
}

// TestSliceIsOwned checks that the endpoint slice is the Addon's, whether it
// makes it or finds it.
func TestSliceIsOwned(t *testing.T) {
	ctx := context.Background()
	cl := workspaceClient(t)
	if err := EnsureAPIExportEndpointSlice(ctx, cl, testSliceName, testExport, "", testOwner); err != nil {
		t.Fatal(err)
	}
	if !owns(testOwner, get(t, cl, apiExportEndpointSliceGVR, testSliceName)) {
		t.Fatal("a slice made is not the Addon's")
	}

	found := existingSlice("root:railgrid:system:addons:code")
	cl = workspaceClient(t, found)
	if err := EnsureAPIExportEndpointSlice(ctx, cl, testSliceName, testExport, "", testOwner); err != nil {
		t.Fatal(err)
	}
	if !owns(testOwner, get(t, cl, apiExportEndpointSliceGVR, testSliceName)) {
		t.Fatal("a slice found is not the Addon's")
	}
}
