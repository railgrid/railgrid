/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

// Package deploykey reconciles DeployKey CRs. When spec.publicKey is empty the
// controller generates an ed25519 keypair, registers the public half on the
// repository via the git backend, and stores the private half in a Secret in
// the tenant workspace (status.secretRef, owned by the DeployKey CR) — the
// cross-provider seam another provider mounts to clone/push. A BYO public key
// (spec.publicKey set) is registered as-is with no Secret.
//
// The key is owned by its Repository (an ownerReference stamped on first
// reconcile), and its finalizer removes it from the host before it goes.
package deploykey

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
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

// secretDataKeyPrivate / secretDataKeyPublic are the Secret data keys the
// generated keypair is written under. ssh-privatekey matches the well-known key
// kubernetes.io/ssh-auth Secrets use.
const (
	secretDataKeyPrivate = "ssh-privatekey"
	secretDataKeyPublic  = "ssh-publickey"
)

// Reconciler manages DeployKey CRs.
type Reconciler struct {
	Manager  mcmanager.Manager
	Backends *backend.Registry
}

// SetupWithManager wires the reconciler into the multicluster manager.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	dependents := shared.Enqueue(shared.RepositoryDependents(&codev1alpha1.DeployKeyList{}, deployKeyRefs))
	return mcbuilder.ControllerManagedBy(mgr).
		Named("code-deploykey").
		For(&codev1alpha1.DeployKey{}).
		// The generated private-key Secret: a deleted or damaged one is
		// repaired at once, not at the next unrelated event.
		Owns(&corev1.Secret{}).
		// What the key depends on: a Repository or Connection that becomes
		// ready, or a credential that arrives, retries a waiting key.
		Watches(&codev1alpha1.Repository{}, dependents, shared.DependencyPredicates).
		Watches(&codev1alpha1.Connection{}, dependents, shared.DependencyPredicates).
		Watches(&corev1.Secret{}, dependents, mcbuilder.WithPredicates(predicate.ResourceVersionChangedPredicate{})).
		Complete(r)
}

func deployKeyRefs(list client.ObjectList) map[string]string {
	out := map[string]string{}
	for _, key := range list.(*codev1alpha1.DeployKeyList).Items {
		if shared.Waiting(!key.DeletionTimestamp.IsZero(), key.Status.Conditions) {
			out[key.Name] = key.Spec.RepositoryRef
		}
	}
	return out
}

// Reconcile ensures one DeployKey.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	logger := klog.FromContext(ctx).WithValues("deploykey", req.Name, "cluster", req.ClusterName)

	c, err := shared.ClusterClient(ctx, r.Manager, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}

	var key codev1alpha1.DeployKey
	if err := c.Get(ctx, req.NamespacedName, &key); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if !key.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, c, &key)
	}

	if controllerutil.AddFinalizer(&key, codev1alpha1.FinalizerDeployKey) {
		if err := c.Update(ctx, &key); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{Requeue: true}, nil
	}

	target, err := shared.ResolveTarget(ctx, c, r.Backends, key.Spec.RepositoryRef)
	if err != nil {
		// The watches on the Repository, the Connection and the credential
		// bring the key back when a missing piece arrives; anything else is
		// retried with backoff.
		if shared.IsGone(err) {
			return ctrl.Result{}, setNotReady(ctx, c, &key, "RepositoryNotReady", err.Error())
		}
		return r.fail(ctx, c, &key, "RepositoryNotReady", err.Error())
	}
	b, conn, repo, cred := target.Backend, target.Connection, target.Repository, target.Credential
	// The key goes with its Repository.
	if _, err := shared.EnsureRepositoryOwner(ctx, c, &key, repo); err != nil {
		return ctrl.Result{}, err
	}

	reader, err := shared.ClusterAPIReader(ctx, r.Manager, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	// Resolve the public key to register: BYO, or generated (persisted in a Secret).
	publicKey, secretRef, err := r.ensurePublicKey(ctx, c, reader, &key, target)
	if err != nil {
		if wait, msg, ok := shared.RateLimitWait(err, time.Now()); ok {
			return r.waitForRateLimit(ctx, c, &key, msg, wait)
		}
		return r.fail(ctx, c, &key, "KeyMaterialError", err.Error())
	}

	res, err := b.EnsureDeployKey(ctx, conn, cred, repo, &key, publicKey)
	if err != nil {
		if wait, msg, ok := shared.RateLimitWait(err, time.Now()); ok {
			return r.waitForRateLimit(ctx, c, &key, msg, wait)
		}
		return r.fail(ctx, c, &key, "EnsureFailed", err.Error())
	}

	key.Status.ObservedGeneration = key.Generation
	key.Status.KeyID = res.KeyID
	key.Status.SecretRef = secretRef
	shared.SetCondition(&key.Status.Conditions, codev1alpha1.ConditionReady, metav1.ConditionTrue, codev1alpha1.ReasonReady, "", key.Generation)
	if err := c.Status().Update(ctx, &key); err != nil {
		return ctrl.Result{}, err
	}
	logger.V(3).Info("DeployKey ensured", "keyID", res.KeyID, "generated", secretRef != nil)
	return ctrl.Result{}, nil
}

