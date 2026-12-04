// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package controllers runs the reconcilers of the code add-on on one
// multicluster manager over the add-on's APIExportEndpointSlice: the manager
// engages every workspace that binds the export, through the export's
// virtual workspace, and each reconciler resolves the workspace's client from
// req.ClusterName. They write, so they run on the leader only: every object
// has one writer however many replicas there are. Verbs, MCP and the pages
// keep serving on every replica.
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

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/collaborator"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/connection"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/deploykey"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/packages"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/pullrequest"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/pullrequestcommand"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/repository"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/repositorybuildstatus"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/repositorycheckout"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/repositorycommit"
	codescheme "github.com/railgrid/railgrid/pkg/addons/code/scheme"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/stores"
	"github.com/railgrid/railgrid/pkg/addons/sdk/apiexportprovider"
	"github.com/railgrid/railgrid/pkg/addons/sdk/leaderelection"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
)

// leaseName is the Lease, in the add-on workspace, the reconcilers are
// elected on.
const leaseName = "code-controllers"

// Start runs the reconcilers under leader election, until ctx
// ends. The manager is rebuilt for each term: a stopped controller-runtime
// manager cannot be started again. ready reports, for the length of each
// term, whether the workspaces are actually being watched.
func Start(ctx context.Context, config *rest.Config, backends *backend.Registry, stores stores.Stores, ready *vwhealth.Readiness) {
	ctrl.SetLogger(klog.NewKlogr())
	logger := klog.Background().WithName("controllers")
	go func() {
		err := leaderelection.Run(ctx, leaderelection.Options{
			Config:    config,
			Namespace: leaderelection.DefaultNamespace,
			Name:      leaseName,
		}, func(term context.Context) {
			if err := run(term, config, backends, stores, ready); err != nil {
				logger.Error(err, "the controller manager exited")
			}
		})
		if err != nil {
			logger.Error(err, "leader election failed; the reconcilers are not running")
		}
	}()
}

// run builds the leader's manager, registers every reconciler on
// it and blocks until the term ends.
func run(ctx context.Context, config *rest.Config, backends *backend.Registry, stores stores.Stores, ready *vwhealth.Readiness) error {
	scheme := codescheme.NewScheme()
	provider, err := apiexportprovider.New(config, codev1alpha1.APIExportName, apiexportprovider.Options{Scheme: scheme})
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
		"connection":            (&connection.Reconciler{Backends: backends}).SetupWithManager,
		"repository":            (&repository.Reconciler{Backends: backends}).SetupWithManager,
		"repositorycommit":      (&repositorycommit.Reconciler{Backends: backends, Bundles: stores.Bundles}).SetupWithManager,
		"repositorycheckout":    (&repositorycheckout.Reconciler{Backends: backends, Bundles: stores.Bundles}).SetupWithManager,
		"deploykey":             (&deploykey.Reconciler{Backends: backends}).SetupWithManager,
		"collaborator":          (&collaborator.Reconciler{Backends: backends}).SetupWithManager,
		"packages":              (&packages.Reconciler{Backends: backends}).SetupWithManager,
		"repositorybuildstatus": (&repositorybuildstatus.Reconciler{Backends: backends}).SetupWithManager,
		"pullrequest":           (&pullrequest.Reconciler{Backends: backends, Snapshots: stores.Snapshots}).SetupWithManager,
		"pullrequestcommand":    (&pullrequestcommand.Reconciler{Backends: backends}).SetupWithManager,
	} {
		if err := setup(mgr); err != nil {
			return fmt.Errorf("%s controller: %w", name, err)
		}
	}
	// Orphan reclamation (file backend only) runs for the leadership term.
	stores.RunSweepers(ctx)
	return mgr.Start(ctx)
}
