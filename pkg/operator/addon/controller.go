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

// Package addon is the PlatformAddon controller: it runs an add-on for a
// Platform. Once the Platform is Ready it provisions the add-on's database,
// runs the add-on's init as a Job keyed by a hash of its inputs, and runs the
// add-on's server as a Deployment behind a Service, with the kubeconfig init
// wrote.
//
// A pass works through four steps in order, each setting one condition, and
// stops at the first that is not satisfied:
//
//   - RequirementsReady (requirements.go): the catalog's entry, the Platform
//     (Ready), the add-ons this one requires (Available), its RuntimeCluster
//     (Ready) and its kcp workspace, which the hub creates and kcp.go asks
//     for. The database step runs while only the workspace is missing.
//   - DatabaseReady (database.go): spec.databaseSecretRef, or a role and a
//     database of the add-on's own on the Platform's Postgres.
//   - Initialized (init.go): the init Job, which is started only against a
//     hub that is rolled out and ready. status.initHash records the inputs
//     of the last one that succeeded.
//   - Available (serve.go, route.go): the Service, the Deployment, a volume
//     claim for an add-on with durable files and, for a public listener, an
//     HTTPRoute.
//
// What a step needs to know later is in status or in an object it created.
// The one poll is of kcp, which cannot be watched from here: every
// workspacePoll while the workspace is not there, every workspaceRecheck
// once it is, so that a workspace that is lost after init is noticed and
// init runs again when it is back. When kcp was last asked for an
// initialized add-on is the one thing kept in memory: the passes between two
// rechecks do not ask again, and an operator that starts asks once. That
// recheck is also what brings back, within its interval, what the controller
// applies and cannot watch: the init Job's ServiceAccount, Role and
// RoleBinding, the volume claim, and an HTTPRoute when Gateway API was
// installed after the operator started. A failed database Job is run again
// after jobrunner.RetryInterval.
//
// # Init and the hub
//
// init talks to kcp as its admin, in a workspace the hub creates, and with
// embedded kcp the hub is kcp. So an init Job is started, the first time and
// after every failure, only while the Platform is Ready (the requirements
// step) and the hub's workload is rolled out with every pod ready (the init
// step, which reads the workload itself: the Platform's condition follows it
// a pass later). Until then Initialized is False with reason WaitingForHub
// and no pod exists. The Job makes a single attempt and ends after
// initDeadline at the latest; one that failed is run again
// initRetryInterval later, or as soon after that as the hub is ready.
//
// A hosted add-on that is initialized rolls the hub, which would take kcp
// from under the inits of the others. The hub sub-reconciler prevents that
// (package hub): it takes in an add-on that is new to it only once no init
// Job of the Platform's add-ons runs, so add-ons that initialize together
// are rolled out together. What is left is a hub that restarts for another
// reason while an init runs (a certificate that is issued again, a changed
// hosted add-on, a PlatformAddon that is added): that init may fail, and is
// then run again when the hub is back.
//
// It reads the Platform's status (see package platform for what each part
// means) and never writes to the Platform. Everything it creates is in the
// PlatformAddon's namespace and owned by the PlatformAddon, under the names
// package resources gives. The one exception is the volume claim of an
// add-on's durable files, which is not owned and outlives the PlatformAddon,
// as the add-on's kcp workspace and its database do.
//
// # Deletion
//
// A PlatformAddon carries the operator's finalizer from its first pass on,
// before any Job ran. Deleting it unpublishes the add-on in kcp (finalize.go):
// its Addon stops naming an APIExport, so the catalog stops offering a server
// that is about to be gone, and the server's ServiceAccount and token in the
// workspace are deleted. The workspace, the database and the volume claim are
// retained (deletionPolicy Retain), and an Event on the PlatformAddon says
// which. The finalizer is released when that is done, or when kcp went with
// its Platform: the Platform or its admin kubeconfig is gone.
//
// # Where the add-on reaches kcp
//
// The add-on's init runs with kcp's admin kubeconfig, from the Secret
// status.kcp.adminKubeconfigSecretRef of the Platform names, with its server
// rewritten to the add-on's workspace. The kubeconfig init writes for the
// server carries that same server and CA with a token of a ServiceAccount of
// the workspace. So whatever address the Platform's admin kubeconfig names
// is the address the add-on's pods use, in every mode of spec.kcp: the hub's
// Service with embedded kcp, kcp-operator's front proxy Service, which
// accepts ServiceAccount tokens and serves a certificate for that name, and
// the administrator's own address with an external kcp.
package addon

