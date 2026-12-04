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
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"strings"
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
	"github.com/railgrid/railgrid/pkg/addons/code/utils/commandhook"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/oauthgithub"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/stores"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/tenant"
	"github.com/railgrid/railgrid/pkg/addons/code/virtual-workspaces/actions"
	codevw "github.com/railgrid/railgrid/pkg/addons/code/virtual-workspaces/code"
	"github.com/railgrid/railgrid/pkg/addons/code/virtual-workspaces/mcpserver"
	"github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

// runServe runs the add-on until ctx ends: the verbs and the MCP endpoint kcp
// forwards, the pages, the two routes reached directly (the GitHub OAuth
// popup and the GitHub webhook), and the reconcilers.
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

	// Ready means this process can reach the export's virtual workspace and,
	// while it leads, that the reconcilers are watching the workspaces.
	ready := &vwhealth.Readiness{}
	go vwhealth.Watch(ctx, config, codev1alpha1.APIExportName, ready, vwhealth.DefaultInterval)
	controllers.Start(ctx, config, backends, transient, ready)

	// The GitHub "Connect" popup. Off (token paste only) unless GITHUB_OAUTH_*
	// is set; the pages read config.json and show the button only when on.
	oauthCfg, oauthEnabled, oauthErr := oauthgithub.FromEnv()
	if oauthErr != nil {
		log.Error(oauthErr, "GitHub OAuth configuration invalid; Connect with GitHub is off")
	} else if oauthEnabled {
		log.Info("GitHub OAuth connect enabled", "callback", oauthCfg.RedirectURL)
	}
	oauthHandler := oauthgithub.NewHandler(oauthCfg, oauthEnabled && oauthErr == nil)
	// An OAuth App with expiring user tokens issues 8h access tokens; every
	// credential read renews them with the app's refresh grant.
	credentials := tenant.CredentialResolver{}
	if cfg := oauthHandler.OAuth2Config(); cfg != nil {
		credentials.OAuth = &tenant.OAuthRefresher{Config: cfg}
	}
	shared.Credentials = credentials
	oauthRoutes := http.NewServeMux()
	oauthHandler.Mount(oauthRoutes)

	codeActions := actions.New(provider, backends)
	codeActions.Credentials = credentials
	codeActions.Bundles = transient.Bundles
	codeActions.Snapshots = transient.Snapshots

	// The add-on's server is a virtual-workspace root API server, like the
	// hub's: what kcp forwards is authenticated and authorized there, in the
	// workspace it is for, before the verbs or the MCP endpoint see it. The
	// rest of the surface authenticates its own callers.
	server, err := virtualworkspace.New(virtualworkspace.Options{
		Name: "code",
		Addr: ":" + envOr("PORT", "8083"),
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			// What kcp forwards: the verbs, and the mcp resource.
			codevw.VirtualWorkspace(codevw.Options{
				Reviewer: virtualworkspace.NewReviewer(virtualworkspace.ReviewsFromClusters(clusters)),
				Actions:  codeActions,
				MCP:      mcpserver.NewHandler(mcpserver.Deps{Tenant: callers, Bundles: transient.Bundles}),
				Ready:    ready.Check,
			}),
			// The "Connect with GitHub" popup, reached by a browser.
			virtualworkspace.Handler("code-oauth", "/oauth/github", oauthRoutes),
			// GitHub's webhook deliveries, verified by their signature.
			virtualworkspace.Handler("code-webhooks", "/webhooks/github", commandhook.Handler(provider)),
			// The micro-frontend, fetched by the hub for the console.
			virtualworkspace.Handler("code-ui", uiRoot, uiHandler(portalFiles(), uiConfig{OAuth: oauthHandler.UI()})),
		},
		CertFile: os.Getenv("RAILGRID_CODE_TLS_CERT_FILE"),
		KeyFile:  os.Getenv("RAILGRID_CODE_TLS_KEY_FILE"),
	})
	if err != nil {
		return err
	}
	return server.Run(ctx)
}

// uiRoot is where the server serves the micro-frontend. The hub fetches it
// from here for the console (the Addon's spec.ui.url); nobody else needs to.
const uiRoot = "/ui"

// uiConfigFile is the one file of the micro-frontend that is not built: what
// this installation tells its pages.
const uiConfigFile = "config.json"

// uiConfig is uiConfigFile. Like the rest of the micro-frontend it is public,
// so it holds nothing an anonymous caller may not know.
type uiConfig struct {
	// OAuth says whether "Connect with GitHub" is on, and where the popup
	// starts.
	OAuth oauthgithub.UIConfig `json:"oauth"`
}

// uiHandler serves the micro-frontend's files, and only files: they are
// public, the same for every caller.
func uiHandler(files fs.FS, config uiConfig) http.Handler {
	server := http.StripPrefix(uiRoot+"/", http.FileServerFS(files))
	configJSON, _ := json.Marshal(config)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, uiRoot+"/")
		if name == uiConfigFile && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(configJSON)
			return
		}
		if info, err := fs.Stat(files, name); err != nil || info.IsDir() || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			http.NotFound(w, r)
			return
		}
		server.ServeHTTP(w, r)
	})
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
