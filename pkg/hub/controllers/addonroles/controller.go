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

// Package addonroles reconciles what the hub keeps in each workspace of an
// organization, one workspace at a time: the roles that follow the add-ons
// bound there (tenant-admin, workspace-tools, addon-callers and its
// binding), the claims those bindings accept, the WorkspaceSeeds, and the
// Tokens' binding and Secrets; in an add-on workspace, the authors' role.
// The work itself is pkg/hub/kcp.ReconcileWorkspace.
//
// The workspaces are reached through the hub's own export, hub.railgrid.ai
// in system:controllers, which the `workspace` and `addon` WorkspaceTypes
// bind into every workspace of theirs (and EnsureHubBinding into one made
// before they did). It serves no kind; it claims APIBindings, APIExports and
// Token ServiceAccounts, so its virtual workspace serves them for every
// workspace that binds it, add-on workspaces included. A multicluster manager on the export's endpoint slice
// (pkg/addons/sdk/apiexportprovider, as the add-ons use) engages each
// workspace that binds it, and two controllers watch those kinds in all of
// them, each with workers enough for the fleet:
//
//   - workspace-tokens reconciles a workspace's Tokens
//     (ReconcileWorkspaceTokens) when one of its Token ServiceAccounts
//     changes. It has a queue of its own, so a Token being created never
//     waits behind a fleet-wide pass of the other one.
//   - workspace-roles reconciles the rest (ReconcileWorkspace).
//
// workspace-roles reconciles a workspace, under one key, when
//
//   - any APIBinding in it changes: an add-on bound or unbound (the bind and
//     unbind handlers write the binding and nothing else), a seed's binding
//     Bound, or kcp updating a binding after its export changed (new
//     resources, new claims);
//
//   - an add-on's APIExport changes, is created or is deleted, core or an
//     organization's own, for the workspaces whose add-on binding references
//     an export in that add-on workspace (bindersOf): a resource or a verb
//     added to an export, or a claim it adds or drops, is not something kcp
//     reports on the binding, and an add-on whose API group changed publishes
//     a new export and deletes the old one, which is what moves its bindings
//     to the new one (pkg/hub/kcp syncAddonExports);
//
//   - any WorkspaceSeed changes, for every workspace;
//
//   - a hub starts leading: the first list of every workspace's bindings.
//
// Each workspace fails and is retried on its own. Nothing here walks the
// fleet, except a WorkspaceSeed's deletion, which checks once that every team
// workspace there is is watched before it lets the seed go (PruneSeed).
//
// The same manager keeps the hub's key Secrets in system:controllers
// (Options.Keys): one that is deleted is made again at once.
package addonroles

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/kcp-dev/logicalcluster/v3"
	apisv1alpha1 "github.com/kcp-dev/sdk/apis/apis/v1alpha1"
	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	crcontroller "sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/apiexportprovider"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/hub/leaderelection"
)

// workspaceKey is the one request a workspace is reconciled under: every
// event in it maps to this name, in its cluster, so the queue holds a
// workspace once however many of its objects changed.
const workspaceKey = "workspace"

// Workers: a fleet-wide pass (a seed changed, a hub started leading) queues
// every workspace, and each reconcile is a few dozen kcp calls.
const (
	roleWorkers  = 16
	tokenWorkers = 8
)

// Ops is the slice of *pkg/hub/kcp.Bootstrapper the controller needs.
type Ops interface {
	// ReconcileWorkspace brings what the hub keeps in the workspace of the
	// logical cluster to the workspace's objects.
	ReconcileWorkspace(ctx context.Context, cluster string) error
	// ReconcileWorkspaceTokens brings the Tokens of the workspace of the
	// logical cluster to their ServiceAccounts.
	ReconcileWorkspaceTokens(ctx context.Context, cluster string) error
	// PruneWorkspaceSeed removes what seed created from the workspace of the
	// logical cluster.
	PruneWorkspaceSeed(ctx context.Context, cluster string, seed *managementv1alpha1.WorkspaceSeed) error
	// TeamWorkspaceClusters is the logical cluster of every team workspace.
	TeamWorkspaceClusters(ctx context.Context) ([]string, error)
}

