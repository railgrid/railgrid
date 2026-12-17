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
// Kubernetes cluster, a Linux server or a Mac, dials kcp as its edge's own
// identity, and holds a reverse tunnel open on its edge's proxy verb, which
// kubectl, SSH and the kube MCP tools reach the edge through. Nothing ever
// connects to the edge; the agent only dials out.
//
// Which kind of edge it is comes with the credential. A Linux server and a
// Mac are both servers, served alike: the Mac's sshd is Remote Login, and its
// harness runners run as the account the agent runs as (harness.go).
//
//	credential  what it runs with: the edge's identity's token and where kcp
//	            is, handed out by the console (agentapi.Credential)
//	tunnel      the connection, kept up across failures (tunnel.go)
//	serve     what the add-on asks through the tunnel: the cluster's API for a
//	          Kubernetes cluster, the machine's sshd and its harnesses' runners
//	          for a server (serve.go, harness.go)
//	harness   a server's coding harnesses: a runner per harness the edge's
//	          spec.harness asks for and the machine has (harness.go,
//	          harnessplane)
//	report    what the agent says about itself, through kcp, as the edge's
//	          identity: its version, and a server's SSH credentials and
//	          harnesses (report.go)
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

	"github.com/railgrid/railgrid/pkg/addons/edges/agent/harnessplane"
	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
)

// Options is how one agent is told what it is.
type Options struct {
	// Credential is the edge's agent credential, encoded
	// (agentapi.Credential.Encode): which edge, its identity's token, and
	// where kcp is. The console hands it out for the command that starts the
	// agent.
	Credential string
	// CredentialFile, when Credential is empty, is a file that holds it: what
	// an installed agent runs with (railgrid-agent install), so the credential
	// is in neither a unit file nor the process's arguments.
	CredentialFile string
	// Labels are the operator's own labels for the edge, put into its
	// status.labels next to what the agent reports about the machine.
	Labels map[string]string
	// DebugAddr, when set, is where the agent serves pprof and /healthz.
	// Bind it to loopback: goroutine dumps are not for the network.
	DebugAddr string
	// StateDir is where a server's agent keeps the SSH key it generates, the
	// last spec.harness it saw, and the state of harness runners it runs as
	// itself. Default: ~/.railgrid.
	StateDir string
	// InsecureSkipTLSVerify turns off verification of kcp's certificate. For
	// development.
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
	// Harness SEEDS which coding harnesses a server offers: "auto" (every
	// harness installed on the machine), "none", or a comma-separated list.
	// It only fills the agent's cache of spec.harness before the agent has
	// seen its edge; the edge's spec.harness wins, always.
	Harness string
	// RunnerUser is the non-root account harness runners run as. A root
	// agent creates DefaultRunnerUser when it is empty; a non-root agent runs
	// them as itself.
	RunnerUser string
}

// complete reads the credential and fills in the defaults.
func (o *Options) complete() (agentapi.Credential, error) {
	if strings.TrimSpace(o.Credential) == "" && o.CredentialFile != "" {
		raw, err := os.ReadFile(o.CredentialFile)
		if err != nil {
			return agentapi.Credential{}, fmt.Errorf("reading --credential-file: %w", err)
		}
		o.Credential = strings.TrimSpace(string(raw))
	}
	if strings.TrimSpace(o.Credential) == "" {
		return agentapi.Credential{}, fmt.Errorf("--credential is required: take it from the edge's page in the console")
	}
	if err := ValidateLabels(o.Labels); err != nil {
		return agentapi.Credential{}, err
	}
	credential, err := agentapi.DecodeCredential(o.Credential)
	if err != nil {
		return agentapi.Credential{}, err
	}
	for field, value := range map[string]string{"hubURL": credential.HubURL, "clusterID": credential.ClusterID, "resource": credential.Resource, "name": credential.Name} {
		if strings.TrimSpace(value) == "" {
			return agentapi.Credential{}, fmt.Errorf("the credential has no %s", field)
		}
	}
	if credential.Resource != agentapi.ResourceKubernetesClusters && !agentapi.IsServer(credential.Resource) {
		return agentapi.Credential{}, fmt.Errorf("the credential is for a %q, which is no kind of edge", credential.Resource)
	}
	hub, err := url.Parse(credential.HubURL)
	if err != nil || hub.Host == "" || (hub.Scheme != "http" && hub.Scheme != "https") {
		return agentapi.Credential{}, fmt.Errorf("the credential's hubURL %q is not an http(s) address", credential.HubURL)
	}
	credential.HubURL = strings.TrimRight(credential.HubURL, "/")
	if o.StateDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return agentapi.Credential{}, fmt.Errorf("no --state-dir and no home directory: %w", err)
		}
		o.StateDir = filepath.Join(home, ".railgrid")
	}
	if agentapi.IsServer(credential.Resource) && o.SSHPort <= 0 {
		o.SSHPort = 22
	}
	return credential, nil
}

// Run runs the agent until ctx ends. It returns early only for what no retry
// will fix: options that make no sense, or a cluster it cannot be configured
// for.
func Run(ctx context.Context, opts Options) error {
	credential, err := opts.complete()
	if err != nil {
		return err
	}
	log := klog.FromContext(ctx).WithName("agent").WithValues("edge", credential.Name, "resource", credential.Resource)
	a := &agent{opts: opts, credential: credential, log: log}
	switch credential.Resource {
	case agentapi.ResourceKubernetesClusters:
		handler, err := kubernetesHandler(opts.Kubeconfig)
		if err != nil {
			return fmt.Errorf("the cluster this agent serves: %w", err)
		}
		a.handler = handler
	case agentapi.ResourceLinuxServers, agentapi.ResourceMacOSServers:
		var source runners
		if a.harness = a.startHarness(ctx); a.harness != nil {
			source = a.harness
		}
		a.handler = serverHandler(opts.SSHPort, source)
	}
	log.Info("Starting", "kcp", credential.HubURL, "cluster", credential.ClusterID, "version", opts.Version)
	if opts.DebugAddr != "" {
		if err := serveDebug(ctx, opts.DebugAddr, log); err != nil {
			return err
		}
	}
	a.run(ctx)
	if a.harnessStopped != nil {
		// The runners drain before the agent goes: an attempt in flight is
		// persisted and parked, not cut off.
		<-a.harnessStopped
	}
	return nil
}

// agent is one running agent.
type agent struct {
	opts       Options
	credential agentapi.Credential
	log        klog.Logger
	// handler answers what the add-on asks through the tunnel.
	handler http.Handler
	// harness is a server's harness plane, or nil; harnessStopped is closed
	// when it has stopped its runners.
	harness        *harnessplane.Manager
	harnessStopped chan struct{}
}
