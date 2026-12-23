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

// Package management reconciles the kinds the platform's managers write
// (apis/management), stored in root:railgrid:system:management.
//
// A SystemWorkspace gets its workspace, the ServiceAccount that administers
// it and a kubeconfig for that account, in a Secret it owns and the
// controller watches; deleting it removes the workspace.
//
// A WorkspaceSeed is checked, the answer written as its Accepted condition,
// and the resources of its objects recorded (status.resources) before any
// workspace applies one. Applying it is not done here: every team workspace
// is reconciled on its own, on the seed's every change, by
// pkg/hub/controllers/addonroles. A seed carries a finalizer, added before
// any workspace applies it; deleting the seed removes what it created from
// every workspace (SeedPruner) before the finalizer is released.
package management

import (
	"context"
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/hub/leaderelection"
	"github.com/railgrid/railgrid/pkg/hub/workspaceseeds"
	"github.com/railgrid/railgrid/pkg/util/kubeconfig"
)

// Ops is the slice of *pkg/hub/kcp.Bootstrapper the controllers need.
type Ops interface {
	EnsureSystemWorkspace(ctx context.Context, name string) (cluster string, err error)
	EnsureSystemWorkspaceToken(ctx context.Context, name string) (string, error)
	WriteSystemWorkspaceKubeconfig(ctx context.Context, sw *managementv1alpha1.SystemWorkspace, kubeconfig []byte) (*managementv1alpha1.SecretKeyReference, error)
	DeleteSystemWorkspace(ctx context.Context, name string) (gone bool, err error)
	KCPCAData() ([]byte, error)
	CoreAddons() []string
	GetAddon(ctx context.Context, orgUUID, name string) (*extensionsv1alpha1.Addon, error)
	AddonExportExists(ctx context.Context, orgUUID, name, export string) (bool, error)
}

// SeedPruner removes what a WorkspaceSeed created from every workspace:
// pkg/hub/controllers/addonroles.Controller, which knows the workspaces.
type SeedPruner interface {
	PruneSeed(ctx context.Context, seed *managementv1alpha1.WorkspaceSeed) error
}

// Options configures the controllers.
type Options struct {
	// Kubeconfig is what the kubeconfig of a platform service is written
	// from: kcp's public address, unless the SystemWorkspace overrides it.
	Kubeconfig kubeconfig.Options
	// Seeds removes a deleted WorkspaceSeed's objects and bindings from the
	// workspaces. Required.
	Seeds SeedPruner
}

// NewManager constructs a controller-runtime manager for
// root:railgrid:system:management (Bootstrapper.ManagementConfig).
func NewManager(cfg *rest.Config, scheme *runtime.Scheme) (manager.Manager, error) {
	return manager.New(cfg, manager.Options{
		Controller: leaderelection.ControllerOptions(),
		Scheme:     scheme,
		// The hub serves its own /metrics and has no probes here.
		Metrics:                server.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
	})
}

