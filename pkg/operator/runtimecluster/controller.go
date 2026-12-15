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

// Package runtimecluster is the RuntimeCluster controller. A RuntimeCluster
// is a Kubernetes cluster, often not the one the operator runs on, where the
// infrastructure add-on runs tenant Instances through kro. Each pass the
// controller
//
//   - builds a client from the cluster's kubeconfig and asks the cluster for
//     its version (Reachable). The kubeconfig is the administrator's Secret
//     in spec.kubeconfigSecretRef, for another cluster; or, with
//     spec.local, one the controller writes for the hosting cluster: it
//     keeps a token Secret of the ServiceAccount spec.local names and a
//     kubeconfig for the in-cluster address of the API server made of it.
//     Either way status.kubeconfigSecretRef names it, for the add-ons;
//   - with spec.kro.managed, applies the kro release this operator is pinned
//     to (KroVersion) and waits for its controller and its
//     ResourceGraphDefinition CRD; without it, only looks for a kro that is
//     already there (KroReady, status.kroVersion);
//   - when spec.gateway or spec.addonGateway is set, checks that the
//     Gateways they name exist (GatewayReady). The Gateways are the
//     administrator's: nothing of the Gateway API is installed here.
//
// The cluster is, in general, outside the hosting cluster and cannot be
// watched from the manager's cache, so the controller polls it with RequeueAfter: every
// recheckInterval while all is well, sooner while kro rolls out, and with a
// growing delay while something fails. That delay is derived from how long
// the failing condition has been failing, so nothing about a cluster is kept
// in memory between passes, the client included.
//
// Deleting a RuntimeCluster changes nothing on the cluster. In particular
// kro is NOT uninstalled, managed or not, and neither is it when
// spec.kro.managed is turned off: the workloads the add-on deployed there are
// kro's instances, and removing kro's CRDs would delete them. What the
// deletion does protect is the add-ons: a RuntimeCluster carries the
// operator's finalizer, and one that a PlatformAddon still names in
// spec.runtimeClusterRef is held until that add-on is deleted or names
// another, so that a running add-on never loses the cluster it deploys to.
package runtimecluster

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// The reasons of the conditions this controller writes.
const (
	ReasonKubeconfigSecretNotFound = "KubeconfigSecretNotFound"
	ReasonKubeconfigInvalid        = "KubeconfigInvalid"
	ReasonUnreachable              = "Unreachable"
	ReasonReachable                = "Reachable"

	// ReasonClusterUnreachable is the reason of every condition that could
	// not be checked because the cluster did not answer.
	ReasonClusterUnreachable = "ClusterUnreachable"

	ReasonKroUnsupportedVersion = "UnsupportedVersion"
	ReasonKroInstallFailed      = "InstallFailed"
	ReasonKroInstalling         = "Installing"
	ReasonKroNotInstalled       = "NotInstalled"
	ReasonKroNotAvailable       = "NotAvailable"
	ReasonKroCheckFailed        = "CheckFailed"
	ReasonKroAvailable          = "Available"

	ReasonGatewayNotFound        = "GatewayNotFound"
	ReasonGatewayAPINotInstalled = "GatewayAPINotInstalled"
	ReasonGatewayCheckFailed     = "CheckFailed"
	ReasonGatewayFound           = "Found"
)

const (
	// recheckInterval is how often a cluster that is as it should be is
	// looked at again.
	recheckInterval = 5 * time.Minute

	// retryMin and retryMax bound the delay before a failing check is
	// tried again; rolloutRetryMax bounds it while kro is only rolling
	// out, which is waiting rather than failing.
	retryMin        = 15 * time.Second
	retryMax        = recheckInterval
	rolloutRetryMax = 30 * time.Second

	// passTimeout bounds one pass over a cluster, whatever each request
	// to it is bounded by.
	passTimeout = 2 * time.Minute
)

// Reconciler is the RuntimeCluster controller.
type Reconciler struct {
	client  client.Client
	scheme  *runtime.Scheme
	connect Connector
}

// NewReconciler returns the RuntimeCluster controller. connect makes the
// client of a runtime cluster; the operator passes Connect.
func NewReconciler(c client.Client, scheme *runtime.Scheme, connect Connector) *Reconciler {
	return &Reconciler{client: c, scheme: scheme, connect: connect}
}

