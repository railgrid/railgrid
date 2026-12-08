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

// Package addonrequirements binds, in each add-on's workspace, the add-ons
// its Addon requires (spec.requires), whenever the Addon changes. The work
// is pkg/hub/kcp.ReconcileAddonRequirements; the reasons the hub does it are
// there.
//
// The Addons are watched through the extensions.railgrid.ai export of
// system:controllers, which serves them: the `addon` WorkspaceType binds it
// into every add-on workspace, an organization's and a core one. A binding
// in the add-on's workspace changing (one deleted by hand) is the add-on
// roles controller's event, which brings the same bindings back
// (pkg/hub/controllers/addonroles).
package addonrequirements

import (
	"context"
	"fmt"

	apisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	crcontroller "sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/apiexportprovider"
	"github.com/railgrid/railgrid/pkg/hub/leaderelection"
)

// ExportName is the export the Addons are watched through.
const ExportName = "extensions.railgrid.ai"

// workers: an Addon's requirements are a few kcp calls, and a hub starting
// to lead reconciles every add-on workspace once.
const workers = 4

// Ops is the slice of *pkg/hub/kcp.Bootstrapper the controller needs.
type Ops interface {
	// ReconcileAddonRequirements brings the bindings of the required
	// add-ons in the add-on workspace of the logical cluster to its Addon.
	ReconcileAddonRequirements(ctx context.Context, cluster string) error
}

// Controller reconciles the requirements of every add-on.
type Controller struct {
	mgr mcmanager.Manager
	ops Ops
}

// New builds the controller on hub, a configuration of system:controllers.
// It runs on the leader, under Start.
func New(ops Ops, hub *rest.Config) (*Controller, error) {
	if hub == nil {
		return nil, fmt.Errorf("add-on requirements: a configuration of system:controllers is required")
	}
	// The export's endpoint slice is how the add-on workspaces are found.
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(apisv1alpha1.AddToScheme(scheme))
	utilruntime.Must(apisv1alpha2.AddToScheme(scheme))
	utilruntime.Must(extensionsv1alpha1.AddToScheme(scheme))
	provider, err := apiexportprovider.New(hub, ExportName, apiexportprovider.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("creating the provider of the %s workspaces: %w", ExportName, err)
	}
	mgr, err := mcmanager.New(hub, provider, manager.Options{
		Controller:             leaderelection.ControllerOptions(),
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
	})
	if err != nil {
		return nil, fmt.Errorf("creating the add-on requirements manager: %w", err)
	}
	c := &Controller{mgr: mgr, ops: ops}
	if err := mcbuilder.ControllerManagedBy(mgr).
		Named("addon-requirements").
		For(&extensionsv1alpha1.Addon{}, mcbuilder.WithPredicates(predicate.GenerationChangedPredicate{})).
		WithOptions(crcontroller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: workers}).
		Complete(c); err != nil {
		return nil, fmt.Errorf("setting up the add-on requirements controller: %w", err)
	}
	return c, nil
}

// Start runs the controller until ctx ends.
func (c *Controller) Start(ctx context.Context) error { return c.mgr.Start(ctx) }

// Reconcile brings the requirement bindings of one add-on's workspace to its
// Addon.
func (c *Controller) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	if req.ClusterName == "" {
		return ctrl.Result{}, nil
	}
	if err := c.ops.ReconcileAddonRequirements(ctx, string(req.ClusterName)); err != nil {
		klog.FromContext(ctx).V(2).Info("The add-on's requirements are not bound yet; retrying", "cluster", req.ClusterName, "err", err.Error())
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}
