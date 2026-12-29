/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

// Package repositorycheckout reconciles RepositoryCheckout requests by reading
// a Repository's tree (text verbatim; binaries as base64 when requested)
// through the git backend into a provider-owned source bundle — the
// RepositoryCommit flow in reverse. The consumer (the checkout verb or MCP
// tool) reads the bundle; contents never land in the CR.
//
// A checkout is transient and this controller owns its end: it deletes a
// settled checkout checkoutRetention after status.completedAt, and its
// finalizer, added before the bundle is written, deletes the bundle.
package repositorycheckout

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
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
	"github.com/railgrid/railgrid/pkg/addons/code/utils/commitbundle"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/commitexec"
)

// Reconciler reads RepositoryCheckout requests from the git host into bundles.
type Reconciler struct {
	Manager  mcmanager.Manager
	Backends *backend.Registry
	Bundles  commitbundle.Store
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// checkoutRetention is how long a settled checkout, and its bundle, outlive
// status.completedAt. Its consumer reads the result as soon as it settles.
const checkoutRetention = 2 * time.Minute

func (r *Reconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Checkout bounds, passed explicitly so every backend behaves consistently
// (never backend defaults). They match the workspace and commit bundle limits:
// 500 files, 2 MiB per text file and 16 MiB total for a text-only checkout. A
// checkout annotated with AnnotationCheckoutBinaryEncoding=base64 also keeps
// binaries of up to 25 MiB each, 48 MiB total (decoded bytes) — the bundle
// store's own caps, so a checkout that respects them always fits in its bundle.
const (
	checkoutMaxFiles                = 500
	checkoutMaxFileBytes            = commitbundle.MaxFileBytes
	checkoutMaxTotalBytes           = 16 << 20
	checkoutMaxBinaryFileBytes      = commitbundle.MaxBinaryFileBytes
	checkoutMaxTotalBytesWithBinary = commitbundle.MaxTotalBytes
)

// checkoutInput derives the backend request from the checkout, opting into
// binary files only when the requester annotated it.
func checkoutInput(checkout *codev1alpha1.RepositoryCheckout) (backend.RepositoryCheckoutInput, error) {
	input := backend.RepositoryCheckoutInput{
		Ref:           checkout.Spec.Ref,
		MaxFiles:      checkoutMaxFiles,
		MaxFileBytes:  checkoutMaxFileBytes,
		MaxTotalBytes: checkoutMaxTotalBytes,
	}
	encoding, set := checkout.Annotations[codev1alpha1.AnnotationCheckoutBinaryEncoding]
	switch {
	case !set:
	case encoding == backend.EncodingBase64:
		input.IncludeBinary = true
		input.MaxBinaryFileBytes = checkoutMaxBinaryFileBytes
		input.MaxTotalBytes = checkoutMaxTotalBytesWithBinary
	default:
		return backend.RepositoryCheckoutInput{}, fmt.Errorf("unsupported %s %q: only %q is supported", codev1alpha1.AnnotationCheckoutBinaryEncoding, encoding, backend.EncodingBase64)
	}
	if rawPaths, hasPaths := checkout.Annotations[codev1alpha1.AnnotationCheckoutPaths]; hasPaths {
		var paths []string
		if err := json.Unmarshal([]byte(rawPaths), &paths); err != nil {
			return backend.RepositoryCheckoutInput{}, fmt.Errorf("invalid %s: %w", codev1alpha1.AnnotationCheckoutPaths, err)
		}
		normalized, err := commitexec.ValidateCheckoutPaths(paths)
		if err != nil {
			return backend.RepositoryCheckoutInput{}, fmt.Errorf("invalid %s: %w", codev1alpha1.AnnotationCheckoutPaths, err)
		}
		input.Paths = normalized
	}
	return input, nil
}

// SetupWithManager wires the reconciler into the multicluster manager.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	return mcbuilder.ControllerManagedBy(mgr).
		Named("code-repositorycheckouts").
		For(&codev1alpha1.RepositoryCheckout{}).
		Complete(r)
}

// Reconcile performs the checkout once and records the terminal result.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	logger := klog.FromContext(ctx).WithValues("repositorycheckout", req.Name, "cluster", req.ClusterName)

	c, err := shared.ClusterClient(ctx, r.Manager, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}

	var checkout codev1alpha1.RepositoryCheckout
	if err := c.Get(ctx, req.NamespacedName, &checkout); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	if !checkout.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.finalize(ctx, c, &checkout, string(req.ClusterName))
	}
	if isTerminal(checkout.Status.Phase) {
		return r.expire(ctx, c, &checkout)
	}
	// The finalizer is persisted before a bundle can exist.
	if controllerutil.AddFinalizer(&checkout, codev1alpha1.FinalizerRepositoryCheckout) {
		if err := c.Update(ctx, &checkout); err != nil {
			return ctrl.Result{}, err
		}
	}
	fail := func(message string) error { return r.fail(ctx, c, &checkout, message) }
	if r.Bundles == nil {
		return ctrl.Result{}, fail("bundle store is unavailable")
	}
	if r.Backends == nil {
		return ctrl.Result{}, fail("git backends are unavailable")
	}

	now := metav1.Now()
	if checkout.Status.StartedAt == nil {
		checkout.Status.StartedAt = &now
	}
	checkout.Status.Phase = codev1alpha1.RepositoryCheckoutPhaseRunning
	checkout.Status.ObservedGeneration = checkout.Generation
	shared.SetCondition(&checkout.Status.Conditions, codev1alpha1.ConditionReady, metav1.ConditionFalse, codev1alpha1.ReasonReconciling, "Checkout is running.", checkout.Generation)
	if err := updateStatusIfChanged(ctx, c, &checkout); err != nil {
		return ctrl.Result{}, err
	}

	repo, err := shared.ResolveRepository(ctx, c, checkout.Spec.RepositoryRef)
	if err != nil {
		return ctrl.Result{}, fail(err.Error())
	}
	conn, err := shared.ResolveConnection(ctx, c, repo.Spec.ConnectionRef)
	if err != nil {
		return ctrl.Result{}, fail(err.Error())
	}
	gitBackend, ok := r.Backends.Get(string(conn.Spec.Provider))
	if !ok {
		return ctrl.Result{}, fail(fmt.Sprintf("git provider %q is not registered", conn.Spec.Provider))
	}
	reader, ok := gitBackend.(backend.RepositoryReader)
	if !ok {
		return ctrl.Result{}, fail(fmt.Sprintf("git provider %q does not support reading files", conn.Spec.Provider))
	}
	cred, err := shared.ResolveCredential(ctx, c, conn)
	if err != nil {
		return ctrl.Result{}, fail(err.Error())
	}

	input, err := checkoutInput(&checkout)
	if err != nil {
		return ctrl.Result{}, fail(err.Error())
	}
	res, err := reader.CheckoutFiles(ctx, conn, cred, repo, input)
	if err != nil {
		return ctrl.Result{}, fail(err.Error())
	}

	// Bundle scope = this CR's cluster, same convention the commit flow reads
	// bundles under; the checkout MCP tool reads it there and deletes it.
	bundleScope := string(req.ClusterName)
	files := make([]commitbundle.File, 0, len(res.Files))
	for _, f := range res.Files {
		files = append(files, commitbundle.File{Path: f.Path, Content: f.Content, Encoding: f.Encoding})
	}
	// The bundle's name is derived from this checkout's UID, so the
	// finalizer can name it even if this pass dies before the status write;
	// and it is this checkout's alone, not shared with an identical tree
	// another checkout read.
	bundle, err := r.Bundles.PutNamed(ctx, bundleScope, bundleName(&checkout), files)
	if err != nil {
		return ctrl.Result{}, fail(fmt.Sprintf("store checkout bundle: %v", err))
	}

	completed := metav1.Now()
	next := checkout.DeepCopy()
	next.Status.Phase = codev1alpha1.RepositoryCheckoutPhaseSucceeded
	next.Status.ObservedGeneration = checkout.Generation
	next.Status.CompletedAt = &completed
	next.Status.Ref = res.Ref
	next.Status.CommitSHA = res.CommitSHA
	next.Status.BundleRef = &codev1alpha1.RepositoryCommitBundleReference{
		Name:   bundle.Name,
		Digest: bundle.Digest,
	}
	next.Status.Source = &codev1alpha1.RepositoryCommitSourceStatus{
		Digest:    bundle.Digest,
		Size:      bundle.Size,
		FileCount: len(bundle.Files),
	}
	next.Status.Skipped = res.Skipped
	shared.SetCondition(&next.Status.Conditions, codev1alpha1.ConditionReady, metav1.ConditionTrue, codev1alpha1.ReasonReady, "Checkout succeeded.", checkout.Generation)
	if err := updateStatusIfChanged(ctx, c, next); err != nil {
		// The consumer will never see the bundle reference; reclaim it.
		_ = r.Bundles.Delete(ctx, bundleScope, bundle.Name, bundle.Digest)
		return ctrl.Result{}, fmt.Errorf("update repositorycheckout %q status: %w", checkout.Name, err)
	}
	logger.V(3).Info("repository checkout succeeded", "repository", checkout.Spec.RepositoryRef, "commitSHA", res.CommitSHA, "files", len(bundle.Files))
	return ctrl.Result{RequeueAfter: checkoutRetention}, nil
}