import (
	"context"
	"slices"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/catalog"
	"github.com/railgrid/railgrid/pkg/operator/resources"
)

// conditionTypes are the conditions Ready aggregates, in the order the
// controller works through them.
var conditionTypes = []string{
	operatorv1alpha1.PlatformAddonConditionRequirementsReady,
	operatorv1alpha1.PlatformAddonConditionDatabaseReady,
	operatorv1alpha1.PlatformAddonConditionInitialized,
	operatorv1alpha1.PlatformAddonConditionAvailable,
}

const (
	// ReasonWaiting is the reason of a condition whose step did not run
	// because an earlier one is not satisfied.
	ReasonWaiting = "Waiting"

	// ReasonReconcileError is the reason of the condition of a step that
	// failed on the hosting cluster's API; the pass is retried.
	ReasonReconcileError = "ReconcileError"

	// ReasonInvalidSpec is the reason of a condition whose step the spec
	// does not allow: a config key the add-on does not have, a variable
	// the operator owns in spec.env, a field the add-on has no use for.
	ReasonInvalidSpec = "InvalidSpec"
)

// Reconciler is the PlatformAddon controller.
type Reconciler struct {
	client    client.Client
	apiReader client.Reader
	scheme    *runtime.Scheme

	// kcp answers whether an add-on's workspace is there, and unpublishes
	// the add-on on deletion.
	kcp Workspaces
	// recorder records what a deletion kept; nil records nothing.
	recorder events.EventRecorder
	// now is the clock a failed Job's retry and the recheck of kcp are
	// timed with.
	now func() time.Time
	// workspaceAsked is when kcp was last asked for the workspace of an
	// initialized add-on, by the add-on's key: it is asked again once
	// workspaceRecheck has passed. Kept in memory: an operator that starts
	// asks for each add-on once.
	workspaceAsked sync.Map
}

// NewReconciler returns the PlatformAddon controller. apiReader reads from
// the API server directly, for the reads that must not be stale: the
// kubeconfig Secret a Job has just written, and the pods of a failed Job,
// which the controller does not watch.
func NewReconciler(c client.Client, apiReader client.Reader, scheme *runtime.Scheme) *Reconciler {
	return &Reconciler{client: c, apiReader: apiReader, scheme: scheme, kcp: kcpWorkspaces{}, now: time.Now}
}

// WithWorkspaces replaces how the controller reaches an add-on's kcp
// workspace, and returns the controller. The operator never calls it: it is
// for a test that runs the controller without a kcp.
func (r *Reconciler) WithWorkspaces(kcp Workspaces) *Reconciler {
	r.kcp = kcp
	return r
}

// WithRecorder has the controller record Events with recorder, and returns
// the controller.
func (r *Reconciler) WithRecorder(recorder events.EventRecorder) *Reconciler {
	r.recorder = recorder
	return r
}

