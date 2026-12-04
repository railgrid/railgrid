// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"

	"github.com/go-logr/logr"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/agents"
	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/controllers"
	edgescheme "github.com/railgrid/railgrid/pkg/addons/edges/scheme"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
	edgesvw "github.com/railgrid/railgrid/pkg/addons/edges/virtual-workspaces/edges"
	"github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
	"github.com/railgrid/railgrid/pkg/version"
)

// serveOptions are the switches of `serve`. Each has a flag and an
// environment form; either turns it on.
type serveOptions struct {
	// allowUnverifiedSSHHostKey opens SSH sessions to LinuxServers with no
	// known host key without verifying the server. An edge with a known or
	// pinned key is always verified.
	allowUnverifiedSSHHostKey bool
}

// allowUnverifiedEnvVar is the environment form of
// --allow-unverified-ssh-host-key.
const allowUnverifiedEnvVar = "RAILGRID_EDGES_ALLOW_UNVERIFIED_SSH_HOST_KEY"

func parseServeOptions(args []string) (serveOptions, error) {
	var opts serveOptions
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.BoolVar(&opts.allowUnverifiedSSHHostKey, "allow-unverified-ssh-host-key", false,
		"open SSH sessions to LinuxServers with no known host key without verifying the server (env "+allowUnverifiedEnvVar+"=true)")
	if err := fs.Parse(args); err != nil {
		return opts, err
	}
	// A malformed value is refused, not read as false: this switch decides
	// whether SSH sessions verify the server at all, and a typo must not land
	// on a different answer than the one asked for.
	if raw, set := os.LookupEnv(allowUnverifiedEnvVar); set && raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return opts, fmt.Errorf("%s=%q is not a boolean: %w (use true or false)", allowUnverifiedEnvVar, raw, err)
		}
		opts.allowUnverifiedSSHHostKey = opts.allowUnverifiedSSHHostKey || v
	}
	return opts, nil
}

// runServe runs the add-on until ctx ends: the tunnels, the two things it
// serves, and the reconcilers.
func runServe(ctx context.Context, opts serveOptions) error {
	log := klog.Background().WithName("edges")
	if opts.allowUnverifiedSSHHostKey {
		log.Info("WARNING: --allow-unverified-ssh-host-key is set: SSH sessions to LinuxServers with no known host key will NOT verify the server; pin spec.sshHostKey or let agents report keys, then remove the flag")
	}

	config, err := loadConfig()
	if err != nil {
		return fmt.Errorf("serve needs the kubeconfig `init --write-kubeconfig` wrote (set RAILGRID_PROVIDER_KUBECONFIG): %w", err)
	}
	hubURL, hubCA := os.Getenv("RAILGRID_HUB_EXTERNAL_URL"), hubCAData(log)

	// Prometheus metrics on a listener of their own, never the serving port.
	go metrics.Serve(ctx, metrics.ListenFromEnv())

	conns := tunnel.NewConnManager()
	// Everything below talks to kcp, and gives up if it cannot when it starts.
	// kcp restarting is not a reason for the add-on to be down afterwards.
	if err := waitForKCP(ctx, log, config); err != nil {
		return err
	}
	startRegistry(ctx, log, config, conns)
	conns.StartSweeper(ctx.Done())

	clusters, err := workspaces.Start(ctx, config, edgesv1alpha1.APIExportName, edgescheme.NewScheme())
	if err != nil {
		return err
	}
	// Ready means this process can reach the export's virtual workspace and,
	// while it leads, that the reconcilers are watching the workspaces. A
	// replica whose watches are dead is alive and not ready.
	ready := &vwhealth.Readiness{}
	go vwhealth.Watch(ctx, config, edgesv1alpha1.APIExportName, ready, vwhealth.DefaultInterval)
	controllers.Start(ctx, config, conns, ready)

	// The add-on's server is a virtual-workspace root API server, like the
	// hub's: what kcp forwards is authenticated and authorized there, in the
	// workspace it is for, before the verbs or the MCP endpoint see it. The
	// endpoint agents dial and the micro-frontend authenticate their own
	// callers.
	verbs := edgesvw.New(edgesvw.Options{
		Conns: conns, Clusters: clusters, HubExternalURL: hubURL,
		AllowUnverifiedSSHHostKey: opts.allowUnverifiedSSHHostKey,
	})
	server, err := newServer(serverOptions{
		addr:     ":" + envOr("PORT", "8088"),
		certFile: os.Getenv("RAILGRID_EDGES_TLS_CERT_FILE"),
		keyFile:  os.Getenv("RAILGRID_EDGES_TLS_KEY_FILE"),
		verbs:    verbs,
		ready:    ready.Check,
		agents: agents.New(agents.Options{
			Conns: conns, Clusters: clusters, HubExternalURL: hubURL, HubCAData: hubCA,
		}).Handler(),
		ui: uiHandler(portalFiles(), uiConfig{AgentServer: strings.TrimRight(os.Getenv("RAILGRID_EDGES_AGENT_URL"), "/"), AgentVersion: version.Version}),
	})
	if err != nil {
		return err
	}
	return server.Run(ctx)
}

// serverOptions are the parts of the add-on's server.
type serverOptions struct {
	addr              string
	certFile, keyFile string
	verbs             *edgesvw.Server
	ready             func() error
	agents, ui        http.Handler
}

