// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/go-logr/logr"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	githubbackend "github.com/railgrid/railgrid/pkg/addons/code/backend/github"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/shared"
	codescheme "github.com/railgrid/railgrid/pkg/addons/code/scheme"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/oauthgithub"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/stores"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/tenant"
	"github.com/railgrid/railgrid/pkg/addons/code/virtual-workspaces/actions"
	codevw "github.com/railgrid/railgrid/pkg/addons/code/virtual-workspaces/code"
	"github.com/railgrid/railgrid/pkg/addons/code/virtual-workspaces/mcpserver"
	"github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
	"github.com/railgrid/railgrid/pkg/addons/sdk/readtools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

// runServe runs the add-on until ctx ends: the verbs and the MCP endpoint kcp
// forwards, the pages, and the reconcilers.
func runServe(ctx context.Context) error {
	log := klog.Background().WithName("code")

	config, err := loadConfig()
	if err != nil {
		return fmt.Errorf("serve needs the kubeconfig `init --write-kubeconfig` wrote (set RAILGRID_PROVIDER_KUBECONFIG): %w", err)
	}

	// Prometheus metrics on a listener of their own, never the serving port.
	go metrics.Serve(ctx, metrics.ListenFromEnv())

	// Everything below talks to kcp, and gives up if it cannot when it starts.
	if err := waitForKCP(ctx, log, config); err != nil {
		return err
	}

	// The git hosts behind a Connection. GitHub holds no global credential:
	// every Connection authenticates as its own account.
	backends := backend.NewRegistry()
	if err := backends.Register(githubbackend.New()); err != nil {
		return fmt.Errorf("register github backend: %w", err)
	}

	// The two transient stores (commit bundles, staged git snapshots) are the
	// only state the add-on keeps outside kcp. Which backend they use decides
	// whether the add-on may run more than one replica (utils/stores).
	transient, err := stores.New(ctx)
	if err != nil {
		return fmt.Errorf("transient stores: %w", err)
	}
	log.Info("transient stores", "bundles", transient.Bundles.String(), "snapshots", transient.Snapshots.String())

	// The add-on's reach into the workspaces that bound it, as itself, from
	// every replica: the verbs act through it, and kcp is asked about callers
	// through it. The MCP tools act as the caller instead, with their bearer.
	clusters, err := workspaces.Start(ctx, config, codev1alpha1.APIExportName, codescheme.NewScheme())
	if err != nil {
		return err
	}
	provider := workspaces.NewDynamic(clusters)
	callers, err := mcpserver.CallersFor(config)
	if err != nil {
		return err
	}
	kinds, err := readtools.KindsFromExport(assets, "assets/kcp/apiexport.yaml", codev1alpha1.GroupName, codev1alpha1.Version)
	if err != nil {
		return fmt.Errorf("the add-on's kinds: %w", err)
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
	oauthCfg, oauthOn, err := oauthgithub.FromEnv(os.Getenv("RAILGRID_CONSOLE_URL"), addonName)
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

	codeActions := actions.New(provider, backends)
	codeActions.Credentials = credentials
	codeActions.Bundles = transient.Bundles
	codeActions.Snapshots = transient.Snapshots

	// The add-on's server is a virtual-workspace root API server, like the
	// hub's: what kcp forwards is authenticated and authorized there, in the
	// workspace it is for, before the verbs, the MCP endpoint or the
	// micro-frontend's files are served.
	server, err := virtualworkspace.New(virtualworkspace.Options{
		Name: "code",
		Addr: ":" + envOr("PORT", "8083"),
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			// What kcp forwards: the verbs, the mcp resource and the
			// micro-frontend (ui).
			codevw.VirtualWorkspace(codevw.Options{
				Reviewer:   virtualworkspace.NewReviewer(virtualworkspace.ReviewsFromClusters(clusters)),
				Actions:    codeActions,
				MCP:        mcpserver.NewHandler(mcpserver.Deps{Tenant: callers, Bundles: transient.Bundles, Kinds: kinds}),
				UI:         portalFiles(),
				UIHandlers: oauthFlow.Handlers(),
				Ready:      ready.Check,
			}),
		},
		CertFile: os.Getenv("RAILGRID_CODE_TLS_CERT_FILE"),
		KeyFile:  os.Getenv("RAILGRID_CODE_TLS_KEY_FILE"),
		// What kcp is known by when it forwards a request (kcp's
		// --virtual-resource-endpoint-client-cert-file): the CA of that
		// certificate. Without it, and TLS, nothing kcp forwards is served.
		ClientCAFile: os.Getenv("RAILGRID_CODE_KCP_CLIENT_CA_FILE"),
	})
	if err != nil {
		return err
	}
	return server.Run(ctx)
}

// waitForKCP returns once the add-on's workspace answers, however long that
// takes. It says so while it waits; only ctx ending stops it.
func waitForKCP(ctx context.Context, log logr.Logger, config *rest.Config) error {
	client, err := discovery.NewDiscoveryClientForConfig(config)
	if err != nil {
		return err
	}
	waited := false
	return wait.PollUntilContextCancel(ctx, 2*time.Second, true, func(context.Context) (bool, error) {
		if _, err := client.ServerVersion(); err != nil {
			if !waited {
				log.Info("Waiting for kcp to answer", "address", config.Host, "err", err.Error())
				waited = true
			}
			return false, nil
		}
		if waited {
			log.Info("kcp answers")
		}
		return true, nil
	})
}

// loadConfig is the add-on's own kcp credential, for the add-on workspace:
// RAILGRID_PROVIDER_KUBECONFIG, else KUBECONFIG, else the pod's.
func loadConfig() (*rest.Config, error) {
	for _, name := range []string{"RAILGRID_PROVIDER_KUBECONFIG", "KUBECONFIG"} {
		if path := os.Getenv(name); path != "" {
			return clientcmd.BuildConfigFromFlags("", path)
		}
	}
	return rest.InClusterConfig()
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// addonName is the add-on's name (assets/addon.yaml): where the console serves
// its ui resource, /addons/<name>/ on the console's origin.
const addonName = "code"
