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
	"net/http"
	"os"
	"time"

	"github.com/go-logr/logr"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/controllers"
	"github.com/railgrid/railgrid/pkg/addons/ai/mcpconnect"
	"github.com/railgrid/railgrid/pkg/addons/ai/probe"
	aischeme "github.com/railgrid/railgrid/pkg/addons/ai/scheme"
	aivw "github.com/railgrid/railgrid/pkg/addons/ai/virtual-workspaces/ai"
	"github.com/railgrid/railgrid/pkg/addons/ai/virtual-workspaces/mcpserver"
	"github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
	"github.com/railgrid/railgrid/pkg/addons/sdk/readtools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

// addonName is the add-on's name (assets/addon.yaml).
const addonName = "ai"

// runServe runs the add-on until ctx ends: the verb and the MCP endpoint kcp
// forwards, the pages, and the reconcilers.
func runServe(ctx context.Context) error {
	log := klog.Background().WithName(addonName)

	config, err := loadConfig()
	if err != nil {
		return fmt.Errorf("serve needs the kubeconfig `init --write-kubeconfig` wrote (set RAILGRID_PROVIDER_KUBECONFIG): %w", err)
	}

	// Prometheus metrics on a listener of their own, never the serving port.
	go metrics.Serve(ctx, metrics.ListenFromEnv())

	if err := waitForKCP(ctx, log, config); err != nil {
		return err
	}

	// The add-on's reach into the workspaces that bound it, as itself, from
	// every replica: the verb reads a provider and its Secret through it, and
	// kcp is asked about callers through it. The MCP tools act as the caller.
	clusters, err := workspaces.Start(ctx, config, aiv1alpha1.APIExportName, aischeme.NewScheme())
	if err != nil {
		return err
	}
	callers, err := mcpserver.CallersFor(config)
	if err != nil {
		return err
	}
	kinds, err := readtools.KindsFromExport(assets, "assets/kcp/apiexport.yaml", aiv1alpha1.GroupName, aiv1alpha1.Version)
	if err != nil {
		return fmt.Errorf("the add-on's kinds: %w", err)
	}

	// Ready means this replica is watching every workspace that bound the
	// export and, while it leads, that the reconcilers are too.
	ready := &vwhealth.Readiness{}
	ready.Attach("workspaces", clusters)
	// A provider's base URL is a workspace user's; it is dialed from inside
	// the platform's network, so private addresses are refused unless the
	// add-on was started to allow them (development, e2e).
	allowPrivate := probe.AllowPrivateEndpointsFromEnv()
	if allowPrivate {
		log.Info("Model providers at loopback and private addresses are allowed", "env", probe.EnvAllowPrivateEndpoints)
	}
	controllers.Start(ctx, config, ready, allowPrivate)

	// The add-on's server is a virtual-workspace root API server, like the
	// hub's: what kcp forwards is authenticated and authorized there, in the
	// workspace it is for, before the verb, the MCP endpoint or the
	// micro-frontend's files are served.
	server, err := virtualworkspace.New(virtualworkspace.Options{
		Name: addonName,
		Addr: ":" + envOr("PORT", "8085"),
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			aivw.New(aivw.Options{
				Reviewer:   virtualworkspace.NewReviewer(virtualworkspace.ReviewsFromClusters(clusters)),
				Workspaces: workspaces.NewDynamic(clusters),
				MCP:        mcpserver.NewHandler(callers, kinds),
				UI:         portalFiles(),
				UIHandlers: map[string]http.Handler{
					mcpconnect.CallbackName:       mcpconnect.CallbackHandler(),
					mcpconnect.CallbackScriptName: mcpconnect.CallbackScriptHandler(),
				},
				ConsoleURL: os.Getenv("RAILGRID_CONSOLE_URL"),
				Ready:      ready.Check,
				// The test and oauth verbs dial what their caller wrote.
				AllowPrivateEndpoints: allowPrivate,
			}).VirtualWorkspace(),
		},
		CertFile: os.Getenv("RAILGRID_AI_TLS_CERT_FILE"),
		KeyFile:  os.Getenv("RAILGRID_AI_TLS_KEY_FILE"),
		// What kcp is known by when it forwards a request (kcp's
		// --virtual-resource-endpoint-client-cert-file): the CA of that
		// certificate. Without it, and TLS, nothing kcp forwards is served.
		ClientCAFile: os.Getenv("RAILGRID_AI_KCP_CLIENT_CA_FILE"),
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
