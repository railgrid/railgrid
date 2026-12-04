// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0

// railgrid-agent runs on an edge and connects it to a workspace: it dials the
// edges add-on and holds a reverse tunnel open (package agent).
//
//	railgrid-agent --server https://edges.example.com \
//	    --cluster 2r4g6075o2pp5mr3 --kind kubernetes --name prod-eu-1 --token <join token>
//
// The join token is needed the first time only.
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
		Server:    os.Getenv("RAILGRID_AGENT_SERVER"),
		Cluster:   os.Getenv("RAILGRID_AGENT_CLUSTER"),
		Kind:      os.Getenv("RAILGRID_AGENT_KIND"),
		Name:      os.Getenv("RAILGRID_AGENT_NAME"),
		JoinToken: os.Getenv("RAILGRID_AGENT_TOKEN"),
		StateDir:  os.Getenv("RAILGRID_AGENT_STATE_DIR"),
		Version:   version.Version,
	}
	fs := flag.NewFlagSet("railgrid-agent", flag.ExitOnError)
	klog.InitFlags(fs)
	fs.StringVar(&opts.Server, "server", opts.Server, "address of the edges add-on, where agents connect (env RAILGRID_AGENT_SERVER)")
	fs.StringVar(&opts.Cluster, "cluster", opts.Cluster, "kcp cluster of the workspace the edge is in (env RAILGRID_AGENT_CLUSTER)")
	fs.StringVar(&opts.Kind, "kind", opts.Kind, "what the edge is: kubernetes or server (env RAILGRID_AGENT_KIND)")
	fs.StringVar(&opts.Name, "name", opts.Name, "the edge's name (env RAILGRID_AGENT_NAME)")
	fs.StringVar(&opts.JoinToken, "token", opts.JoinToken, "the edge's join token; needed the first time only (env RAILGRID_AGENT_TOKEN)")
	fs.StringVar(&opts.StateDir, "state-dir", opts.StateDir, "where the agent keeps its credential (default ~/.railgrid; env RAILGRID_AGENT_STATE_DIR)")
	fs.BoolVar(&opts.InsecureSkipTLSVerify, "insecure-skip-tls-verify", false, "do not verify the add-on's and kcp's certificates (development only)")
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
