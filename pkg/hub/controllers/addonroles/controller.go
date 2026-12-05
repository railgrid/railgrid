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

// Package addonroles keeps the roles the hub manages in team workspaces, and
// the claims their add-on bindings accept, in step with the add-ons bound
// there.
//
// Binding an add-on writes the workspace's tenant-admin and tools roles from
// the export's resources as they are then. An export that grows a resource
// afterwards (an add-on upgrade adding a verb, or its MCP endpoint) changed
// nothing in the workspace until the next bind or unbind: kcp served the new
// resource and nobody could use it; an export that claims more was refused
// the new claim in every workspace bound before. So the roles and the
// bindings' accepted claims are written again on two
// occasions: when a core add-on's APIExport changes, watched in its own
// workspace, and when a hub starts leading, since an upgrade restarts the
// hub. Both do the same thing, bring every team workspace's roles to its
// bindings, which is idempotent: a change that means nothing costs reads
// and no write.
//
// An organization's own add-on is edited by its authors in a workspace the
// hub does not watch; its workspaces are brought up to date on the next bind,
// unbind or hub start.
package addonroles

import (
	"context"
	"fmt"
	"sync"

	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	"golang.org/x/sync/errgroup"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/railgrid/railgrid/pkg/hub/leaderelection"
)

// Roles is the slice of *pkg/hub/kcp.Bootstrapper the controller needs.
type Roles interface {
	// SyncAllWorkspaceRoles brings every team workspace's roles to its
	// bound add-ons.
	SyncAllWorkspaceRoles(ctx context.Context) error
}

// Controller syncs the roles: once when started, and on every change to a
// core add-on's export.
type Controller struct {
	roles    Roles
	managers map[string]manager.Manager
	syncer   *syncer
}

// New builds the controller. exports is a rest.Config per core add-on,
// addressing the workspace that holds its APIExport.
func New(roles Roles, exports map[string]*rest.Config) (*Controller, error) {
	c := &Controller{roles: roles, managers: map[string]manager.Manager{}, syncer: &syncer{roles: roles}}
	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(apisv1alpha2.AddToScheme(scheme))
	for name, cfg := range exports {
		mgr, err := manager.New(cfg, manager.Options{
			Controller: leaderelection.ControllerOptions(),
			Scheme:     scheme,
			// The hub serves its own /metrics and has no probes here.
			Metrics:                metricsserver.Options{BindAddress: "0"},
			HealthProbeBindAddress: "0",
		})
		if err != nil {
			return nil, fmt.Errorf("creating the manager for add-on %s: %w", name, err)
		}
		if err := builder.ControllerManagedBy(mgr).
			Named("addon-roles-" + name).
			For(&apisv1alpha2.APIExport{}).
			Complete(&reconciler{syncer: c.syncer, addon: name}); err != nil {
			return nil, fmt.Errorf("setting up the export watch of add-on %s: %w", name, err)
		}
		c.managers[name] = mgr
	}
	return c, nil
}

// Start syncs every workspace once, then watches the core add-ons' exports
// until ctx ends.
func (c *Controller) Start(ctx context.Context) error {
	if err := c.syncer.sync(ctx); err != nil {
		klog.FromContext(ctx).Error(err, "Syncing workspace roles at start failed for some workspaces")
	}
	group, ctx := errgroup.WithContext(ctx)
	for name, mgr := range c.managers {
		group.Go(func() error {
			if err := mgr.Start(ctx); err != nil {
				return fmt.Errorf("the export watch of add-on %s: %w", name, err)
			}
			return nil
		})
	}
	return group.Wait()
}

// syncer runs one sync at a time. A request that arrives during a sync runs
// another one after it, once, whatever the number of requests: each sync
// reads the state as it is then.
type syncer struct {
	roles   Roles
	mu      sync.Mutex
	running bool
	pending bool
}

func (s *syncer) sync(ctx context.Context) error {
	s.mu.Lock()
	if s.running {
		s.pending = true
		s.mu.Unlock()
		return nil
	}
	s.running = true
	s.mu.Unlock()
	var err error
	for {
		err = s.roles.SyncAllWorkspaceRoles(ctx)
		s.mu.Lock()
		if !s.pending || ctx.Err() != nil {
			s.running = false
			s.mu.Unlock()
			return err
		}
		s.pending = false
		s.mu.Unlock()
	}
}

// reconciler syncs every workspace when a core add-on's export changes.
type reconciler struct {
	syncer *syncer
	addon  string
}

func (r *reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := klog.FromContext(ctx).WithValues("addon", r.addon, "export", req.Name)
	if err := r.syncer.sync(ctx); err != nil {
		logger.Error(err, "Syncing workspace roles failed for some workspaces; retrying")
		return ctrl.Result{}, err
	}
	logger.V(2).Info("Workspace roles follow the add-on's export")
	return ctrl.Result{}, nil
}
