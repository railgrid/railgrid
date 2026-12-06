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

// Package session reconciles every Session, in every workspace that bound
// the add-on: the conversation it stands for, which the assistant store
// keeps outside kcp.
//
// The create-session verb writes the Session, its intent in spec (who, the
// title and settings it starts with) and the Model in an annotation; this
// creates the store's conversation of it, guarded by the Session's
// finalizer, and mirrors the conversation into status: its title, phase,
// the turn in flight and how many there were. It is the only writer of that
// status. Deleting a Session (the discard verbs, kubectl, or kcp's garbage
// collector after its Project) purges the conversation's turns, transcript
// and attachments before the finalizer goes.
//
// A turn changing, on any replica, wakes the Session through the store's
// turn notifications; a Session whose turn is in flight is also read again
// every activeTurnPoll, because a notification can be lost and the store
// cannot be watched like kcp. Nothing else is polled.
package session

import (
	"context"
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Phases of a Session.
const (
	PhaseActive   = "active"
	PhaseArchived = "archived"
)

// activeTurnPoll is how often a Session whose turn is in flight is read
// again from the store, in case a turn notification was lost.
const activeTurnPoll = 30 * time.Second

// Conversation is what the store says of a Session's conversation.
type Conversation struct {
	Title    string
	Archived bool
	// ActiveTurnID and ActiveTurnStatus are the turn in flight; empty when
	// the conversation is idle.
	ActiveTurnID     string
	ActiveTurnStatus string
	// NewTurns is how many turns started in the journal after the event
	// asked about, and EventSeq the last event read.
	NewTurns int32
	EventSeq int64
}

// Change is a turn that changed, by the Session it belongs to.
type Change struct {
	Cluster   string
	SessionID string
}

// Conversations is the assistant store, as the reconciler reaches it
// (pkg/addons/apps/assistant). A Session is addressed with the UID of the
// Project it belongs to: a conversation is of one Project incarnation.
type Conversations interface {
	// Ensure creates the conversation of s when the store has none, and
	// returns what the store says of it, its turns counted from the
	// journal's events after afterSeq.
	Ensure(ctx context.Context, cluster, projectUID string, s *appsv1alpha1.Session, afterSeq int64) (Conversation, error)
	// Purge deletes the conversation of s with its turns, transcript and
	// attachments. One already gone is purged.
	Purge(ctx context.Context, cluster, projectUID string, s *appsv1alpha1.Session) error
	// Changes delivers a Change for every turn created or changed, by any
	// replica, until cancel or ctx ends.
	Changes(ctx context.Context) (changes <-chan Change, cancel func(), err error)
}

// Reconciler converges every Session's conversation and its status.
type Reconciler struct {
	Conversations Conversations
	// Clusters reaches the workspaces; SetupWithManager sets it to the
	// manager.
	Clusters virtualworkspace.Clusters
}

// SetupWithManager registers the reconciler: a Session, and a turn of it
// changing in the store, wake it.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Clusters = mgr
	b := mcbuilder.ControllerManagedBy(mgr).
		Named("apps-session").
		// 4 Sessions are reconciled at once.
		WithOptions(controller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: 4}).
		For(&appsv1alpha1.Session{})
	if r.Conversations != nil {
		b = b.WatchesRawSource(turnChanges(r.Conversations))
	}
	return b.Complete(r)
}

// turnChanges enqueues the Session of every turn that changed.
func turnChanges(conversations Conversations) source.TypedSource[mcreconcile.Request] {
	return source.TypedFunc[mcreconcile.Request](func(ctx context.Context, q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) error {
		changes, cancel, err := conversations.Changes(ctx)
		if err != nil {
			return fmt.Errorf("watching the assistant's turns: %w", err)
		}
		go func() {
			defer cancel()
			for {
				select {
				case <-ctx.Done():
					return
				case change, ok := <-changes:
					if !ok {
						return
					}
					if change.Cluster == "" || change.SessionID == "" {
						continue
					}
					q.Add(mcreconcile.Request{
						ClusterName: multicluster.ClusterName(change.Cluster),
						Request:     reconcile.Request{NamespacedName: types.NamespacedName{Name: change.SessionID}},
					})
				}
			}
		}()
		return nil
	})
}

