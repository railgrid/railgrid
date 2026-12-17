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
//
//	railgrid-agent install --credential <credential> [agent flags]
//	railgrid-agent uninstall
//
// keep a Linux server's or a Mac's agent running as a systemd unit or a
// launchd job, with the agent flags given (package install).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/agent"
	"github.com/railgrid/railgrid/pkg/addons/edges/agent/harnessplane"
	"github.com/railgrid/railgrid/pkg/addons/edges/agent/install"
	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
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
	if len(os.Args) > 1 && os.Args[1] == "install" {
		if err := installCommand(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "railgrid-agent install: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "uninstall" {
		if err := uninstallCommand(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "railgrid-agent uninstall: %v\n", err)
			os.Exit(1)
		}
		return
	}
	fs := flag.NewFlagSet("railgrid-agent", flag.ExitOnError)
	opts, labels := agentFlags(fs)
	_ = fs.Parse(os.Args[1:])
	if err := opts.finish(*labels); err != nil {
		fmt.Fprintf(os.Stderr, "railgrid-agent: %v\n", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := agent.Run(ctx, opts.Options); err != nil {
		fmt.Fprintf(os.Stderr, "railgrid-agent: %v\n", err)
		stop()
		os.Exit(1)
	}
}

// options are the agent's, as its flags fill them.
type options struct{ agent.Options }

// finish turns what only parses as strings into options.
func (o *options) finish(labels []string) error {
	parsed, err := agent.ParseLabels(labels)
	if err != nil {
		return fmt.Errorf("--label: %w", err)
	}
	o.Labels = parsed
	return nil
}

// flagEnv is the environment variable each agent flag defaults from: what
// install passes on to the service as a flag when it is set.
var flagEnv = map[string]string{ //nolint:gochecknoglobals
	"credential":   "RAILGRID_AGENT_CREDENTIAL",
	"state-dir":    "RAILGRID_AGENT_STATE_DIR",
	"harness":      "RAILGRID_AGENT_HARNESS",
	"runner-user":  "RAILGRID_AGENT_RUNNER_USER",
	"ssh-password": "RAILGRID_AGENT_SSH_PASSWORD",
	"label":        "RAILGRID_AGENT_LABELS",
	"debug-addr":   "RAILGRID_AGENT_DEBUG_ADDR",
}

// agentFlags defines the agent's flags on fs: running it, and installing it
// to run with them.
func agentFlags(fs *flag.FlagSet) (*options, *[]string) {
	opts := &options{agent.Options{
		Credential: os.Getenv("RAILGRID_AGENT_CREDENTIAL"),
		StateDir:   os.Getenv("RAILGRID_AGENT_STATE_DIR"),
		Version:    version.Version,
		Harness:    os.Getenv("RAILGRID_AGENT_HARNESS"),
		RunnerUser: os.Getenv("RAILGRID_AGENT_RUNNER_USER"),
		DebugAddr:  os.Getenv("RAILGRID_AGENT_DEBUG_ADDR"),
	}}
	var labels []string
	if env := os.Getenv("RAILGRID_AGENT_LABELS"); env != "" {
		labels = append(labels, env)
	}
	klog.InitFlags(fs)
	fs.StringVar(&opts.Credential, "credential", opts.Credential, "the edge's agent credential, from the edge's page in the console (env RAILGRID_AGENT_CREDENTIAL)")
	fs.StringVar(&opts.CredentialFile, "credential-file", "", "a file holding the credential, read when --credential is not given: what an installed agent runs with")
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
	fs.Var(agent.LabelFlag(&labels), "label", "a key=value label of the edge's, in its status.labels; repeatable, or comma-separated (env RAILGRID_AGENT_LABELS)")
	fs.StringVar(&opts.DebugAddr, "debug-addr", opts.DebugAddr, "serve pprof and /healthz here, e.g. 127.0.0.1:6060; keep it on loopback (env RAILGRID_AGENT_DEBUG_ADDR)")
	return opts, &labels
}

// installOnly are install's own flags, not passed on to the agent.
var installOnly = map[string]bool{"unit-name": true, "worker-user": true, "launchd-plist": true, "dry-run": true} //nolint:gochecknoglobals

// pathFlags name a file or directory: the service gets them absolute.
var pathFlags = map[string]bool{"state-dir": true, "ssh-private-key": true, "kubeconfig": true} //nolint:gochecknoglobals

func installCommand(args []string) error {
	fs := flag.NewFlagSet("railgrid-agent install", flag.ExitOnError)
	opts, labels := agentFlags(fs)
	o := install.Options{}
	fs.StringVar(&o.UnitName, "unit-name", install.DefaultUnitName, "Linux: the systemd unit")
	fs.StringVar(&o.WorkerUser, "worker-user", "", "macOS with sudo: the existing account the LaunchDaemon runs the agent as")
	fs.StringVar(&o.PlistPath, "launchd-plist", "", "macOS: where the launchd job is written (default ~/Library/LaunchAgents/com.railgrid.agent.<edge>.plist, or /Library/LaunchDaemons/... with sudo)")
	fs.BoolVar(&o.DryRun, "dry-run", false, "print what would be written and run, and change nothing")
	fs.Usage = func() {
		_, _ = fmt.Fprintf(fs.Output(), "Usage: railgrid-agent install --credential <credential> [agent flags]\n\nKeeps this machine's agent running: a systemd unit on Linux (a system unit with sudo, else your own), a launchd job on a Mac (yours, or with sudo a LaunchDaemon run as --worker-user).\n\n")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	if err := opts.finish(*labels); err != nil {
		return err
	}
	if opts.Credential == "" && opts.CredentialFile != "" {
		raw, err := os.ReadFile(opts.CredentialFile)
		if err != nil {
			return fmt.Errorf("reading --credential-file: %w", err)
		}
		opts.Credential = strings.TrimSpace(string(raw))
	}
	if opts.Credential == "" {
		return fmt.Errorf("--credential is required: take it from the edge's page in the console")
	}
	edge, err := agentapi.DecodeCredential(opts.Credential)
	if err != nil {
		return err
	}
	if opts.SSHPassword != "" {
		return fmt.Errorf("--ssh-password is not kept in a service: give --ssh-private-key, or neither for a key the agent generates")
	}
	o.Credential, o.Edge = opts.Credential, edge
	if o.Args, err = passOn(fs); err != nil {
		return err
	}
	if o.Binary, err = os.Executable(); err != nil {
		return err
	}
	if o.Binary, err = filepath.EvalSymlinks(o.Binary); err != nil {
		return err
	}
	return install.Install(o)
}

// passOn are the agent flags given on the command line or by environment,
// as the service is to run with them. The credential is not among them: the
// service reads it from a file.
func passOn(fs *flag.FlagSet) ([]string, error) {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	for name, env := range flagEnv {
		if os.Getenv(env) != "" {
			set[name] = true
		}
	}
	names := make([]string, 0, len(set))
	for name := range set {
		if !installOnly[name] && name != "credential" && name != "credential-file" && name != "ssh-password" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var args []string
	for _, name := range names {
		f := fs.Lookup(name)
		if f == nil {
			continue
		}
		if name == "label" {
			for _, value := range strings.Split(f.Value.String(), ",") {
				if value != "" {
					args = append(args, "--label="+value)
				}
			}
			continue
		}
		value := f.Value.String()
		if pathFlags[name] && value != "" {
			abs, err := filepath.Abs(value)
			if err != nil {
				return nil, err
			}
			value = abs
		}
		args = append(args, "--"+name+"="+value)
	}
	return args, nil
}

func uninstallCommand(args []string) error {
	fs := flag.NewFlagSet("railgrid-agent uninstall", flag.ExitOnError)
	o := install.UninstallOptions{}
	fs.StringVar(&o.UnitName, "unit-name", install.DefaultUnitName, "Linux: the systemd unit")
	fs.StringVar(&o.Edge, "edge", "", "macOS: the edge whose launchd job to remove (default: the one installed)")
	fs.StringVar(&o.PlistPath, "launchd-plist", "", "macOS: the launchd job to remove")
	fs.BoolVar(&o.DryRun, "dry-run", false, "print what would be removed, and change nothing")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	return install.Uninstall(o)
}