// newServer is the add-on's whole HTTP surface: a virtual-workspace root API
// server, like the hub's, with
//
//	/clusters/   what kcp forwards: the verbs and the mcp resource,
//	             authenticated and authorized in the workspace they are for
//	/agent/      the endpoint agents dial, directly; it authenticates agents
//	             itself
//	/ui/         the micro-frontend's files, fetched by the hub for the console
//
// and the API server's own /healthz, /livez and /readyz.
func newServer(opts serverOptions) (*virtualworkspace.Server, error) {
	return virtualworkspace.New(virtualworkspace.Options{
		Name: "edges",
		Addr: opts.addr,
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			opts.verbs.VirtualWorkspace(opts.ready),
			virtualworkspace.Handler("edges-agents", "/"+agents.Root, opts.agents),
			virtualworkspace.Handler("edges-ui", uiRoot, opts.ui),
		},
		CertFile: opts.certFile,
		KeyFile:  opts.keyFile,
	})
}

// uiRoot is where the server serves the micro-frontend. The hub fetches it
// from here for the console (the Addon's spec.ui.url); nobody else needs to.
const uiRoot = "/ui"

// waitForKCP returns once the add-on's workspace answers, however long that
// takes. It says so while it waits; only ctx ending stops it.
func waitForKCP(ctx context.Context, log logr.Logger, config *rest.Config) error {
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

// uiConfigFile is the one file of the micro-frontend that is not built: what
// this installation tells its pages.
const uiConfigFile = "config.json"

// uiConfig is uiConfigFile. Like the rest of the micro-frontend it is public,
// so it holds nothing an anonymous caller may not know.
type uiConfig struct {
	// AgentServer is the address agents dial, which the pages put into the
	// command that starts one. Empty when the installation did not say.
	AgentServer string `json:"agentServer,omitempty"`
	// AgentVersion is the version of the agent that goes with this server.
	AgentVersion string `json:"agentVersion,omitempty"`
}

// uiHandler serves the micro-frontend's files, and only files: they are
// public, the same for every caller.
func uiHandler(files fs.FS, config uiConfig) http.Handler {
	server := http.StripPrefix(uiRoot+"/", http.FileServerFS(files))
	configJSON, _ := json.Marshal(config)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, uiRoot+"/")
		if name == uiConfigFile && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(configJSON)
			return
		}
		if info, err := fs.Stat(files, name); err != nil || info.IsDir() || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			http.NotFound(w, r)
			return
		}
		server.ServeHTTP(w, r)
	})
}

// startRegistry wires the tunnel registry: a Lease in the add-on workspace
// per tunnel, claimed by the replica that holds it. The lifecycle reconciler
// derives every edge's connectivity from those Leases.
//
// With POD_IP set the replicas also route between themselves: an agent dials
// one replica, and the others reach its tunnel through that one, over a
// listener only pods can reach (EDGES_INTERNAL_PORT).
func startRegistry(ctx context.Context, log logr.Logger, config *rest.Config, conns *tunnel.ConnManager) {
	replica := tunnel.SanitizeReplicaID(envOr("POD_NAME", hostname()))
	podIP, port := os.Getenv("POD_IP"), envOr("EDGES_INTERNAL_PORT", "8090")
	routed := podIP != "" && config.BearerToken != ""

	address := "local/" + replica
	if routed {
		address = net.JoinHostPort(podIP, port)
	}
	registry, err := tunnel.NewRegistry(config, replica, address)
	if err != nil {
		log.Error(err, "no tunnel registry; edges will not report Connected", "replica", replica)
		return
	}
	if !routed {
		log.Info("one replica: tunnels are not routed between replicas (POD_IP unset)")
		conns.SetRegistry(registry, "")
		return
	}
	conns.SetRegistry(registry, config.BearerToken)
	internal := &http.Server{Addr: ":" + port, Handler: conns.InternalHandler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		log.Info("internal listener for peer replicas", "addr", internal.Addr, "replica", replica)
		if err := listenAndServe(ctx, internal); err != nil {
			log.Error(err, "internal listener failed; peer replicas cannot reach this one's tunnels")
		}
	}()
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

// loadConfig is the add-on's own kcp credential, for the add-on workspace:
// RAILGRID_PROVIDER_KUBECONFIG, else KUBECONFIG, else the pod's.
func loadConfig() (*rest.Config, error) {
	for _, name := range []string{"RAILGRID_PROVIDER_KUBECONFIG", "KUBECONFIG"} {
		if path := os.Getenv(name); path != "" {
			return clientcmd.BuildConfigFromFlags("", path)
		}
	}
	return rest.InClusterConfig()
}

// hubCAData is the CA bundle (PEM) of kcp's public address, which agents are
// handed so they can verify it. From RAILGRID_HUB_CA_FILE (a path) or
// RAILGRID_HUB_CA_DATA (PEM); neither means the system pool.
func hubCAData(log logr.Logger) []byte {
	if path := os.Getenv("RAILGRID_HUB_CA_FILE"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			log.Error(err, "RAILGRID_HUB_CA_FILE is set but unreadable")
		}
		return data
	}
	if data := os.Getenv("RAILGRID_HUB_CA_DATA"); data != "" {
		return []byte(data)
	}
	return nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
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
