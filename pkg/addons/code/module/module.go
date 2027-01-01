// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package module is the code add-on as a module.Module: what `code serve`
// runs on a server of its own, and what the hub runs at /services/code.
package module

import (
	"context"
	"fmt"
	"maps"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/klog/v2"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/assets"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	githubbackend "github.com/railgrid/railgrid/pkg/addons/code/backend/github"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/shared"
	"github.com/railgrid/railgrid/pkg/addons/code/portal"
	codescheme "github.com/railgrid/railgrid/pkg/addons/code/scheme"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/githubapp"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/oauthgithub"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/stores"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/tenant"
	"github.com/railgrid/railgrid/pkg/addons/code/virtual-workspaces/actions"
	codevw "github.com/railgrid/railgrid/pkg/addons/code/virtual-workspaces/code"
	"github.com/railgrid/railgrid/pkg/addons/code/virtual-workspaces/mcpserver"
	"github.com/railgrid/railgrid/pkg/addons/sdk/module"
	"github.com/railgrid/railgrid/pkg/addons/sdk/readtools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

// Name is the add-on's name (assets/addon.yaml).
const Name = "code"

// Code is the code add-on.
type Code struct{}

// New is the code add-on as a module.
func New() module.Module { return Code{} }

// Name is the add-on's name.
func (Code) Name() string { return Name }

// Start runs the reconcilers and the workspaces' watches until ctx ends, and
// returns the verbs, the MCP endpoint and the pages to serve.
func (Code) Start(ctx context.Context, opts module.Options) (module.Mount, error) {
	log := klog.Background().WithName(Name)
	config := opts.Config

	if err := module.WaitForKCP(ctx, log, config); err != nil {
		return module.Mount{}, err
	}

	// The git hosts behind a Connection. GitHub holds no global credential:
	// every Connection authenticates as its own account.
	backends := backend.NewRegistry()
	if err := backends.Register(githubbackend.New()); err != nil {
		return module.Mount{}, fmt.Errorf("register github backend: %w", err)
	}

	// The two transient stores (commit bundles, staged git snapshots) are the
	// only state the add-on keeps outside kcp. Which backend they use decides
	// whether the add-on may run more than one replica (utils/stores).
	// TODO(module): stores.New reads CODE_* from the process environment.
	transient, err := stores.New(ctx)
	if err != nil {
		return module.Mount{}, fmt.Errorf("transient stores: %w", err)
	}
	log.Info("transient stores", "bundles", transient.Bundles.String(), "snapshots", transient.Snapshots.String())

	// The add-on's reach into the workspaces that bound it, as itself, from
	// every replica: the verbs act through it, and kcp is asked about callers
	// through it. The MCP tools act as the caller instead, with their bearer.
	clusters, err := workspaces.Start(ctx, config, codev1alpha1.APIExportName, codescheme.NewScheme())
	if err != nil {
		return module.Mount{}, err
	}
	provider := workspaces.NewDynamic(clusters)
	callers, err := mcpserver.CallersFor(config)
	if err != nil {
		return module.Mount{}, err
	}
	kinds, err := readtools.KindsFromExport(assets.KCP, "kcp/apiexport.yaml", codev1alpha1.GroupName, codev1alpha1.Version)
	if err != nil {
		return module.Mount{}, fmt.Errorf("the add-on's kinds: %w", err)
	}

	// Ready means this replica is watching every workspace that bound the
	// export and, while it leads, that the reconcilers are too. A replica
	// whose watches are dead is alive and not ready.
	ready := &vwhealth.Readiness{}
	ready.Attach("workspaces", clusters)
	controllers.Start(ctx, config, backends, transient, ready)

	// "Connect with GitHub": GitHub's OAuth web flow, served as objects of
	// the ui resource, which the console reaches on its own origin. Off
	// (token paste only) unless GITHUB_OAUTH_CLIENT_ID and _SECRET are set.
	oauthCfg, oauthOn, err := oauthgithub.FromEnv(opts.Env("RAILGRID_CONSOLE_URL"), Name)
	if err != nil {
		log.Error(err, "GitHub OAuth configuration invalid; Connect with GitHub is off")
	} else if oauthOn {
		log.Info("Connect with GitHub is on", "callback", oauthCfg.RedirectURL)
	}
	oauthFlow := oauthgithub.New(oauthCfg, oauthOn && err == nil)
	// An OAuth App with expiring user tokens issues 8h tokens; every
	// credential read renews them with the app's refresh grant.
	credentials := tenant.CredentialResolver{}
	if cfg := oauthFlow.OAuth2Config(); cfg != nil {
		credentials.OAuth = &tenant.OAuthRefresher{Config: cfg}
	}
	shared.Credentials = credentials

	// The pages' two popup flows with GitHub: signing in, and creating a
	// GitHub App, which needs no configuration.
	uiHandlers := oauthFlow.Handlers()
	maps.Copy(uiHandlers, githubapp.New("").Handlers())

	codeActions := actions.New(provider, backends)
	codeActions.Credentials = credentials
	codeActions.Bundles = transient.Bundles
	codeActions.Snapshots = transient.Snapshots

	return module.Mount{
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			// What kcp forwards: the verbs, the mcp resource and the
			// micro-frontend (ui).
			codevw.VirtualWorkspace(codevw.Options{
				Reviewer:   virtualworkspace.NewReviewer(virtualworkspace.ReviewsFromClusters(clusters)),
				Actions:    codeActions,
				MCP:        mcpserver.NewHandler(mcpserver.Deps{Tenant: callers, Bundles: transient.Bundles, Kinds: kinds}),
				UI:         portal.Files(),
				UIHandlers: uiHandlers,
				Ready:      ready.Check,
				PathPrefix: opts.PathPrefix,
			}),
		},
	}, nil
}
