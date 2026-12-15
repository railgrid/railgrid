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

// Package service is the PlatformService controller: it runs a platform
// service that is not an add-on for a Platform. Such a service has an API of
// its own in kcp, in a workspace of its own, and no place in the add-on
// catalog; what it does in tenants' workspaces a platform manager decides
// with a WorkspaceSeed.
//
// A pass works through three steps in order, each setting one condition, and
// stops at the first that is not satisfied:
//
//   - RequirementsReady: the Platform is Ready and has kcp's admin
//     kubeconfig.
//   - WorkspaceReady (kcp.go): the hub's SystemWorkspace of the service's
//     name exists and is Ready, and its kubeconfig is copied into a Secret
//     of the namespace, addressed the way the Platform's own pods reach kcp.
//   - Available (workload.go): the Deployment, the Service and, for a port
//     with a hostname, an HTTPRoute on the Platform's Gateway.
//
// The operator asks the hub for the workspace instead of making one: the hub
// owns the layout of kcp, and the SystemWorkspace is what the management
// console shows and a WorkspaceSeed refers to. kcp is not watched, so it is
// polled: every workspacePoll until the workspace is Ready, and every
// workspaceRecheck after that, which re-reads the token (a rotated or revoked
// one reaches the pods), applies the SystemWorkspace's spec again, and brings
// back an HTTPRoute when Gateway API was installed after the operator
// started.
//
// A PlatformService carries the operator's finalizer from its first pass on,
// before it writes the SystemWorkspace. By default nothing of kcp is removed
// with it (deletionPolicy Retain): the workspace holds the service's API, and
// every team workspace a seed bound it into loses that API with it, so a
// platform manager deletes the SystemWorkspace when it is to go. With
// deletionPolicy Delete the operator deletes the SystemWorkspace it created
// (systemworkspace.CreatedForAnnotation; one a manager created is left)
// and releases the PlatformService once the hub has removed it, or once kcp
// went with the Platform. The annotation is written when the operator creates the
// SystemWorkspace and never added to one that is already there: a
// SystemWorkspace without it, whoever made it, is left, and the deletion
// says so in a SystemWorkspaceRetained Event on the PlatformService.
package service

import (
	"context"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/resources"
	"github.com/railgrid/railgrid/pkg/operator/systemworkspace"
)

// conditionTypes are the conditions Ready aggregates, in the order the
// controller works through them.
var conditionTypes = []string{
	operatorv1alpha1.PlatformServiceConditionRequirementsReady,
	operatorv1alpha1.PlatformServiceConditionWorkspaceReady,
	operatorv1alpha1.PlatformServiceConditionAvailable,
}

// Reasons of a condition that is not True.
const (
	ReasonWaiting             = "Waiting"
	ReasonReconcileError      = "ReconcileError"
	ReasonInvalidSpec         = "InvalidSpec"
	ReasonPlatformNotFound    = "PlatformNotFound"
	ReasonPlatformNotReady    = "PlatformNotReady"
	ReasonWorkspaceNotReady   = "WorkspaceNotReady"
	ReasonRollingOut          = "RollingOut"
	ReasonScaledToZero        = "ScaledToZero"
	ReasonGatewayNotAvailable = "GatewayNotAvailable"
)

// workspacePoll is how often kcp is asked for a workspace the hub has not
// provisioned yet, or has not removed yet on deletion; workspaceRecheck how
// often it is asked again for one that is Ready.
const (
	workspacePoll    = 5 * time.Second
	workspaceRecheck = 5 * time.Minute
)

// ReasonWorkspaceDeleting is the reason of WorkspaceReady while a deleted
// PlatformService waits for its SystemWorkspace to go.
const ReasonWorkspaceDeleting = "WorkspaceDeleting"

// ReasonWorkspaceRetained is the reason of the Event a deletion with
// deletionPolicy Delete records when it leaves the SystemWorkspace: one that
// is not marked as created for the PlatformService.
const ReasonWorkspaceRetained = "SystemWorkspaceRetained"

// Reconciler is the PlatformService controller.
type Reconciler struct {
	client client.Client
	scheme *runtime.Scheme
	// kcp asks the hub, through kcp, for a service's workspace.
	kcp systemworkspace.Workspaces
	// recorder records what a deletion left; nil records nothing.
	recorder events.EventRecorder
}

