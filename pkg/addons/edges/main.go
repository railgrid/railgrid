// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0

// edges is the add-on that connects Kubernetes clusters and Linux servers to
// a workspace: an agent on the edge holds a reverse tunnel open, and kubectl,
// SSH and the kube MCP tools reach the edge through it.
//
//	edges init   install the add-on into its workspace (init.go)
//	edges serve  run it (serve.go)
//
// The code is laid out by what each part is to kcp:
//
//	apis/                 the API: KubernetesCluster, LinuxServer, MacOSServer
//	controllers/          the reconcilers of those kinds
//	virtual-workspaces/   what the add-on serves through kcp: the verbs of an
//	                      edge (edges)
//	agents/               the endpoint agents dial, directly
//	agent/, cmd/agent/    the agent itself, which runs on an edge: its own
//	                      binary, sharing only agentapi/ with the add-on
//	tunnel/               the reverse tunnels, and which replica holds which
//	portal/               the add-on's pages in the console, a micro-frontend
//	                      embedded in the binary and served at /ui/
//	utils/                SSH sessions and WebSocket helpers
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	command, args := "serve", []string(nil)
	if len(os.Args) > 1 {
		command, args = os.Args[1], os.Args[2:]
	}
	var err error
	switch command {
	case "init":
		var opts initOptions
		if opts, err = parseInitOptions(args); err == nil {
			err = runInit(ctx, opts)
		}
	case "serve":
		var opts serveOptions
		if opts, err = parseServeOptions(args); err == nil {
			err = runServe(ctx, opts)
		}
	default:
		err = fmt.Errorf("unknown subcommand\nusage: edges init --url URL [--write-kubeconfig FILE] [--write-kubeconfig-secret [NAMESPACE/]NAME] | edges serve [--allow-unverified-ssh-host-key]")
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", command, err)
		stop()
		os.Exit(1)
	}
}
