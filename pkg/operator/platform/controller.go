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

package platform

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

const (
	// ReasonBlocked is the reason of the condition of a sub-reconciler
	// that did not run because an earlier one is not ready.
	ReasonBlocked = "Blocked"

	// ReasonReconcileError is the reason of the condition of a
	// sub-reconciler that returned an error.
	ReasonReconcileError = "ReconcileError"

	// ReasonContractViolation is the reason of the condition of a
	// sub-reconciler that reported Ready without the status the ones after
	// it read. It is a bug in that sub-reconciler.
	ReasonContractViolation = "ContractViolation"

	// ReasonNoVersion is the reason Ready is False when the Platform has no
	// spec.version and the operator no --default-version to fall back on.
	ReasonNoVersion = "NoVersion"
)

// step is one sub-reconciler with the condition it owns.
type step struct {
	condition string
	sub       SubReconciler
	// advisory says the condition is reported but is no part of Ready:
	// nothing that waits for the Platform needs what the step installs.
	advisory bool
	// complete says what a Ready sub-reconciler left out of the status the
	// later ones read; empty when nothing.
	complete func(*operatorv1alpha1.PlatformStatus) string
}

// Reconciler is the Platform controller.
type Reconciler struct {
	client client.Client
	steps  []step
}

// NewReconciler returns the Platform controller over the given
// sub-reconcilers.
func NewReconciler(c client.Client, subs SubReconcilers) *Reconciler {
	return &Reconciler{client: c, steps: []step{
		{condition: operatorv1alpha1.PlatformConditionIdentityReady, sub: subs.Identity, complete: identityComplete},
		{condition: operatorv1alpha1.PlatformConditionKCPReady, sub: subs.KCP, complete: kcpComplete},
		{condition: operatorv1alpha1.PlatformConditionDatabaseReady, sub: subs.Database, complete: databaseComplete},
		{condition: operatorv1alpha1.PlatformConditionHubReady, sub: subs.Hub, complete: hubComplete},
		// Metering fails open: kcp calls its webhook with failurePolicy
		// Ignore and the hub works without it. A metering that is not
		// ready must not hold back the add-ons and services that wait
		// for Ready, nor status.version.
		{condition: operatorv1alpha1.PlatformConditionMeteringReady, sub: subs.Metering, complete: meteringComplete, advisory: true},
	}}
}

// SetupWithManager registers the Platform controller with mgr.
func SetupWithManager(mgr ctrl.Manager, subs SubReconcilers) error {
	r := NewReconciler(mgr.GetClient(), subs)

	b := ctrl.NewControllerManagedBy(mgr).
		Named("platform").
		For(&operatorv1alpha1.Platform{}).
		Owns(&appsv1.Deployment{}).
		Owns(&appsv1.StatefulSet{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.ConfigMap{}).
		Owns(&batchv1.Job{}).
		// Secrets are matched by namespace, not by owner: spec refers to
		// Secrets the administrator wrote (a kubeconfig, a database URL, a
		// CA), and a change to one of those has to reconcile as well.
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.platformsInNamespace)).
		// A RuntimeCluster's Gateways decide the add-on domains, which the
		// add-on endpoint CA is constrained to: a change has to re-issue it
		// before the add-ons issue certificates for the new domain.
		Watches(&operatorv1alpha1.RuntimeCluster{}, handler.EnqueueRequestsFromMapFunc(r.platformsInNamespace)).
		// A Platform being deleted waits for the objects that run for it:
		// one of them going reconciles it.
		Watches(&operatorv1alpha1.PlatformAddon{}, handler.EnqueueRequestsFromMapFunc(r.platformBeingDeleted)).
		Watches(&operatorv1alpha1.PlatformService{}, handler.EnqueueRequestsFromMapFunc(r.platformBeingDeleted))

	for _, s := range r.steps {
		if err := s.sub.Setup(mgr, b); err != nil {
			return fmt.Errorf("setting up the %s sub-reconciler: %w", s.condition, err)
		}
	}
	return b.Complete(r)
}

// platformsInNamespace maps an object to every Platform in its namespace.
func (r *Reconciler) platformsInNamespace(ctx context.Context, obj client.Object) []reconcile.Request {
	var platforms operatorv1alpha1.PlatformList
	if err := r.client.List(ctx, &platforms, client.InNamespace(obj.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "Listing Platforms failed", "namespace", obj.GetNamespace())
		return nil
	}
	requests := make([]reconcile.Request, 0, len(platforms.Items))
	for i := range platforms.Items {
		requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{
			Namespace: platforms.Items[i].Namespace, Name: platforms.Items[i].Name,
		}})
	}
	return requests
}

