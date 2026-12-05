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
// is, and works for as long as the edge exists.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/agent"
	"github.com/railgrid/railgrid/pkg/version"
)

func main() {
	opts := agent.Options{
		Credential: os.Getenv("RAILGRID_AGENT_CREDENTIAL"),
		StateDir:   os.Getenv("RAILGRID_AGENT_STATE_DIR"),
		Version:    version.Version,
	}
	fs := flag.NewFlagSet("railgrid-agent", flag.ExitOnError)
	klog.InitFlags(fs)
	fs.StringVar(&opts.Credential, "credential", opts.Credential, "the edge's agent credential, from the edge's page in the console (env RAILGRID_AGENT_CREDENTIAL)")
	fs.StringVar(&opts.StateDir, "state-dir", opts.StateDir, "server: where the agent keeps the SSH key it generates (default ~/.railgrid; env RAILGRID_AGENT_STATE_DIR)")
	fs.BoolVar(&opts.InsecureSkipTLSVerify, "insecure-skip-tls-verify", false, "do not verify kcp's certificate (development only)")
	fs.StringVar(&opts.Kubeconfig, "kubeconfig", "", "kubernetes: the cluster to serve (default: the one the agent runs in, else the default kubeconfig)")
	fs.IntVar(&opts.SSHPort, "ssh-port", 22, "server: the local port sshd listens on")
	fs.StringVar(&opts.SSHUser, "ssh-user", "", "server: the user SSH sessions log in as (default: the user the agent runs as)")
	fs.StringVar(&opts.SSHPassword, "ssh-password", os.Getenv("RAILGRID_AGENT_SSH_PASSWORD"), "server: that user's password (env RAILGRID_AGENT_SSH_PASSWORD)")
	fs.StringVar(&opts.SSHPrivateKeyPath, "ssh-private-key", "", "server: a private key that user accepts (default without a password: one the agent generates and authorizes)")
	_ = fs.Parse(os.Args[1:])

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := agent.Run(ctx, opts); err != nil {
		fmt.Fprintf(os.Stderr, "railgrid-agent: %v\n", err)
		stop()
		os.Exit(1)
	}
}