// SetupWithManager registers the RuntimeCluster controller with mgr.
func SetupWithManager(mgr ctrl.Manager) error {
	r := NewReconciler(mgr.GetClient(), mgr.GetScheme(), Connect)
	return ctrl.NewControllerManagedBy(mgr).
		Named("runtimecluster").
		// A pass talks to another cluster, so the controller's own status
		// write must not start the next one.
		For(&operatorv1alpha1.RuntimeCluster{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		// A change to a Secret reconciles the RuntimeClusters that read it:
		// the administrator's kubeconfig Secret, or with spec.local the
		// token Secret the cluster fills and the kubeconfig made of it.
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.clustersUsingSecret)).
		// A RuntimeCluster being deleted waits for the add-ons that name it.
		Watches(&operatorv1alpha1.PlatformAddon{}, handler.EnqueueRequestsFromMapFunc(r.clusterBeingDeleted)).
		Complete(r)
}

// clusterBeingDeleted maps a PlatformAddon to the RuntimeCluster it names
// while that cluster is being deleted, and to nothing otherwise.
func (r *Reconciler) clusterBeingDeleted(ctx context.Context, obj client.Object) []reconcile.Request {
	addon, ok := obj.(*operatorv1alpha1.PlatformAddon)
	if !ok || addon.Spec.RuntimeClusterRef == nil {
		return nil
	}
	var cluster operatorv1alpha1.RuntimeCluster
	if err := r.client.Get(ctx, client.ObjectKey{Namespace: addon.Namespace, Name: addon.Spec.RuntimeClusterRef.Name}, &cluster); err != nil {
		return nil
	}
	if cluster.DeletionTimestamp.IsZero() {
		return nil
	}
	return []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(&cluster)}}
}

// ReasonInUse is the reason of Ready on a RuntimeCluster whose deletion
// waits for the add-ons that deploy to it.
const ReasonInUse = "InUse"

// finalize holds a RuntimeCluster being deleted while a PlatformAddon names
// it, and releases it once none does. Nothing on the cluster is removed but
// the access the operator provisioned for a local one.
func (r *Reconciler) finalize(ctx context.Context, cluster *operatorv1alpha1.RuntimeCluster) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(cluster, operatorv1alpha1.Finalizer) {
		return ctrl.Result{}, nil
	}
	var addons operatorv1alpha1.PlatformAddonList
	if err := r.client.List(ctx, &addons, client.InNamespace(cluster.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	var users []string
	for i := range addons.Items {
		if ref := addons.Items[i].Spec.RuntimeClusterRef; ref != nil && ref.Name == cluster.Name {
			users = append(users, addons.Items[i].Name)
		}
	}
	if len(users) > 0 {
		original := cluster.DeepCopy()
		resources.SetCondition(&cluster.Status.Conditions, cluster.Generation, operatorv1alpha1.ConditionReady, metav1.ConditionFalse, ReasonInUse,
			fmt.Sprintf("The RuntimeCluster is being deleted and PlatformAddon %s still deploys to it: delete the add-on, or point its spec.runtimeClusterRef elsewhere, first",
				strings.Join(users, ", ")))
		if !equality.Semantic.DeepEqual(original.Status, cluster.Status) {
			if err := r.client.Status().Patch(ctx, cluster, client.MergeFrom(original)); err != nil {
				return ctrl.Result{}, client.IgnoreNotFound(err)
			}
		}
		return ctrl.Result{}, nil
	}
	// The account the operator provisioned may no longer act on the
	// cluster; the account and the Secrets go with the RuntimeCluster.
	if provisioned(cluster) {
		if err := r.unprovision(ctx, cluster); err != nil {
			return ctrl.Result{}, err
		}
	}
	controllerutil.RemoveFinalizer(cluster, operatorv1alpha1.Finalizer)
	return ctrl.Result{}, client.IgnoreNotFound(r.client.Update(ctx, cluster))
}

// clustersUsingSecret maps a Secret to the RuntimeClusters that read it.
func (r *Reconciler) clustersUsingSecret(ctx context.Context, obj client.Object) []reconcile.Request {
	var clusters operatorv1alpha1.RuntimeClusterList
	if err := r.client.List(ctx, &clusters, client.InNamespace(obj.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "Listing RuntimeClusters failed", "namespace", obj.GetNamespace())
		return nil
	}
	var requests []reconcile.Request
	for i := range clusters.Items {
		if !slices.Contains(secretNames(&clusters.Items[i]), obj.GetName()) {
			continue
		}
		requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{
			Namespace: clusters.Items[i].Namespace, Name: clusters.Items[i].Name,
		}})
	}
	return requests
}

