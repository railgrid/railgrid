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

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	agentsmodule "github.com/railgrid/railgrid/pkg/addons/agents/module"
	"github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
	"github.com/railgrid/railgrid/pkg/addons/sdk/module"
)

// addonName is the add-on's name (assets/addon.yaml).
const addonName = agentsmodule.Name

// runServe runs the add-on on a server of its own until ctx ends: the
// dedicated placement. The hub runs the same module at /services/agents.
func runServe(ctx context.Context) error {
	config, err := loadConfig()
	if err != nil {
		return fmt.Errorf("serve needs the kubeconfig `init --write-kubeconfig` wrote (set RAILGRID_PROVIDER_KUBECONFIG): %w", err)
	}

	// Prometheus metrics on a listener of their own, never the serving port.
	go metrics.Serve(ctx, metrics.ListenFromEnv())

	// The add-on's server is a virtual-workspace root API server, like the
	// hub's: what kcp forwards is authenticated and authorized there, in the
	// workspace it is for, before a verb, the MCP endpoint or the
	// micro-frontend's files are served. The public listener for webhooks
	// and channels runs beside it.
	return module.Serve(ctx, agentsmodule.New(), config, module.ServeOptions{
		Addr:           ":" + envOr("PORT", "8089"),
		KubeconfigPath: os.Getenv("RAILGRID_PROVIDER_KUBECONFIG"),
		CertFile:       os.Getenv("RAILGRID_AGENTS_TLS_CERT_FILE"),
		KeyFile:        os.Getenv("RAILGRID_AGENTS_TLS_KEY_FILE"),
		// What kcp is known by when it forwards a request (kcp's
		// --virtual-resource-endpoint-client-cert-file): the CA of that
		// certificate. Without it, and TLS, nothing kcp forwards is served.
		ClientCAFile: os.Getenv("RAILGRID_AGENTS_KCP_CLIENT_CA_FILE"),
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
