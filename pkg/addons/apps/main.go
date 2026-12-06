// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// apps is the add-on behind App Studio: Projects, each an application built
// with an AI assistant from an infrastructure Template, its source in a code
// Repository, run on infrastructure Instances, acting as a ServiceAccount of
// its own; Sessions, the conversations about it; and the workspace's Studio,
// the services every project shares. It requires the ai, infrastructure and
// code add-ons and uses them through their APIs, as itself.
//
//	apps init   install the add-on into its workspace (init.go)
//	apps serve  run it (serve.go)
//
// The code is laid out by what each part is to kcp:
//
//	apis/                 the API: the stored kinds
//	controllers/          the reconcilers of those kinds, over every workspace
//	                      that binds the export
//	virtual-workspaces/   what the add-on serves through kcp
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
		err = fmt.Errorf("unknown subcommand\nusage: apps init --url URL [--write-kubeconfig FILE] [--write-kubeconfig-secret [NAMESPACE/]NAME] | apps serve")
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", command, err)
		stop()
		os.Exit(1)
	}
}
