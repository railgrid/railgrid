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

package addonroles

import (
	"context"
	"errors"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
)

// fakeOps records what it was asked, per workspace, and fails the
// workspaces named in fail.
type fakeOps struct {
	reconciled []string
	tokens     []string
	pruned     []string
	fail       map[string]error
	// teams is every team workspace there is.
	teams []string
}

func (f *fakeOps) ReconcileWorkspaceTokens(_ context.Context, cluster string) error {
	f.tokens = append(f.tokens, cluster)
	return f.fail[cluster]
}

func (f *fakeOps) TeamWorkspaceClusters(context.Context) ([]string, error) { return f.teams, nil }

func (f *fakeOps) ReconcileWorkspace(_ context.Context, cluster string) error {
	f.reconciled = append(f.reconciled, cluster)
	return f.fail[cluster]
}

func (f *fakeOps) PruneWorkspaceSeed(_ context.Context, cluster string, _ *managementv1alpha1.WorkspaceSeed) error {
	f.pruned = append(f.pruned, cluster)
	return f.fail[cluster]
}

func request(cluster string) mcreconcile.Request {
	return mcreconcile.Request{
		Request:     reconcile.Request{NamespacedName: types.NamespacedName{Name: workspaceKey}},
		ClusterName: multicluster.ClusterName(cluster),
	}
}

// A workspace is reconciled on its own; its failure is its own retry and
// says nothing of any other.
func TestReconcileIsPerWorkspace(t *testing.T) {
	ops := &fakeOps{fail: map[string]error{"broken": errors.New("kcp is away")}}
	c := &Controller{ops: ops}
	if _, err := c.Reconcile(context.Background(), request("broken")); err == nil {
		t.Fatal("a failed workspace was not retried")
	}
	if _, err := c.Reconcile(context.Background(), request("fine")); err != nil {
		t.Fatalf("a workspace failed for another one: %v", err)
	}
	if !slices.Equal(ops.reconciled, []string{"broken", "fine"}) {
		t.Errorf("reconciled %v", ops.reconciled)
	}
	// An event of system:controllers itself names no workspace.
	if _, err := c.Reconcile(context.Background(), request("")); err != nil || len(ops.reconciled) != 2 {
		t.Errorf("the local cluster was reconciled as a workspace: %v %v", ops.reconciled, err)
	}
	// Tokens are their own reconcile, and touch no roles.
	if _, err := c.reconcileTokens(context.Background(), request("fine")); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ops.tokens, []string{"fine"}) || len(ops.reconciled) != 2 {
		t.Errorf("tokens %v, reconciled %v", ops.tokens, ops.reconciled)
	}
}

// A seed's deletion waits until every workspace is watched, then prunes
// every one of them, and fails while any one fails.
func TestPruneSeedReachesEveryWorkspace(t *testing.T) {
	seed := &managementv1alpha1.WorkspaceSeed{ObjectMeta: metav1.ObjectMeta{Name: "switchboard"}}
	clusters := func() []multicluster.ClusterName { return []multicluster.ClusterName{"a", "b", "c"} }

	ops := &fakeOps{}
	notWatched := func() error { return errors.New("endpoint failing") }
	if err := pruneSeed(context.Background(), notWatched, clusters, ops, seed); err == nil || len(ops.pruned) != 0 {
		t.Fatalf("a seed was pruned while not every workspace was watched: %v %v", ops.pruned, err)
	}

	// A team workspace without the hub's binding is not watched: the seed
	// would stay there, so it holds the seed.
	watched := func() error { return nil }
	ops = &fakeOps{teams: []string{"a", "b", "c", "old"}}
	if err := pruneSeed(context.Background(), watched, clusters, ops, seed); err == nil || len(ops.pruned) != 0 {
		t.Fatalf("a seed was let go while a team workspace is not watched: %v %v", ops.pruned, err)
	}

	ops = &fakeOps{fail: map[string]error{"b": errors.New("conflict")}, teams: []string{"a", "b"}}
	if err := pruneSeed(context.Background(), watched, clusters, ops, seed); err == nil {
		t.Fatal("a workspace that kept the seed's objects let the seed go")
	}
	if !slices.Equal(ops.pruned, []string{"a", "b", "c"}) {
		t.Errorf("pruned %v, want every workspace despite one failing", ops.pruned)
	}

	ops = &fakeOps{}
	if err := pruneSeed(context.Background(), watched, clusters, ops, seed); err != nil {
		t.Fatal(err)
	}
}
