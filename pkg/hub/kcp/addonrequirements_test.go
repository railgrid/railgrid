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

package kcp

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

func TestAddonWorkspaceOf(t *testing.T) {
	for path, want := range map[string]struct {
		org, name string
		ok        bool
	}{
		"root:railgrid:system:addons:edges":           {"", "edges", true},
		"root:railgrid:system:addons:edges:x":         {},
		"root:railgrid:system:addons":                 {},
		"root:railgrid:tenants:org:addons:addon-a1b2": {"org", "addon-a1b2", true},
		"root:railgrid:tenants:org:team":              {},
		"root:railgrid:system:controllers":            {},
	} {
		org, name, ok := addonWorkspaceOf(path)
		if org != want.org || name != want.name || ok != want.ok {
			t.Errorf("%s: got %q %q %t, want %+v", path, org, name, ok, want)
		}
	}
}

// The hub binds a required add-on's export in the add-on's workspace once,
// takes one an earlier init made as it is (labelling and owning it), makes
// one of another export again, and leaves an APIBinding that is not a
// requirement's alone.
func TestBindRequirement(t *testing.T) {
	ctx := context.Background()
	addon := &extensionsv1alpha1.Addon{ObjectMeta: metav1.ObjectMeta{Name: "addon-stats", UID: "stats-uid"}}
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{apiBindingGVR: "APIBindingList"})
	get := func(name string) *unstructured.Unstructured {
		t.Helper()
		binding, err := client.Resource(apiBindingGVR).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return binding
	}
	const edges = "root:railgrid:system:addons:edges"
	if err := bindRequirement(ctx, client, addon, "edges", edges, "edges.providers.railgrid.ai"); err != nil {
		t.Fatal(err)
	}
	binding := get("edges")
	path, _, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "path")
	name, _, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "name")
	claims, found, _ := unstructured.NestedSlice(binding.Object, "spec", "permissionClaims")
	if path != edges || name != "edges.providers.railgrid.ai" || found || len(claims) > 0 ||
		binding.GetLabels()[extensionsv1alpha1.RequiredAddonLabel] != "edges" || len(binding.GetOwnerReferences()) != 1 || binding.GetOwnerReferences()[0].UID != "stats-uid" {
		t.Fatalf("binding = %v", binding.Object)
	}
	if err := bindRequirement(ctx, client, addon, "edges", edges, "edges.providers.railgrid.ai"); err != nil {
		t.Fatalf("again: %v", err)
	}

	// One an earlier init made, unlabelled and unowned, is taken.
	earlier := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apis.kcp.io/v1alpha2", "kind": "APIBinding", "metadata": map[string]any{"name": "ai"},
		"spec": map[string]any{"reference": map[string]any{"export": map[string]any{"path": "root:railgrid:system:addons:ai", "name": "ai.railgrid.ai"}}},
	}}
	if _, err := client.Resource(apiBindingGVR).Create(ctx, earlier, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := bindRequirement(ctx, client, addon, "ai", "root:railgrid:system:addons:ai", "ai.railgrid.ai"); err != nil {
		t.Fatal(err)
	}
	if taken := get("ai"); taken.GetLabels()[extensionsv1alpha1.RequiredAddonLabel] != "ai" || len(taken.GetOwnerReferences()) != 1 {
		t.Fatalf("the earlier binding is %v", taken.Object)
	}

	// The required add-on publishes another export: its binding goes, and
	// the next reconcile makes it again.
	if err := bindRequirement(ctx, client, addon, "edges", edges, "edges.railgrid.ai"); !apierrors.IsConflict(err) {
		t.Fatalf("another export: got %v, want a Conflict to retry on", err)
	}
	if _, err := client.Resource(apiBindingGVR).Get(ctx, "edges", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the binding of the old export: %v", err)
	}
	if err := bindRequirement(ctx, client, addon, "edges", edges, "edges.railgrid.ai"); err != nil {
		t.Fatal(err)
	}

	// An APIBinding of the name that is no requirement's is in the way.
	other := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apis.kcp.io/v1alpha2", "kind": "APIBinding", "metadata": map[string]any{"name": "code"},
		"spec": map[string]any{"reference": map[string]any{"export": map[string]any{"path": "root:elsewhere", "name": "code"}}},
	}}
	if _, err := client.Resource(apiBindingGVR).Create(ctx, other, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := bindRequirement(ctx, client, addon, "code", "root:railgrid:system:addons:code", "code.railgrid.ai"); err == nil {
		t.Fatal("an APIBinding of another export was taken")
	}
	if kept := get("code"); kept.GetLabels()[extensionsv1alpha1.RequiredAddonLabel] != "" {
		t.Fatalf("it was labelled: %v", kept.Object)
	}
}

func TestSyncAddonRequirementsOptional(t *testing.T) {
	ctx := context.Background()
	b := &Bootstrapper{coreAddons: []string{"ai"}}
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{apiBindingGVR: "APIBindingList"})

	// ensureRequirementBinding wraps errOptionalRequirementUnavailable when an add-on
	// is missing or unpublished; verify those errors match the sentinel.
	err := b.ensureRequirementBinding(ctx, client, "", &extensionsv1alpha1.Addon{ObjectMeta: metav1.ObjectMeta{Name: "agents"}}, "code")
	if err == nil {
		t.Fatal("expected error for missing core addon")
	}
	if !apierrors.IsNotFound(err) && !errors.Is(err, errOptionalRequirementUnavailable) {
		t.Fatalf("expected errOptionalRequirementUnavailable, got %v", err)
	}
	// Self-requirement must never be treated as optional-unavailable.
	selfErr := b.ensureRequirementBinding(ctx, client, "", &extensionsv1alpha1.Addon{ObjectMeta: metav1.ObjectMeta{Name: "agents"}}, "agents")
	if selfErr == nil || errors.Is(selfErr, errOptionalRequirementUnavailable) {
		t.Fatalf("self-requirement should be a hard error, got %v", selfErr)
	}
}
