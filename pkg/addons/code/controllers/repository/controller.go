/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

// Package repository reconciles Repository CRs: it ensures the repository
// exists on the git host (creating it via the backend) and, on delete, removes
// its DeployKeys and Collaborators first and then the remote repository
// (unless it is retained) before releasing the finalizer.
package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/shared"
)

// Reconciler ensures Repository CRs against the git host.
type Reconciler struct {
	Manager  mcmanager.Manager
	Backends *backend.Registry
}

// SetupWithManager wires the reconciler into the multicluster manager.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("code-repository").
		For(&codev1alpha1.Repository{}).
		Watches(&codev1alpha1.DeployKey{}, shared.Enqueue(repositoryWhileDeleting)).
		Watches(&codev1alpha1.Collaborator{}, shared.Enqueue(repositoryWhileDeleting)).
		Complete(r)
}

// Reconcile ensures one Repository.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	logger := klog.FromContext(ctx).WithValues("repository", req.Name, "cluster", req.ClusterName)

	c, err := shared.ClusterClient(ctx, r.Manager, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}

	var repo codev1alpha1.Repository
	if err := c.Get(ctx, req.NamespacedName, &repo); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if !repo.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, c, &repo)
	}

	if repo.RetainsRemote() {
		// Keep the finalizer aligned with RetainsRemote in one update.
		// finalize() is governed by spec.deletionPolicy (Retain by default;
		// Delete unless code.railgrid.ai/existing-only="true"), regardless of
		// which finalizer is present when deletion starts.
		added := controllerutil.AddFinalizer(&repo, codev1alpha1.FinalizerRepositoryRetain)
		removed := controllerutil.RemoveFinalizer(&repo, codev1alpha1.FinalizerRepository)
		if added || removed {
			return ctrl.Result{RequeueAfter: time.Millisecond}, c.Update(ctx, &repo)
		}
	} else {
		added := controllerutil.AddFinalizer(&repo, codev1alpha1.FinalizerRepository)
		removed := controllerutil.RemoveFinalizer(&repo, codev1alpha1.FinalizerRepositoryRetain)
		if added || removed {
			return ctrl.Result{RequeueAfter: time.Millisecond}, c.Update(ctx, &repo)
		}
	}

	target, err := shared.ResolveTarget(ctx, c, r.Backends, repo.Name)
	if err != nil {
		// The message names exactly which piece is missing (wrong
		// connectionRef, unknown provider, or unreadable credential) so the
		// status is actionable.
		return r.fail(ctx, c, &repo, "ConnectionNotReady", err.Error())
	}
	b, conn, cred := target.Backend, target.Connection, target.Credential

	// Invalid input is terminal until the user changes the desired state.
	if repo.Status.ObservedGeneration == repo.Generation {
		for _, condition := range repo.Status.Conditions {
			if condition.Type == codev1alpha1.ConditionReady && condition.Status == metav1.ConditionFalse && condition.Reason == "InvalidRepositoryName" {
				return ctrl.Result{}, nil
			}
		}
	}
	// Identity conflicts cannot be healed by polling GitHub. Retry only when
	// desired state changes; status/claim-label updates and controller restarts
	// must not spend API quota on abandoned create-only resources.
	if repo.Annotations["code.railgrid.ai/create-only"] == "true" && repo.Status.RepoID == "" && repo.Status.ObservedGeneration == repo.Generation {
		for _, condition := range repo.Status.Conditions {
			if condition.Type == codev1alpha1.ConditionReady && condition.Status == metav1.ConditionFalse && condition.Reason == "RepositoryIdentityConflict" {
				return ctrl.Result{}, nil
			}
		}
	}
	res, err := b.EnsureRepository(ctx, conn, cred, &repo)
	if err != nil {
		if wait, msg, ok := shared.RateLimitWait(err, time.Now()); ok {
			return r.waitForRateLimit(ctx, c, &repo, msg, wait)
		}
		if errors.Is(err, backend.ErrInvalidRepositoryName) {
			return ctrl.Result{}, setNotReady(ctx, c, &repo, "InvalidRepositoryName", err.Error())
		}
		if errors.Is(err, backend.ErrRepositoryIdentityConflict) {
			if repo.Annotations["code.railgrid.ai/create-only"] == "true" && repo.Status.RepoID == "" {
				return ctrl.Result{}, setNotReady(ctx, c, &repo, "RepositoryIdentityConflict", err.Error())
			}
			return r.fail(ctx, c, &repo, "RepositoryIdentityConflict", err.Error())
		}
		return r.fail(ctx, c, &repo, "EnsureFailed", err.Error())
	}

	repo.Status.ObservedGeneration = repo.Generation
	repo.Status.RepoID = res.RepoID
	repo.Status.HTMLURL = res.HTMLURL
	repo.Status.CloneURL = res.CloneURL
	repo.Status.SSHURL = res.SSHURL
	shared.SetCondition(&repo.Status.Conditions, codev1alpha1.ConditionReady, metav1.ConditionTrue, codev1alpha1.ReasonReady, "", repo.Generation)
	if err := c.Status().Update(ctx, &repo); err != nil {
		return ctrl.Result{}, err
	}
	logger.Info("Repository ensured", "url", res.HTMLURL)
	return ctrl.Result{}, nil
}