// Options says where the controller reads from.
type Options struct {
	// Hub addresses system:controllers, where the hub export and its
	// endpoint slice are.
	Hub *rest.Config
	// Management addresses system:management, where the WorkspaceSeeds are.
	Management *rest.Config
	// Keys ensures each of the hub's key Secrets in kcp.HubSystemNamespace
	// of system:controllers, by Secret name; run again whenever one changes
	// or goes.
	Keys map[string]func(context.Context) error
}

// Controller reconciles every workspace that binds the hub export.
type Controller struct {
	mgr      mcmanager.Manager
	provider *apiexportprovider.Provider
	ops      Ops
}

// NewScheme is what the controller reads: the bindings, the exports and the
// export endpoint slice of apis.kcp.io, ServiceAccounts and WorkspaceSeeds.
func NewScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(apisv1alpha1.AddToScheme(scheme))
	utilruntime.Must(apisv1alpha2.AddToScheme(scheme))
	utilruntime.Must(managementv1alpha1.AddToScheme(scheme))
	return scheme
}

// New builds the controller. It runs on the leader, under Start.
func New(ops Ops, opts Options) (*Controller, error) {
	if opts.Hub == nil || opts.Management == nil {
		return nil, fmt.Errorf("workspace roles: Hub and Management are required")
	}
	scheme := NewScheme()
	provider, err := apiexportprovider.New(opts.Hub, kcp.HubExportName, apiexportprovider.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("creating the provider of the %s workspaces: %w", kcp.HubExportName, err)
	}
	mgr, err := mcmanager.New(opts.Hub, provider, manager.Options{
		Controller: leaderelection.ControllerOptions(),
		Scheme:     scheme,
		// The hub serves its own /metrics and has no probes here.
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		// In system:controllers itself only the hub's key Secrets.
		Cache: cache.Options{ByObject: map[client.Object]cache.ByObject{
			&corev1.Secret{}: {Namespaces: map[string]cache.Config{kcp.HubSystemNamespace: {}}},
		}},
	})
	if err != nil {
		return nil, fmt.Errorf("creating the workspaces manager: %w", err)
	}
	c := &Controller{mgr: mgr, provider: provider, ops: ops}

	inWorkspace := mchandler.EventHandlerFunc(func(name multicluster.ClusterName, _ cluster.Cluster) mchandler.EventHandler {
		return mchandler.ForCluster(handler.EnqueueRequestsFromMapFunc(func(context.Context, client.Object) []reconcile.Request {
			return []reconcile.Request{{NamespacedName: types.NamespacedName{Name: workspaceKey}}}
		}), name)
	})
	if err := mcbuilder.ControllerManagedBy(mgr).
		Named("workspace-tokens").
		Watches(&corev1.ServiceAccount{}, inWorkspace).
		WithOptions(crcontroller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: tokenWorkers}).
		Complete(mcreconcile.Func(c.reconcileTokens)); err != nil {
		return nil, fmt.Errorf("setting up the workspace tokens controller: %w", err)
	}
	// An export's event reconciles the workspaces bound to an export of its
	// workspace, not the add-on workspace it is in. Its status changes
	// nothing they are given.
	exports := mchandler.EventHandlerFunc(func(name multicluster.ClusterName, _ cluster.Cluster) mchandler.EventHandler {
		return mchandler.TypedEnqueueRequestsFromMapFuncWithClusterPreservation(func(ctx context.Context, _ client.Object) []mcreconcile.Request {
			var bindings apisv1alpha1.APIBindingList
			if err := provider.Lister().List(ctx, &bindings, client.HasLabels{extensionsv1alpha1.AddonLabel}); err != nil {
				klog.FromContext(ctx).Error(err, "Listing the add-on bindings of every workspace", "export cluster", name)
				return nil
			}
			return workspaceRequests(bindersOf(bindings.Items, name))
		})
	})
	b := mcbuilder.ControllerManagedBy(mgr).
		Named("workspace-roles").
		Watches(&apisv1alpha1.APIBinding{}, inWorkspace).
		// An export's status changes for reasons of kcp's own; what the roles
		// follow is its spec. Its annotations count too: touching one is how an
		// operator has every workspace bound to the export reconciled again.
		Watches(&apisv1alpha2.APIExport{}, exports, mcbuilder.WithPredicates(predicate.Or(predicate.GenerationChangedPredicate{}, predicate.AnnotationChangedPredicate{}))).
		WithOptions(crcontroller.TypedOptions[mcreconcile.Request]{MaxConcurrentReconciles: roleWorkers})

	seeds, err := cache.New(opts.Management, cache.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("creating the WorkspaceSeed cache: %w", err)
	}
	if err := mgr.GetLocalManager().Add(seeds); err != nil {
		return nil, err
	}
	b = b.WatchesRawSource(fanout(seeds, &managementv1alpha1.WorkspaceSeed{}, func(context.Context, client.Object) []multicluster.ClusterName {
		return provider.Clusters.ClusterNames()
	}))
	if err := b.Complete(c); err != nil {
		return nil, fmt.Errorf("setting up the workspace roles controller: %w", err)
	}
	if len(opts.Keys) > 0 {
		if err := ctrl.NewControllerManagedBy(mgr.GetLocalManager()).
			Named("hub-keys").
			For(&corev1.Secret{}, builder.WithPredicates(predicate.NewPredicateFuncs(func(o client.Object) bool {
				return o.GetNamespace() == kcp.HubSystemNamespace && opts.Keys[o.GetName()] != nil
			}))).
			WatchesRawSource(source.Func(func(_ context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request]) error {
				// Once at start: a key that is not there has no event.
				for name := range opts.Keys {
					q.Add(reconcile.Request{NamespacedName: types.NamespacedName{Namespace: kcp.HubSystemNamespace, Name: name}})
				}
				return nil
			})).
			Complete(keys(opts.Keys)); err != nil {
			return nil, fmt.Errorf("setting up the hub keys controller: %w", err)
		}
	}
	return c, nil
}