// projectUID is the UID of the Project a Session belongs to, from its owner
// reference.
func projectUID(s *appsv1alpha1.Session) string {
	for _, ref := range s.OwnerReferences {
		if ref.Kind == "Project" && ref.APIVersion == appsv1alpha1.SchemeGroupVersion.String() && ref.Name == s.Spec.ProjectRef {
			return string(ref.UID)
		}
	}
	return ""
}

// Reconcile brings one Session's conversation to its spec and its status to
// what the store says.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	log := klog.FromContext(ctx).WithValues("cluster", req.ClusterName, "session", req.Name)
	cl, err := r.Clusters.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("workspace %s: %w", req.ClusterName, err)
	}
	c := cl.GetClient()
	s := &appsv1alpha1.Session{}
	if err := c.Get(ctx, req.NamespacedName, s); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	uid := projectUID(s)
	cluster := string(req.ClusterName)

	if !s.DeletionTimestamp.IsZero() {
		if !controllerutil.ContainsFinalizer(s, appsv1alpha1.SessionFinalizer) {
			return ctrl.Result{}, nil
		}
		// A Session that names no Project incarnation never got a
		// conversation (Ensure needs one): there is nothing to purge.
		if uid != "" && r.Conversations != nil {
			if err := r.Conversations.Purge(ctx, cluster, uid, s); err != nil {
				return ctrl.Result{}, fmt.Errorf("purging the conversation: %w", err)
			}
		}
		controllerutil.RemoveFinalizer(s, appsv1alpha1.SessionFinalizer)
		return ctrl.Result{}, client.IgnoreNotFound(c.Update(ctx, s))
	}
	if uid == "" || s.Spec.ThreadID != s.Name || r.Conversations == nil {
		// Not a conversation this add-on keeps: the verbs refuse it too.
		log.V(1).Info("Session names no Project incarnation or another thread; not reconciled")
		return ctrl.Result{}, nil
	}
	// The finalizer before the conversation, so there is never one nobody
	// purges.
	if !controllerutil.ContainsFinalizer(s, appsv1alpha1.SessionFinalizer) {
		controllerutil.AddFinalizer(s, appsv1alpha1.SessionFinalizer)
		return ctrl.Result{}, c.Update(ctx, s)
	}

	// A conversation is of a living Project incarnation: one of a Project
	// gone or being deleted is not created again under its teardown, which
	// purges them all (controllers/project/teardown.go).
	p := &appsv1alpha1.Project{}
	if err := c.Get(ctx, types.NamespacedName{Name: s.Spec.ProjectRef}, p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if string(p.UID) != uid || !p.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	conversation, err := r.Conversations.Ensure(ctx, cluster, uid, s, s.Status.ObservedEventSeq)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("ensuring the conversation: %w", err)
	}
	before := s.Status.DeepCopy()
	project(&s.Status, conversation)
	if !equality.Semantic.DeepEqual(*before, s.Status) {
		now := metav1.Now()
		s.Status.UpdatedAt = &now
		if conversation.NewTurns > 0 || conversation.ActiveTurnID != before.ActiveTurnID || conversation.ActiveTurnStatus != before.ActiveTurnStatus {
			s.Status.LastActivityAt = &now
		}
		// Under the version read: a write that lost a race is retried with
		// the controller's backoff, never dropped.
		if err := c.Status().Update(ctx, s); err != nil {
			return ctrl.Result{}, err
		}
	}
	if conversation.ActiveTurnID != "" {
		return ctrl.Result{RequeueAfter: activeTurnPoll}, nil
	}
	return ctrl.Result{}, nil
}

// project writes what the store says of a conversation into status, and
// counts the turns started since the last event counted.
func project(status *appsv1alpha1.SessionStatus, c Conversation) {
	status.Title = c.Title
	status.Phase = PhaseActive
	if c.Archived {
		status.Phase = PhaseArchived
	}
	status.ActiveTurnID, status.ActiveTurnStatus = c.ActiveTurnID, c.ActiveTurnStatus
	if c.EventSeq > status.ObservedEventSeq {
		if status.ObservedEventSeq == 0 {
			// Counted from the journal's start: a count the Session carries
			// from before (an older projection) is replaced, not added to.
			status.TurnCount = 0
		}
		status.TurnCount += c.NewTurns
		status.ObservedEventSeq = c.EventSeq
	}
}
