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

package thumbnail

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/thumbnail"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

const testCluster = "ws1"

type workspace struct{ client client.Client }

func (w *workspace) GetCluster(_ context.Context, name multicluster.ClusterName) (cluster.Cluster, error) {
	if name != testCluster {
		return nil, fmt.Errorf("workspace %s has not bound the add-on", name)
	}
	return engaged{client: w.client}, nil
}

type engaged struct {
	cluster.Cluster
	client client.Client
}

func (e engaged) GetClient() client.Client { return e.client }
func (e engaged) GetConfig() *rest.Config  { return &rest.Config{} }

type refresher struct {
	calls int
	err   error
}

func (r *refresher) Refresh(context.Context, verbs.Call, *appsv1alpha1.Project) error {
	r.calls++
	return r.err
}

func atCheckpoint(revision int64) *appsv1alpha1.Project {
	return &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-1"},
		Status: appsv1alpha1.ProjectStatus{Workspace: &appsv1alpha1.ProjectWorkspaceStatus{
			LastPreviewCheckpoint: &appsv1alpha1.ProjectSourceChange{SourceRevision: revision},
		}},
	}
}

func setup(t *testing.T, p *appsv1alpha1.Project) (*workspace, *refresher, *Reconciler, *time.Time) {
	t.Helper()
	w := &workspace{client: fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithObjects(p).WithStatusSubresource(p).Build()}
	rf := &refresher{}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	return w, rf, &Reconciler{Thumbnails: rf, clusters: w, Now: func() time.Time { return now }}, &now
}

func (w *workspace) reconcile(t *testing.T, r *Reconciler) reconcile.Result {
	t.Helper()
	result, err := r.Reconcile(t.Context(), mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "shop"}}})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func (w *workspace) project(t *testing.T) *appsv1alpha1.Project {
	t.Helper()
	p := &appsv1alpha1.Project{}
	if err := w.client.Get(t.Context(), types.NamespacedName{Name: "shop"}, p); err != nil {
		t.Fatal(err)
	}
	return p
}

// A failed capture is recorded and retried, backing off, a bounded number of
// times; then the revision is given up on, and the view stops saying it is
// refreshing. A new revision is tried again, and a success clears the record.
func TestReconcileBacksOffAndGivesUp(t *testing.T) {
	w, rf, r, now := setup(t, atCheckpoint(3))
	rf.err = errors.New("the browser is down")
	var last time.Duration
	for attempt := int32(1); attempt <= thumbnail.MaxAttempts; attempt++ {
		result := w.reconcile(t, r)
		failed := w.project(t).Status.Thumbnail
		if failed == nil || failed.FailedRevision != 3 || failed.Attempts != attempt || failed.LastError == "" {
			t.Fatalf("attempt %d: status.thumbnail %+v", attempt, failed)
		}
		if attempt < thumbnail.MaxAttempts && result.RequeueAfter <= last {
			t.Fatalf("attempt %d: requeue %v after %v, want a backoff", attempt, result.RequeueAfter, last)
		}
		// Too early: nothing is tried.
		if early := w.reconcile(t, r); attempt < thumbnail.MaxAttempts && early.RequeueAfter <= 0 {
			t.Fatalf("attempt %d: an early pass did not wait", attempt)
		}
		last = result.RequeueAfter
		*now = now.Add(result.RequeueAfter + time.Second)
	}
	calls := rf.calls
	if result := w.reconcile(t, r); result.RequeueAfter != 0 || rf.calls != calls {
		t.Fatalf("tried again after giving up: %v, %d calls", result, rf.calls)
	}
	if !thumbnail.GaveUp(w.project(t), 3) {
		t.Error("GaveUp does not say so")
	}

	p := w.project(t)
	p.Status.Workspace.LastPreviewCheckpoint.SourceRevision = 4
	if err := w.client.Status().Update(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	rf.err = nil
	w.reconcile(t, r)
	if rf.calls != calls+1 || w.project(t).Status.Thumbnail != nil {
		t.Errorf("a new revision: %d calls, status %+v", rf.calls, w.project(t).Status.Thumbnail)
	}
}

// Only a move of the preview checkpoint wakes the reconciler.
func TestCheckpointChanged(t *testing.T) {
	before, after := atCheckpoint(3), atCheckpoint(3)
	after.Status.Model = "gpt"
	if checkpointChanged.Update(event.UpdateEvent{ObjectOld: before, ObjectNew: after}) {
		t.Error("an unrelated change woke the reconciler")
	}
	after.Status.Workspace.LastPreviewCheckpoint.SourceRevision = 4
	if !checkpointChanged.Update(event.UpdateEvent{ObjectOld: before, ObjectNew: after}) {
		t.Error("a checkpoint move did not")
	}
}