// keys makes again a key Secret of the hub that is not there.
type keys map[string]func(context.Context) error

func (k keys) Reconcile(ctx context.Context, req reconcile.Request) (ctrl.Result, error) {
	ensure := k[req.Name]
	if req.Namespace != kcp.HubSystemNamespace || ensure == nil {
		return ctrl.Result{}, nil
	}
	return ctrl.Result{}, ensure(ctx)
}

// reconcileTokens brings one workspace's Tokens to their ServiceAccounts.
func (c *Controller) reconcileTokens(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	if req.ClusterName == "" {
		return ctrl.Result{}, nil
	}
	if err := c.ops.ReconcileWorkspaceTokens(ctx, string(req.ClusterName)); err != nil {
		klog.FromContext(ctx).V(2).Info("The workspace's Tokens are not reconciled yet; retrying", "cluster", req.ClusterName, "err", err.Error())
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// Start runs the controller until ctx ends.
func (c *Controller) Start(ctx context.Context) error {
	return c.mgr.Start(ctx)
}

// Reconcile brings one workspace to its objects.
func (c *Controller) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	if req.ClusterName == "" {
		// An event of system:controllers itself: no workspace of a tenant.
		return ctrl.Result{}, nil
	}
	logger := klog.FromContext(ctx).WithValues("cluster", req.ClusterName)
	if err := c.ops.ReconcileWorkspace(ctx, string(req.ClusterName)); err != nil {
		logger.V(2).Info("The workspace is not reconciled yet; retrying", "err", err.Error())
		return ctrl.Result{}, err
	}
	logger.V(4).Info("Workspace reconciled")
	return ctrl.Result{}, nil
}

// PruneSeed removes what seed created from every workspace the controller
// watches. It refuses while a workspace endpoint is not being watched, or
// while a team workspace exists that it does not watch (one without the
// hub's binding yet): that workspace would keep what the seed put there.
func (c *Controller) PruneSeed(ctx context.Context, seed *managementv1alpha1.WorkspaceSeed) error {
	return pruneSeed(ctx, c.provider.Check, c.provider.Clusters.ClusterNames, c.ops, seed)
}

func pruneSeed(ctx context.Context, check func() error, clusters func() []multicluster.ClusterName, ops Ops, seed *managementv1alpha1.WorkspaceSeed) error {
	if err := check(); err != nil {
		return fmt.Errorf("not every workspace is watched yet: %w", err)
	}
	engaged := clusters()
	watched := make(map[string]bool, len(engaged))
	for _, name := range engaged {
		watched[string(name)] = true
	}
	all, err := ops.TeamWorkspaceClusters(ctx)
	if err != nil {
		return fmt.Errorf("listing the team workspaces: %w", err)
	}
	var unwatched []string
	for _, cluster := range all {
		if !watched[cluster] {
			unwatched = append(unwatched, cluster)
		}
	}
	if len(unwatched) > 0 {
		sort.Strings(unwatched)
		return fmt.Errorf("%d team workspaces are not watched yet (no hub binding, or not engaged): %s", len(unwatched), strings.Join(unwatched, ", "))
	}
	var errs []error
	for _, name := range engaged {
		if err := ops.PruneWorkspaceSeed(ctx, string(name), seed); err != nil {
			errs = append(errs, fmt.Errorf("workspace %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// bindersOf names the workspaces among bindings' that hold an add-on binding
// of an export in the logical cluster export: the workspaces an event of an
// APIExport there changes. kcp records the cluster of the export a binding
// references once it has bound it; until then the binding's own events are
// what reconcile its workspace. It is matched by cluster rather than by
// export name so that a new export of the add-on (its API group changed)
// reaches the workspaces still bound to the old one.
func bindersOf(bindings []apisv1alpha1.APIBinding, export multicluster.ClusterName) []multicluster.ClusterName {
	var out []multicluster.ClusterName
	seen := map[multicluster.ClusterName]bool{}
	for i := range bindings {
		binding := &bindings[i]
		if binding.Labels[extensionsv1alpha1.AddonLabel] == "" || binding.Status.APIExportClusterName != string(export) {
			continue
		}
		name := multicluster.ClusterName(logicalcluster.From(binding).String())
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// workspaceRequests is the request each of names is reconciled under.
func workspaceRequests(names []multicluster.ClusterName) []mcreconcile.Request {
	out := make([]mcreconcile.Request, 0, len(names))
	for _, name := range names {
		out = append(out, mcreconcile.Request{
			Request:     reconcile.Request{NamespacedName: types.NamespacedName{Name: workspaceKey}},
			ClusterName: name,
		})
	}
	return out
}

// fanout is a source on a cache outside the workspaces: every event of obj
// there reconciles the workspaces affected names.
func fanout(c cache.Cache, obj client.Object, affected func(ctx context.Context, obj client.Object) []multicluster.ClusterName) source.TypedSource[mcreconcile.Request] {
	enqueue := func(ctx context.Context, obj client.Object, q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) {
		for _, req := range workspaceRequests(affected(ctx, obj)) {
			q.Add(req)
		}
	}
	return source.TypedKind[client.Object, mcreconcile.Request](c, obj, handler.TypedFuncs[client.Object, mcreconcile.Request]{
		CreateFunc: func(ctx context.Context, e event.TypedCreateEvent[client.Object], q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) {
			enqueue(ctx, e.Object, q)
		},
		UpdateFunc: func(ctx context.Context, e event.TypedUpdateEvent[client.Object], q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) {
			enqueue(ctx, e.ObjectNew, q)
		},
		DeleteFunc: func(ctx context.Context, e event.TypedDeleteEvent[client.Object], q workqueue.TypedRateLimitingInterface[mcreconcile.Request]) {
			enqueue(ctx, e.Object, q)
		},
	})
}
