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

// Package controllers runs the reconcilers of the ai add-on on one
// multicluster manager over the add-on's APIExportEndpointSlice: the manager
// engages every workspace that binds the export, through the export's
// virtual workspace, and each reconciler resolves the workspace's client from
// req.ClusterName. They write status, so they run on the leader only. The
// verb, MCP and the pages keep serving on every replica.
package controllers

import (
	"context"
	"fmt"

	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/controllers/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/controllers/modelprovider"
	"github.com/railgrid/railgrid/pkg/addons/ai/controllers/toolconnection"
	aischeme "github.com/railgrid/railgrid/pkg/addons/ai/scheme"
	"github.com/railgrid/railgrid/pkg/addons/sdk/apiexportprovider"
	"github.com/railgrid/railgrid/pkg/addons/sdk/leaderelection"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
)

// leaseName is the Lease, in the add-on workspace, the reconcilers are
// elected on.
const leaseName = "ai-controllers"

// Start runs the reconcilers under leader election, until ctx ends. The
// manager is rebuilt for each term: a stopped controller-runtime manager
// cannot be started again. ready reports, for the length of each term,
// whether the workspaces are actually being watched. allowPrivateEndpoints
// lets the provider probes dial loopback and private addresses.
func Start(ctx context.Context, config *rest.Config, ready *vwhealth.Readiness, allowPrivateEndpoints bool) {
	ctrl.SetLogger(klog.NewKlogr())
	logger := klog.Background().WithName("controllers")
	go func() {
		err := leaderelection.Run(ctx, leaderelection.Options{
			Config:    config,
			Namespace: leaderelection.DefaultNamespace,
			Name:      leaseName,
		}, func(term context.Context) {
			if err := run(term, config, ready, allowPrivateEndpoints); err != nil {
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
func run(ctx context.Context, config *rest.Config, ready *vwhealth.Readiness, allowPrivateEndpoints bool) error {
	scheme := aischeme.NewScheme()
	provider, err := apiexportprovider.New(config, aiv1alpha1.APIExportName, apiexportprovider.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("creating the APIExport provider: %w", err)
	}
	if ready != nil {
		defer ready.Attach("controllers", provider)()
	}
	skipNameValidation := true
	mgr, err := mcmanager.New(config, provider, manager.Options{
		Scheme:  scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
		// Controller names register process-wide; the manager of a later
		// term must skip that check.
		Controller: ctrlconfig.Controller{SkipNameValidation: &skipNameValidation},
	})
	if err != nil {
		return fmt.Errorf("creating the controller manager: %w", err)
	}
	for name, setup := range map[string]func(mcmanager.Manager) error{
		"modelprovider":  (&modelprovider.Reconciler{AllowPrivateEndpoints: allowPrivateEndpoints}).SetupWithManager,
		"model":          (&model.Reconciler{}).SetupWithManager,
		"toolconnection": (&toolconnection.Reconciler{AllowPrivateEndpoints: allowPrivateEndpoints}).SetupWithManager,
	} {
		if err := setup(mgr); err != nil {
			return fmt.Errorf("%s controller: %w", name, err)
		}
	}
	return mgr.Start(ctx)
}
