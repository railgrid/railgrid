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
	"slices"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

const kcpBindingFinalizer = "apis.kcp.io/apibinding-finalizer"

// addonBindingOf is the add-on binding "addon-a" of export, holding
// finalizers, being deleted when deleting says so.
func addonBindingOf(export string, deleting bool, finalizers ...string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apis.kcp.io/v1alpha2",
		"kind":       "APIBinding",
		"metadata": map[string]any{
			"name":   "addon-a",
			"uid":    "old-uid",
			"labels": map[string]any{"extensions.railgrid.ai/addon": "addon-a"},
		},
		"spec": map[string]any{"reference": map[string]any{"export": map[string]any{
			"path": "root:railgrid:tenants:org:addons:addon-a", "name": export,
		}}},
	}}
	u.SetFinalizers(finalizers)
	if deleting {
		now := metav1.Now()
		u.SetDeletionTimestamp(&now)
	}
	return u
}

// rebindClient is a workspace holding binding. Like kcp, it removes a
// binding being deleted once nothing holds it, and keeps one that something
// still does on a delete.
func rebindClient(t *testing.T, binding *unstructured.Unstructured) *fake.FakeDynamicClient {
	t.Helper()
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{apiBindingGVR: "APIBindingList"}, binding)
	tracker := client.Tracker()
	client.PrependReactor("update", "apibindings", func(action clienttesting.Action) (bool, runtime.Object, error) {
		obj := action.(clienttesting.UpdateAction).GetObject().(*unstructured.Unstructured)
		if obj.GetDeletionTimestamp() != nil && len(obj.GetFinalizers()) == 0 {
			return true, obj, tracker.Delete(apiBindingGVR, "", obj.GetName())
		}
		return false, nil, nil
	})
	client.PrependReactor("delete", "apibindings", func(action clienttesting.Action) (bool, runtime.Object, error) {
		stored, err := tracker.Get(apiBindingGVR, "", action.(clienttesting.DeleteAction).GetName())
		if err != nil {
			return true, nil, err
		}
		obj := stored.(*unstructured.Unstructured).DeepCopy()
		if len(obj.GetFinalizers()) == 0 {
			return false, nil, nil
		}
		now := metav1.Now()
		obj.SetDeletionTimestamp(&now)
		return true, nil, tracker.Update(apiBindingGVR, obj, "")
	})
	return client
}

