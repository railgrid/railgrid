/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

// Package connection reconciles Connection CRs: it resolves the referenced
// credential Secret, renews an expiring OAuth token in it ahead of its
// expiry, and validates it against the chosen git host, recording the
// authenticated login + scopes on status.
//
// It is the only writer of a credential Secret: every other controller and
// every verb reads it. It keeps a finalizer on that Secret, so the credential
// stays for as long as the Connection does. A deleted Connection waits for
// the Repositories that reference it, whose own finalizers need its
// credential, and keeps renewing it meanwhile.
package connection

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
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
	"github.com/railgrid/railgrid/pkg/addons/code/utils/tenant"
)

// Reconciler validates Connection credentials against the git host.
type Reconciler struct {
	Manager  mcmanager.Manager
	Backends *backend.Registry
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// revalidateInterval re-checks a credential after the last result. The host can
// revoke a token at any time (user revocation, OAuth token limits, secret
// scanning) without touching the Connection or its Secret, so a one-time
// validation would keep reporting Validated while every repository call fails.
const revalidateInterval = 15 * time.Minute

// SetupWithManager wires the reconciler into the multicluster manager.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("code-connection").
		For(&codev1alpha1.Connection{}).
		// The credential Secret is mapped by spec.secretRef, not by an owner
		// reference: whoever created it may not have set a controller one,
		// and the Connection depends on it either way. Its arrival after the
		// Connection, and every rotation, re-validate.
		Watches(&corev1.Secret{}, shared.Enqueue(shared.ConnectionsForSecret), mcbuilder.WithPredicates(predicate.ResourceVersionChangedPredicate{})).
		// A deleted Connection waits for the Repositories referencing it.
		Watches(&codev1alpha1.Repository{}, shared.Enqueue(connectionOfRepository)).
		Complete(r)
}