// finalize deletes the repository on the git host, unless its remote is
// retained, once the Repository's DeployKeys and Collaborators are gone.
//
// Their own finalizers remove the key or the grant on the host and need this
// Repository to do it; on a retained remote nothing else would revoke a deploy
// key. So they go first: each is deleted here, and the Repository waits for
// them (the DeployKey and Collaborator watches bring it back). On a retained
// remote a Collaborator keeps its grant and goes at once.
//
// The host-side delete is skipped only when what it needs is gone for good
// (the Connection or its credential Secret is not there); any other failure
// is retried, so a transient error never leaks the remote repository.
func (r *Reconciler) finalize(ctx context.Context, c client.Client, repo *codev1alpha1.Repository) (ctrl.Result, error) {
	hasRetain := controllerutil.ContainsFinalizer(repo, codev1alpha1.FinalizerRepositoryRetain)
	hasDelete := controllerutil.ContainsFinalizer(repo, codev1alpha1.FinalizerRepository)
	if !hasRetain && !hasDelete {
		return ctrl.Result{}, nil
	}
	remaining, err := r.deleteDependents(ctx, c, repo)
	if err != nil {
		return ctrl.Result{}, err
	}
	if len(remaining) > 0 {
		msg := fmt.Sprintf("deletion waits for %s: deploy keys are revoked on the git host first (collaborators too, unless the remote is retained); see their Ready condition for what holds them", strings.Join(remaining, ", "))
		return ctrl.Result{}, setNotReady(ctx, c, repo, "DependentsRemain", msg)
	}
	if repo.RetainsRemote() {
		controllerutil.RemoveFinalizer(repo, codev1alpha1.FinalizerRepositoryRetain)
		controllerutil.RemoveFinalizer(repo, codev1alpha1.FinalizerRepository)
		return ctrl.Result{}, c.Update(ctx, repo)
	}
	target, err := shared.ResolveTarget(ctx, c, r.Backends, repo.Name)
	switch {
	case err == nil:
		if err := target.Backend.DeleteRepository(ctx, target.Connection, target.Credential, repo); err != nil {
			if wait, msg, ok := shared.RateLimitWait(err, time.Now()); ok {
				return r.waitForRateLimit(ctx, c, repo, msg, wait)
			}
			return r.fail(ctx, c, repo, "DeleteFailed", err.Error())
		}
	case shared.IsGone(err):
		// Nothing can reach the host for this Repository any more. Say so
		// on the object before it goes.
		klog.FromContext(ctx).Info("releasing Repository without deleting it on the git host", "repository", repo.Name, "reason", err.Error())
		if err := setNotReady(ctx, c, repo, shared.ReleaseWithoutCleanup, "the remote repository was not deleted: "+err.Error()); err != nil {
			return ctrl.Result{}, err
		}
	default:
		return r.fail(ctx, c, repo, "DeleteFailed", err.Error())
	}
	controllerutil.RemoveFinalizer(repo, codev1alpha1.FinalizerRepositoryRetain)
	controllerutil.RemoveFinalizer(repo, codev1alpha1.FinalizerRepository)
	return ctrl.Result{}, c.Update(ctx, repo)
}

