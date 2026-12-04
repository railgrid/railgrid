// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0

// railgrid is the command line: sign in, choose a workspace, and reach what
// is in it. The core commands are package cli; each add-on built in brings
// its own (the edges add-on: "edges" and "ssh").
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	edgescli "github.com/railgrid/railgrid/pkg/addons/edges/cli"
	"github.com/railgrid/railgrid/pkg/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	root := cli.NewRoot(cli.Options{
		Commands:    edgescli.Commands,
		KubeTargets: []func(context.Context, *cli.Workspace) ([]cli.KubeTarget, error){edgescli.KubeTargets},
	})
	if err := root.ExecuteContext(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "railgrid: %v\n", err)
		stop()
		os.Exit(1)
	}
}