// finalize removes the key from the host, then its generated Secret, then the
// finalizer.
//
// The key is found by status.keyID, or by its material when the id was never
// recorded (a crash between the host call and the status write). It is left
// on the host only when what removing it needs is gone for good: the
// Repository, its Connection or the credential Secret is not there. Any other
// failure is retried.
func (r *Reconciler) finalize(ctx context.Context, c client.Client, key *codev1alpha1.DeployKey) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(key, codev1alpha1.FinalizerDeployKey) {
		return ctrl.Result{}, nil
	}
	target, err := shared.ResolveTarget(ctx, c, r.Backends, key.Spec.RepositoryRef)
	switch {
	case err == nil:
		keyID := key.Status.KeyID
		if keyID == "" {
			material, err := r.publicKeyMaterial(ctx, c, key)
			if err != nil {
				return r.fail(ctx, c, key, "DeleteFailed", err.Error())
			}
			if material != "" {
				if keyID, err = target.Backend.FindDeployKey(ctx, target.Connection, target.Credential, target.Repository, material); err != nil {
					if wait, msg, ok := shared.RateLimitWait(err, time.Now()); ok {
						return r.waitForRateLimit(ctx, c, key, msg, wait)
					}
					return r.fail(ctx, c, key, "DeleteFailed", err.Error())
				}
			}
		}
		if keyID != "" {
			if err := target.Backend.DeleteDeployKey(ctx, target.Connection, target.Credential, target.Repository, keyID); err != nil {
				if wait, msg, ok := shared.RateLimitWait(err, time.Now()); ok {
					return r.waitForRateLimit(ctx, c, key, msg, wait)
				}
				return r.fail(ctx, c, key, "DeleteFailed", err.Error())
			}
		}
	case shared.IsGone(err):
		klog.FromContext(ctx).Info("releasing DeployKey without removing it from the git host", "deploykey", key.Name, "reason", err.Error())
		if err := setNotReady(ctx, c, key, shared.ReleaseWithoutCleanup, "the key was not removed from the git host: "+err.Error()); err != nil {
			return ctrl.Result{}, err
		}
	default:
		return r.fail(ctx, c, key, "DeleteFailed", err.Error())
	}
	// Explicitly delete the generated private-key Secret (the
	// ownerReference would GC it too, but be deterministic about it).
	if err := r.deleteSecret(ctx, c, key); err != nil {
		return r.fail(ctx, c, key, "SecretCleanupFailed", err.Error())
	}
	controllerutil.RemoveFinalizer(key, codev1alpha1.FinalizerDeployKey)
	return ctrl.Result{}, c.Update(ctx, key)
}

// publicKeyMaterial is the key the DeployKey registers: spec.publicKey, or
// the public half of its generated Secret. "" when there is none to find.
func (r *Reconciler) publicKeyMaterial(ctx context.Context, c client.Client, key *codev1alpha1.DeployKey) (string, error) {
	if pub := strings.TrimSpace(key.Spec.PublicKey); pub != "" {
		return pub, nil
	}
	var secret corev1.Secret
	err := c.Get(ctx, types.NamespacedName{Namespace: tenant.DefaultCredentialsNamespace(), Name: secretName(key)}, &secret)
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get key secret: %w", err)
	}
	if !ownedBy(&secret, key) {
		return "", nil
	}
	return strings.TrimSpace(string(secret.Data[secretDataKeyPublic])), nil
}

