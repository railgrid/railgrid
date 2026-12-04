/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package agent is the edge's side of an edge: the process that runs on a
// Kubernetes cluster or a Linux server, dials the edges add-on, and holds a
// reverse tunnel open that kubectl, SSH and the kube MCP tools reach the edge
// through. Nothing ever connects to the edge; the agent only dials out.
//
//	enrol     the first connection presents the edge's join token and is
//	          handed the token of the edge's own identity, which the agent
//	          keeps on disk and presents from then on (state.go)
//	tunnel    the connection, kept up across failures (tunnel.go)
//	serve     what the add-on asks through the tunnel: the cluster's API for a
//	          Kubernetes cluster, the machine's sshd for a server (serve.go)
//	report    what the agent says about itself, through kcp, as the edge's
//	          identity: its version, and a server's SSH credentials (report.go)
//
// What the agent and the add-on say to each other is package agentapi.
package agent

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
)

// The kinds of edge an agent can be, as its --kind flag names them.
const (
	KindKubernetes = "kubernetes"
	KindServer     = "server"
)

// Options is how one agent is told what it is.
type Options struct {
	// Server is the edges add-on's address, where agents connect.
	Server string
	// Cluster is the kcp logical cluster of the workspace the edge is in.
	Cluster string
	// Kind is KindKubernetes or KindServer.
	Kind string
	// Name is the edge's name.
	Name string
	// JoinToken is the edge's join token. It is needed once: an agent that
	// has enrolled keeps what it was handed in StateDir.
	JoinToken string
	// StateDir is where the agent keeps its credential and, for a server, the
	// SSH key it generates. Default: ~/.railgrid.
	StateDir string
	// InsecureSkipTLSVerify turns off verification of the add-on's and kcp's
	// certificates. For development.
	InsecureSkipTLSVerify bool
	// Version is what the agent reports as its own.
	Version string

	// Kubeconfig is the cluster a Kubernetes agent serves. Empty means the
	// one the agent runs in, or else the default kubeconfig.
	Kubeconfig string

	// SSHPort is the local port sshd listens on, for a server.
	SSHPort int
	// SSHUser, with SSHPassword or SSHPrivateKeyPath, is how the add-on logs
	// in to the server. With neither, the agent generates a key and
	// authorizes it for the user it runs as.
	SSHUser           string
	SSHPassword       string
	SSHPrivateKeyPath string
}

// resource is the API resource of the agent's kind.
func (o *Options) resource() (string, error) {
	switch o.Kind {
	case KindKubernetes:
		return agentapi.ResourceKubernetesClusters, nil
	case KindServer:
		return agentapi.ResourceLinuxServers, nil
	}
	return "", fmt.Errorf("--kind must be %s or %s, not %q", KindKubernetes, KindServer, o.Kind)
}

func (o *Options) complete() error {
	for flag, value := range map[string]string{"--server": o.Server, "--cluster": o.Cluster, "--name": o.Name} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s is required", flag)
		}
	}
	if _, err := o.resource(); err != nil {
		return err
	}
	server, err := url.Parse(o.Server)
	if err != nil || server.Host == "" || (server.Scheme != "http" && server.Scheme != "https") {
		return fmt.Errorf("--server %q is not an http(s) address", o.Server)
	}
	o.Server = strings.TrimRight(o.Server, "/")
	if o.StateDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("no --state-dir and no home directory: %w", err)
		}
		o.StateDir = filepath.Join(home, ".railgrid")
	}
	if o.Kind == KindServer && o.SSHPort <= 0 {
		o.SSHPort = 22
	}
	return nil
}

// Run runs the agent until ctx ends. It returns early only for what no retry
// will fix: options that make no sense, or a cluster it cannot be configured
// for.
func Run(ctx context.Context, opts Options) error {
	if err := opts.complete(); err != nil {
		return err
	}
	resource, _ := opts.resource()
	log := klog.FromContext(ctx).WithName("agent").WithValues("edge", opts.Name, "kind", opts.Kind)

	a := &agent{opts: opts, resource: resource, log: log, state: stateFile(opts.StateDir, opts.Cluster, resource, opts.Name)}
	switch opts.Kind {
	case KindKubernetes:
		handler, err := kubernetesHandler(opts.Kubeconfig)
		if err != nil {
			return fmt.Errorf("the cluster this agent serves: %w", err)
		}
		a.handler = handler
	case KindServer:
		a.handler = serverHandler(opts.SSHPort)
	}
	if credential, err := a.state.load(); err != nil {
		return err
	} else if credential != nil {
		a.credential = credential
		log.Info("Using the credential of an earlier enrolment", "file", a.state.path)
	} else if opts.JoinToken == "" {
		return fmt.Errorf("this agent has not enrolled yet (nothing at %s): pass the edge's join token with --token", a.state.path)
	}

	log.Info("Starting", "server", opts.Server, "cluster", opts.Cluster, "version", opts.Version)
	a.run(ctx)
	return nil
}

// agent is one running agent.
type agent struct {
	opts     Options
	resource string
	log      klog.Logger
	state    state
	// handler answers what the add-on asks through the tunnel.
	handler http.Handler
	// credential is what the agent was handed when it enrolled. Nil until
	// then. Only the tunnel loop writes it.
	credential *agentapi.Credential
}