// NewReconciler returns the PlatformService controller.
func NewReconciler(c client.Client, scheme *runtime.Scheme) *Reconciler {
	return &Reconciler{client: c, scheme: scheme, kcp: systemworkspace.KCP{}}
}

// WithWorkspaces replaces how the controller reaches kcp, and returns the
// controller. The operator never calls it: it is for a test that runs the
// controller without a kcp.
func (r *Reconciler) WithWorkspaces(kcp systemworkspace.Workspaces) *Reconciler {
	r.kcp = kcp
	return r
}

// WithRecorder has the controller record Events with recorder, and returns
// the controller.
func (r *Reconciler) WithRecorder(recorder events.EventRecorder) *Reconciler {
	r.recorder = recorder
	return r
}

// SetupWithManager registers the PlatformService controller with mgr. The
// Deployment, the Service and the kubeconfig Secret are owned; a Platform
// becoming Ready reconciles the services of its namespace.
func SetupWithManager(mgr ctrl.Manager) error {
	r := NewReconciler(mgr.GetClient(), mgr.GetScheme()).WithRecorder(mgr.GetEventRecorder("platformservice"))
	b := ctrl.NewControllerManagedBy(mgr).
		Named("platformservice").
		For(&operatorv1alpha1.PlatformService{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.Secret{}).
		Watches(&operatorv1alpha1.Platform{}, handler.EnqueueRequestsFromMapFunc(r.servicesInNamespace))
	// A watch on a kind the cluster does not serve fails the manager, and
	// Gateway API is the administrator's to install.
	if route, _ := resources.GatewayKindsServed(mgr.GetRESTMapper()); route {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(resources.HTTPRouteGVK)
		b = b.Owns(obj)
	}
	return b.Complete(r)
}

func (r *Reconciler) servicesInNamespace(ctx context.Context, obj client.Object) []reconcile.Request {
	var services operatorv1alpha1.PlatformServiceList
	if err := r.client.List(ctx, &services, client.InNamespace(obj.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "Listing PlatformServices failed", "namespace", obj.GetNamespace())
		return nil
	}
	requests := make([]reconcile.Request, 0, len(services.Items))
	for i := range services.Items {
		requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{
			Namespace: services.Items[i].Namespace, Name: services.Items[i].Name,
		}})
	}
	return requests
}

// Reconcile brings one service to what its spec asks for and writes its
// status once.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var service operatorv1alpha1.PlatformService
	if err := r.client.Get(ctx, req.NamespacedName, &service); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	// What the operator created on the hosting cluster is owned by the
	// PlatformService and goes with it; the kcp workspace stays unless
	// deletionPolicy is Delete.
	if !service.DeletionTimestamp.IsZero() {
		return r.finalize(ctx, &service)
	}
	// Persisted before the SystemWorkspace is written.
	if controllerutil.AddFinalizer(&service, operatorv1alpha1.Finalizer) {
		if err := r.client.Update(ctx, &service); err != nil {
			return ctrl.Result{}, err
		}
	}

	original := service.DeepCopy()
	result, reconcileErr := r.reconcile(ctx, &service)

	service.Status.ObservedGeneration = service.Generation
	resources.SetReady(&service.Status.Conditions, service.Generation, conditionTypes...)
	if !equality.Semantic.DeepEqual(original.Status, service.Status) {
		if err := r.client.Status().Patch(ctx, &service, client.MergeFrom(original)); err != nil {
			return ctrl.Result{}, err
		}
	}
	return result, reconcileErr
}

// pass is one reconciliation of one service.
type pass struct {
	service  *operatorv1alpha1.PlatformService
	platform *operatorv1alpha1.Platform
	// adminKubeconfig is kcp's admin kubeconfig, as the Platform has it.
	adminKubeconfig []byte
	// kubeconfigHash changes with the service's kubeconfig, so that its pods
	// are replaced when it does.
	kubeconfigHash string
}

func (p *pass) set(conditionType string, status metav1.ConditionStatus, reason, message string) {
	resources.SetCondition(&p.service.Status.Conditions, p.service.Generation, conditionType, status, reason, message)
}

// waiting marks the steps that did not run because blocked is not satisfied.
func (p *pass) waiting(blocked string, rest ...string) {
	for _, conditionType := range rest {
		p.set(conditionType, metav1.ConditionUnknown, ReasonWaiting, "Waiting for "+blocked)
	}
}

