/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

// Package collaborator reconciles Collaborator CRs: it grants the user the
// requested permission on the referenced Repository via the git backend and, on
// delete, revokes it (cancelling any pending invitation). The host's
// invitation-pending state is surfaced on the InvitationPending condition.
// A Collaborator is owned by its Repository (an ownerReference stamped on
// first reconcile).
package collaborator

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/shared"
)

// invitationPollInterval is how often a Collaborator whose invitation is
// still pending is re-checked. Acceptance is external GitHub state with no
// event to watch, so the controller polls, slowly.
const invitationPollInterval = 2 * time.Minute

// Reconciler manages Collaborator CRs.
type Reconciler struct {
	Manager  mcmanager.Manager
	Backends *backend.Registry
}

// SetupWithManager wires the reconciler into the multicluster manager.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	dependents := shared.Enqueue(shared.RepositoryDependents(&codev1alpha1.CollaboratorList{}, collaboratorRefs))
	return mcbuilder.ControllerManagedBy(mgr).
		Named("code-collaborator").
		For(&codev1alpha1.Collaborator{}).
		// What the grant depends on: a Repository or Connection that becomes
		// ready, or a credential that arrives, retries a waiting grant.
		Watches(&codev1alpha1.Repository{}, dependents, shared.DependencyPredicates).
		Watches(&codev1alpha1.Connection{}, dependents, shared.DependencyPredicates).
		Watches(&corev1.Secret{}, dependents, mcbuilder.WithPredicates(predicate.ResourceVersionChangedPredicate{})).
		Complete(r)
}

func collaboratorRefs(list client.ObjectList) map[string]string {
	out := map[string]string{}
	for _, collab := range list.(*codev1alpha1.CollaboratorList).Items {
		if shared.Waiting(!collab.DeletionTimestamp.IsZero(), collab.Status.Conditions) {
			out[collab.Name] = collab.Spec.RepositoryRef
		}
	}
	return out
}

// Reconcile ensures one Collaborator.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	logger := klog.FromContext(ctx).WithValues("collaborator", req.Name, "cluster", req.ClusterName)

	c, err := shared.ClusterClient(ctx, r.Manager, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}

	var collab codev1alpha1.Collaborator
	if err := c.Get(ctx, req.NamespacedName, &collab); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if !collab.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, c, &collab)
	}

	if controllerutil.AddFinalizer(&collab, codev1alpha1.FinalizerCollaborator) {
		if err := c.Update(ctx, &collab); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	target, err := shared.ResolveTarget(ctx, c, r.Backends, collab.Spec.RepositoryRef)
	if err != nil {
		// The watches on the Repository, the Connection and the credential
		// bring the grant back when a missing piece arrives; anything else is
		// retried with backoff.
		if shared.IsGone(err) {
			return ctrl.Result{}, setNotReady(ctx, c, &collab, "RepositoryNotReady", err.Error())
		}
		return r.fail(ctx, c, &collab, "RepositoryNotReady", err.Error())
	}
	// The grant goes with its Repository.
	if _, err := shared.EnsureRepositoryOwner(ctx, c, &collab, target.Repository); err != nil {
		return ctrl.Result{}, err
	}

	res, err := target.Backend.EnsureCollaborator(ctx, target.Connection, target.Credential, target.Repository, &collab)
	if err != nil {
		if wait, msg, ok := shared.RateLimitWait(err, time.Now()); ok {
			return r.waitForRateLimit(ctx, c, &collab, msg, wait)
		}
		return r.fail(ctx, c, &collab, "EnsureFailed", err.Error())
	}

	collab.Status.ObservedGeneration = collab.Generation
	collab.Status.InvitationID = res.InvitationID
	if res.Pending {
		shared.SetCondition(&collab.Status.Conditions, codev1alpha1.ConditionInvitationPending, metav1.ConditionTrue, "Invited", "invitation sent; awaiting acceptance", collab.Generation)
		// Ready=true: the grant is correctly applied from our side; acceptance
		// is the invitee's action, tracked separately by InvitationPending.
		shared.SetCondition(&collab.Status.Conditions, codev1alpha1.ConditionReady, metav1.ConditionTrue, codev1alpha1.ReasonReady, "invitation pending acceptance", collab.Generation)
	} else {
		shared.SetCondition(&collab.Status.Conditions, codev1alpha1.ConditionInvitationPending, metav1.ConditionFalse, codev1alpha1.ReasonReady, "", collab.Generation)
		shared.SetCondition(&collab.Status.Conditions, codev1alpha1.ConditionReady, metav1.ConditionTrue, codev1alpha1.ReasonReady, "", collab.Generation)
	}
	if err := c.Status().Update(ctx, &collab); err != nil {
		return ctrl.Result{}, err
	}
	logger.V(3).Info("Collaborator ensured", "user", collab.Spec.Username, "pending", res.Pending)
	if res.Pending {
		// Acceptance happens on GitHub, which nothing here watches; poll so
		// InvitationPending converges once the invitee accepts.
		return ctrl.Result{RequeueAfter: invitationPollInterval}, nil
	}
	return ctrl.Result{}, nil
}