// expire deletes a settled checkout once its retention has passed, and
// otherwise comes back when it will have.
func (r *Reconciler) expire(ctx context.Context, c client.Client, checkout *codev1alpha1.RepositoryCheckout) (ctrl.Result, error) {
	completed := checkout.CreationTimestamp.Time
	if checkout.Status.CompletedAt != nil {
		completed = checkout.Status.CompletedAt.Time
	}
	if left := completed.Add(checkoutRetention).Sub(r.now()); left > 0 {
		return ctrl.Result{RequeueAfter: left}, nil
	}
	if err := c.Delete(ctx, checkout, client.Preconditions{UID: &checkout.UID}); err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, fmt.Errorf("delete settled repositorycheckout %q: %w", checkout.Name, err)
	}
	return ctrl.Result{}, nil
}

// finalize deletes the checkout's bundle, then releases the finalizer.
func (r *Reconciler) finalize(ctx context.Context, c client.Client, checkout *codev1alpha1.RepositoryCheckout, scope string) error {
	if !controllerutil.ContainsFinalizer(checkout, codev1alpha1.FinalizerRepositoryCheckout) {
		return nil
	}
	if r.Bundles == nil {
		return fmt.Errorf("bundle store is unavailable to delete the bundle of repositorycheckout %q", checkout.Name)
	}
	// By the derived name, whether or not the status recorded it.
	if err := r.Bundles.Delete(ctx, scope, bundleName(checkout), ""); err != nil {
		return fmt.Errorf("delete the bundle of repositorycheckout %q: %w", checkout.Name, err)
	}
	controllerutil.RemoveFinalizer(checkout, codev1alpha1.FinalizerRepositoryCheckout)
	return c.Update(ctx, checkout)
}