// SetupWithManager registers both controllers with mgr.
func SetupWithManager(mgr manager.Manager, ops Ops, opts Options) error {
	if opts.Seeds == nil {
		return fmt.Errorf("management controllers: Seeds is required")
	}
	// The kubeconfig Secret is owned by its SystemWorkspace: one that is
	// edited or deleted is written again.
	if err := builder.ControllerManagedBy(mgr).
		Named("system-workspaces").
		For(&managementv1alpha1.SystemWorkspace{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Owns(&corev1.Secret{}).
		Complete(&systemWorkspaceReconciler{client: mgr.GetClient(), ops: ops, opts: opts}); err != nil {
		return fmt.Errorf("setting up the SystemWorkspace controller: %w", err)
	}
	if err := builder.ControllerManagedBy(mgr).
		Named("workspace-seeds").
		// A finalizer removed by hand is put back at once, not on the next
		// spec change.
		For(&managementv1alpha1.WorkspaceSeed{}, builder.WithPredicates(predicate.Or[client.Object](
			predicate.GenerationChangedPredicate{},
			predicate.NewPredicateFuncs(func(o client.Object) bool {
				return o.GetDeletionTimestamp() == nil && !controllerutil.ContainsFinalizer(o, managementv1alpha1.WorkspaceSeedFinalizer)
			}),
		))).
		Complete(&workspaceSeedReconciler{client: mgr.GetClient(), ops: ops, seeds: opts.Seeds}); err != nil {
		return fmt.Errorf("setting up the WorkspaceSeed controller: %w", err)
	}
	return nil
}

type systemWorkspaceReconciler struct {
	client client.Client
	ops    Ops
	opts   Options
}

// deletePoll is how often a SystemWorkspace being deleted looks whether kcp
// has removed its workspace: the workspace lives in another logical cluster
// than the object, where this manager has no watch.
const deletePoll = 2 * time.Second

func (r *systemWorkspaceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := klog.FromContext(ctx).WithValues("systemWorkspace", req.Name)
	var sw managementv1alpha1.SystemWorkspace
	if err := r.client.Get(ctx, req.NamespacedName, &sw); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if sw.DeletionTimestamp != nil {
		if !controllerutil.ContainsFinalizer(&sw, managementv1alpha1.SystemWorkspaceFinalizer) {
			return ctrl.Result{}, nil
		}
		gone, err := r.ops.DeleteSystemWorkspace(ctx, sw.Name)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("deleting the workspace: %w", err)
		}
		if !gone {
			return ctrl.Result{RequeueAfter: deletePoll}, nil
		}
		controllerutil.RemoveFinalizer(&sw, managementv1alpha1.SystemWorkspaceFinalizer)
		logger.Info("Removed the platform service's workspace")
		return ctrl.Result{}, r.client.Update(ctx, &sw)
	}

	if controllerutil.AddFinalizer(&sw, managementv1alpha1.SystemWorkspaceFinalizer) {
		if err := r.client.Update(ctx, &sw); err != nil {
			return ctrl.Result{}, err
		}
	}

	status, err := r.provision(ctx, &sw)
	condition := metav1.Condition{
		Type: managementv1alpha1.ConditionReady, Status: metav1.ConditionTrue,
		Reason: "Provisioned", Message: "The workspace and its kubeconfig are ready.",
		ObservedGeneration: sw.Generation,
	}
	switch {
	case errors.Is(err, kcp.ErrSystemWorkspaceNotOwned):
		condition.Status, condition.Reason, condition.Message = metav1.ConditionFalse, "WorkspaceNotOwned", err.Error()
	case err != nil:
		condition.Status, condition.Reason, condition.Message = metav1.ConditionFalse, "ProvisioningFailed", err.Error()
	default:
		sw.Status.WorkspacePath = status.WorkspacePath
		sw.Status.WorkspaceCluster = status.WorkspaceCluster
		sw.Status.SecretRef = status.SecretRef
	}
	meta.SetStatusCondition(&sw.Status.Conditions, condition)
	if updateErr := r.client.Status().Update(ctx, &sw); updateErr != nil {
		if apierrors.IsConflict(updateErr) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, updateErr
	}
	if errors.Is(err, kcp.ErrSystemWorkspaceNotOwned) {
		// Nothing here changes it; whoever removes the other workspace
		// touches the SystemWorkspace to have it tried again.
		logger.Info("A workspace of that name exists and is not this SystemWorkspace's; it is left alone")
		return ctrl.Result{}, nil
	}
	return ctrl.Result{}, err
}

func (r *systemWorkspaceReconciler) provision(ctx context.Context, sw *managementv1alpha1.SystemWorkspace) (managementv1alpha1.SystemWorkspaceStatus, error) {
	var status managementv1alpha1.SystemWorkspaceStatus
	cluster, err := r.ops.EnsureSystemWorkspace(ctx, sw.Name)
	if err != nil {
		return status, err
	}
	token, err := r.ops.EnsureSystemWorkspaceToken(ctx, sw.Name)
	if err != nil {
		return status, err
	}
	options := r.opts.Kubeconfig
	// The service signs in as its ServiceAccount whatever people sign in with.
	options.OIDCIssuerURL, options.OIDCClientID, options.OIDCScopes = "", "", nil
	if sw.Spec.ServerURLOverride != "" {
		// An address of the service's own choosing is kcp as the hub reaches
		// it, not as the public does: the hub's CA is the one it presents.
		options.ExternalURL = sw.Spec.ServerURLOverride
		if options.CAData, err = r.ops.KCPCAData(); err != nil {
			return status, fmt.Errorf("reading kcp's certificate authority: %w", err)
		}
	}
	path := kcp.SystemServicePath(sw.Name)
	config, err := options.Write(sw.Name, path, token)
	if err != nil {
		return status, fmt.Errorf("writing the kubeconfig: %w", err)
	}
	ref, err := r.ops.WriteSystemWorkspaceKubeconfig(ctx, sw, config)
	if err != nil {
		return status, fmt.Errorf("storing the kubeconfig: %w", err)
	}
	status.WorkspacePath, status.WorkspaceCluster, status.SecretRef = path, cluster, ref
	return status, nil
}

type workspaceSeedReconciler struct {
	client client.Client
	ops    workspaceseeds.AddonLookup
	seeds  SeedPruner
}

func (r *workspaceSeedReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := klog.FromContext(ctx).WithValues("workspaceSeed", req.Name)
	var seed managementv1alpha1.WorkspaceSeed
	if err := r.client.Get(ctx, req.NamespacedName, &seed); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if seed.DeletionTimestamp != nil {
		if !controllerutil.ContainsFinalizer(&seed, managementv1alpha1.WorkspaceSeedFinalizer) {
			return ctrl.Result{}, nil
		}
		if !seed.Spec.InitialWorkspacesOnly {
			if err := r.seeds.PruneSeed(ctx, &seed); err != nil {
				return ctrl.Result{}, fmt.Errorf("removing what the seed created: %w", err)
			}
			logger.Info("Removed what the seed created from every workspace")
		} else {
			logger.Info("Released starter WorkspaceSeed without pruning existing workspaces")
		}
		controllerutil.RemoveFinalizer(&seed, managementv1alpha1.WorkspaceSeedFinalizer)
		return ctrl.Result{}, r.client.Update(ctx, &seed)
	}

	// Before any workspace applies the seed: what it creates must be found
	// again when it goes.
	if controllerutil.AddFinalizer(&seed, managementv1alpha1.WorkspaceSeedFinalizer) {
		if err := r.client.Update(ctx, &seed); err != nil {
			return ctrl.Result{}, err
		}
	}

	msg := "The seed is applied to every team workspace."
	if seed.Spec.InitialWorkspacesOnly {
		msg = "The seed is applied once to the initial workspace of each new organization."
	}
	condition := metav1.Condition{
		Type: managementv1alpha1.ConditionAccepted, Status: metav1.ConditionTrue,
		Reason: "Valid", Message: msg,
		ObservedGeneration: seed.Generation,
	}
	invalid := workspaceseeds.Validate(&seed.Spec)
	if invalid == nil && r.ops != nil && len(seed.Spec.Addons) > 0 {
		addonInvalid, err := workspaceseeds.ValidateAddons(ctx, &seed.Spec, r.ops)
		if err != nil {
			return ctrl.Result{}, err
		}
		invalid = addonInvalid
	}
	if invalid != nil {
		condition.Status, condition.Reason, condition.Message = metav1.ConditionFalse, "Invalid", invalid.Error()
	} else if conflict, err := r.conflict(ctx, &seed); err != nil {
		return ctrl.Result{}, err
	} else if conflict != nil {
		// The older seed keeps what both declare (pkg/hub/kcp applyingSeeds).
		invalid = conflict
		condition.Status, condition.Reason, condition.Message = metav1.ConditionFalse, "Conflict", conflict.Error()
	}
	// The resources are recorded together with the generation they are of:
	// a workspace applies the seed only once the two agree
	// (pkg/hub/kcp.SeedResources). Starter seeds never prune objects.
	if !seed.Spec.InitialWorkspacesOnly {
		seed.Status.Resources = kcp.SeedResources(seed.Status.Resources, &seed.Spec)
	}
	seed.Status.ObservedGeneration = seed.Generation
	seed.Status.Addons = int32(len(seed.Spec.Addons))
	seed.Status.Bindings = int32(len(seed.Spec.Bindings))
	seed.Status.Objects = int32(len(seed.Spec.Objects))
	meta.SetStatusCondition(&seed.Status.Conditions, condition)
	if err := r.client.Status().Update(ctx, &seed); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, err
	}
	if invalid != nil {
		logger.Info("WorkspaceSeed refused", "reason", invalid.Error())
	}
	return ctrl.Result{}, nil
}

// conflict reports what seed declares that an older seed, not being
// deleted, already does.
func (r *workspaceSeedReconciler) conflict(ctx context.Context, seed *managementv1alpha1.WorkspaceSeed) (error, error) {
	var list managementv1alpha1.WorkspaceSeedList
	if err := r.client.List(ctx, &list); err != nil {
		return nil, err
	}
	older := map[string]*managementv1alpha1.WorkspaceSeedSpec{}
	for i := range list.Items {
		other := &list.Items[i]
		if other.Name == seed.Name || other.DeletionTimestamp != nil {
			continue
		}
		if other.CreationTimestamp.Before(&seed.CreationTimestamp) ||
			(other.CreationTimestamp.Equal(&seed.CreationTimestamp) && other.Name < seed.Name) {
			older[other.Name] = &other.Spec
		}
	}
	return workspaceseeds.Conflict(&seed.Spec, older), nil
}