// ReasonGrantRetained says a Collaborator went without revoking its grant,
// because its Repository was deleted with the remote retained.
const ReasonGrantRetained = "GrantRetained"

// retainedOnDelete reports whether repo is being deleted with its remote
// retained.
func retainedOnDelete(repo *codev1alpha1.Repository) bool {
	return !repo.DeletionTimestamp.IsZero() && controllerutil.ContainsFinalizer(repo, codev1alpha1.FinalizerRepositoryRetain)
}

// finalize revokes the grant on the host, then releases the finalizer. The
// grant is kept when the Repository goes with its remote retained, and left
// on the host when what revoking it needs is gone for good: the Repository,
// its Connection or the credential Secret is not there. Either way a
// condition says so. Any other failure is retried.
func (r *Reconciler) finalize(ctx context.Context, c client.Client, collab *codev1alpha1.Collaborator) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(collab, codev1alpha1.FinalizerCollaborator) {
		return ctrl.Result{}, nil
	}
	// A Repository deleted with its remote retained keeps the people who
	// have access to it: the grant is someone's access to a repository the
	// user chose to keep, not a credential of this add-on's.
	if repo, err := shared.ResolveRepository(ctx, c, collab.Spec.RepositoryRef); err == nil && retainedOnDelete(repo) {
		if err := setNotReady(ctx, c, collab, ReasonGrantRetained, "the Repository was deleted with its remote retained; "+collab.Spec.Username+" keeps access on the git host"); err != nil {
			return ctrl.Result{}, err
		}
		controllerutil.RemoveFinalizer(collab, codev1alpha1.FinalizerCollaborator)
		return ctrl.Result{}, c.Update(ctx, collab)
	}
	target, err := shared.ResolveTarget(ctx, c, r.Backends, collab.Spec.RepositoryRef)
	switch {
	case err == nil:
		if err := target.Backend.RemoveCollaborator(ctx, target.Connection, target.Credential, target.Repository, collab); err != nil {
			if wait, msg, ok := shared.RateLimitWait(err, time.Now()); ok {
				return r.waitForRateLimit(ctx, c, collab, msg, wait)
			}
			return r.fail(ctx, c, collab, "RemoveFailed", err.Error())
		}
	case shared.IsGone(err):
		klog.FromContext(ctx).Info("releasing Collaborator without revoking it on the git host", "collaborator", collab.Name, "reason", err.Error())
		if err := setNotReady(ctx, c, collab, shared.ReleaseWithoutCleanup, "the grant was not revoked on the git host: "+err.Error()); err != nil {
			return ctrl.Result{}, err
		}
	default:
		return r.fail(ctx, c, collab, "RemoveFailed", err.Error())
	}
	controllerutil.RemoveFinalizer(collab, codev1alpha1.FinalizerCollaborator)
	return ctrl.Result{}, c.Update(ctx, collab)
}

func (r *Reconciler) fail(ctx context.Context, c client.Client, collab *codev1alpha1.Collaborator, reason, msg string) (ctrl.Result, error) {
	if err := setNotReady(ctx, c, collab, reason, msg); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, fmt.Errorf("%s: %s", reason, msg)
}

// waitForRateLimit records the host rate limit on Ready and schedules the
// retry for the reset instead of returning an error (see shared.RateLimitWait).
func (r *Reconciler) waitForRateLimit(ctx context.Context, c client.Client, collab *codev1alpha1.Collaborator, msg string, wait time.Duration) (ctrl.Result, error) {
	if err := setNotReady(ctx, c, collab, codev1alpha1.ReasonRateLimited, msg); err != nil {
		return ctrl.Result{}, err
	}
	klog.FromContext(ctx).V(3).Info("collaborator rate limited, requeuing", "collaborator", collab.Name, "after", wait)
	return ctrl.Result{RequeueAfter: wait}, nil
}

func setNotReady(ctx context.Context, c client.Client, collab *codev1alpha1.Collaborator, reason, msg string) error {
	collab.Status.ObservedGeneration = collab.Generation
	shared.SetCondition(&collab.Status.Conditions, codev1alpha1.ConditionReady, metav1.ConditionFalse, reason, msg, collab.Generation)
	return c.Status().Update(ctx, collab)
}