// SetupWithManager registers the PlatformAddon controller with mgr.
//
// The Deployment, the Service and the Jobs are watched as owned objects, and
// so is the HTTPRoute of a public listener where the cluster serves the
// kind at start. Every Secret of the namespace reconciles its add-ons, which
// covers the Secrets the add-on owns as well. The init Job's ServiceAccount,
// Role and RoleBinding and the volume claim get no watch (package operator's
// UncachedKinds says why): they are applied on every pass that reaches them,
// and the kcp recheck makes such a pass at least every workspaceRecheck.
func SetupWithManager(mgr ctrl.Manager) error {
	r := NewReconciler(mgr.GetClient(), mgr.GetAPIReader(), mgr.GetScheme()).WithRecorder(mgr.GetEventRecorder("platformaddon"))
	b := ctrl.NewControllerManagedBy(mgr).
		Named("platformaddon").
		For(&operatorv1alpha1.PlatformAddon{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Owns(&batchv1.Job{}).
		// The HostedAddon ConfigMap of an add-on the hub hosts.
		Owns(&corev1.ConfigMap{}).
		// An add-on the hub hosts is served once the hub's workload runs
		// it: the hub's rollouts reconcile the add-ons of the namespace.
		Watches(&appsv1.Deployment{}, handler.EnqueueRequestsFromMapFunc(r.addonsInNamespace), builder.WithPredicates(hubWorkload)).
		Watches(&appsv1.StatefulSet{}, handler.EnqueueRequestsFromMapFunc(r.addonsInNamespace), builder.WithPredicates(hubWorkload)).
		// An add-on waits for the add-ons it requires to be Available: one
		// of them changing reconciles the ones that require it.
		Watches(&operatorv1alpha1.PlatformAddon{}, handler.EnqueueRequestsFromMapFunc(r.dependents)).
		// An add-on waits for its Platform and its RuntimeCluster to be
		// Ready, and reads Secrets it does not own (spec.databaseSecretRef,
		// the Platform's). A change to any of them reconciles the add-ons
		// of the namespace.
		Watches(&operatorv1alpha1.Platform{}, handler.EnqueueRequestsFromMapFunc(r.addonsInNamespace)).
		Watches(&operatorv1alpha1.RuntimeCluster{}, handler.EnqueueRequestsFromMapFunc(r.addonsInNamespace)).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.addonsInNamespace))

	// A watch on a kind the cluster does not serve fails the manager, and
	// Gateway API is the administrator's to install.
	if route, _ := resources.GatewayKindsServed(mgr.GetRESTMapper()); route {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(resources.HTTPRouteGVK)
		b = b.Owns(obj)
	}
	return b.Complete(r)
}

// hubWorkload selects the hub's Deployment or StatefulSet.
var hubWorkload = predicate.NewPredicateFuncs(func(obj client.Object) bool {
	return obj.GetLabels()[resources.LabelComponent] == resources.ComponentHub
})

// addonsInNamespace maps an object to every PlatformAddon in its namespace.
func (r *Reconciler) addonsInNamespace(ctx context.Context, obj client.Object) []reconcile.Request {
	var addons operatorv1alpha1.PlatformAddonList
	if err := r.client.List(ctx, &addons, client.InNamespace(obj.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "Listing PlatformAddons failed", "namespace", obj.GetNamespace())
		return nil
	}
	requests := make([]reconcile.Request, 0, len(addons.Items))
	for i := range addons.Items {
		requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{
			Namespace: addons.Items[i].Namespace, Name: addons.Items[i].Name,
		}})
	}
	return requests
}

// dependents maps a PlatformAddon to the add-ons of the same Platform that
// require it (required or optional).
func (r *Reconciler) dependents(ctx context.Context, obj client.Object) []reconcile.Request {
	changed, ok := obj.(*operatorv1alpha1.PlatformAddon)
	if !ok {
		return nil
	}
	var addons operatorv1alpha1.PlatformAddonList
	if err := r.client.List(ctx, &addons, client.InNamespace(changed.Namespace)); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "Listing PlatformAddons failed", "namespace", changed.Namespace)
		return nil
	}
	var requests []reconcile.Request
	for i := range addons.Items {
		other := &addons.Items[i]
		if other.Name == changed.Name || other.Spec.PlatformRef.Name != changed.Spec.PlatformRef.Name {
			continue
		}
		if entry, known := entryFor(other); known &&
			(slices.Contains(entry.Requires, changed.Name) || slices.Contains(entry.OptionalRequires, changed.Name)) {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(other)})
		}
	}
	return requests
}

