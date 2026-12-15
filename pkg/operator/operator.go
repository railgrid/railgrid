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

// Package operator is the railgrid operator: a controller-runtime manager on
// the hosting Kubernetes cluster that installs and runs Railgrid from three
// kinds of operator.railgrid.ai, Platform, PlatformAddon and RuntimeCluster,
// and runs the platform services that are not add-ons from a fourth,
// PlatformService.
//
// It is not a kcp add-on and does not use multicluster-runtime: it watches
// one cluster, the one it runs on.
package operator

import (
	"context"
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	operatorv1alpha1 "github.com/railgrid/railgrid/apis/operator/v1alpha1"
	"github.com/railgrid/railgrid/pkg/operator/addon"
	"github.com/railgrid/railgrid/pkg/operator/platform"
	"github.com/railgrid/railgrid/pkg/operator/platform/database"
	"github.com/railgrid/railgrid/pkg/operator/platform/hub"
	"github.com/railgrid/railgrid/pkg/operator/platform/identity"
	"github.com/railgrid/railgrid/pkg/operator/platform/kcp"
	"github.com/railgrid/railgrid/pkg/operator/platform/metering"
	"github.com/railgrid/railgrid/pkg/operator/resources"
	"github.com/railgrid/railgrid/pkg/operator/runtimecluster"
	"github.com/railgrid/railgrid/pkg/operator/service"
)

// LeaderElectionID is the name of the Lease the operator's replicas elect a
// leader with.
const LeaderElectionID = "railgrid-operator.operator.railgrid.ai"

// Options holds configuration for the operator.
type Options struct {
	// MetricsListenAddr is the plain-HTTP Prometheus /metrics listener:
	// controller-runtime's reconcile, workqueue and client metrics plus
	// the Go runtime. Cluster-internal; empty disables it.
	MetricsListenAddr string
	// HealthListenAddr serves /healthz and /readyz for the kubelet's
	// probes. Empty disables it.
	HealthListenAddr string
	// LeaderElect has the replicas elect a leader, so that one of them
	// reconciles. Every controller here writes; it is off only to run a
	// single process outside a cluster.
	LeaderElect bool
	// LeaderElectionNamespace is the namespace of the Lease. Empty, it is
	// the namespace the operator's pod runs in.
	LeaderElectionNamespace string
	// WatchNamespace limits the operator to the Platforms, PlatformAddons
	// and RuntimeClusters of one namespace, and to that namespace's
	// objects. Empty, it watches every namespace.
	WatchNamespace string
	// DefaultVersion is the release a Platform without spec.version runs:
	// the operator's own. The chart sets it to its appVersion.
	DefaultVersion string
}

// NewOptions returns default Options.
func NewOptions() *Options {
	return &Options{
		MetricsListenAddr: ":9090",
		HealthListenAddr:  ":8081",
		LeaderElect:       true,
	}
}

// NewScheme returns the scheme of the kinds the operator reads and writes
// with a typed client: its own, and the core, apps, batch and rbac groups.
// It is the one place a group is registered: the controllers add none.
//
// Gateway API is not in it. The module does not depend on
// sigs.k8s.io/gateway-api, so the routes the operator creates (HTTPRoute,
// BackendTLSPolicy) are unstructured objects, and so are kcp-operator's kinds.
func NewScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(appsv1.AddToScheme(scheme))
	utilruntime.Must(batchv1.AddToScheme(scheme))
	utilruntime.Must(rbacv1.AddToScheme(scheme))
	utilruntime.Must(operatorv1alpha1.AddToScheme(scheme))
	return scheme
}

// Run starts the operator and blocks until ctx ends.
func Run(ctx context.Context, opts *Options) error {
	ctrl.SetLogger(klog.NewKlogr())
	resources.DefaultVersion = opts.DefaultVersion

	cacheOptions := cache.Options{}
	if opts.WatchNamespace != "" {
		cacheOptions.DefaultNamespaces = map[string]cache.Config{opts.WatchNamespace: {}}
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                  NewScheme(),
		Cache:                   cacheOptions,
		Client:                  client.Options{Cache: &client.CacheOptions{DisableFor: UncachedKinds()}},
		Metrics:                 metricsserver.Options{BindAddress: metricsBindAddress(opts.MetricsListenAddr)},
		HealthProbeBindAddress:  opts.HealthListenAddr,
		LeaderElection:          opts.LeaderElect,
		LeaderElectionID:        LeaderElectionID,
		LeaderElectionNamespace: opts.LeaderElectionNamespace,
		// Run returns when the manager stops, and the process exits with
		// it, so the lease is given up on shutdown instead of left to
		// expire: the next replica takes over at once.
		LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		return fmt.Errorf("creating the manager: %w", err)
	}

	if err := SetupControllers(mgr); err != nil {
		return err
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return fmt.Errorf("adding the health check: %w", err)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return fmt.Errorf("adding the readiness check: %w", err)
	}

	klog.FromContext(ctx).Info("Starting railgrid-operator", "leaderElect", opts.LeaderElect, "watchNamespace", opts.WatchNamespace)
	return mgr.Start(ctx)
}

// UncachedKinds are the kinds the operator reads from the API server instead
// of a cache. It creates them, applies them again on every pass and watches
// none of them, so a cache would be a list and a watch of every
// ServiceAccount, Role, RoleBinding, ClusterRoleBinding and volume claim it
// can see, kept for the sake of a few reads by name. Without one the operator needs get on them and
// no list or watch. One that is deleted or changed by hand is brought back by
// the next pass of its owner, and each controller that applies them makes a
// pass at least every few minutes for that (the Platform's resync, the
// PlatformAddon's recheck of kcp).
func UncachedKinds() []client.Object {
	return []client.Object{
		&corev1.ServiceAccount{},
		&rbacv1.Role{},
		&rbacv1.RoleBinding{},
		&rbacv1.ClusterRoleBinding{},
		&corev1.PersistentVolumeClaim{},
	}
}

// SetupControllers registers the operator's controllers with mgr.
func SetupControllers(mgr ctrl.Manager) error {
	deps := platform.Dependencies{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Scheme:    mgr.GetScheme(),
	}
	if err := platform.SetupWithManager(mgr, platform.SubReconcilers{
		Identity: identity.New(deps),
		KCP:      kcp.New(deps),
		Database: database.New(deps),
		Hub:      hub.New(deps),
		Metering: metering.New(deps),
	}); err != nil {
		return fmt.Errorf("setting up the Platform controller: %w", err)
	}
	if err := addon.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("setting up the PlatformAddon controller: %w", err)
	}
	if err := runtimecluster.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("setting up the RuntimeCluster controller: %w", err)
	}
	if err := service.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("setting up the PlatformService controller: %w", err)
	}
	return nil
}

// metricsBindAddress is addr in the form the manager takes: "0" is how it
// spells "no metrics listener".
func metricsBindAddress(addr string) string {
	if addr == "" {
		return "0"
	}
	return addr
}
