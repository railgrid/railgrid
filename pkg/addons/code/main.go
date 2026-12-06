// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// code is the add-on that manages source-code repositories and their access
// on a git host (GitHub today) for a workspace: Connections hold a credential
// for one account, and Repositories, DeployKeys, Collaborators, commits,
// checkouts and pull requests are declared next to them and reconciled onto
// the host.
//
//	code init   install the add-on into its workspace (init.go)
//	code serve  run it (serve.go)
//
// The code is laid out by what each part is to kcp:
//
//	apis/                 the API: the stored kinds and the verbs' request kinds
//	controllers/          the reconcilers of those kinds, over every workspace
//	                      that binds the export
//	virtual-workspaces/   what the add-on serves through kcp: the gate (code),
//	                      the verbs (actions), the mcp resource (mcpserver)
//	                      and the ui resource
//	backend/              the git host behind a Connection
//	utils/                the credential of a Connection (tenant) and the
//	                      transient artifacts kept outside kcp (stores and the
//	                      stores behind it)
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
		err = fmt.Errorf("unknown subcommand\nusage: code init --url URL [--write-kubeconfig FILE] [--write-kubeconfig-secret [NAMESPACE/]NAME] | code serve")
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", command, err)
		stop()
		os.Exit(1)
	}
}
