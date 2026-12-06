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

// Package controllers runs the reconcilers of the apps add-on on one
// multicluster manager over the add-on's APIExportEndpointSlice: the manager
// engages every workspace that binds the export, through the export's
// virtual workspace, and each reconciler resolves the workspace's client from
// req.ClusterName. They write, so they run on the leader only; the verbs keep
// serving on every replica.
//
//	project            a Project's Instances, Repository, pull credentials,
//	                   seeded source, commits and the CI run of its commit
//	development        a Project's working copy synced into its sandbox
//	thumbnail          a Project's thumbnail, of what its preview serves
//	session            a Session's conversation in the assistant store
//	studio             the Studio's shared services and its default model
//	readiness          the Model a Project runs on, and whether its assistant
//	                   can take a turn (status.model, status.conditions)
//	workloadidentity   every Project's ServiceAccount, and the role and binding
//	                   granting it `use` on its Models (sdk/workloadidentity,
//	                   ProjectUses)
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

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	developmentcontroller "github.com/railgrid/railgrid/pkg/addons/apps/controllers/development"
	"github.com/railgrid/railgrid/pkg/addons/apps/controllers/project"
	sessioncontroller "github.com/railgrid/railgrid/pkg/addons/apps/controllers/session"
	"github.com/railgrid/railgrid/pkg/addons/apps/controllers/studio"
	thumbnailcontroller "github.com/railgrid/railgrid/pkg/addons/apps/controllers/thumbnail"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/store"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/apiexportprovider"
	"github.com/railgrid/railgrid/pkg/addons/sdk/leaderelection"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// leaseName is the Lease, in the add-on workspace, the reconcilers are
// elected on.
const leaseName = "apps-controllers"

// ProjectIdentityPrefix starts the name of every Project's ServiceAccount
// (workloadidentity.Name).
const ProjectIdentityPrefix = "project"

// Options is what the reconcilers keep outside kcp.
type Options struct {
	// Files is the projects' working copies, which the Project reconciler
	// commits and deletes with a project.
	Files *appsworkspace.FileStore
	// Store is the add-on's store, whose rows of a project are deleted with
	// it.
	Store store.Store
	// Purge purges a deleted project's assistant conversations and
	// attachments (project.Reconciler.Conversations).
	Purge func(ctx context.Context, cluster, name, uid string) error
	// ActionsExternalURL is where a project's application reaches kcp to
	// call its approved actions (RAILGRID_ACTIONS_EXTERNAL_URL).
	ActionsExternalURL string
	// ActionsCABundle is the PEM bundle the application trusts kcp's
	// certificate with there (integrations.CABundle).
	ActionsCABundle string
	// Development syncs a Project's working copy into its sandbox
	// (development.Syncer). Nil syncs nothing.
	Development developmentcontroller.Syncer
	// Thumbnails takes a Project's thumbnail (thumbnail.Server). Nil takes
	// none.
	Thumbnails thumbnailcontroller.Refresher
	// Conversations is the assistant store a Session's conversation is in
	// (assistant.Conversations). Nil reconciles no Session.
	Conversations sessioncontroller.Conversations
}

// Start runs the reconcilers under leader election, until ctx ends. The
// manager is rebuilt for each term: a stopped controller-runtime manager
// cannot be started again. ready reports, for the length of each term,
// whether the workspaces are actually being watched.
func Start(ctx context.Context, config *rest.Config, ready *vwhealth.Readiness, opts Options) {
	ctrl.SetLogger(klog.NewKlogr())
	logger := klog.Background().WithName("controllers")
	go func() {
		err := leaderelection.Run(ctx, leaderelection.Options{
			Config:    config,
			Namespace: leaderelection.DefaultNamespace,
			Name:      leaseName,
		}, func(term context.Context) {
			if err := run(term, config, ready, opts); err != nil {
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
func run(ctx context.Context, config *rest.Config, ready *vwhealth.Readiness, opts Options) error {
	scheme := appsscheme.NewScheme()
	provider, err := apiexportprovider.New(config, appsv1alpha1.APIExportName, apiexportprovider.Options{Scheme: scheme})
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
		"project": (&project.Reconciler{
			Files: opts.Files, Store: opts.Store, Conversations: opts.Purge,
			Tokens: workloadidentity.NewIdentities(mgr, ProjectIdentityPrefix), ActionsExternalURL: opts.ActionsExternalURL,
			ActionsCABundle: opts.ActionsCABundle,
		}).SetupWithManager,
		"development": (&developmentcontroller.Reconciler{Syncer: opts.Development}).SetupWithManager,
		"thumbnail":   (&thumbnailcontroller.Reconciler{Thumbnails: opts.Thumbnails}).SetupWithManager,
		"session":     (&sessioncontroller.Reconciler{Conversations: opts.Conversations}).SetupWithManager,
		"studio":      (&studio.Reconciler{}).SetupWithManager,
		"readiness":   (&Readiness{Permissions: workloadidentity.NewIdentities(mgr, ProjectIdentityPrefix)}).SetupWithManager,
		"workloadidentity": func(mgr mcmanager.Manager) error {
			return workloadidentity.Setup(mgr, workloadidentity.Options{
				Owner:     &appsv1alpha1.Project{},
				AddonName: appsv1alpha1.Owner,
				Prefix:    ProjectIdentityPrefix,
				Uses:      ProjectUses,
				Watches:   projectUsesWatches,
			})
		},
	} {
		if err := setup(mgr); err != nil {
			return fmt.Errorf("%s controller: %w", name, err)
		}
	}
	if err := setupUsage(mgr, config); err != nil {
		return fmt.Errorf("usage: %w", err)
	}
	return mgr.Start(ctx)
}
