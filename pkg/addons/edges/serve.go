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
	"flag"
	"fmt"
	"os"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	edgesmodule "github.com/railgrid/railgrid/pkg/addons/edges/module"
	"github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
	"github.com/railgrid/railgrid/pkg/addons/sdk/module"
)

// serveOptions are the switches of `serve`. Each has a flag and an
// environment form; either turns it on.
type serveOptions struct {
	// allowUnverifiedSSHHostKey opens SSH sessions to LinuxServers with no
	// known host key without verifying the server. An edge with a known or
	// pinned key is always verified.
	allowUnverifiedSSHHostKey bool
}

// allowUnverifiedEnvVar is the environment form of
// --allow-unverified-ssh-host-key.
const allowUnverifiedEnvVar = edgesmodule.AllowUnverifiedEnvVar

func parseServeOptions(args []string) (serveOptions, error) {
	var opts serveOptions
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.BoolVar(&opts.allowUnverifiedSSHHostKey, "allow-unverified-ssh-host-key", false,
		"open SSH sessions to LinuxServers with no known host key without verifying the server (env "+allowUnverifiedEnvVar+"=true)")
	if err := fs.Parse(args); err != nil {
		return opts, err
	}
	// A malformed value is refused, not read as false: this switch decides
	// whether SSH sessions verify the server at all, and a typo must not land
	// on a different answer than the one asked for.
	v, err := edgesmodule.ParseAllowUnverified(os.Getenv(allowUnverifiedEnvVar))
	if err != nil {
		return opts, err
	}
	opts.allowUnverifiedSSHHostKey = opts.allowUnverifiedSSHHostKey || v
	return opts, nil
}

// runServe runs the add-on on a server of its own until ctx ends: the
// dedicated placement. The hub runs the same module at /services/edges.
func runServe(ctx context.Context, opts serveOptions) error {
	config, err := loadConfig()
	if err != nil {
		return fmt.Errorf("serve needs the kubeconfig `init --write-kubeconfig` wrote (set RAILGRID_PROVIDER_KUBECONFIG): %w", err)
	}

	// Prometheus metrics on a listener of their own, never the serving port.
	go metrics.Serve(ctx, metrics.ListenFromEnv())

	// The add-on's server is a virtual-workspace root API server, like the
	// hub's, with
	//
	//	/clusters/   what kcp forwards: the verbs (the agents' tunnels among
	//	             them), the mcp resource and the micro-frontend's files
	//	             (ui), authenticated and authorized in the workspace they
	//	             are for
	//
	// and the API server's own /healthz, /livez and /readyz.
	return module.Serve(ctx, edgesmodule.New(edgesmodule.Options{AllowUnverifiedSSHHostKey: opts.allowUnverifiedSSHHostKey}), config, module.ServeOptions{
		Addr:           ":" + envOr("PORT", "8088"),
		KubeconfigPath: os.Getenv("RAILGRID_PROVIDER_KUBECONFIG"),
		CertFile:       os.Getenv("RAILGRID_EDGES_TLS_CERT_FILE"),
		KeyFile:        os.Getenv("RAILGRID_EDGES_TLS_KEY_FILE"),
		// What kcp is known by when it forwards a request (kcp's
		// --virtual-resource-endpoint-client-cert-file): the CA of that
		// certificate. Without it, and TLS, nothing kcp forwards is served.
		ClientCAFile: os.Getenv("RAILGRID_EDGES_KCP_CLIENT_CA_FILE"),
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