// connectionOfRepository enqueues a Repository's Connection only while that
// Connection is being deleted: a live one has nothing to learn from a
// Repository, and validating it on every Repository change would spend the
// host's rate budget.
func connectionOfRepository(ctx context.Context, c client.Client, obj client.Object) []string {
	repo, ok := obj.(*codev1alpha1.Repository)
	if !ok || repo.Spec.ConnectionRef == "" {
		return nil
	}
	var conn codev1alpha1.Connection
	if err := c.Get(ctx, client.ObjectKey{Name: repo.Spec.ConnectionRef}, &conn); err != nil || conn.DeletionTimestamp.IsZero() {
		return nil
	}
	return []string{conn.Name}
}

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Reconcile validates one Connection.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	logger := klog.FromContext(ctx).WithValues("connection", req.Name, "cluster", req.ClusterName)

	c, err := shared.ClusterClient(ctx, r.Manager, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}

	var conn codev1alpha1.Connection
	if err := c.Get(ctx, req.NamespacedName, &conn); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	deleting := !conn.DeletionTimestamp.IsZero()
	if deleting {
		// A deleting Connection is held while Repositories use it, and their
		// finalizers need its credential the whole time: it keeps renewing
		// and validating it until it is released.
		held, err := r.finalize(ctx, c, &conn)
		if err != nil || !held {
			return ctrl.Result{}, err
		}
	} else if controllerutil.AddFinalizer(&conn, codev1alpha1.FinalizerConnection) {
		if err := c.Update(ctx, &conn); err != nil {
			return ctrl.Result{}, err
		}
		// Re-reconcile on the fresh object after the finalizer write.
		return ctrl.Result{Requeue: true}, nil
	}

	b, ok := r.Backends.Get(string(conn.Spec.Provider))
	if !ok {
		return r.fail(ctx, c, &conn, "ProviderNotFound", fmt.Sprintf("no backend registered for provider %q", conn.Spec.Provider), 0)
	}

	// The credential Secret is held for as long as the Connection is, so a
	// direct delete of the Secret, or a workspace teardown, cannot take the
	// credential away from the finalizers that clean up on the host.
	if !deleting {
		if err := r.holdSecret(ctx, c, &conn); err != nil {
			return ctrl.Result{}, err
		}
	}

	store := shared.CredentialStore(c, &conn)
	data, _, err := store.Load(ctx)
	if err != nil {
		// The Secret watch catches a just-created Secret; a requeue covers a
		// Secret not yet visible through the claim.
		return r.fail(ctx, c, &conn, "CredentialUnavailable", err.Error(), 30*time.Second)
	}
	if refresher := shared.Credentials.OAuth; refresher.Refreshable(&conn) {
		due, err := refresher.Due(data)
		if err != nil {
			return r.fail(ctx, c, &conn, "CredentialInvalid", err.Error(), 0)
		}
		if due {
			data, err = refresher.Refresh(ctx, secretKey(string(req.ClusterName), &conn), tenant.CredentialTokenKey(&conn), store)
			if errors.Is(err, tenant.ErrOAuthReconnectRequired) {
				// Only a new authorization recovers; it rewrites the Secret,
				// which the watch sees.
				return r.fail(ctx, c, &conn, "ReconnectRequired", err.Error(), 0)
			}
			if err != nil {
				if _, failErr := r.fail(ctx, c, &conn, "RefreshFailed", err.Error(), 0); failErr != nil {
					return ctrl.Result{}, failErr
				}
				return ctrl.Result{}, err
			}
			logger.Info("Connection OAuth token renewed")
		}
	}
	expiry, expires, err := tenant.StoredExpiry(data)
	if err != nil {
		return r.fail(ctx, c, &conn, "CredentialInvalid", err.Error(), 0)
	}
	conn.Status.CredentialExpiresAt = nil
	if expires {
		at := metav1.NewTime(expiry)
		conn.Status.CredentialExpiresAt = &at
	}

	cred, err := shared.Credentials.Resolve(ctx, &conn, data)
	if err != nil {
		return r.fail(ctx, c, &conn, "CredentialUnavailable", err.Error(), r.nextCheck(&conn, revalidateInterval))
	}

	login, scopes, err := b.ValidateConnection(ctx, &conn, cred)
	if err != nil {
		// A rate limit says nothing about the credential: report it as such
		// (not "rejected") and validate again once the host's limit resets.
		if wait, msg, ok := shared.RateLimitWait(err, r.now()); ok {
			return r.fail(ctx, c, &conn, codev1alpha1.ReasonRateLimited, msg, r.nextCheck(&conn, wait))
		}
		return r.fail(ctx, c, &conn, "ValidationFailed", err.Error(), r.nextCheck(&conn, revalidateInterval))
	}

	conn.Status.ObservedGeneration = conn.Generation
	conn.Status.Login = login
	conn.Status.Scopes = scopes
	shared.SetCondition(&conn.Status.Conditions, codev1alpha1.ConditionValidated, metav1.ConditionTrue, codev1alpha1.ReasonReady, "credential authenticated as "+login, conn.Generation)
	shared.SetCondition(&conn.Status.Conditions, codev1alpha1.ConditionReady, metav1.ConditionTrue, codev1alpha1.ReasonReady, "", conn.Generation)
	if err := c.Status().Update(ctx, &conn); err != nil {
		return ctrl.Result{}, err
	}
	logger.V(3).Info("Connection validated", "login", login)
	return ctrl.Result{RequeueAfter: r.nextCheck(&conn, revalidateInterval)}, nil
}

// minRenewInterval floors the wait before a renewal, so a token that lives
// no longer than the refresh skew is renewed at this pace, not in a loop.
const minRenewInterval = time.Minute

// nextCheck is how long to wait before the next pass: at most after, and no
// later than the moment the credential has to be renewed.
func (r *Reconciler) nextCheck(conn *codev1alpha1.Connection, after time.Duration) time.Duration {
	if conn.Status.CredentialExpiresAt == nil || !shared.Credentials.OAuth.Refreshable(conn) {
		return after
	}
	renew := conn.Status.CredentialExpiresAt.Add(-tenant.OAuthRefreshSkew).Sub(r.now())
	return max(min(after, max(renew, minRenewInterval)), time.Second)
}

// secretKey names a Connection's credential Secret across calls.
func secretKey(cluster string, conn *codev1alpha1.Connection) string {
	ns := conn.Spec.SecretRef.Namespace
	if ns == "" {
		ns = tenant.DefaultCredentialsNamespace()
	}
	return cluster + "/" + ns + "/" + conn.Spec.SecretRef.Name
}

// secretFinalizer is the finalizer a Connection keeps on its credential
// Secret. It names the Connection by UID, so two Connections sharing a Secret
// each hold it, and a recreated Connection does not inherit the old hold.
func secretFinalizer(conn *codev1alpha1.Connection) string {
	sum := sha256.Sum256([]byte(conn.UID))
	return "code.railgrid.ai/connection-" + hex.EncodeToString(sum[:8])
}

