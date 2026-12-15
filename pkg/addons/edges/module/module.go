// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package module is the edges add-on as a module.Module: what `edges serve`
// runs on a server of its own, and what the hub runs at /services/edges.
package module

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"

	"github.com/go-logr/logr"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/agents"
	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/assets"
	"github.com/railgrid/railgrid/pkg/addons/edges/controllers"
	"github.com/railgrid/railgrid/pkg/addons/edges/portal"
	edgescheme "github.com/railgrid/railgrid/pkg/addons/edges/scheme"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
	edgesvw "github.com/railgrid/railgrid/pkg/addons/edges/virtual-workspaces/edges"
	"github.com/railgrid/railgrid/pkg/addons/sdk/module"
	"github.com/railgrid/railgrid/pkg/addons/sdk/readtools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

// Name is the add-on's name (assets/addon.yaml).
const Name = "edges"

// AllowUnverifiedEnvVar turns on Options.AllowUnverifiedSSHHostKey from the
// environment. A malformed value is refused, not read as false: it decides
// whether SSH sessions verify the server at all.
const AllowUnverifiedEnvVar = "RAILGRID_EDGES_ALLOW_UNVERIFIED_SSH_HOST_KEY"

// Options are the edges add-on's switches.
type Options struct {
	// AllowUnverifiedSSHHostKey opens SSH sessions to LinuxServers with no
	// known host key without verifying the server. An edge with a known or
	// pinned key is always verified. AllowUnverifiedEnvVar turns it on too.
	AllowUnverifiedSSHHostKey bool
}

// Edges is the edges add-on.
type Edges struct{ opts Options }

// New is the edges add-on as a module.
func New(opts Options) module.Module { return Edges{opts: opts} }

// Name is the add-on's name.
func (Edges) Name() string { return Name }

// ParseAllowUnverified reads AllowUnverifiedEnvVar's value; empty is false.
func ParseAllowUnverified(raw string) (bool, error) {
	if raw == "" {
		return false, nil
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s=%q is not a boolean: %w (use true or false)", AllowUnverifiedEnvVar, raw, err)
	}
	return v, nil
}

// Start runs the tunnels, the reconcilers and the workspaces' watches until
// ctx ends, and returns the verbs, the agents' tunnels, the MCP endpoint and
// the pages to serve, and the listener peer replicas reach tunnels through.
func (e Edges) Start(ctx context.Context, opts module.Options) (module.Mount, error) {
	log := klog.Background().WithName(Name)
	config := opts.Config

	allowUnverified, err := ParseAllowUnverified(opts.Env(AllowUnverifiedEnvVar))
	if err != nil {
		return module.Mount{}, err
	}
	allowUnverified = allowUnverified || e.opts.AllowUnverifiedSSHHostKey
	if allowUnverified {
		log.Info("WARNING: --allow-unverified-ssh-host-key is set: SSH sessions to LinuxServers with no known host key will NOT verify the server; pin spec.sshHostKey or let agents report keys, then remove the flag")
	}
	hubURL, hubCA := opts.Env("RAILGRID_HUB_EXTERNAL_URL"), hubCAData(log, opts)

	conns := tunnel.NewConnManager()
	if err := module.WaitForKCP(ctx, log, config); err != nil {
		return module.Mount{}, err
	}
	var listeners []module.Listener
	if peers := startRegistry(log, config, conns, opts); peers != nil {
		listeners = append(listeners, *peers)
	}
	conns.StartSweeper(ctx.Done())

	clusters, err := workspaces.Start(ctx, config, edgesv1alpha1.APIExportName, edgescheme.NewScheme())
	if err != nil {
		return module.Mount{}, err
	}
	// Ready means this replica is watching every workspace that bound the
	// export and, while it leads, that the reconcilers are too. A replica
	// whose watches are dead is alive and not ready.
	ready := &vwhealth.Readiness{}
	ready.Attach("workspaces", clusters)
	controllers.Start(ctx, config, conns, ready)

	// What kcp forwards is authenticated and authorized in the workspace it
	// is for before the verbs or the MCP endpoint see it. Edge agents come
	// through kcp too, on their edge's proxy verb.
	kinds, err := readtools.KindsFromExport(assets.KCP, "kcp/apiexport.yaml", edgesv1alpha1.GroupName, edgesv1alpha1.Version)
	if err != nil {
		return module.Mount{}, fmt.Errorf("the add-on's kinds: %w", err)
	}
	verbs := edgesvw.New(edgesvw.Options{
		Conns: conns, Clusters: clusters, HubExternalURL: hubURL,
		AllowUnverifiedSSHHostKey: allowUnverified,
		UI:                        portal.Files(),
		Kinds:                     kinds,
		Agents: agents.New(agents.Options{
			Conns: conns, Clusters: clusters, HubExternalURL: hubURL, HubCAData: hubCA,
		}).Handler(),
		PathPrefix: opts.PathPrefix,
	})
	return module.Mount{
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{verbs.VirtualWorkspace(ready.Check)},
		Listeners:         listeners,
	}, nil
}

// startRegistry wires the tunnel registry: a Lease in the add-on workspace
// per tunnel, claimed by the replica that holds it. The lifecycle reconciler
// derives every edge's connectivity from those Leases.
//
// With POD_IP set the replicas also route between themselves: an agent dials
// one replica, and the others reach its tunnel through that one, over a
// listener only pods can reach (EDGES_INTERNAL_PORT), which it returns.
func startRegistry(log logr.Logger, config *rest.Config, conns *tunnel.ConnManager, opts module.Options) *module.Listener {
	replica := tunnel.SanitizeReplicaID(envOr(opts, "POD_NAME", hostname()))
	podIP, port := opts.Env("POD_IP"), envOr(opts, "EDGES_INTERNAL_PORT", "8090")
	routed := podIP != "" && config.BearerToken != ""

	address := "local/" + replica
	if routed {
		address = net.JoinHostPort(podIP, port)
	}
	registry, err := tunnel.NewRegistry(config, replica, address)
	if err != nil {
		log.Error(err, "no tunnel registry; edges will not report Connected", "replica", replica)
		return nil
	}
	if !routed {
		log.Info("one replica: tunnels are not routed between replicas (POD_IP unset)")
		conns.SetRegistry(registry, "")
		return nil
	}
	conns.SetRegistry(registry, config.BearerToken)
	log.Info("tunnels are routed between replicas", "replica", replica)
	return &module.Listener{Name: "peer replicas", Addr: ":" + port, Handler: conns.InternalHandler()}
}

// hubCAData is the CA bundle (PEM) of kcp's public address, which agents are
// handed so they can verify it. From RAILGRID_HUB_CA_FILE (a path) or
// RAILGRID_HUB_CA_DATA (PEM); neither means the system pool.
func hubCAData(log logr.Logger, opts module.Options) []byte {
	if path := opts.Env("RAILGRID_HUB_CA_FILE"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			log.Error(err, "RAILGRID_HUB_CA_FILE is set but unreadable")
		}
		return data
	}
	if data := opts.Env("RAILGRID_HUB_CA_DATA"); data != "" {
		return []byte(data)
	}
	return nil
}

func envOr(opts module.Options, name, fallback string) string {
	if value := opts.Env(name); value != "" {
		return value
	}
	return fallback
}

func hostname() string {
	name, err := os.Hostname()
	if err != nil {
		return "replica"
	}
	return name
}
