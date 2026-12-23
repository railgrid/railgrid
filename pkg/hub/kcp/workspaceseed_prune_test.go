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
	"encoding/json"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic/fake"
	kubetesting "k8s.io/client-go/testing"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
)

var configMapGVR = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

// prunableSeed declares the binding "switchboard" and the ConfigMap
// default/keep, has recorded configmaps, and applies.
func prunableSeed() *managementv1alpha1.WorkspaceSeed {
	return &managementv1alpha1.WorkspaceSeed{
		ObjectMeta: metav1.ObjectMeta{Name: "switchboard", Generation: 2},
		Spec: managementv1alpha1.WorkspaceSeedSpec{
			Bindings: []managementv1alpha1.SeedBinding{{Name: "switchboard", Export: seedServiceExport}},
			Objects: []managementv1alpha1.SeedObject{{
				Resource: "configmaps",
				Manifest: runtime.RawExtension{Raw: []byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"keep","namespace":"default"}}`)},
			}},
		},
		Status: managementv1alpha1.WorkspaceSeedStatus{
			ObservedGeneration: 2,
			Resources:          []managementv1alpha1.SeedResource{{Version: "v1", Resource: "configmaps"}},
		},
	}
}

func seededConfigMap(name, seed string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]interface{}{"name": name, "namespace": "default"},
	}}
	if seed != "" {
		u.SetLabels(map[string]string{managementv1alpha1.WorkspaceSeedLabel: seed})
	}
	return u
}

func seededBinding(name, seed string) *unstructured.Unstructured {
	return seedTestBinding(name, seedServiceExport, "Bound", map[string]string{managementv1alpha1.WorkspaceSeedLabel: seed}, nil)
}

func pruneTestClient(objects ...runtime.Object) *fake.FakeDynamicClient {
	return fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		apiBindingGVR: "APIBindingList", configMapGVR: "ConfigMapList",
	}, objects...)
}

func exists(t *testing.T, client *fake.FakeDynamicClient, gvr schema.GroupVersionResource, namespace, name string) bool {
	t.Helper()
	_, err := client.Resource(gvr).Namespace(namespace).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	return err == nil
}

// A binding or an object taken out of the spec goes; what the spec still
// declares, and what no seed made, stays.
func TestPruneDropsWhatTheSpecNoLongerDeclares(t *testing.T) {
	client := pruneTestClient(
		seededBinding("seed-switchboard", "switchboard"),
		seededBinding("seed-old", "switchboard"),
		seedTestBinding("edges", seedAIExport, "Bound", nil, nil),
		seededConfigMap("keep", "switchboard"),
		seededConfigMap("dropped", "switchboard"),
		seededConfigMap("mine", ""),
	)
	if err := pruneWorkspaceSeeds(context.Background(), client, []managementv1alpha1.WorkspaceSeed{*prunableSeed()}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		gvr       schema.GroupVersionResource
		namespace string
		name      string
		want      bool
	}{
		{apiBindingGVR, "", "seed-switchboard", true},
		{apiBindingGVR, "", "seed-old", false},
		{apiBindingGVR, "", "edges", true},
		{configMapGVR, "default", "keep", true},
		{configMapGVR, "default", "dropped", false},
		{configMapGVR, "default", "mine", true},
	} {
		if got := exists(t, client, c.gvr, c.namespace, c.name); got != c.want {
			t.Errorf("%s %s: there = %v, want %v", c.gvr.Resource, c.name, got, c.want)
		}
	}
}

// A seed whose spec is invalid, or whose resources are not recorded for its
// generation yet, removes nothing: a mistake deletes no tenant data.
func TestPruneHoldsASeedThatDoesNotApply(t *testing.T) {
	invalid := prunableSeed()
	invalid.Spec.Objects = append(invalid.Spec.Objects, managementv1alpha1.SeedObject{
		Resource: "clusterroles",
		Manifest: runtime.RawExtension{Raw: []byte(`{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"x"}}`)},
	})
	unrecorded := prunableSeed()
	unrecorded.Generation = 3
	unrecorded.Spec.Bindings = nil
	for name, seed := range map[string]*managementv1alpha1.WorkspaceSeed{"invalid": invalid, "unrecorded": unrecorded} {
		client := pruneTestClient(seededBinding("seed-old", "switchboard"), seededConfigMap("dropped", "switchboard"))
		if err := pruneWorkspaceSeeds(context.Background(), client, []managementv1alpha1.WorkspaceSeed{*seed}); err != nil {
			t.Fatal(err)
		}
		if !exists(t, client, apiBindingGVR, "", "seed-old") || !exists(t, client, configMapGVR, "default", "dropped") {
			t.Errorf("%s seed: something was pruned", name)
		}
	}
}

// A seed being deleted takes everything it made; a seed that is simply
// not in the list takes nothing: the finalizer removed what it made, and an
// empty list says more about the management workspace than about seeds.
func TestPruneRemovesADeletedSeed(t *testing.T) {
	deleting := prunableSeed()
	now := metav1.Now()
	deleting.DeletionTimestamp = &now
	client := pruneTestClient(
		seededBinding("seed-switchboard", "switchboard"),
		seededConfigMap("keep", "switchboard"),
		seededBinding("seed-gone", "gone"),
		seededConfigMap("other", "gone"),
	)
	if err := pruneWorkspaceSeeds(context.Background(), client, []managementv1alpha1.WorkspaceSeed{*deleting}); err != nil {
		t.Fatal(err)
	}
	if exists(t, client, apiBindingGVR, "", "seed-switchboard") || exists(t, client, configMapGVR, "default", "keep") {
		t.Error("a deleted seed left what it made")
	}
	if !exists(t, client, apiBindingGVR, "", "seed-gone") || !exists(t, client, configMapGVR, "default", "other") {
		t.Error("what a seed that is not listed made was pruned on its absence")
	}

	// An empty list, a management workspace restored empty, prunes nothing.
	client = pruneTestClient(seededBinding("seed-switchboard", "switchboard"), seededConfigMap("keep", "switchboard"))
	if err := pruneWorkspaceSeeds(context.Background(), client, nil); err != nil {
		t.Fatal(err)
	}
	if !exists(t, client, apiBindingGVR, "", "seed-switchboard") || !exists(t, client, configMapGVR, "default", "keep") {
		t.Error("an empty seed list pruned the workspace")
	}

	// The finalizer's own pass: everything of the seed, nothing else.
	client = pruneTestClient(seededBinding("seed-switchboard", "switchboard"), seededConfigMap("keep", "switchboard"), seededConfigMap("other", "gone"))
	for range 2 {
		if err := pruneSeed(context.Background(), client, prunableSeed()); err != nil {
			t.Fatal(err)
		}
	}
	if exists(t, client, apiBindingGVR, "", "seed-switchboard") || exists(t, client, configMapGVR, "default", "keep") || !exists(t, client, configMapGVR, "default", "other") {
		t.Error("pruneSeed did not remove exactly the seed's")
	}
}

// What a seed applies carries its label, which is how it is found again.
func TestSeedObjectsCarryTheSeedLabel(t *testing.T) {
	seed := prunableSeed()
	client := pruneTestClient(seededBinding("seed-switchboard", "switchboard"))
	var labels map[string]interface{}
	client.PrependReactor("patch", "configmaps", func(action kubetesting.Action) (bool, runtime.Object, error) {
		patch := action.(kubetesting.PatchAction)
		if patch.GetPatchType() != types.ApplyPatchType {
			return false, nil, nil
		}
		var body map[string]interface{}
		if err := json.Unmarshal(patch.GetPatch(), &body); err != nil {
			return true, nil, err
		}
		labels, _, _ = unstructured.NestedMap(body, "metadata", "labels")
		return true, &unstructured.Unstructured{Object: body}, nil
	})
	if err := syncWorkspaceSeeds(context.Background(), client, []managementv1alpha1.WorkspaceSeed{*seed}, current(seed), nil, nil); err != nil {
		t.Fatal(err)
	}
	if labels[managementv1alpha1.WorkspaceSeedLabel] != "switchboard" {
		t.Errorf("applied labels = %v", labels)
	}
}

// The recorded resources only grow, and are sorted.
func TestSeedResources(t *testing.T) {
	spec := prunableSeed().Spec
	got := SeedResources([]managementv1alpha1.SeedResource{{Group: "switchboard.railgrid.ai", Version: "v1alpha1", Resource: "requests"}}, &spec)
	want := []managementv1alpha1.SeedResource{
		{Version: "v1", Resource: "configmaps"},
		{Group: "switchboard.railgrid.ai", Version: "v1alpha1", Resource: "requests"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("SeedResources = %+v, want %+v", got, want)
	}
	if again := SeedResources(got, &spec); len(again) != 2 {
		t.Errorf("recording twice = %+v", again)
	}
}

// current is a seedLookup that finds seeds as they are given.
func current(seeds ...*managementv1alpha1.WorkspaceSeed) seedLookup {
	return func(_ context.Context, name string) (*managementv1alpha1.WorkspaceSeed, error) {
		for _, seed := range seeds {
			if seed.Name == name {
				return seed, nil
			}
		}
		return nil, apierrors.NewNotFound(workspaceSeedGVR.GroupResource(), name)
	}
}

// An object whose declared version changed is the same object: listed in
// the old version, it is kept, not deleted and applied again.
func TestPruneMatchesObjectsWhateverTheirVersion(t *testing.T) {
	gvrOld := schema.GroupVersionResource{Group: "switchboard.railgrid.ai", Version: "v1alpha1", Resource: "requests"}
	seed := prunableSeed()
	seed.Spec.Objects = []managementv1alpha1.SeedObject{{
		Resource: "requests",
		Manifest: runtime.RawExtension{Raw: []byte(`{"apiVersion":"switchboard.railgrid.ai/v1beta1","kind":"Request","metadata":{"name":"free","namespace":"default"}}`)},
	}}
	seed.Status.Resources = []managementv1alpha1.SeedResource{
		{Group: gvrOld.Group, Version: "v1alpha1", Resource: "requests"},
		{Group: gvrOld.Group, Version: "v1beta1", Resource: "requests"},
	}
	request := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "switchboard.railgrid.ai/v1alpha1", "kind": "Request",
		"metadata": map[string]interface{}{"name": "free", "namespace": "default", "labels": map[string]interface{}{managementv1alpha1.WorkspaceSeedLabel: "switchboard"}},
	}}
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		apiBindingGVR: "APIBindingList", gvrOld: "RequestList",
		{Group: gvrOld.Group, Version: "v1beta1", Resource: "requests"}: "RequestList",
	}, request)
	if err := pruneWorkspaceSeeds(context.Background(), client, []managementv1alpha1.WorkspaceSeed{*seed}); err != nil {
		t.Fatal(err)
	}
	if !exists(t, client, gvrOld, "default", "free") {
		t.Error("the object was deleted for being listed in another version")
	}
}

// What another seed declares is never pruned for this one, and of two seeds
// that declare one object only the older applies.
func TestPruneKeepsWhatAnotherSeedDeclares(t *testing.T) {
	older := prunableSeed()
	older.Name = "older"
	older.CreationTimestamp = metav1.NewTime(metav1.Now().Add(-time.Hour))
	older.Spec.Bindings = nil
	newer := prunableSeed()
	newer.CreationTimestamp = metav1.Now()
	newer.Spec.Bindings = nil
	newer.Spec.Objects = nil // took "keep" out of its spec

	full := prunableSeed()
	full.CreationTimestamp = newer.CreationTimestamp
	if applying := applyingSeeds([]managementv1alpha1.WorkspaceSeed{*full, *older}); !applying["older"] || applying["switchboard"] {
		t.Errorf("applying = %v, want the older of two seeds declaring one object", applying)
	}

	// The object carries the newer seed's label; the older still declares it.
	client := pruneTestClient(seededConfigMap("keep", "switchboard"))
	if err := pruneWorkspaceSeeds(context.Background(), client, []managementv1alpha1.WorkspaceSeed{*older, *newer}); err != nil {
		t.Fatal(err)
	}
	if !exists(t, client, configMapGVR, "default", "keep") {
		t.Error("an object another seed declares was pruned")
	}
	now := metav1.Now()
	newer.DeletionTimestamp = &now
	if err := pruneWorkspaceSeeds(context.Background(), client, []managementv1alpha1.WorkspaceSeed{*older, *newer}); err != nil {
		t.Fatal(err)
	}
	if !exists(t, client, configMapGVR, "default", "keep") {
		t.Error("deleting one seed deleted an object another declares")
	}
}

// A seed deleted or changed after the list is not applied.
func TestSyncReReadsTheSeedBeforeApplying(t *testing.T) {
	listed := prunableSeed()
	for name, now := range map[string]*managementv1alpha1.WorkspaceSeed{
		"deleting": func() *managementv1alpha1.WorkspaceSeed {
			s := prunableSeed()
			ts := metav1.Now()
			s.DeletionTimestamp = &ts
			return s
		}(),
		"changed": func() *managementv1alpha1.WorkspaceSeed { s := prunableSeed(); s.Generation = 3; return s }(),
	} {
		client := pruneTestClient()
		if err := syncWorkspaceSeeds(context.Background(), client, []managementv1alpha1.WorkspaceSeed{*listed}, current(now), nil, nil); err != nil {
			t.Fatal(err)
		}
		if exists(t, client, apiBindingGVR, "", "seed-switchboard") {
			t.Errorf("%s: the seed was applied as listed", name)
		}
	}
	client := pruneTestClient()
	if err := syncWorkspaceSeeds(context.Background(), client, []managementv1alpha1.WorkspaceSeed{*listed}, current(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if exists(t, client, apiBindingGVR, "", "seed-switchboard") {
		t.Error("a seed gone since the list was applied")
	}
}

func TestPruneIgnoresInitialWorkspacesOnlySeeds(t *testing.T) {
	starter := prunableSeed()
	starter.Spec.InitialWorkspacesOnly = true
	starter.Spec.Addons = []string{"ai"}
	now := metav1.Now()
	starter.DeletionTimestamp = &now

	client := pruneTestClient(
		seededBinding("seed-switchboard", "switchboard"),
		seededConfigMap("keep", "switchboard"),
		seedTestBinding("ai", seedAIExport, "Bound", map[string]string{"extensions.railgrid.ai/addon": "ai"}, nil),
	)
	if err := pruneWorkspaceSeeds(context.Background(), client, []managementv1alpha1.WorkspaceSeed{*starter}); err != nil {
		t.Fatal(err)
	}
	if err := pruneSeed(context.Background(), client, starter); err != nil {
		t.Fatal(err)
	}
	if !exists(t, client, apiBindingGVR, "", "seed-switchboard") || !exists(t, client, configMapGVR, "default", "keep") || !exists(t, client, apiBindingGVR, "", "ai") {
		t.Error("pruning touched an initialWorkspacesOnly seed's bindings or objects")
	}
}