// holdSecret puts the Connection's finalizer on its credential Secret and
// takes it off any other Secret it was left on (a changed secretRef). The
// add-on's secrets claim reaches only Secrets labelled for it, which is what
// a credential Secret carries.
func (r *Reconciler) holdSecret(ctx context.Context, c client.Client, conn *codev1alpha1.Connection) error {
	ns := conn.Spec.SecretRef.Namespace
	if ns == "" {
		ns = tenant.DefaultCredentialsNamespace()
	}
	var secret corev1.Secret
	err := c.Get(ctx, client.ObjectKey{Namespace: ns, Name: conn.Spec.SecretRef.Name}, &secret)
	switch {
	case apierrors.IsNotFound(err) || apierrors.IsForbidden(err):
		// Not there (yet), or not labelled for the claim: nothing to hold.
	case err != nil:
		return fmt.Errorf("reading the credential secret of connection %s: %w", conn.Name, err)
	case secret.DeletionTimestamp.IsZero() && controllerutil.AddFinalizer(&secret, secretFinalizer(conn)):
		if err := c.Update(ctx, &secret); err != nil {
			return fmt.Errorf("holding the credential secret of connection %s: %w", conn.Name, err)
		}
	}
	return r.releaseSecrets(ctx, c, conn, client.ObjectKey{Namespace: ns, Name: conn.Spec.SecretRef.Name})
}

// releaseSecrets takes the Connection's finalizer off every Secret but keep.
func (r *Reconciler) releaseSecrets(ctx context.Context, c client.Client, conn *codev1alpha1.Connection, keep client.ObjectKey) error {
	var secrets corev1.SecretList
	if err := c.List(ctx, &secrets, client.MatchingLabels{codev1alpha1.OwnerLabel: codev1alpha1.Owner}); err != nil {
		return fmt.Errorf("listing credential secrets of connection %s: %w", conn.Name, err)
	}
	finalizer := secretFinalizer(conn)
	for i := range secrets.Items {
		secret := &secrets.Items[i]
		if client.ObjectKeyFromObject(secret) == keep || !controllerutil.RemoveFinalizer(secret, finalizer) {
			continue
		}
		if err := c.Update(ctx, secret); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("releasing secret %s/%s of connection %s: %w", secret.Namespace, secret.Name, conn.Name, err)
		}
	}
	return nil
}

// finalize releases the Connection once no Repository references it. Their
// finalizers delete or revoke on the git host with this Connection's
// credential, so letting it go first would strand them. held reports that
// it is still waiting, which the InUse condition says.
func (r *Reconciler) finalize(ctx context.Context, c client.Client, conn *codev1alpha1.Connection) (held bool, _ error) {
	if !controllerutil.ContainsFinalizer(conn, codev1alpha1.FinalizerConnection) {
		return false, nil
	}
	var repos codev1alpha1.RepositoryList
	if err := c.List(ctx, &repos); err != nil {
		return true, fmt.Errorf("listing Repositories of connection %s: %w", conn.Name, err)
	}
	var users []string
	for _, repo := range repos.Items {
		if repo.Spec.ConnectionRef == conn.Name {
			users = append(users, repo.Name)
		}
	}
	if len(users) > 0 {
		msg := fmt.Sprintf("deletion waits for %d Repositories that use this Connection (e.g. %s): their cleanup on the git host needs its credential", len(users), users[0])
		shared.SetCondition(&conn.Status.Conditions, codev1alpha1.ConditionInUse, metav1.ConditionTrue, "RepositoriesRemain", msg, conn.Generation)
		// The Repository watch re-enqueues this Connection as they go.
		return true, c.Status().Update(ctx, conn)
	}
	if err := r.releaseSecrets(ctx, c, conn, client.ObjectKey{}); err != nil {
		return true, err
	}
	controllerutil.RemoveFinalizer(conn, codev1alpha1.FinalizerConnection)
	return false, c.Update(ctx, conn)
}

// fail records a not-ready status and swallows the error (the bad state is on
// the CR). A non-zero requeueAfter re-polls a recoverable cause (a not-yet-
// visible credential Secret, a rate limit, a credential the host may accept
// again); zero leaves recovery to the next spec change or a
// watched-object event, since re-writing an unchanged status won't re-enqueue.
func (r *Reconciler) fail(ctx context.Context, c client.Client, conn *codev1alpha1.Connection, reason, msg string, requeueAfter time.Duration) (ctrl.Result, error) {
	conn.Status.ObservedGeneration = conn.Generation
	shared.SetCondition(&conn.Status.Conditions, codev1alpha1.ConditionValidated, metav1.ConditionFalse, reason, msg, conn.Generation)
	shared.SetCondition(&conn.Status.Conditions, codev1alpha1.ConditionReady, metav1.ConditionFalse, reason, msg, conn.Generation)
	if err := c.Status().Update(ctx, conn); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}
