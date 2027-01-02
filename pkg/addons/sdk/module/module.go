// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package module is an add-on as a part that runs in a process it does not
// own. The same add-on runs in one of two placements:
//
//   - hosted: the hub starts it and mounts its virtual workspaces on the
//     hub's own server, at /services/<name>, next to the hub's;
//   - dedicated: its own binary starts it and serves it alone (Serve), at
//     the root of a server of its own, as add-ons have always run.
//
// kcp tells the two apart by nothing but the URL the add-on's EndpointSlice
// names, so moving an add-on from one to the other is a matter of where it is
// started and what that URL says.
package module

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apiserver/pkg/server/healthz"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/sdk/turnauth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Module is an add-on that can be started inside a process.
type Module interface {
	// Name is the add-on's name: its workspace's under
	// root:railgrid:system:addons, and the path segment it is mounted at
	// when hosted.
	Name() string
	// Start starts what runs in the background (watches, reconcilers,
	// stores) until ctx ends, and returns what is to be served. It returns
	// once the add-on can be mounted, not when it stops.
	Start(ctx context.Context, opts Options) (Mount, error)
}

// Options is what a Module is started with.
type Options struct {
	// Config is the add-on's own kcp credential, for its workspace: the
	// kubeconfig its init wrote. Each add-on has its own, hosted or not.
	Config *rest.Config
	// KubeconfigPath is the file Config was read from, for an add-on that
	// derives something of its own from it (agents' inbound-token key).
	// Empty when Config did not come from a file.
	KubeconfigPath string
	// PathPrefix is where the add-on's virtual workspaces are mounted:
	// /services/<name> when hosted, empty on a server of its own. The
	// Module passes it to virtualworkspace.WorkspacesOptions.PathPrefix.
	PathPrefix string
	// Getenv reads the add-on's configuration. Hosted, the add-ons share
	// one environment, so an add-on reads only variables of its own
	// (RAILGRID_<NAME>_...), never a generic one such as PORT or
	// RAILGRID_PROVIDER_KUBECONFIG; nil is os.Getenv.
	Getenv func(string) string
	// TurnSigner signs short-lived Ed25519 turn assertions attached to
	// outbound MCP calls when the module runs hosted in the hub.
	TurnSigner turnauth.Signer
}

// Env is Options.Getenv, or os.Getenv.
func (o Options) Env(name string) string {
	if o.Getenv != nil {
		return o.Getenv(name)
	}
	return os.Getenv(name)
}

// Mount is what a started Module serves.
type Mount struct {
	// VirtualWorkspaces are what kcp forwards to the add-on, mounted at
	// Options.PathPrefix.
	VirtualWorkspaces []rootapiserver.NamedVirtualWorkspace
	// ReadyChecks join the server's /readyz, next to each virtual
	// workspace's own.
	ReadyChecks []healthz.HealthChecker
	// Listeners are what the add-on serves that kcp does not forward: a
	// public listener the platform's Gateway routes to (agents' webhooks),
	// or one only the add-on's own replicas reach (edges' tunnel relay).
	// Whoever runs the module serves them (RunListeners), hosted or not.
	Listeners []Listener
}

// Listener is a plain-HTTP listener of an add-on, beside its server.
type Listener struct {
	// Name says what it is for, in logs.
	Name string
	// Addr is the address it listens on, host:port.
	Addr string
	// Handler serves it.
	Handler http.Handler
}

// RunListeners serves each listener until ctx ends. A listener that fails is
// logged, not fatal: the add-on's server goes on without it.
func RunListeners(ctx context.Context, addon string, listeners []Listener) {
	log := klog.FromContext(ctx).WithValues("addon", addon)
	for _, l := range listeners {
		srv := &http.Server{Addr: l.Addr, Handler: l.Handler, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			log.Info("Listening", "listener", l.Name, "addr", l.Addr)
			if err := listenAndServe(ctx, srv); err != nil {
				log.Error(err, "Listener failed", "listener", l.Name, "addr", l.Addr)
			}
		}()
	}
}

// listenAndServe serves until ctx ends, then shuts down.
func listenAndServe(ctx context.Context, srv *http.Server) error {
	failed := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			failed <- err
		}
	}()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

// WaitForKCP returns once the add-on's workspace answers, however long that
// takes. It says so while it waits; only ctx ending stops it. Everything an
// add-on starts talks to kcp and gives up if it cannot when it starts, and
// kcp restarting is no reason for the add-on to be down afterwards.
func WaitForKCP(ctx context.Context, log logr.Logger, config *rest.Config) error {
	client, err := discovery.NewDiscoveryClientForConfig(config)
	if err != nil {
		return err
	}
	waited := false
	return wait.PollUntilContextCancel(ctx, 2*time.Second, true, func(context.Context) (bool, error) {
		if _, err := client.ServerVersion(); err != nil {
			if !waited {
				log.Info("Waiting for kcp to answer", "address", config.Host, "err", err.Error())
				waited = true
			}
			return false, nil
		}
		if waited {
			log.Info("kcp answers")
		}
		return true, nil
	})
}

// HostedPrefix is the path a hosted add-on is mounted at: /services/<name>,
// beside the hub's own virtual workspaces.
func HostedPrefix(name string) string { return "/services/" + name }

// ReservedNames are the hub's own virtual workspaces under /services. No
// hosted add-on may take one of these names: its prefix would be one of the
// hub's, which kcp's front proxy routes to the hub from anywhere.
var ReservedNames = []string{"authentication", "tenancy", "extensions", "management", "mcp", "billing", "telemetry"}

// ValidateHostedName reports whether name can be mounted at HostedPrefix.
func ValidateHostedName(name string) error {
	if name == "" || strings.ContainsAny(name, "/?#") {
		return fmt.Errorf("add-on name %q cannot be a path segment", name)
	}
	for _, reserved := range ReservedNames {
		if name == reserved {
			return fmt.Errorf("add-on name %q is one of the hub's own virtual workspaces (/services/%s)", name, reserved)
		}
	}
	return nil
}

// ServeOptions is the server a dedicated add-on serves on.
type ServeOptions struct {
	// Addr is the address the server listens on, host:port.
	Addr string
	// CertFile, KeyFile and ClientCAFile are virtualworkspace.Options'.
	CertFile, KeyFile, ClientCAFile string
	// KubeconfigPath is Options.KubeconfigPath.
	KubeconfigPath string
	// Getenv is Options.Getenv.
	Getenv func(string) string
}

// Serve runs m alone, at the root of a server of its own, until ctx ends:
// the dedicated placement.
func Serve(ctx context.Context, m Module, config *rest.Config, opts ServeOptions) error {
	mount, err := m.Start(ctx, Options{Config: config, KubeconfigPath: opts.KubeconfigPath, Getenv: opts.Getenv})
	if err != nil {
		return err
	}
	RunListeners(ctx, m.Name(), mount.Listeners)
	server, err := virtualworkspace.New(virtualworkspace.Options{
		Name:              m.Name(),
		Addr:              opts.Addr,
		VirtualWorkspaces: mount.VirtualWorkspaces,
		ReadyChecks:       mount.ReadyChecks,
		CertFile:          opts.CertFile,
		KeyFile:           opts.KeyFile,
		ClientCAFile:      opts.ClientCAFile,
	})
	if err != nil {
		return err
	}
	return server.Run(ctx)
}
