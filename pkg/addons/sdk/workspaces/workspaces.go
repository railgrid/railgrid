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

// Package workspaces is an add-on's reach into the workspaces that bound its
// APIExport, as itself: a multicluster manager over the export's endpoint
// slice that engages each of them through the export's virtual workspace,
// and reconciles nothing. Every replica runs one, so any replica can serve a
// request for any workspace; the reconcilers run on a manager of their own,
// on the leader.
package workspaces

import (
	"context"
	"fmt"
	"sync"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	"github.com/railgrid/railgrid/pkg/addons/sdk/apiexportprovider"
)

// Clusters is what hands out one workspace's clients, as the add-on: the
// manager Start returns, or a fake in tests.
type Clusters interface {
	GetCluster(ctx context.Context, name multicluster.ClusterName) (cluster.Cluster, error)
}

// Manager engages every workspace bound to the export. Its Check is the
// add-on's readiness on every replica: whether the export's endpoint slice
// has been seen and every virtual-workspace endpoint it publishes is being
// watched (apiexportprovider.Provider.Check).
type Manager struct {
	mcmanager.Manager
	provider *apiexportprovider.Provider
}

// Check reports why the workspaces are not being watched, or nil.
func (m *Manager) Check() error { return m.provider.Check() }

// Start runs the manager that engages every workspace bound to exportName,
// until ctx ends, and returns it. config is the add-on's own, for its
// workspace.
func Start(ctx context.Context, config *rest.Config, exportName string, scheme *runtime.Scheme) (*Manager, error) {
	return StartWith(ctx, config, exportName, apiexportprovider.Options{Scheme: scheme})
}

// StartWith is Start with the APIExport provider's options, for an add-on
// that watches its export's endpoints differently (EndpointCAData). Its
// Scheme is the manager's too.
func StartWith(ctx context.Context, config *rest.Config, exportName string, opts apiexportprovider.Options) (*Manager, error) {
	ctrl.SetLogger(klog.NewKlogr())
	scheme := opts.Scheme
	provider, err := apiexportprovider.New(config, exportName, opts)
	if err != nil {
		return nil, fmt.Errorf("creating the APIExport provider: %w", err)
	}
	mgr, err := mcmanager.New(config, provider, manager.Options{
		Scheme:  scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
		// Nothing here watches the add-on's own workspace.
		Cache: cache.Options{ByObject: map[client.Object]cache.ByObject{}},
	})
	if err != nil {
		return nil, fmt.Errorf("creating the workspaces manager: %w", err)
	}
	go func() {
		if err := mgr.Start(ctx); err != nil {
			klog.Background().Error(err, "the workspaces manager exited")
		}
	}()
	return &Manager{Manager: mgr, provider: provider}, nil
}

// Dynamic hands out dynamic clients acting as the add-on in one workspace,
// for code that works with unstructured objects.
type Dynamic struct {
	clusters Clusters
	mu       sync.Mutex
	clients  map[string]dynamicClient
}

type dynamicClient struct {
	config *rest.Config
	client dynamic.Interface
}

// NewDynamic builds dynamic clients out of clusters.
func NewDynamic(clusters Clusters) *Dynamic {
	return &Dynamic{clusters: clusters, clients: map[string]dynamicClient{}}
}

// For is a dynamic client acting as the add-on in the workspace cluster. A
// workspace that has not bound the export, or is not engaged yet, is an
// error.
func (d *Dynamic) For(ctx context.Context, name string) (dynamic.Interface, error) {
	client, _, err := d.ForConfig(ctx, name)
	return client, err
}

// ForConfig is For and the client configuration it is built on: the export's
// virtual workspace, addressed at the workspace, as the add-on. The
// configuration is a copy, the caller's to change.
func (d *Dynamic) ForConfig(ctx context.Context, name string) (dynamic.Interface, *rest.Config, error) {
	ws, err := d.clusters.GetCluster(ctx, multicluster.ClusterName(name))
	if err != nil {
		return nil, nil, fmt.Errorf("workspace %s: %w", name, err)
	}
	config := ws.GetConfig()
	d.mu.Lock()
	defer d.mu.Unlock()
	// A workspace engaged again comes with a new config; its client is
	// rebuilt with it.
	if cached, ok := d.clients[name]; ok && cached.config == config {
		return cached.client, rest.CopyConfig(config), nil
	}
	client, err := dynamic.NewForConfig(config)
	if err != nil {
		return nil, nil, err
	}
	d.clients[name] = dynamicClient{config: config, client: client}
	return client, rest.CopyConfig(config), nil
}