func storedBinding(t *testing.T, client *fake.FakeDynamicClient) *unstructured.Unstructured {
	t.Helper()
	u, err := client.Resource(apiBindingGVR).Get(context.Background(), "addon-a", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// desiredOf is the binding rebindAddon creates, of export.
func desiredOf(export string) func(context.Context) (*unstructured.Unstructured, error) {
	return func(context.Context) (*unstructured.Unstructured, error) {
		return addonBindingOf(export, false), nil
	}
}

// A binding of the export the Addon names is left alone, and so is one
// while the add-on offers none.
func TestRebindAddonKeepsTheBindingOfTheAddonsExport(t *testing.T) {
	for _, export := range []string{"a.example.com", ""} {
		client := rebindClient(t, addonBindingOf("a.example.com", false, kcpBindingFinalizer))
		if err := rebindAddon(context.Background(), client, storedBinding(t, client), export, desiredOf(export)); err != nil {
			t.Fatal(err)
		}
		for _, a := range client.Actions() {
			if a.GetVerb() != "get" {
				t.Fatalf("export %q: wrote %s", export, a.GetVerb())
			}
		}
	}
}

// The whole move: the old binding is held and deleted, nothing happens while
// kcp removes it, and once only the hub holds it it is released and the new
// one created, of the new export.
func TestRebindAddonMovesTheBindingToTheNewExport(t *testing.T) {
	ctx := context.Background()
	client := rebindClient(t, addonBindingOf("a.example.com", false, kcpBindingFinalizer))

	if err := rebindAddon(ctx, client, storedBinding(t, client), "b.example.com", desiredOf("b.example.com")); err != nil {
		t.Fatal(err)
	}
	old := storedBinding(t, client)
	if old == nil || old.GetDeletionTimestamp() == nil || !slices.Contains(old.GetFinalizers(), AddonRebindFinalizer) {
		t.Fatalf("the old binding is not held and being deleted: %v", old)
	}

	// kcp is still removing the old kinds' objects.
	client.ClearActions()
	if err := rebindAddon(ctx, client, old, "b.example.com", desiredOf("b.example.com")); err != nil {
		t.Fatal(err)
	}
	if len(client.Actions()) != 0 {
		t.Fatalf("acted while kcp still holds the binding: %v", client.Actions())
	}

	// kcp is done. The workspace's approval of the add-on's pages goes with
	// the binding.
	old.SetFinalizers([]string{AddonRebindFinalizer})
	old.SetAnnotations(map[string]string{
		extensionsv1alpha1.AddonUIApprovedDigestAnnotation: "sha384-abc",
		extensionsv1alpha1.AddonUIApprovedByAnnotation:     "alice",
	})
	if err := client.Tracker().Update(apiBindingGVR, old, ""); err != nil {
		t.Fatal(err)
	}
	if err := rebindAddon(ctx, client, storedBinding(t, client), "b.example.com", desiredOf("b.example.com")); err != nil {
		t.Fatal(err)
	}
	now := storedBinding(t, client)
	if now == nil || now.GetDeletionTimestamp() != nil || bindingExport(now).Name != "b.example.com" {
		t.Fatalf("the workspace is not bound to the new export: %v", now)
	}
	if got := now.GetAnnotations(); got[extensionsv1alpha1.AddonUIApprovedDigestAnnotation] != "sha384-abc" || got[extensionsv1alpha1.AddonUIApprovedByAnnotation] != "alice" {
		t.Fatalf("the new binding lost the approval of the add-on's pages: %v", got)
	}
}

// A held binding the deletion of which never started, whose add-on names its
// export again, is released and kept.
func TestRebindAddonReleasesAnUnstartedMove(t *testing.T) {
	client := rebindClient(t, addonBindingOf("a.example.com", false, kcpBindingFinalizer, AddonRebindFinalizer))
	if err := rebindAddon(context.Background(), client, storedBinding(t, client), "a.example.com", desiredOf("a.example.com")); err != nil {
		t.Fatal(err)
	}
	b := storedBinding(t, client)
	if b == nil || b.GetDeletionTimestamp() != nil || slices.Contains(b.GetFinalizers(), AddonRebindFinalizer) {
		t.Fatalf("binding = %v", b)
	}
}

// A binding being deleted that the hub does not hold is an unbind; one it
// holds while the add-on offers no export stays held, the record that the
// workspace bound it.
func TestRebindAddonLeavesUnbindsAndWaitsForAnExport(t *testing.T) {
	for name, binding := range map[string]*unstructured.Unstructured{
		"unbind":    addonBindingOf("a.example.com", true, kcpBindingFinalizer),
		"no export": addonBindingOf("a.example.com", true, AddonRebindFinalizer),
	} {
		client := rebindClient(t, binding)
		export := "b.example.com"
		if name == "no export" {
			export = ""
		}
		if err := rebindAddon(context.Background(), client, storedBinding(t, client), export, desiredOf(export)); err != nil {
			t.Fatal(err)
		}
		if len(client.Actions()) != 1 { // the Get above
			t.Fatalf("%s: acted: %v", name, client.Actions())
		}
	}
}

// Unbinding an add-on the hub is moving cancels the move.
func TestReleaseAddonBindingCancelsAMove(t *testing.T) {
	client := rebindClient(t, addonBindingOf("a.example.com", true, AddonRebindFinalizer))
	if err := releaseAddonBinding(context.Background(), client, storedBinding(t, client)); err != nil {
		t.Fatal(err)
	}
	if b := storedBinding(t, client); b != nil {
		t.Fatalf("the binding is still there: %v", b)
	}
}
