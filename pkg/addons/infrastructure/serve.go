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
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/operators"
	infrascheme "github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/scheme"
	infravw "github.com/railgrid/railgrid/pkg/addons/infrastructure/virtual-workspaces/infrastructure"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/virtual-workspaces/mcpserver"
	"github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
	"github.com/railgrid/railgrid/pkg/addons/sdk/readtools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

// runServe runs the add-on until ctx ends: what kcp forwards to it, and the
// reconcilers.
func runServe(ctx context.Context) error {
	log := klog.Background().WithName("infrastructure")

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

	// The add-on's reach into the workspaces that bound it, as itself, from
	// every replica: kcp is asked about callers through it.
	clusters, err := workspaces.Start(ctx, config, infrav1alpha1.APIExportName, infrascheme.NewScheme())
	if err != nil {
		return err
	}

	// Ready means this replica is watching every workspace that bound the
	// export and, while it leads, that the reconcilers are too.
	ready := &vwhealth.Readiness{}
	ready.Attach("workspaces", clusters)
	if err := operators.Start(ctx, config, ready); err != nil {
		return err
	}

	// Callers of the add-on's own workspace are reviewed there directly,
	// everyone else's through the workspaces that bound the export.
	reviews, err := infravw.ReviewsFor(ctx, config, clusters)
	if err != nil {
		return err
	}
	// The verbs on an Instance are forwarded to the runtime cluster, with the
	// runtime's credential, which no caller ever holds.
	runtime, executor, err := runtimeCluster(log)
	if err != nil {
		return err
	}
	catalog, err := dynamic.NewForConfig(config)
	if err != nil {
		return err
	}
	// The workspace's MCP tools act as the caller, with their bearer.
	callers, err := mcpserver.CallersFor(config)
	if err != nil {
		return err
	}
	kinds, err := readtools.KindsFromExport(assets, "assets/kcp/apiexport.yaml", infrav1alpha1.GroupName, infrav1alpha1.Version)
	if err != nil {
		return fmt.Errorf("the add-on's kinds: %w", err)
	}
	// A browser sign-in to a private app is the hub's, asked for as the
	// add-on on kcp's address, where the hub is mounted.
	handoffs, err := infravw.NewHubHandoffs(config)
	if err != nil {
		return err
	}

	// The add-on's server is a virtual-workspace root API server: what kcp
	// forwards is authenticated and authorized there, in the workspace it is
	// for, before it is served.
	server, err := virtualworkspace.New(virtualworkspace.Options{
		Name: "infrastructure",
		Addr: ":" + envOr("PORT", "8084"),
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			infravw.New(infravw.Options{
				Reviewer:   virtualworkspace.NewReviewer(reviews),
				Workspaces: workspaces.NewDynamic(clusters),
				Templates:  infravw.NewTemplates(catalog),
				Runtime:    runtime,
				Executor:   executor,
				Handoffs:   handoffs,
				MCP:        mcpserver.NewHandler(mcpserver.Deps{Tenant: callers, Verbs: callers, Kinds: kinds}),
				UI:         portalFiles(),
				Ready:      ready.Check,
			}).VirtualWorkspace(),
		},
		CertFile: os.Getenv("RAILGRID_INFRASTRUCTURE_TLS_CERT_FILE"),
		KeyFile:  os.Getenv("RAILGRID_INFRASTRUCTURE_TLS_KEY_FILE"),
		// What kcp is known by when it forwards a request (kcp's
		// --virtual-resource-endpoint-client-cert-file): the CA of that
		// certificate. Without it, and TLS, nothing kcp forwards is served.
		ClientCAFile: os.Getenv("RAILGRID_INFRASTRUCTURE_KCP_CLIENT_CA_FILE"),
	})
	if err != nil {
		return err
	}
	return server.Run(ctx)
}

// runtimeCluster is the cluster the Instances run on and exec there. Without
// one both are nil and every verb answers 503: there is nothing to forward to.
func runtimeCluster(log logr.Logger) (infravw.Runtime, infravw.Executor, error) {
	_, config, source, err := operators.RuntimeCluster()
	if err != nil {
		log.Info("No runtime cluster; the verbs answer 503", "reason", err.Error())
		return nil, nil, nil
	}
	runtime, err := infravw.NewRuntime(config)
	if err != nil {
		return nil, nil, fmt.Errorf("runtime cluster client: %w", err)
	}
	executor, err := infravw.NewPersistentExecutor(runtime)
	if err != nil {
		return nil, nil, fmt.Errorf("exec on the runtime cluster: %w", err)
	}
	log.Info("Verbs forward to the runtime cluster", "source", source)
	return runtime, executor, nil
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
