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
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

// owned is an object of gvr named name, owned by testOwner when owned says so.
func owned(gvr schema.GroupVersionResource, kind, name string, isOwned bool) *unstructured.Unstructured {
	u := object(gvr, kind, name)
	u.SetUID(types.UID("uid-" + kind + "-" + name))
	if isOwned {
		u.SetOwnerReferences([]metav1.OwnerReference{*testOwner})
	}
	return u
}

func selfBinding(export string, isOwned bool) *unstructured.Unstructured {
	u := owned(apiBindingGVR, "APIBinding", export, isOwned)
	_ = unstructured.SetNestedField(u.Object, export, "spec", "reference", "export", "name")
	return u
}

// An add-on whose export changed name has the old export, its endpoint
// slice and its self-binding removed once its Addon names the new one;
// exports, slices and bindings that are not its own stay.
func TestPublishAddonPrunesTheExportsItNoLongerShips(t *testing.T) {
	ctx := context.Background()
	addon := object(addonGVR, "Addon", "code")
	addon.SetUID(testOwner.UID)
	cl := workspaceClient(t, addon,
		owned(apiExportGVR, "APIExport", "old.example.com", true),
		owned(apiExportEndpointSliceGVR, "APIExportEndpointSlice", "old.example.com", true),
		selfBinding("old.example.com", true),
		owned(apiExportGVR, "APIExport", "new.example.com", true),
		owned(apiExportEndpointSliceGVR, "APIExportEndpointSlice", "new.example.com", true),
		selfBinding("new.example.com", true),
		// Somebody else's export, and an export of the add-on's whose
		// same-named slice and binding are somebody else's.
		owned(apiExportGVR, "APIExport", "theirs.example.com", false),
		owned(apiExportEndpointSliceGVR, "APIExportEndpointSlice", "theirs.example.com", false),
		owned(apiExportGVR, "APIExport", "mixed.example.com", true),
		owned(apiExportEndpointSliceGVR, "APIExportEndpointSlice", "mixed.example.com", false),
		selfBinding("mixed.example.com", false),
	)
	spec := extensionsv1alpha1.AddonSpec{DisplayName: "Code", Export: &extensionsv1alpha1.AddonExport{Name: "new.example.com"}}
	if err := PublishAddon(ctx, cl, spec); err != nil {
		t.Fatal(err)
	}
	gone := func(gvr schema.GroupVersionResource, name string) {
		t.Helper()
		if _, err := cl.Resource(gvr).Get(ctx, name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Errorf("%s %s is still there: %v", gvr.Resource, name, err)
		}
	}
	gone(apiExportGVR, "old.example.com")
	gone(apiExportEndpointSliceGVR, "old.example.com")
	gone(apiBindingGVR, "old.example.com")
	gone(apiExportGVR, "mixed.example.com")
	for _, kept := range []struct {
		gvr  schema.GroupVersionResource
		name string
	}{
		{apiExportGVR, "new.example.com"}, {apiExportEndpointSliceGVR, "new.example.com"}, {apiBindingGVR, "new.example.com"},
		{apiExportGVR, "theirs.example.com"}, {apiExportEndpointSliceGVR, "theirs.example.com"},
		{apiExportEndpointSliceGVR, "mixed.example.com"}, {apiBindingGVR, "mixed.example.com"},
	} {
		get(t, cl, kept.gvr, kept.name)
	}

	// Published again, nothing more goes; and without an owner nothing does.
	if err := PublishAddon(ctx, cl, spec); err != nil {
		t.Fatal(err)
	}
	get(t, cl, apiExportGVR, "theirs.example.com")
	if err := PruneExports(ctx, cl, "new.example.com", nil); err != nil {
		t.Fatal(err)
	}
	get(t, cl, apiExportGVR, "theirs.example.com")
}

func TestPublishAddonPreservesExistingLogoWhenUnset(t *testing.T) {
	ctx := context.Background()
	addon := object(addonGVR, "Addon", "code")
	existingLogo := "data:image/svg+xml;base64,PHN2Zz48L3N2Zz4="
	if err := unstructured.SetNestedField(addon.Object, "Statuspage", "spec", "displayName"); err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(addon.Object, existingLogo, "spec", "logo"); err != nil {
		t.Fatal(err)
	}
	cl := workspaceClient(t, addon)

	if err := PublishAddon(ctx, cl, extensionsv1alpha1.AddonSpec{Description: "Status page"}); err != nil {
		t.Fatal(err)
	}
	got := get(t, cl, addonGVR, "code")
	if name, _, _ := unstructured.NestedString(got.Object, "spec", "displayName"); name != "Statuspage" {
		t.Errorf("spec.displayName = %q, want %q", name, "Statuspage")
	}
	if logo, _, _ := unstructured.NestedString(got.Object, "spec", "logo"); logo != existingLogo {
		t.Errorf("spec.logo = %q, want preserved %q", logo, existingLogo)
	}

	newLogo := "data:image/svg+xml;base64,PHN2ZyB2aWV3Qm94PSIwIDAgMjQgMjQiPjwvc3ZnPg=="
	if err := PublishAddon(ctx, cl, extensionsv1alpha1.AddonSpec{Description: "Status page", Logo: newLogo}); err != nil {
		t.Fatal(err)
	}
	got = get(t, cl, addonGVR, "code")
	if logo, _, _ := unstructured.NestedString(got.Object, "spec", "logo"); logo != newLogo {
		t.Errorf("spec.logo = %q, want replaced %q", logo, newLogo)
	}
}
