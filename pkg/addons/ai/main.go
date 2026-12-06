// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// ai is the add-on that holds a workspace's model machinery, for every add-on
// that runs an assistant (agents, apps): ModelProviders say where models are
// served and with what key, Models are what an agent or an app selects,
// Skills are reusable instructions and ToolConnections are tool sources an
// assistant may be granted. Other add-ons use a Model through resolve/.
//
//	ai init   install the add-on into its workspace (init.go)
//	ai serve  run it (serve.go)
//
// The code is laid out by what each part is to kcp:
//
//	apis/                 the API: the stored kinds and the verb's request kind
//	controllers/          the reconcilers of those kinds, over every workspace
//	                      that binds the export
//	virtual-workspaces/   what the add-on serves through kcp: the verb and the
//	                      routing (ai), the mcp resource (mcpserver) and the
//	                      ui resource
//	probe/                a provider's credential and the models it serves
//	resolve/              a Model, made ready to call, for other add-ons
//	portal/               the add-on's pages in the console, a micro-frontend
//	                      embedded in the binary and served as the ui resource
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
		err = runServe(ctx)
	default:
		err = fmt.Errorf("unknown subcommand\nusage: ai init --url URL [--write-kubeconfig FILE] [--write-kubeconfig-secret [NAMESPACE/]NAME] | ai serve")
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", command, err)
		stop()
		os.Exit(1)
	}
}
