// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0

// railgrid-agent runs on an edge and connects it to a workspace: it dials its
// edge's proxy verb through kcp and holds a reverse tunnel open (package
// agent).
//
//	railgrid-agent --credential <the edge's agent credential>
//
// The credential is the edge's own, read from its agent-credential verb (the
// console puts it in the command). It says where kcp is and which edge this
// is, a Kubernetes cluster, a Linux server, a Mac, or a Windows host, and works
// for as long as the edge exists. The same binary serves all four; on macOS
// and Windows it runs as the user whose harnesses it offers.
//
//	railgrid-agent runner --harness claude --config ... --state-dir ...
//
// is the runner of one coding harness (runner/runnercli): the child a server's
// agent supervises for each harness it offers. Nobody starts it by hand.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/agent"
	"github.com/railgrid/railgrid/pkg/addons/edges/agent/harnessplane"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/runnercli"
	"github.com/railgrid/railgrid/pkg/version"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "runner" {
		if err := runnercli.Command(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "railgrid-agent runner: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "harness" {
		if err := agent.HarnessCommand(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "railgrid-agent harness: %v\n", err)
			os.Exit(1)
		}
		return
	}
	opts := agent.Options{
		Credential: os.Getenv("RAILGRID_AGENT_CREDENTIAL"),
		StateDir:   os.Getenv("RAILGRID_AGENT_STATE_DIR"),
		Version:    version.Version,
		Harness:    os.Getenv("RAILGRID_AGENT_HARNESS"),
		RunnerUser: os.Getenv("RAILGRID_AGENT_RUNNER_USER"),
	}
	fs := flag.NewFlagSet("railgrid-agent", flag.ExitOnError)
	klog.InitFlags(fs)
	fs.StringVar(&opts.Credential, "credential", opts.Credential, "the edge's agent credential, from the edge's page in the console (env RAILGRID_AGENT_CREDENTIAL)")
	fs.StringVar(&opts.StateDir, "state-dir", opts.StateDir, "server, Mac, or Windows: where the agent keeps the SSH key it generates, the last spec.harness it saw and, running them as itself, its harness runners (default ~/.railgrid; env RAILGRID_AGENT_STATE_DIR)")
	fs.BoolVar(&opts.InsecureSkipTLSVerify, "insecure-skip-tls-verify", false, "do not verify kcp's certificate (development only)")
	fs.StringVar(&opts.Kubeconfig, "kubeconfig", "", "kubernetes: the cluster to serve (default: the one the agent runs in, else the default kubeconfig)")
	fs.IntVar(&opts.SSHPort, "ssh-port", 22, "server, Mac, or Windows: the local port sshd (on a Mac, Remote Login; on Windows, OpenSSH Server) listens on")
	fs.StringVar(&opts.SSHUser, "ssh-user", "", "server, Mac, or Windows: the user SSH sessions log in as (default: the user the agent runs as)")
	fs.StringVar(&opts.SSHPassword, "ssh-password", os.Getenv("RAILGRID_AGENT_SSH_PASSWORD"), "server, Mac, or Windows: that user's password (env RAILGRID_AGENT_SSH_PASSWORD)")
	fs.StringVar(&opts.SSHPrivateKeyPath, "ssh-private-key", "", "server, Mac, or Windows: a private key that user accepts (default without a password: one the agent generates and authorizes)")
	fs.StringVar(&opts.Harness, "harness", opts.Harness, "server, Mac, or Windows: the coding harnesses this machine offers until its edge says otherwise: \"auto\" (default: every one installed), \"none\", or a comma-separated list of "+
		strings.Join(harnessplane.Names, ",")+"; only SEEDS spec.harness, which wins (env RAILGRID_AGENT_HARNESS)")
	fs.StringVar(&opts.RunnerUser, "runner-user", opts.RunnerUser, "server, Mac, or Windows: the non-root account harness runners run as (default: a root agent creates "+agent.DefaultRunnerUser+
		" on Linux and needs an existing account named on a Mac, any other runs them as itself; on Windows, must run non-elevated; env RAILGRID_AGENT_RUNNER_USER)")
	_ = fs.Parse(os.Args[1:])

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := runWithServiceSupport(ctx, opts); err != nil {
		fmt.Fprintf(os.Stderr, "railgrid-agent: %v\n", err)
		stop()
		os.Exit(1)
	}
}
