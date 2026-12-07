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

// Package controllers runs the reconcilers of the edges add-on.
//
// Both are multicluster managers over the add-on's APIExportEndpointSlice:
// the manager engages each workspace that binds the export, through the
// export's virtual workspace. They are two managers because they differ in
// how many may run:
//
//   - Clusters only hands out the add-on's clients for a workspace. It
//     reconciles nothing, so it runs on every replica: any replica can hold an agent's
//     tunnel or answer a verb, and both need to reach the edge's workspace.
//   - Start runs the reconcilers, which write. They run on the leader only,
//     so every edge has one writer however many replicas there are.
package controllers

import (
	"context"
	"fmt"

	coordinationv1 "k8s.io/api/coordination/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/controllers/identity"
	"github.com/railgrid/railgrid/pkg/addons/edges/controllers/lifecycle"
	"github.com/railgrid/railgrid/pkg/addons/edges/controllers/sshcredentials"
	edgescheme "github.com/railgrid/railgrid/pkg/addons/edges/scheme"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
	"github.com/railgrid/railgrid/pkg/addons/sdk/apiexportprovider"
	"github.com/railgrid/railgrid/pkg/addons/sdk/leaderelection"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
)

// leaseName is the Lease, in the add-on workspace, the reconcilers are
// elected on.
const leaseName = "edges-controllers"

// Start runs the reconcilers under leader election, until ctx ends. The
// manager is rebuilt for each term: a stopped controller-runtime manager
// cannot be started again.
//
// ready reports, for the length of each term, whether the workspaces are
// actually being watched. Without that a watcher that failed to start would
// leave the add-on looking healthy while no edge ever got a status.
func Start(ctx context.Context, config *rest.Config, conns *tunnel.ConnManager, ready *vwhealth.Readiness) {
	logger := klog.Background().WithName("controllers")
	go func() {
		err := leaderelection.Run(ctx, leaderelection.Options{
			Config:    config,
			Namespace: leaderelection.DefaultNamespace,
			Name:      leaseName,
		}, func(term context.Context) {
			if err := run(term, config, conns, ready); err != nil {
				logger.Error(err, "the controller manager exited")
			}
		})
		if err != nil {
			logger.Error(err, "leader election failed; the reconcilers are not running")
		}
	}()
}

// run builds the leader's manager, registers every reconciler on it and
// blocks until the term ends.
func run(ctx context.Context, config *rest.Config, conns *tunnel.ConnManager, ready *vwhealth.Readiness) error {
	scheme := edgescheme.NewScheme()
	provider, err := apiexportprovider.New(config, edgesv1alpha1.APIExportName, apiexportprovider.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("creating the APIExport provider: %w", err)
	}
	if ready != nil {
		defer ready.Attach("controllers", provider)()
	}

	registryLeases, err := labels.NewRequirement(tunnel.TunnelLeaseLabel, selection.Exists, nil)
	if err != nil {
		return fmt.Errorf("registry lease selector: %w", err)
	}
	skipNameValidation := true
	mgr, err := mcmanager.New(config, provider, manager.Options{
		Scheme:  scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
		// Controller names register process-wide; the manager of a later
		// term must skip that check.
		Controller: ctrlconfig.Controller{SkipNameValidation: &skipNameValidation},
		Cache: cache.Options{
			// The local cache serves one thing: the tunnel registry's Leases
			// (tunnel and presence), in the add-on workspace, which the
			// lifecycle and registry lease reconcilers watch.
			ByObject: map[client.Object]cache.ByObject{
				&coordinationv1.Lease{}: {Label: labels.NewSelector().Add(*registryLeases)},
			},
		},
	})
	if err != nil {
		return fmt.Errorf("creating the controller manager: %w", err)
	}

	for _, kind := range edgesv1alpha1.Connectables {
		if err := identity.SetupWithManager(mgr, kind.GVR, kind.Kind, kind.New); err != nil {
			return fmt.Errorf("%s identity controller: %w", kind.Kind, err)
		}
		if err := lifecycle.SetupWithManager(mgr, kind.GVR, kind.New, conns); err != nil {
			return fmt.Errorf("%s lifecycle controller: %w", kind.Kind, err)
		}
		if _, server := edgesv1alpha1.NewServer(kind.GVR.Resource); server {
			if err := sshcredentials.SetupWithManager(mgr, kind); err != nil {
				return fmt.Errorf("%s SSH credentials controller: %w", kind.Kind, err)
			}
		}
	}
	if err := lifecycle.SetupLeasesWithManager(mgr); err != nil {
		return fmt.Errorf("registry lease controller: %w", err)
	}
	if err := setupUsage(mgr, config); err != nil {
		return fmt.Errorf("usage: %w", err)
	}
	return mgr.Start(ctx)
}