// deleteDependents deletes the DeployKeys and Collaborators that reference
// repo and names the ones still there (at most a few).
func (r *Reconciler) deleteDependents(ctx context.Context, c client.Client, repo *codev1alpha1.Repository) ([]string, error) {
	var keys codev1alpha1.DeployKeyList
	if err := c.List(ctx, &keys); err != nil {
		return nil, fmt.Errorf("listing DeployKeys of repository %s: %w", repo.Name, err)
	}
	var collaborators codev1alpha1.CollaboratorList
	if err := c.List(ctx, &collaborators); err != nil {
		return nil, fmt.Errorf("listing Collaborators of repository %s: %w", repo.Name, err)
	}
	var dependents []client.Object
	for i := range keys.Items {
		if keys.Items[i].Spec.RepositoryRef == repo.Name {
			dependents = append(dependents, &keys.Items[i])
		}
	}
	for i := range collaborators.Items {
		if collaborators.Items[i].Spec.RepositoryRef == repo.Name {
			dependents = append(dependents, &collaborators.Items[i])
		}
	}
	var names []string
	for _, obj := range dependents {
		kind := "DeployKey"
		if _, ok := obj.(*codev1alpha1.Collaborator); ok {
			kind = "Collaborator"
		}
		if len(names) < 3 {
			names = append(names, kind+" "+obj.GetName())
		}
		if obj.GetDeletionTimestamp() != nil {
			continue
		}
		if err := c.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("deleting %s of repository %s: %w", obj.GetName(), repo.Name, err)
		}
	}
	if more := len(dependents) - len(names); more > 0 {
		names = append(names, fmt.Sprintf("%d more", more))
	}
	return names, nil
}

// repositoryWhileDeleting enqueues the Repository a DeployKey or Collaborator
// references, only while that Repository is being deleted and waits for it.
// A live Repository has nothing to learn from them, and reconciling it calls
// the git host.
func repositoryWhileDeleting(ctx context.Context, c client.Client, obj client.Object) []string {
	var ref string
	switch o := obj.(type) {
	case *codev1alpha1.DeployKey:
		ref = o.Spec.RepositoryRef
	case *codev1alpha1.Collaborator:
		ref = o.Spec.RepositoryRef
	}
	if ref == "" {
		return nil
	}
	var repo codev1alpha1.Repository
	if err := c.Get(ctx, client.ObjectKey{Name: ref}, &repo); err != nil || repo.DeletionTimestamp.IsZero() {
		return nil
	}
	return []string{repo.Name}
}

func (r *Reconciler) fail(ctx context.Context, c client.Client, repo *codev1alpha1.Repository, reason, msg string) (ctrl.Result, error) {
	if err := setNotReady(ctx, c, repo, reason, msg); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, fmt.Errorf("%s: %s", reason, msg)
}

// waitForRateLimit records the host rate limit on Ready and schedules the
// retry for the reset instead of returning an error (see shared.RateLimitWait).
func (r *Reconciler) waitForRateLimit(ctx context.Context, c client.Client, repo *codev1alpha1.Repository, msg string, wait time.Duration) (ctrl.Result, error) {
	if err := setNotReady(ctx, c, repo, codev1alpha1.ReasonRateLimited, msg); err != nil {
		return ctrl.Result{}, err
	}
	klog.FromContext(ctx).V(3).Info("repository rate limited, requeuing", "repository", repo.Name, "after", wait)
	return ctrl.Result{RequeueAfter: wait}, nil
}

func setNotReady(ctx context.Context, c client.Client, repo *codev1alpha1.Repository, reason, msg string) error {
	repo.Status.ObservedGeneration = repo.Generation
	shared.SetCondition(&repo.Status.Conditions, codev1alpha1.ConditionReady, metav1.ConditionFalse, reason, msg, repo.Generation)
	return c.Status().Update(ctx, repo)
}
