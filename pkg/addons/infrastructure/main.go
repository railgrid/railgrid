// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// infrastructure is the add-on that runs applications and infrastructure from
// a curated catalog: a Template is one entry of it, an Instance a workspace's
// request for one, run on a kro runtime cluster.
//
//	infrastructure init   install the add-on into its workspace (init.go)
//	infrastructure serve  run it (serve.go)
//
// The code is laid out by what each part is to kcp:
//
//	apis/                 the API: Template, Instance and the verbs' request kinds
//	assets/               what init installs, embedded in the binary
//	portal/               the micro-frontend, embedded and served as the ui resource
//	operators/            the reconcilers: Templates in the add-on's workspace,
//	                      Instances in every workspace that binds the export
//	virtual-workspaces/   what kcp forwards: the verbs, mcp and ui
//	                      (infrastructure) and the MCP tools (mcpserver)
//	utils/                what both use: the catalog, the kro backend, the
//	                      runtime's objects and the contracts Templates declare
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	krobackend "github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/backend/kro"
	"github.com/railgrid/railgrid/pkg/version"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// A release build runs the dev agent and the access gate published under
	// its own tag.
	krobackend.SetVersion(version.Version)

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
		err = runServe(ctx)
	default:
		err = fmt.Errorf("unknown subcommand\nusage: infrastructure init --url URL [--write-kubeconfig FILE] [--write-kubeconfig-secret [NAMESPACE/]NAME] | infrastructure serve")
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", command, err)
		stop()
		os.Exit(1)
	}
}