// Reconcile checks one cluster and writes its status once.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var cluster operatorv1alpha1.RuntimeCluster
	if err := r.client.Get(ctx, req.NamespacedName, &cluster); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	// Deleting a RuntimeCluster leaves the cluster as it is, kro included:
	// workloads the add-ons deployed there depend on it.
	if !cluster.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, &cluster)
	}
	if controllerutil.AddFinalizer(&cluster, operatorv1alpha1.Finalizer) {
		if err := r.client.Update(ctx, &cluster); err != nil {
			return ctrl.Result{}, err
		}
	}

	original := cluster.DeepCopy()
	result, reconcileErr := r.reconcile(ctx, &cluster)

	cluster.Status.ObservedGeneration = cluster.Generation
	resources.SetReady(&cluster.Status.Conditions, cluster.Generation, readyConditions(&cluster)...)
	if !equality.Semantic.DeepEqual(original.Status, cluster.Status) {
		if err := r.client.Status().Patch(ctx, &cluster, client.MergeFrom(original)); err != nil {
			return ctrl.Result{}, err
		}
	}
	return result, reconcileErr
}

// readyConditions are the conditions Ready aggregates for cluster.
func readyConditions(cluster *operatorv1alpha1.RuntimeCluster) []string {
	conditions := []string{
		operatorv1alpha1.RuntimeClusterConditionReachable,
		operatorv1alpha1.RuntimeClusterConditionKroReady,
	}
	if hasGateway(cluster) {
		conditions = append(conditions, operatorv1alpha1.RuntimeClusterConditionGatewayReady)
	}
	return conditions
}

// reconcile does the work: it sets the conditions of readyConditions, and
// kroVersion, on cluster.Status in memory, and says when to look again.
func (r *Reconciler) reconcile(ctx context.Context, cluster *operatorv1alpha1.RuntimeCluster) (ctrl.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()

	status := &cluster.Status
	set := func(conditionType string, conditionStatus metav1.ConditionStatus, reason, message string) {
		resources.SetCondition(&status.Conditions, cluster.Generation, conditionType, conditionStatus, reason, message)
	}
	if !hasGateway(cluster) {
		meta.RemoveStatusCondition(&status.Conditions, operatorv1alpha1.RuntimeClusterConditionGatewayReady)
	}
	// unreachable is the answer when the cluster cannot be asked: what was
	// last seen of kro stays in status.kroVersion, and the conditions say
	// that it is no longer known.
	unreachable := func(reason, message string) {
		set(operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionFalse, reason, message)
		for _, conditionType := range readyConditions(cluster)[1:] {
			set(conditionType, metav1.ConditionUnknown, ReasonClusterUnreachable, "The cluster cannot be reached; see the Reachable condition")
		}
	}

	kubeconfig, ref, problem, err := r.kubeconfig(ctx, cluster)
	if err != nil {
		return ctrl.Result{}, err
	}
	if problem != nil {
		status.KubeconfigSecretRef = nil
		unreachable(problem.reason, problem.message)
		if problem.poll {
			return ctrl.Result{RequeueAfter: retryAfter(status.Conditions, operatorv1alpha1.RuntimeClusterConditionReachable, retryMax)}, nil
		}
		return ctrl.Result{}, nil
	}
	config, err := restConfigFromKubeconfig(kubeconfig)
	if err != nil {
		status.KubeconfigSecretRef = nil
		unreachable(ReasonKubeconfigInvalid, fmt.Sprintf("Key %q of Secret %s cannot be used: %v", ref.Key, ref.Name, err))
		return ctrl.Result{}, nil
	}
	status.KubeconfigSecretRef = &ref

	remote, err := r.connect(config)
	if err == nil {
		var version string
		if version, err = remote.Version(ctx); err == nil {
			set(operatorv1alpha1.RuntimeClusterConditionReachable, metav1.ConditionTrue, ReasonReachable,
				fmt.Sprintf("The cluster answers at %s: Kubernetes %s", config.Host, version))
		}
	}
	if err != nil {
		unreachable(ReasonUnreachable, fmt.Sprintf("The cluster at %s does not answer: %v", config.Host, err))
		return ctrl.Result{RequeueAfter: retryAfter(status.Conditions, operatorv1alpha1.RuntimeClusterConditionReachable, retryMax)}, nil
	}

	after := r.reconcileKro(ctx, cluster, remote.Client())
	if hasGateway(cluster) {
		after = sooner(after, r.reconcileGateway(ctx, cluster, remote.Client()))
	}
	return ctrl.Result{RequeueAfter: after}, nil
}