// entryFor is what the operator knows about the add-on: the catalog's entry
// of its name, or the one catalog.Custom makes of spec.custom.
func entryFor(addon *operatorv1alpha1.PlatformAddon) (catalog.Entry, bool) {
	custom := addon.Spec.Custom
	if custom == nil {
		return catalog.Get(addon.Name)
	}
	input := catalog.CustomInput{Port: custom.Port, Database: custom.Database, DatabaseEnv: custom.DatabaseEnv}
	for _, requirement := range custom.Requires {
		input.Requires = append(input.Requires, requirement.Name)
	}
	return catalog.Custom(addon.Name, input), true
}

// Reconcile brings one add-on to what its spec asks for and writes its status
// once.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var addon operatorv1alpha1.PlatformAddon
	if err := r.client.Get(ctx, req.NamespacedName, &addon); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	// What the operator created on the hosting cluster is owned by the
	// PlatformAddon and goes with it; what it did in kcp is undone first.
	if !addon.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, &addon)
	}
	// Persisted before the first Job runs: init is what writes to kcp.
	if controllerutil.AddFinalizer(&addon, operatorv1alpha1.Finalizer) {
		if err := r.client.Update(ctx, &addon); err != nil {
			return ctrl.Result{}, err
		}
	}

	original := addon.DeepCopy()
	result, reconcileErr := r.reconcile(ctx, &addon)

	addon.Status.ObservedGeneration = addon.Generation
	resources.SetReady(&addon.Status.Conditions, addon.Generation, conditionTypes...)
	if !equality.Semantic.DeepEqual(original.Status, addon.Status) {
		if err := r.client.Status().Patch(ctx, &addon, client.MergeFrom(original)); err != nil {
			return ctrl.Result{}, err
		}
	}
	return result, reconcileErr
}

// pass is one reconciliation of one add-on: what the steps resolved so far.
// Nothing of it outlives the pass.
type pass struct {
	addon *operatorv1alpha1.PlatformAddon
	// entry and platform are set by the requirements step, runtime too for
	// the add-on that runs on a RuntimeCluster.
	entry    catalog.Entry
	platform *operatorv1alpha1.Platform
	runtime  *operatorv1alpha1.RuntimeCluster
	// adminKubeconfig is kcp's admin kubeconfig, as the Platform has it.
	adminKubeconfig []byte
	// database is the Secret key with the add-on's database URL, nil for an
	// add-on without one. Set by the database step.
	database *corev1.SecretKeySelector
	// optionalAvailable holds the sorted names of optional add-ons on the
	// same Platform whose exports are published. Set by the requirements step.
	optionalAvailable []string
	// placement is where the add-on is served and is to be. Set before the
	// init step, whose URL it decides.
	placement placement
	// addonEndpointCA is the Secret of the Platform's add-on endpoint CA
	// when the add-on issues add-on Instances' certificates from it and the
	// CA exists; empty otherwise. Set by the server step.
	addonEndpointCA string
}

// step is how one step of a pass ended. after, when set, asks for another
// pass that long from now: a poll of kcp, or the retry of a failed Job.
type step struct {
	ready bool
	after time.Duration
}

func (p *pass) set(conditionType string, status metav1.ConditionStatus, reason, message string) {
	resources.SetCondition(&p.addon.Status.Conditions, p.addon.Generation, conditionType, status, reason, message)
}

// satisfied sets the step's condition True.
func (p *pass) satisfied(conditionType, reason, message string) step {
	p.set(conditionType, metav1.ConditionTrue, reason, message)
	return step{ready: true}
}

