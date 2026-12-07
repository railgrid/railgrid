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

package management

import (
	"context"
	"errors"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
)

type fakePruner struct {
	pruned []string
	err    error
}

func (f *fakePruner) PruneSeed(_ context.Context, seed *managementv1alpha1.WorkspaceSeed) error {
	f.pruned = append(f.pruned, seed.Name)
	return f.err
}

func seedClient(t *testing.T, objects ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	utilruntime.Must(managementv1alpha1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&managementv1alpha1.WorkspaceSeed{}).
		WithObjects(objects...).Build()
}

func validSeed() *managementv1alpha1.WorkspaceSeed {
	return &managementv1alpha1.WorkspaceSeed{
		ObjectMeta: metav1.ObjectMeta{Name: "switchboard", Generation: 3},
		Spec: managementv1alpha1.WorkspaceSeedSpec{
			Objects: []managementv1alpha1.SeedObject{{
				Resource: "configmaps",
				Manifest: runtime.RawExtension{Raw: []byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"defaults","namespace":"default"}}`)},
			}},
		},
		Status: managementv1alpha1.WorkspaceSeedStatus{
			// Recorded by an earlier generation, and kept.
			Resources: []managementv1alpha1.SeedResource{{Group: "switchboard.railgrid.ai", Version: "v1alpha1", Resource: "requests"}},
		},
	}
}

func reconcileSeed(t *testing.T, r *workspaceSeedReconciler) (ctrl.Result, error) {
	t.Helper()
	return r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "switchboard"}})
}

// A live seed gets its finalizer before any workspace applies it, and the
// resources of its objects, old and new, with the generation they are of.
func TestSeedIsHeldAndItsResourcesRecorded(t *testing.T) {
	c := seedClient(t, validSeed())
	pruner := &fakePruner{}
	if _, err := reconcileSeed(t, &workspaceSeedReconciler{client: c, seeds: pruner}); err != nil {
		t.Fatal(err)
	}
	var got managementv1alpha1.WorkspaceSeed
	if err := c.Get(context.Background(), types.NamespacedName{Name: "switchboard"}, &got); err != nil {
		t.Fatal(err)
	}
	if !controllerutil.ContainsFinalizer(&got, managementv1alpha1.WorkspaceSeedFinalizer) {
		t.Error("the seed carries no finalizer")
	}
	want := []managementv1alpha1.SeedResource{
		{Version: "v1", Resource: "configmaps"},
		{Group: "switchboard.railgrid.ai", Version: "v1alpha1", Resource: "requests"},
	}
	if len(got.Status.Resources) != len(want) || got.Status.Resources[0] != want[0] || got.Status.Resources[1] != want[1] {
		t.Errorf("resources = %+v, want %+v", got.Status.Resources, want)
	}
	if got.Status.ObservedGeneration != got.Generation {
		t.Errorf("observedGeneration %d, generation %d", got.Status.ObservedGeneration, got.Generation)
	}
	if len(pruner.pruned) != 0 {
		t.Errorf("a live seed was pruned: %v", pruner.pruned)
	}
}

// A deleted seed is released only once every workspace is rid of it.
func TestDeletedSeedWaitsForEveryWorkspace(t *testing.T) {
	seed := validSeed()
	seed.Finalizers = []string{managementv1alpha1.WorkspaceSeedFinalizer}
	c := seedClient(t, seed)
	if err := c.Delete(context.Background(), seed); err != nil {
		t.Fatal(err)
	}

	pruner := &fakePruner{err: errors.New("workspace b: conflict")}
	r := &workspaceSeedReconciler{client: c, seeds: pruner}
	if _, err := reconcileSeed(t, r); err == nil {
		t.Fatal("a failed prune was not retried")
	}
	var held managementv1alpha1.WorkspaceSeed
	if err := c.Get(context.Background(), types.NamespacedName{Name: "switchboard"}, &held); err != nil {
		t.Fatalf("the seed went before its objects did: %v", err)
	}

	pruner.err = nil
	if _, err := reconcileSeed(t, r); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(context.Background(), types.NamespacedName{Name: "switchboard"}, &held); !apierrors.IsNotFound(err) {
		t.Errorf("the seed is still there once pruned: %v", err)
	}
	if len(pruner.pruned) != 2 {
		t.Errorf("pruned %v", pruner.pruned)
	}
}

// A seed that declares what an older seed does is refused, and says why.
func TestSeedConflictingWithAnOlderOneIsRefused(t *testing.T) {
	older := validSeed()
	older.Name = "older"
	older.CreationTimestamp = metav1.NewTime(metav1.Now().Add(-time.Hour))
	newer := validSeed()
	newer.CreationTimestamp = metav1.Now()
	c := seedClient(t, older, newer)
	if _, err := reconcileSeed(t, &workspaceSeedReconciler{client: c, seeds: &fakePruner{}}); err != nil {
		t.Fatal(err)
	}
	var got managementv1alpha1.WorkspaceSeed
	if err := c.Get(context.Background(), types.NamespacedName{Name: "switchboard"}, &got); err != nil {
		t.Fatal(err)
	}
	accepted := meta.FindStatusCondition(got.Status.Conditions, managementv1alpha1.ConditionAccepted)
	if accepted == nil || accepted.Status != metav1.ConditionFalse || accepted.Reason != "Conflict" {
		t.Errorf("Accepted = %+v, want False for the conflict", accepted)
	}
}