// platformBeingDeleted maps a PlatformAddon or a PlatformService to its
// Platform while that Platform is being deleted, and to nothing otherwise:
// their every status write is no reason to run the sub-reconcilers.
func (r *Reconciler) platformBeingDeleted(ctx context.Context, obj client.Object) []reconcile.Request {
	var ref string
	switch dependent := obj.(type) {
	case *operatorv1alpha1.PlatformAddon:
		ref = dependent.Spec.PlatformRef.Name
	case *operatorv1alpha1.PlatformService:
		ref = dependent.Spec.PlatformRef.Name
	default:
		return nil
	}
	var platform operatorv1alpha1.Platform
	if err := r.client.Get(ctx, client.ObjectKey{Namespace: obj.GetNamespace(), Name: ref}, &platform); err != nil {
		return nil
	}
	if platform.DeletionTimestamp.IsZero() {
		return nil
	}
	return []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(&platform)}}
}

// Reconcile runs the sub-reconcilers over one Platform and writes its status
// once.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var platform operatorv1alpha1.Platform
	if err := r.client.Get(ctx, req.NamespacedName, &platform); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	// Everything the operator created is owned by the Platform and goes
	// with it, once nothing runs for it any more.
	if !platform.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, &platform)
	}
	if controllerutil.AddFinalizer(&platform, operatorv1alpha1.Finalizer) {
		if err := r.client.Update(ctx, &platform); err != nil {
			return ctrl.Result{}, err
		}
	}

	original := platform.DeepCopy()
	requeueAfter, runErr := r.run(ctx, &platform)

	var patchErr error
	if !equality.Semantic.DeepEqual(original.Status, platform.Status) {
		// Only status is sent: a sub-reconciler that changed spec or
		// metadata in memory, against the contract, changes nothing.
		status := platform.Status
		platform = *original.DeepCopy()
		platform.Status = status
		patchErr = r.client.Status().Patch(ctx, &platform, client.MergeFrom(original))
	}
	if err := errors.Join(runErr, patchErr); err != nil {
		return ctrl.Result{}, err
	}
	// What the sub-reconcilers apply and do not watch (package operator's
	// UncachedKinds, the cert-manager Issuer, and a Gateway API or
	// kcp-operator kind installed after the operator started) is brought
	// back by a pass at least this often.
	if requeueAfter == 0 || requeueAfter > resyncInterval {
		requeueAfter = resyncInterval
	}
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

// resyncInterval is the longest a Platform goes without a pass: see
// Reconcile.
const resyncInterval = 10 * time.Minute

// ReasonDependentsExist is the reason of Ready on a Platform whose deletion
// waits for the PlatformAddons and PlatformServices that run for it.
const ReasonDependentsExist = "DependentsExist"

