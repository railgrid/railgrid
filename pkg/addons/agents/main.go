// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// agents is the add-on of a workspace's long-running assistants: Agents that
// chat, run on a clock (Schedules) and on events (Webhooks and Triggers),
// talk on Channels, and keep a memory. It builds on the ai add-on, whose
// Models, Skills and ToolConnections an Agent names, and on edges, whose
// machines a harness Agent runs on. The turn loop itself is the shared
// assistant engine's (pkg/addons/ai/assistant).
//
//	agents init   install the add-on into its workspace (init.go)
//	agents serve  run it (serve.go)
//
// The code is laid out by what each part is to kcp:
//
//	apis/                 the API: the stored kinds and the verbs' kinds
//	controllers/          the reconcilers of those kinds, over every workspace
//	                      that binds the export
//	virtual-workspaces/   what the add-on serves through kcp: the verbs and
//	                      the routing (agents), the mcp resource (mcpserver)
//	                      and the ui resource
//	inbound/              the public listener kcp does not route: webhook
//	                      deliveries and chat services' posts
//	engine/               the seam the assistant engine is mounted at
//	runs/, webhooks/,     creating Runs; routing a delivery through Triggers;
//	channels/             talking to chat services
//	store/                the add-on's own tables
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
		err = fmt.Errorf("unknown subcommand\nusage: agents init --url URL [--write-kubeconfig FILE] [--write-kubeconfig-secret [NAMESPACE/]NAME] | agents serve")
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", command, err)
		stop()
		os.Exit(1)
	}
}
