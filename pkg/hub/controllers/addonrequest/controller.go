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

// Package addonrequest reconciles AddonRequests: an add-on asked for from
// inside a team workspace (extensionsv1alpha1.AddonRequest). kcp authorized
// the request in that workspace (only its admins hold the role that may
// create one) and admitted its author annotation (the hub's admission policy
// in system:controllers), so the hub acts for the author without a bearer of
// theirs: it applies the rules the extensions API applies to a Request and an
// AddonBinding (pkg/virtual-workspaces/extensions, delegated.go) to the
// author's memberships.
//
// AddonRequest is served by the hub's own export, hub.railgrid.ai, which
// every team workspace binds. A multicluster manager on that export's
// endpoint slice engages every workspace that binds it, as
// pkg/hub/controllers/addonroles does, and the controller is reconciled on
//
//   - the AddonRequest itself;
//   - the APIBindings of its workspace, so the binding it asked for is seen
//     being served;
//   - the stored tenancy Workspace of the add-on it made (system:tenants),
//     which carries what it was made for (AddonRequestClusterLabel and
//     annotations): its phase, its server's kubeconfig, its removal.
//
// Waiting for an add-on to be published is the one thing on a clock: the
// Addon lives in the add-on workspace, whose Addons this export does not
// serve.
package addonrequest

import (
	"context"
	"fmt"

	apisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	crcontroller "sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/apiexportprovider"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/hub/leaderelection"
)

const workers = 8

// Options says where the controller reads from.
type Options struct {
	// Hub addresses system:controllers, where the hub export and its
	// endpoint slice are.
	Hub *rest.Config
	// Tenants addresses system:tenants, where the stored Workspaces are.
	Tenants *rest.Config
}

// Controller reconciles the AddonRequests of every team workspace.
type Controller struct {
	mgr mcmanager.Manager
	r   *reconciler
}

// NewScheme is what the controller reads in the workspaces: AddonRequests
// and APIBindings.
func NewScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(apisv1alpha1.AddToScheme(scheme))
	utilruntime.Must(apisv1alpha2.AddToScheme(scheme))
	utilruntime.Must(extensionsv1alpha1.AddToScheme(scheme))
	return scheme
}

// New builds the controller. It runs on the leader, under Start.
func New(ext Extensions, workspaces Workspaces, opts Options) (*Controller, error) {
	if opts.Hub == nil || opts.Tenants == nil {
		return nil, fmt.Errorf("add-on requests: Hub and Tenants are required")
	}
	scheme := NewScheme()
	provider, err := apiexportprovider.New(opts.Hub, kcp.HubExportName, apiexportprovider.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("creating the provider of the %s workspaces: %w", kcp.HubExportName, err)
	}
	mgr, err := mcmanager.New(opts.Hub, provider, manager.Options{
		Controller:             leaderelection.ControllerOptions(),
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
	})
	if err != nil {
		return nil, fmt.Errorf("creating the add-on requests manager: %w", err)
	}
	c := &Controller{mgr: mgr, r: newReconciler(ext, workspaces)}

	// An APIBinding changing reconciles every AddonRequest of its workspace
	// that made an add-on: one of them may be waiting for it.
	bindings := mchandler.EventHandlerFunc(func(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
		return mchandler.ForCluster(handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
			var list extensionsv1alpha1.AddonRequestList
			if err := cl.GetClient().List(ctx, &list); err != nil {
				klog.FromContext(ctx).Error(err, "Listing a workspace's AddonRequests", "cluster", name)
				return nil
			}
			var out []reconcile.Request
			for i := range list.Items {
				if list.Items[i].Status.Addon != "" {
					out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Name: list.Items[i].Name}})
				}
			}
			return out
		}), name)
	})

	tenantsScheme := runtime.NewScheme()
	utilruntime.Must(tenancyv1alpha1.AddToScheme(tenantsScheme))
	stored, err := cache.New(opts.Tenants, cache.Options{Scheme: tenantsScheme})
	if err != nil {
		return nil, fmt.Errorf("creating the stored Workspace cache: %w", err)
	}
	if err := mgr.GetLocalManager().Add(stored); err != nil {
		return nil, err
	}

	if err := mcbuilder.ControllerManagedBy(mgr).
		Named("addon-requests").
		For(&extensionsv1alpha1.AddonRequest{}).
		Watches(&apisv1alpha1.APIBinding{}, bindings).
		WatchesRawSource(madeFor(stored)).
		WithOptions(crcontroller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: workers}).
		Complete(c); err != nil {
		return nil, fmt.Errorf("setting up the add-on requests controller: %w", err)
	}
	return c, nil
}

// madeFor maps a stored Workspace to the AddonRequest that made it, from
// the label and annotation the reconciler put on it.
func madeFor(stored cache.Cache) source.TypedSource[mcreconcile.Request] {
	enqueue := func(obj client.Object, q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) {
		cluster := obj.GetLabels()[extensionsv1alpha1.AddonRequestClusterLabel]
		name := obj.GetAnnotations()[extensionsv1alpha1.AddonRequestNameAnnotation]
		if cluster == "" || name == "" {
			return
		}
		q.Add(mcreconcile.Request{
			Request:     reconcile.Request{NamespacedName: types.NamespacedName{Name: name}},
			ClusterName: multicluster.ClusterName(cluster),
		})
	}
	return source.TypedKind[client.Object, mcreconcile.Request](stored, &tenancyv1alpha1.Workspace{}, handler.TypedFuncs[client.Object, mcreconcile.Request]{
		CreateFunc: func(_ context.Context, e event.TypedCreateEvent[client.Object], q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) {
			enqueue(e.Object, q)
		},
		UpdateFunc: func(_ context.Context, e event.TypedUpdateEvent[client.Object], q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) {
			enqueue(e.ObjectNew, q)
		},
		DeleteFunc: func(_ context.Context, e event.TypedDeleteEvent[client.Object], q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) {
			enqueue(e.Object, q)
		},
	})
}

// Start runs the controller until ctx ends.
func (c *Controller) Start(ctx context.Context) error {
	return c.mgr.Start(ctx)
}

// Reconcile brings one AddonRequest to what it asks.
func (c *Controller) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	if req.ClusterName == "" {
		return ctrl.Result{}, nil
	}
	cl, err := c.mgr.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	result, err := c.r.reconcile(ctx, cl.GetClient(), string(req.ClusterName), req.Name)
	if err != nil {
		klog.FromContext(ctx).V(2).Info("The AddonRequest is not reconciled yet; retrying", "cluster", req.ClusterName, "name", req.Name, "err", err.Error())
	}
	return result, err
}