// finalize holds a Platform being deleted until no PlatformAddon or
// PlatformService runs for it any more, and then releases it to the garbage
// collector. Its kcp, hub and database keep running meanwhile, so that their
// finalizers can undo what they did there; deleting the Platform first would
// take kcp away from under them. A RuntimeCluster names no Platform and does
// not hold one.
func (r *Reconciler) finalize(ctx context.Context, platform *operatorv1alpha1.Platform) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(platform, operatorv1alpha1.Finalizer) {
		return ctrl.Result{}, nil
	}
	var dependents []string
	var addons operatorv1alpha1.PlatformAddonList
	if err := r.client.List(ctx, &addons, client.InNamespace(platform.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	for i := range addons.Items {
		if addons.Items[i].Spec.PlatformRef.Name == platform.Name {
			dependents = append(dependents, "PlatformAddon "+addons.Items[i].Name)
		}
	}
	var services operatorv1alpha1.PlatformServiceList
	if err := r.client.List(ctx, &services, client.InNamespace(platform.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	for i := range services.Items {
		if services.Items[i].Spec.PlatformRef.Name == platform.Name {
			dependents = append(dependents, "PlatformService "+services.Items[i].Name)
		}
	}

	if len(dependents) > 0 {
		original := platform.DeepCopy()
		resources.SetCondition(&platform.Status.Conditions, platform.Generation, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, ReasonDependentsExist,
			fmt.Sprintf("The Platform is being deleted and waits for what runs for it to be deleted first: %s", strings.Join(dependents, ", ")))
		if !equality.Semantic.DeepEqual(original.Status, platform.Status) {
			if err := r.client.Status().Patch(ctx, platform, client.MergeFrom(original)); err != nil {
				return ctrl.Result{}, client.IgnoreNotFound(err)
			}
		}
		// Each of them going is watched.
		return ctrl.Result{}, nil
	}
	controllerutil.RemoveFinalizer(platform, operatorv1alpha1.Finalizer)
	return ctrl.Result{}, client.IgnoreNotFound(r.client.Update(ctx, platform))
}

// run calls the sub-reconcilers in order until one is not ready, and sets
// every condition, observedGeneration and version on platform.Status. It
// returns the shortest requeue asked for and the error of the sub-reconciler
// that failed, if one did.
func (r *Reconciler) run(ctx context.Context, platform *operatorv1alpha1.Platform) (time.Duration, error) {
	var (
		generation   = platform.Generation
		conditions   = &platform.Status.Conditions
		requeueAfter time.Duration
		runErr       error
		blockedBy    string
		all          = make([]string, 0, len(r.steps))
	)

	// Every image is tagged with the release: without one there is nothing
	// to run, and the operator is not restarted with one by waiting.
	if resources.Version(platform) == "" {
		platform.Status.ObservedGeneration = generation
		resources.SetCondition(conditions, generation, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, ReasonNoVersion,
			"spec.version is empty and the operator was started without --default-version: set spec.version, or install the operator from its chart, which sets the flag to its release.")
		return 0, nil
	}

	for _, s := range r.steps {
		if !s.advisory {
			all = append(all, s.condition)
		}

		if blockedBy != "" {
			resources.SetCondition(conditions, generation, s.condition, metav1.ConditionUnknown, ReasonBlocked,
				fmt.Sprintf("Waiting for %s", blockedBy))
			continue
		}

		result, err := s.sub.Reconcile(ctx, platform)
		if err == nil && result.Ready {
			if missing := s.complete(&platform.Status); missing != "" {
				err = fmt.Errorf("the sub-reconciler of %s reported Ready without setting %s", s.condition, missing)
				result = NotReady(ReasonContractViolation, "")
			}
		}
		if result.RequeueAfter > 0 && (requeueAfter == 0 || result.RequeueAfter < requeueAfter) {
			requeueAfter = result.RequeueAfter
		}

		switch {
		case err != nil:
			reason := result.Reason
			if reason == "" || result.Ready {
				reason = ReasonReconcileError
			}
			resources.SetCondition(conditions, generation, s.condition, metav1.ConditionFalse, reason, err.Error())
			runErr = fmt.Errorf("%s: %w", s.condition, err)
			blockedBy = s.condition
		case !result.Ready:
			resources.SetCondition(conditions, generation, s.condition, metav1.ConditionFalse, result.Reason, result.Message)
			blockedBy = s.condition
		default:
			resources.SetCondition(conditions, generation, s.condition, metav1.ConditionTrue, result.Reason, result.Message)
		}
	}

	platform.Status.ObservedGeneration = generation
	if resources.SetReady(conditions, generation, all...) {
		platform.Status.Version = resources.Version(platform)
	}
	return requeueAfter, runErr
}

func identityComplete(status *operatorv1alpha1.PlatformStatus) string {
	switch {
	case status.Identity == nil:
		return "status.identity"
	case status.Identity.IssuerURL == "":
		return "status.identity.issuerURL"
	case status.Identity.ClientID == "":
		return "status.identity.clientID"
	}
	return ""
}

func kcpComplete(status *operatorv1alpha1.PlatformStatus) string {
	switch {
	case status.KCP == nil:
		return "status.kcp"
	case status.KCP.InternalURL == "":
		return "status.kcp.internalURL"
	case status.KCP.ExternalURL == "":
		return "status.kcp.externalURL"
	case status.KCP.AdminKubeconfigSecretRef == nil:
		return "status.kcp.adminKubeconfigSecretRef"
	}
	return ""
}

func databaseComplete(status *operatorv1alpha1.PlatformStatus) string {
	if status.Database == nil || status.Database.AdminSecretRef == nil {
		return "status.database.adminSecretRef"
	}
	return ""
}

func hubComplete(status *operatorv1alpha1.PlatformStatus) string {
	if status.Services == nil || status.Services.Hub == nil {
		return "status.services.hub"
	}
	return ""
}

// meteringComplete has nothing to check: no sub-reconciler runs after
// metering's, and status.metering is unset for a Platform without it.
func meteringComplete(*operatorv1alpha1.PlatformStatus) string {
	return ""
}