func (r *Reconciler) reconcile(ctx context.Context, service *operatorv1alpha1.PlatformService) (ctrl.Result, error) {
	const (
		requirementsReady = operatorv1alpha1.PlatformServiceConditionRequirementsReady
		workspaceReady    = operatorv1alpha1.PlatformServiceConditionWorkspaceReady
		available         = operatorv1alpha1.PlatformServiceConditionAvailable
	)
	p := &pass{service: service}
	fail := func(err error, failed string, rest ...string) (ctrl.Result, error) {
		p.set(failed, metav1.ConditionFalse, ReasonReconcileError, err.Error())
		p.waiting(failed, rest...)
		return ctrl.Result{}, err
	}

	ready, err := r.reconcileRequirements(ctx, p)
	if err != nil {
		return fail(err, requirementsReady, workspaceReady, available)
	}
	if !ready {
		p.waiting(requirementsReady, workspaceReady, available)
		return ctrl.Result{}, nil
	}

	ready, err = r.reconcileWorkspace(ctx, p)
	if err != nil {
		return fail(err, workspaceReady, available)
	}
	if !ready {
		p.waiting(workspaceReady, available)
		return ctrl.Result{RequeueAfter: workspacePoll}, nil
	}

	if err := r.reconcileWorkload(ctx, p); err != nil {
		return fail(err, available)
	}
	return ctrl.Result{RequeueAfter: workspaceRecheck}, nil
}

// reconcileRequirements resolves the Platform and kcp's admin kubeconfig.
func (r *Reconciler) reconcileRequirements(ctx context.Context, p *pass) (bool, error) {
	const condition = operatorv1alpha1.PlatformServiceConditionRequirementsReady
	service := p.service
	unsatisfied := func(reason, message string) (bool, error) {
		p.set(condition, metav1.ConditionFalse, reason, message)
		return false, nil
	}

	if problem := validate(service); problem != "" {
		return unsatisfied(ReasonInvalidSpec, problem)
	}

	platform := &operatorv1alpha1.Platform{}
	err := r.client.Get(ctx, client.ObjectKey{Namespace: service.Namespace, Name: service.Spec.PlatformRef.Name}, platform)
	if apierrors.IsNotFound(err) {
		return unsatisfied(ReasonPlatformNotFound, fmt.Sprintf("Platform %s does not exist in namespace %s", service.Spec.PlatformRef.Name, service.Namespace))
	}
	if err != nil {
		return false, err
	}
	p.platform = platform
	// The hub provisions the workspace, and it runs once the Platform is
	// Ready.
	platformReady := meta.FindStatusCondition(platform.Status.Conditions, operatorv1alpha1.ConditionReady)
	if platformReady == nil || platformReady.ObservedGeneration != platform.Generation || platformReady.Status != metav1.ConditionTrue {
		return unsatisfied(ReasonPlatformNotReady, fmt.Sprintf("Platform %s is not Ready yet", platform.Name))
	}
	if platform.Status.KCP == nil || platform.Status.KCP.AdminKubeconfigSecretRef == nil {
		return unsatisfied(ReasonPlatformNotReady, fmt.Sprintf("Platform %s reports no admin kubeconfig for kcp", platform.Name))
	}
	ref := platform.Status.KCP.AdminKubeconfigSecretRef
	secret := &corev1.Secret{}
	err = r.client.Get(ctx, client.ObjectKey{Namespace: service.Namespace, Name: ref.Name}, secret)
	if err != nil && !apierrors.IsNotFound(err) {
		return false, err
	}
	p.adminKubeconfig = secret.Data[ref.Key]
	if len(p.adminKubeconfig) == 0 {
		return unsatisfied(ReasonPlatformNotReady, fmt.Sprintf("Secret %s has no kcp admin kubeconfig under %q yet", ref.Name, ref.Key))
	}
	p.set(condition, metav1.ConditionTrue, "", "")
	return true, nil
}

// validate says what the schema cannot: a probe or two ports that do not fit
// together.
func validate(service *operatorv1alpha1.PlatformService) string {
	names := map[string]bool{}
	numbers := map[int32]bool{}
	for _, port := range service.Spec.Ports {
		if numbers[port.Port] {
			return fmt.Sprintf("spec.ports lists port %d twice", port.Port)
		}
		names[port.Name], numbers[port.Port] = true, true
	}
	if probe := service.Spec.Probe; probe != nil && !names[probe.Port] {
		return fmt.Sprintf("spec.probe.port names %q, which is not a port of spec.ports", probe.Port)
	}
	return ""
}