// reconcileKro sets KroReady and status.kroVersion, installing kro first
// when the operator manages it. It returns when to look again, zero for
// never: a spec the operator cannot act on changes only with the spec.
func (r *Reconciler) reconcileKro(ctx context.Context, cluster *operatorv1alpha1.RuntimeCluster, remote client.Client) time.Duration {
	status := &cluster.Status
	const conditionType = operatorv1alpha1.RuntimeClusterConditionKroReady
	set := func(conditionStatus metav1.ConditionStatus, reason, message string) {
		resources.SetCondition(&status.Conditions, cluster.Generation, conditionType, conditionStatus, reason, message)
	}
	retry := func(limit time.Duration) time.Duration { return retryAfter(status.Conditions, conditionType, limit) }

	managed := cluster.Spec.Kro.Managed == nil || *cluster.Spec.Kro.Managed
	if managed {
		if want := normalizeKroVersion(cluster.Spec.Kro.Version); want != "" && want != KroVersion {
			set(metav1.ConditionFalse, ReasonKroUnsupportedVersion, fmt.Sprintf(
				"This operator release installs kro %s only, not %s: leave spec.kro.version unset, or install kro yourself and set spec.kro.managed to false",
				KroVersion, want))
			return 0
		}
		if err := installKro(ctx, remote); err != nil {
			set(metav1.ConditionFalse, ReasonKroInstallFailed, fmt.Sprintf("Installing kro %s failed: %v", KroVersion, err))
			return retry(retryMax)
		}
	}

	state, err := observeKro(ctx, remote, !managed)
	if err != nil {
		set(metav1.ConditionUnknown, ReasonKroCheckFailed, fmt.Sprintf("Looking for kro failed: %v", err))
		return retry(retryMax)
	}
	status.KroVersion = state.version
	switch {
	case state.ready:
		set(metav1.ConditionTrue, ReasonKroAvailable, state.message)
		return recheckInterval
	case managed:
		// Applied a moment ago: the CRD is being established and the
		// controller's image pulled.
		set(metav1.ConditionFalse, ReasonKroInstalling, state.message)
		return retry(rolloutRetryMax)
	case state.installed:
		set(metav1.ConditionFalse, ReasonKroNotAvailable, state.message)
		return retry(retryMax)
	default:
		set(metav1.ConditionFalse, ReasonKroNotInstalled,
			state.message+". spec.kro.managed is false, so the operator does not install kro")
		return retry(retryMax)
	}
}

// retryAfter is how long to wait before trying again what the condition
// named reports as failing: as long as it has been failing so far, so that
// the delay doubles from retryMin up to limit. The condition's transition
// time is the only memory it needs.
func retryAfter(conditions []metav1.Condition, conditionType string, limit time.Duration) time.Duration {
	condition := meta.FindStatusCondition(conditions, conditionType)
	if condition == nil || condition.Status == metav1.ConditionTrue {
		return retryMin
	}
	return min(max(time.Since(condition.LastTransitionTime.Time), retryMin), limit)
}

// sooner is the shorter of two requeue delays, where zero means none.
func sooner(a, b time.Duration) time.Duration {
	switch {
	case a == 0:
		return b
	case b == 0:
		return a
	}
	return min(a, b)
}