// unsatisfied sets the step's condition False.
func (p *pass) unsatisfied(conditionType, reason, message string) step {
	p.set(conditionType, metav1.ConditionFalse, reason, message)
	return step{}
}

// reconcile works through the steps in order and stops at the first that is
// not satisfied. Each step sets its own condition on addon.Status in memory;
// the conditions of the steps that did not run say what they wait for.
func (r *Reconciler) reconcile(ctx context.Context, addon *operatorv1alpha1.PlatformAddon) (ctrl.Result, error) {
	const (
		requirementsReady = operatorv1alpha1.PlatformAddonConditionRequirementsReady
		databaseReady     = operatorv1alpha1.PlatformAddonConditionDatabaseReady
		initialized       = operatorv1alpha1.PlatformAddonConditionInitialized
		available         = operatorv1alpha1.PlatformAddonConditionAvailable
	)
	p := &pass{addon: addon}

	requirements, workspacePending, err := r.reconcileRequirements(ctx, p)
	if err != nil {
		return r.failed(ctx, p, err, requirementsReady, databaseReady, initialized, available)
	}
	if !requirements.ready && !workspacePending {
		r.waiting(ctx, p, requirementsReady, databaseReady, initialized, available)
		return result(requirements), nil
	}

	// The database does not need the workspace, and the hub takes a restart
	// to create that: the two are waited for together.
	database, err := r.reconcileDatabase(ctx, p)
	if err != nil {
		return r.failed(ctx, p, err, databaseReady, initialized, available)
	}
	if !requirements.ready {
		r.waiting(ctx, p, requirementsReady, initialized, available)
		return result(requirements, database), nil
	}
	// From here on the requirements step is satisfied, and asks for the
	// recheck of kcp, which every result below keeps.
	if !database.ready {
		r.waiting(ctx, p, databaseReady, initialized, available)
		return result(requirements, database), nil
	}

	// Where the add-on is served decides the URL init registers.
	if err := r.observePlacement(ctx, p); err != nil {
		return r.failed(ctx, p, err, initialized, available)
	}
	init, err := r.reconcileInit(ctx, p)
	if err != nil {
		return r.failed(ctx, p, err, initialized, available)
	}
	if !init.ready {
		r.waiting(ctx, p, initialized, available)
		return result(requirements, init), nil
	}

	serve := r.reconcileServer
	if p.placement.hub {
		serve = r.reconcileHosted
	}
	server, err := serve(ctx, p)
	if err != nil {
		return r.failed(ctx, p, err, available)
	}
	return result(requirements, server), nil
}

// result is the controller's result of a pass that ended in steps: the
// soonest pass any of them asks for.
func result(steps ...step) ctrl.Result {
	var after time.Duration
	for _, s := range steps {
		if s.after > 0 && (after == 0 || s.after < after) {
			after = s.after
		}
	}
	return ctrl.Result{RequeueAfter: after}
}

// failed reports err, an error of the hosting cluster's API, on the
// condition of the step it happened in, and has the steps after it wait.
func (r *Reconciler) failed(ctx context.Context, p *pass, err error, failed string, rest ...string) (ctrl.Result, error) {
	p.set(failed, metav1.ConditionFalse, ReasonReconcileError, err.Error())
	r.waiting(ctx, p, failed, rest...)
	return ctrl.Result{}, err
}

// waiting marks the steps that did not run because the step blocked is not
// satisfied. A step that did not run knows nothing, so its condition is
// Unknown, except Available: the server that is already running keeps
// running while its add-on waits, and the condition keeps saying whether it
// does.
func (r *Reconciler) waiting(ctx context.Context, p *pass, blocked string, rest ...string) {
	message := "Waiting for " + blocked
	for _, conditionType := range rest {
		if conditionType == operatorv1alpha1.PlatformAddonConditionAvailable {
			r.observeServer(ctx, p, message)
			continue
		}
		p.set(conditionType, metav1.ConditionUnknown, ReasonWaiting, message)
	}
}
