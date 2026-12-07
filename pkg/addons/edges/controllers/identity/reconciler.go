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

package identity

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
)

// Finalizer holds an edge until its agent's token is revoked.
const Finalizer = "edges.railgrid.ai/identity"

// Reconciler keeps the identity of each edge's agent: a ServiceAccount of
// the edge's workspace that can reach that one edge (see Ensure). The edge
// owns it; the tunnel reads its token to hand to an agent that joins.
type Reconciler struct {
	mgr    mcmanager.Manager
	newObj func() edgesv1alpha1.Connectable
	kind   string
	gvr    schema.GroupVersionResource
}

// SetupWithManager registers the identity controller for one connectable
// kind on the multicluster manager. It reconciles on:
//   - the edge, but only when what the identity depends on changes (its
//     spec, its deletion, its finalizers), not on every status write: the
//     lifecycle reconciler and the agent write status every heartbeat;
//   - the four objects of the identity, mapped back to their edge through
//     its owner reference, so one deleted or edited by hand is repaired at
//     once rather than at the next edge event.
func SetupWithManager(mgr mcmanager.Manager, gvr schema.GroupVersionResource, kind string, newObj func() edgesv1alpha1.Connectable) error {
	r := &Reconciler{mgr: mgr, newObj: newObj, kind: kind, gvr: gvr}
	owners := mchandler.EnqueueRequestsFromMapFunc(OwnerOf(gvr.Group, kind))
	tokens := predicate.NewPredicateFuncs(func(obj client.Object) bool {
		secret, ok := obj.(*corev1.Secret)
		return ok && secret.Type == corev1.SecretTypeServiceAccountToken
	})
	return mcbuilder.ControllerManagedBy(mgr).
		Named("edge-rbac-"+gvr.Resource).
		For(newObj(), mcbuilder.WithPredicates(EdgeChanged)).
		Watches(&corev1.ServiceAccount{}, owners).
		Watches(&rbacv1.ClusterRole{}, owners).
		Watches(&rbacv1.ClusterRoleBinding{}, owners).
		Watches(&corev1.Secret{}, owners, mcbuilder.WithPredicates(tokens)).
		Complete(r)
}

// EdgeChanged passes an edge's creation and deletion, and an update to its
// spec (generation), its deletion timestamp or its finalizers. Status
// updates, which come with every heartbeat, do not pass.
var EdgeChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		if e.ObjectOld == nil || e.ObjectNew == nil {
			return true
		}
		return e.ObjectOld.GetGeneration() != e.ObjectNew.GetGeneration() ||
			!e.ObjectOld.GetDeletionTimestamp().Equal(e.ObjectNew.GetDeletionTimestamp()) ||
			!slices.Equal(e.ObjectOld.GetFinalizers(), e.ObjectNew.GetFinalizers())
	},
}

// OwnerOf maps an object the add-on wrote for an edge to the edge of kind
// (in group) that owns it. Every owner reference is looked at, not only the
// controller one, so an object whose reference lost its controller flag
// still reaches the edge that repairs it.
func OwnerOf(group, kind string) func(context.Context, client.Object) []reconcile.Request {
	return func(_ context.Context, obj client.Object) []reconcile.Request {
		var out []reconcile.Request
		for _, ref := range obj.GetOwnerReferences() {
			if ref.Kind != kind {
				continue
			}
			if gv, err := schema.ParseGroupVersion(ref.APIVersion); err != nil || gv.Group != group {
				continue
			}
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKey{Name: ref.Name}})
		}
		return out
	}
}

// Reconcile brings the edge's agent identity to what it should be, and
// revokes it when the edge is deleted.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.mgr.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("getting cluster %s: %w", req.ClusterName, err)
	}
	return r.reconcile(ctx, cl.GetClient(), req.Name)
}

// requeueSoon is when an identity just written, or not readable yet, is
// compared again.
const requeueSoon = 5 * time.Second

// reconcile holds the whole decision for one edge, against a workspace
// client, so it can be exercised without a multicluster manager.
func (r *Reconciler) reconcile(ctx context.Context, c client.Client, name string) (ctrl.Result, error) {
	edge := r.newObj()
	if err := c.Get(ctx, client.ObjectKey{Name: name}, edge); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !edge.GetDeletionTimestamp().IsZero() {
		if !controllerutil.ContainsFinalizer(edge, Finalizer) {
			return ctrl.Result{}, nil
		}
		// The token dies now, not once the edge is finally gone and kcp's
		// garbage collector gets to its Secret: an edge can sit in deletion
		// while its tunnel is closed, and its agent has no business with the
		// workspace meanwhile. Until it is revoked the edge is held, and the
		// condition says why (a workspace whose binding has not accepted the
		// add-on's delete claim on secrets yet answers 403 here).
		if err := Revoke(ctx, c, r.gvr, edge.GetName(), edge.GetUID()); err != nil {
			if serr := r.setCondition(ctx, c, edge, metav1.ConditionFalse, "RevokeFailed",
				"The edge is held until its agent's token is revoked, and revoking it failed: "+err.Error()); serr != nil {
				err = errors.Join(err, serr)
			}
			return ctrl.Result{}, err
		}
		controllerutil.RemoveFinalizer(edge, Finalizer)
		if err := c.Update(ctx, edge); err != nil {
			return ctrl.Result{}, fmt.Errorf("releasing the identity finalizer: %w", err)
		}
		return ctrl.Result{}, nil
	}

	// The finalizer comes before the identity: there is never a token nobody
	// will revoke.
	if !controllerutil.ContainsFinalizer(edge, Finalizer) {
		controllerutil.AddFinalizer(edge, Finalizer)
		if err := c.Update(ctx, edge); err != nil {
			return ctrl.Result{}, fmt.Errorf("adding the identity finalizer: %w", err)
		}
	}
	outcome, err := Ensure(ctx, c, r.gvr, r.kind, edge.GetName(), edge.GetUID())
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("ensuring the edge's agent identity: %w", err)
	}
	if outcome.Requeue {
		return ctrl.Result{RequeueAfter: requeueSoon}, nil
	}
	status, reason, message := metav1.ConditionTrue, "Ready", "The agent's identity is as the add-on keeps it."
	if len(outcome.Drift) > 0 {
		status, reason = metav1.ConditionFalse, "Drifted"
		message = "Changed by someone else, and left for a person to put back: " + strings.Join(outcome.Drift, "; ") + "."
		klog.FromContext(ctx).Info("An edge's agent identity was changed", "edge", edge.GetName(), "drift", outcome.Drift)
	}
	return ctrl.Result{}, r.setCondition(ctx, c, edge, status, reason, message)
}

// setCondition records ConnectionConditionAgentIdentity on the edge, when it
// changes. This reconciler is its only writer.
func (r *Reconciler) setCondition(ctx context.Context, c client.Client, edge edgesv1alpha1.Connectable, status metav1.ConditionStatus, reason, message string) error {
	cs := edge.GetConnectionStatus()
	if !meta.SetStatusCondition(&cs.Conditions, metav1.Condition{
		Type: edgesv1alpha1.ConnectionConditionAgentIdentity, Status: status, Reason: reason, Message: message,
	}) {
		return nil
	}
	if err := c.Status().Update(ctx, edge); err != nil {
		return fmt.Errorf("recording the agent identity condition: %w", err)
	}
	return nil
}
