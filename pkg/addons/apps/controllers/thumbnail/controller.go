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

// Package thumbnail keeps every Project's thumbnail, the picture of its
// preview a project list shows, of the revision its preview last synced.
//
// The preview checkpoint is the Project's status
// (status.workspace.lastPreviewCheckpoint); the stored picture records the
// revision it is of. A Project whose checkpoint is past its picture's gets a
// new one (thumbnail.Server.Refresh). A capture that fails is recorded in
// status.thumbnail (this reconciler is its only writer) and tried again
// after thumbnail.RetryCooldown, doubling, at most thumbnail.MaxAttempts times
// per revision: the browser is a system kcp cannot watch. A project's view
// only reads.
package thumbnail

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/thumbnail"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Refresher takes a Project's thumbnail when its stored one is behind
// (thumbnail.Server.Refresh).
type Refresher interface {
	Refresh(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) error
}

// Reconciler keeps every Project's thumbnail current.
type Reconciler struct {
	Thumbnails Refresher
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	clusters virtualworkspace.Clusters
}

// SetupWithManager registers the reconciler: a Project whose preview
// checkpoint moved wakes it.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.clusters = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("apps-thumbnail").
		// 4 captures run at once.
		WithOptions(controller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: 4}).
		For(&appsv1alpha1.Project{}, mcbuilder.WithPredicates(checkpointChanged)).
		Complete(r)
}

// checkpointChanged passes a Project's creation and a move of its preview
// checkpoint, and nothing else of its many changes.
var checkpointChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		before, ok1 := e.ObjectOld.(*appsv1alpha1.Project)
		after, ok2 := e.ObjectNew.(*appsv1alpha1.Project)
		return !ok1 || !ok2 || !reflect.DeepEqual(checkpoint(before), checkpoint(after))
	},
}

func checkpoint(p *appsv1alpha1.Project) *appsv1alpha1.ProjectSourceChange {
	if p.Status.Workspace == nil {
		return nil
	}
	return p.Status.Workspace.LastPreviewCheckpoint
}

// Reconcile takes one Project's thumbnail when it is behind, and records a
// failure in status.thumbnail.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	if r.Thumbnails == nil {
		return ctrl.Result{}, nil
	}
	cl, err := r.clusters.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("workspace %s: %w", req.ClusterName, err)
	}
	c := cl.GetClient()
	p := &appsv1alpha1.Project{}
	if err := c.Get(ctx, req.NamespacedName, p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	revision := int64(0)
	if cp := checkpoint(p); cp != nil {
		revision = cp.SourceRevision
	}
	failed := p.Status.Thumbnail
	if failed != nil && failed.FailedRevision == revision {
		if failed.Attempts >= thumbnail.MaxAttempts {
			// Given up on this revision: the next one is tried.
			return ctrl.Result{}, nil
		}
		if failed.LastAttemptAt != nil {
			if wait := failed.LastAttemptAt.Add(backoff(failed.Attempts)).Sub(r.now()); wait > 0 {
				return ctrl.Result{RequeueAfter: wait}, nil
			}
		}
	}
	call := verbs.Call{
		Request:   virtualworkspace.Request{Cluster: string(req.ClusterName), Resource: verbs.ProjectsResource, Name: p.Name},
		Workspace: verbs.Workspace{Client: c, Config: cl.GetConfig()},
	}
	captureErr := r.Thumbnails.Refresh(ctx, call, p)
	var next *appsv1alpha1.ProjectThumbnailStatus
	if captureErr != nil {
		klog.FromContext(ctx).Info("Project thumbnail not captured", "cluster", req.ClusterName, "project", p.Name, "err", captureErr.Error())
		now := metav1.NewTime(r.now())
		next = &appsv1alpha1.ProjectThumbnailStatus{FailedRevision: revision, Attempts: 1, LastError: bounded(captureErr.Error()), LastAttemptAt: &now}
		if failed != nil && failed.FailedRevision == revision {
			next.Attempts = failed.Attempts + 1
		}
	}
	if !equality.Semantic.DeepEqual(p.Status.Thumbnail, next) {
		p.Status.Thumbnail = next
		if err := c.Status().Update(ctx, p); err != nil {
			return ctrl.Result{}, err
		}
	}
	if next != nil && next.Attempts < thumbnail.MaxAttempts {
		return ctrl.Result{RequeueAfter: backoff(next.Attempts)}, nil
	}
	return ctrl.Result{}, nil
}

// backoff is the wait after the attempts-th failed capture.
func backoff(attempts int32) time.Duration {
	wait := thumbnail.RetryCooldown
	for i := int32(1); i < attempts; i++ {
		wait *= 2
	}
	return wait
}

func bounded(message string) string {
	if len(message) > 1024 {
		return message[:1021] + "..."
	}
	return message
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}
