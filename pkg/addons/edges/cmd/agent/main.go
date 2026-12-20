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
// is, a Kubernetes cluster, a Linux server or a Mac, and works for as long as
// the edge exists. The same binary serves all three; on a Mac it is built for
// darwin and runs as the user whose harnesses it offers.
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
		Credential:         os.Getenv("RAILGRID_AGENT_CREDENTIAL"),
		StateDir:           os.Getenv("RAILGRID_AGENT_STATE_DIR"),
		Version:            version.Version,
		Harness:            os.Getenv("RAILGRID_AGENT_HARNESS"),
		RunnerUser:         os.Getenv("RAILGRID_AGENT_RUNNER_USER"),
		AllowedFolderRoots: splitCommaEnv(os.Getenv("RAILGRID_AGENT_ALLOWED_FOLDER_ROOTS")),
	}
	fs := flag.NewFlagSet("railgrid-agent", flag.ExitOnError)
	klog.InitFlags(fs)
	fs.StringVar(&opts.Credential, "credential", opts.Credential, "the edge's agent credential, from the edge's page in the console (env RAILGRID_AGENT_CREDENTIAL)")
	fs.StringVar(&opts.StateDir, "state-dir", opts.StateDir, "server or Mac: where the agent keeps the SSH key it generates, the last spec.harness it saw and, running them as itself, its harness runners (default ~/.railgrid; env RAILGRID_AGENT_STATE_DIR)")
	fs.BoolVar(&opts.InsecureSkipTLSVerify, "insecure-skip-tls-verify", false, "do not verify kcp's certificate (development only)")
	fs.StringVar(&opts.Kubeconfig, "kubeconfig", "", "kubernetes: the cluster to serve (default: the one the agent runs in, else the default kubeconfig)")
	fs.IntVar(&opts.SSHPort, "ssh-port", 22, "server or Mac: the local port sshd (on a Mac, Remote Login) listens on")
	fs.StringVar(&opts.SSHUser, "ssh-user", "", "server or Mac: the user SSH sessions log in as (default: the user the agent runs as)")
	fs.StringVar(&opts.SSHPassword, "ssh-password", os.Getenv("RAILGRID_AGENT_SSH_PASSWORD"), "server or Mac: that user's password (env RAILGRID_AGENT_SSH_PASSWORD)")
	fs.StringVar(&opts.SSHPrivateKeyPath, "ssh-private-key", "", "server or Mac: a private key that user accepts (default without a password: one the agent generates and authorizes)")
	fs.StringVar(&opts.Harness, "harness", opts.Harness, "server or Mac: the coding harnesses this machine offers until its edge says otherwise: \"auto\" (default: every one installed), \"none\", or a comma-separated list of "+
		strings.Join(harnessplane.Names, ",")+"; only SEEDS spec.harness, which wins (env RAILGRID_AGENT_HARNESS)")
	fs.StringVar(&opts.RunnerUser, "runner-user", opts.RunnerUser, "server or Mac: the non-root account harness runners run as (default: a root agent creates "+agent.DefaultRunnerUser+
		" on Linux and needs an existing account named on a Mac, any other runs them as itself; env RAILGRID_AGENT_RUNNER_USER)")
	var allowedFolderRoots stringListFlag
	if len(opts.AllowedFolderRoots) > 0 {
		allowedFolderRoots.values = append([]string(nil), opts.AllowedFolderRoots...)
	}
	fs.Var(&allowedFolderRoots, "allowed-folder-roots", "server or Mac: comma-separated or repeatable host directory root(s) under which spec.folders entries may be admitted (fail-closed when empty; env RAILGRID_AGENT_ALLOWED_FOLDER_ROOTS)")
	_ = fs.Parse(os.Args[1:])
	opts.AllowedFolderRoots = allowedFolderRoots.values

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := agent.Run(ctx, opts); err != nil {
		fmt.Fprintf(os.Stderr, "railgrid-agent: %v\n", err)
		stop()
		os.Exit(1)
	}
}

type stringListFlag struct {
	values []string
	set    bool
}

func (f *stringListFlag) String() string {
	return strings.Join(f.values, ",")
}

func (f *stringListFlag) Set(value string) error {
	if !f.set {
		f.values = nil
		f.set = true
	}
	for _, part := range strings.Split(value, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			f.values = append(f.values, trimmed)
		}
	}
	return nil
}

func splitCommaEnv(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