func (r *Reconciler) fail(ctx context.Context, c client.Client, checkout *codev1alpha1.RepositoryCheckout, message string) error {
	next := checkout.DeepCopy()
	now := metav1.Now()
	if next.Status.StartedAt == nil {
		next.Status.StartedAt = &now
	}
	next.Status.CompletedAt = &now
	next.Status.ObservedGeneration = checkout.Generation
	next.Status.Phase = codev1alpha1.RepositoryCheckoutPhaseFailed
	shared.SetCondition(&next.Status.Conditions, codev1alpha1.ConditionReady, metav1.ConditionFalse, codev1alpha1.ReasonError, message, checkout.Generation)
	if err := updateStatusIfChanged(ctx, c, next); err != nil {
		return fmt.Errorf("update repositorycheckout %q failure status: %w", checkout.Name, err)
	}
	return nil
}

func updateStatusIfChanged(ctx context.Context, c client.Client, checkout *codev1alpha1.RepositoryCheckout) error {
	current := &codev1alpha1.RepositoryCheckout{}
	if err := c.Get(ctx, client.ObjectKey{Name: checkout.Name}, current); err != nil {
		return err
	}
	if reflect.DeepEqual(current.Status, checkout.Status) {
		return nil
	}
	current.Status = checkout.Status
	if err := c.Status().Update(ctx, current); err != nil {
		return fmt.Errorf("update repositorycheckout %q status: %w", checkout.Name, err)
	}
	return nil
}

// bundleName is the name of the checkout's bundle, derived from its UID.
func bundleName(checkout *codev1alpha1.RepositoryCheckout) string {
	sum := sha256.Sum256([]byte(checkout.UID))
	return "checkout-" + hex.EncodeToString(sum[:16])
}

func isTerminal(phase codev1alpha1.RepositoryCheckoutPhase) bool {
	return phase == codev1alpha1.RepositoryCheckoutPhaseSucceeded || phase == codev1alpha1.RepositoryCheckoutPhaseFailed
}