// ensurePublicKey returns the public key to register plus the Secret reference
// (nil for BYO keys). For generated keys it is idempotent: an intact Secret's
// public half is reused rather than minting a new keypair each reconcile.
//
// A generated Secret that is missing, damaged (no usable keypair) or left by
// an earlier DeployKey of the same name is replaced. The key registered from
// the lost material is removed from the host first, and the removal recorded,
// so a replaced keypair never leaves the old one installed.
func (r *Reconciler) ensurePublicKey(ctx context.Context, c client.Client, reader client.Reader, key *codev1alpha1.DeployKey, target shared.Target) (string, *codev1alpha1.LocalSecretReference, error) {
	if strings.TrimSpace(key.Spec.PublicKey) != "" {
		return strings.TrimSpace(key.Spec.PublicKey), nil, nil
	}

	ns := tenant.DefaultCredentialsNamespace()
	name := secretName(key)
	ref := &codev1alpha1.LocalSecretReference{Name: name, Namespace: ns, Key: secretDataKeyPrivate}

	var existing corev1.Secret
	err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &existing)
	switch {
	case err == nil && ownedBy(&existing, key) && intact(&existing):
		return strings.TrimSpace(string(existing.Data[secretDataKeyPublic])), ref, nil
	case err == nil:
		// Damaged, or another DeployKey's: it is replaced below.
	case apierrors.IsNotFound(err):
	default:
		return "", nil, fmt.Errorf("get existing key secret: %w", err)
	}

	if key.Status.KeyID != "" {
		// The registered key is about to be removed from the host because its
		// Secret looks lost or damaged. That rests on the cache: confirm it
		// with the API server before deleting a working key.
		var confirmed corev1.Secret
		switch cerr := reader.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &confirmed); {
		case cerr == nil && ownedBy(&confirmed, key) && intact(&confirmed):
			return strings.TrimSpace(string(confirmed.Data[secretDataKeyPublic])), ref, nil
		case cerr == nil:
			existing, err = confirmed, nil
		case apierrors.IsNotFound(cerr):
			err = cerr
		default:
			return "", nil, fmt.Errorf("confirm key secret: %w", cerr)
		}
		if err := target.Backend.DeleteDeployKey(ctx, target.Connection, target.Credential, target.Repository, key.Status.KeyID); err != nil {
			return "", nil, fmt.Errorf("removing the key registered from the lost keypair: %w", err)
		}
		key.Status.KeyID = ""
		if err := c.Status().Update(ctx, key); err != nil {
			return "", nil, err
		}
	}
	if err == nil {
		if derr := c.Delete(ctx, &existing, client.Preconditions{UID: &existing.UID}); derr != nil && !apierrors.IsNotFound(derr) {
			return "", nil, fmt.Errorf("delete damaged key secret: %w", derr)
		}
	}

	priv, pub, err := generateED25519(key.Name)
	if err != nil {
		return "", nil, err
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			// The add-on's secrets claim is label-scoped to what it wrote.
			Labels: map[string]string{codev1alpha1.OwnerLabel: codev1alpha1.Owner},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion:         codev1alpha1.SchemeGroupVersion.String(),
				Kind:               "DeployKey",
				Name:               key.Name,
				UID:                key.UID,
				Controller:         ptrBool(true),
				BlockOwnerDeletion: ptrBool(true),
			}},
		},
		Type: corev1.SecretTypeSSHAuth,
		Data: map[string][]byte{
			secretDataKeyPrivate: priv,
			secretDataKeyPublic:  pub,
		},
	}
	if err := c.Create(ctx, secret); err != nil {
		// AlreadyExists: the deletion above has not finished, or another pass
		// raced this one. The Secret watch brings the key back to look again.
		return "", nil, fmt.Errorf("create key secret: %w", err)
	}
	return strings.TrimSpace(string(pub)), ref, nil
}

// ownedBy reports whether secret is key's generated Secret, not one a
// previous DeployKey of the same name left behind.
func ownedBy(secret *corev1.Secret, key *codev1alpha1.DeployKey) bool {
	ref := metav1.GetControllerOf(secret)
	return ref != nil && ref.UID == key.UID
}

// intact reports whether secret holds both halves of a keypair.
func intact(secret *corev1.Secret) bool {
	return len(strings.TrimSpace(string(secret.Data[secretDataKeyPublic]))) > 0 && len(secret.Data[secretDataKeyPrivate]) > 0
}

func (r *Reconciler) deleteSecret(ctx context.Context, c client.Client, key *codev1alpha1.DeployKey) error {
	if strings.TrimSpace(key.Spec.PublicKey) != "" {
		return nil
	}
	ns, name := tenant.DefaultCredentialsNamespace(), secretName(key)
	if ref := key.Status.SecretRef; ref != nil {
		name = ref.Name
		if ref.Namespace != "" {
			ns = ref.Namespace
		}
	}
	var secret corev1.Secret
	if err := c.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, &secret); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	if !ownedBy(&secret, key) {
		return nil
	}
	if err := c.Delete(ctx, &secret, client.Preconditions{UID: &secret.UID}); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

func (r *Reconciler) fail(ctx context.Context, c client.Client, key *codev1alpha1.DeployKey, reason, msg string) (ctrl.Result, error) {
	if err := setNotReady(ctx, c, key, reason, msg); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, fmt.Errorf("%s: %s", reason, msg)
}

// waitForRateLimit records the host rate limit on Ready and schedules the
// retry for the reset instead of returning an error (see shared.RateLimitWait).
func (r *Reconciler) waitForRateLimit(ctx context.Context, c client.Client, key *codev1alpha1.DeployKey, msg string, wait time.Duration) (ctrl.Result, error) {
	if err := setNotReady(ctx, c, key, codev1alpha1.ReasonRateLimited, msg); err != nil {
		return ctrl.Result{}, err
	}
	klog.FromContext(ctx).V(3).Info("deploy key rate limited, requeuing", "deploykey", key.Name, "after", wait)
	return ctrl.Result{RequeueAfter: wait}, nil
}

func setNotReady(ctx context.Context, c client.Client, key *codev1alpha1.DeployKey, reason, msg string) error {
	key.Status.ObservedGeneration = key.Generation
	shared.SetCondition(&key.Status.Conditions, codev1alpha1.ConditionReady, metav1.ConditionFalse, reason, msg, key.Generation)
	return c.Status().Update(ctx, key)
}

// secretName is the deterministic name of the generated private-key Secret.
func secretName(key *codev1alpha1.DeployKey) string {
	return "deploykey-" + key.Name
}

func ptrBool(b bool) *bool { return &b }
