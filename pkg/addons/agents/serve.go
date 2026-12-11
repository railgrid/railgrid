// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package main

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
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels/oauth"
	"github.com/railgrid/railgrid/pkg/addons/agents/chat"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers"
	"github.com/railgrid/railgrid/pkg/addons/agents/discord"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/inbound"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/inboundtoken"
	"github.com/railgrid/railgrid/pkg/addons/agents/mcpapps"
	agentprojects "github.com/railgrid/railgrid/pkg/addons/agents/projects"
	"github.com/railgrid/railgrid/pkg/addons/agents/repository"
	agentsscheme "github.com/railgrid/railgrid/pkg/addons/agents/scheme"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	storememory "github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	storepostgres "github.com/railgrid/railgrid/pkg/addons/agents/store/postgres"
	agentsvw "github.com/railgrid/railgrid/pkg/addons/agents/virtual-workspaces/agents"
	"github.com/railgrid/railgrid/pkg/addons/agents/virtual-workspaces/mcpserver"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/blobs"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	assistantpostgres "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/postgres"
	"github.com/railgrid/railgrid/pkg/addons/ai/skills"
	"github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
	"github.com/railgrid/railgrid/pkg/addons/sdk/readtools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

// addonName is the add-on's name (assets/addon.yaml).
const addonName = "agents"

// runServe runs the add-on until ctx ends: the verbs and the MCP endpoint
// kcp forwards, the public listener, the pages, and the reconcilers.
func runServe(ctx context.Context) error {
	log := klog.Background().WithName(addonName)

	config, err := loadConfig()
	if err != nil {
		return fmt.Errorf("serve needs the kubeconfig `init --write-kubeconfig` wrote (set RAILGRID_PROVIDER_KUBECONFIG): %w", err)
	}

	// Prometheus metrics on a listener of their own, never the serving port.
	go metrics.Serve(ctx, metrics.ListenFromEnv())

	if err := waitForKCP(ctx, log, config); err != nil {
		return err
	}

	own, turns, err := openStores(ctx, log)
	if err != nil {
		return err
	}
	defer func() { _ = own.Close(); _ = turns.Close() }()

	// The add-on's reach into the workspaces that bound it, as itself, from
	// every replica: the verbs and the public listener act through it, and
	// kcp is asked about callers through it. The MCP tools act as the caller.
	clusters, err := workspaces.Start(ctx, config, agentsv1alpha1.APIExportName, agentsscheme.NewScheme())
	if err != nil {
		return err
	}
	callers, err := mcpserver.CallersFor(config)
	if err != nil {
		return err
	}
	kinds, err := readtools.KindsFromExport(assets, "assets/kcp/apiexport.yaml", agentsv1alpha1.GroupName, agentsv1alpha1.Version)
	if err != nil {
		return fmt.Errorf("the add-on's kinds: %w", err)
	}

	publicURL := strings.TrimSpace(os.Getenv("AGENTS_PUBLIC_URL"))
	key := inboundtoken.Key(os.Getenv("AGENTS_INBOUND_KEY"), os.Getenv("RAILGRID_PROVIDER_KUBECONFIG"))
	if publicURL == "" || key == nil {
		log.Info("No public address: Webhooks and Channels get no URL (set AGENTS_PUBLIC_URL, and AGENTS_INBOUND_KEY without RAILGRID_PROVIDER_KUBECONFIG)")
	}

	// The files attached to chats: receipts in the assistant store, bytes in
	// the blob store. Every replica collects what expired.
	blobStore, where, err := blobs.FromEnv(ctx, "AGENTS")
	if err != nil {
		return fmt.Errorf("the attachments' blob store: %w", err)
	}
	log.Info("Attachments", "store", where)
	files := &attachments.Service{Turns: turns, Blobs: blobStore}
	go files.Sweep(ctx, attachmentSweepInterval)

	// The turn engine, built on every replica: any of them runs the turns
	// whose lease it holds, and recovers the ones whose worker died.
	hooks := &engine.Hooks{
		Clusters:    clusters,
		Identities:  workloadidentity.NewIdentities(clusters, controllers.IdentityPrefix),
		Store:       own,
		Turns:       turns,
		Attachments: files,
	}
	// Repository runs: the clone source of each dispatch, and the result
	// published through the code add-on, as the Agent; their artifacts are
	// kept in the blob store.
	agentConfigs, err := repository.WorkspaceConfigs(config)
	if err != nil {
		return err
	}
	repos := &repository.Results{Identities: hooks.Identities, Config: agentConfigs, Blobs: blobStore}
	hooks.Repositories = repos
	eng, err := newEngine(config, hooks, turns)
	if err != nil {
		return err
	}
	defer eng.Close()
	go eng.RunRecovery(ctx, recoveryInterval)

	// Folded Project module (files, templates, sandbox, publishing, releases,
	// project MCP tools): shares this add-on's manager, turn engine, and
	// process without running any second assistant engine.
	projMod, err := agentprojects.Open(ctx, log, config, clusters)
	if err != nil {
		return err
	}
	defer func() { _ = projMod.Close() }()
	projCtrlOpts := projMod.ControllerOptions(true, true)

	// What people write on a Channel, from the public listener or the
	// Discord gateway: commands answered at once, anything else a Run.
	receiver := &chat.Receiver{Store: own, Turns: turns, Engine: eng, Key: key}
	signIn := &oauth.Flow{PublicURL: publicURL, Key: key, Apps: oauth.AppsFromEnv()}

	ready := &vwhealth.Readiness{}
	ready.Attach("workspaces", clusters)
	controllers.Start(ctx, config, controllers.Options{
		Store: own, Turns: turns, Engine: eng, PublicURL: publicURL, Key: key, Ready: ready,
		Gateway: &discord.Gateway{Chat: receiver}, Repositories: repos, Purger: eng, Grants: signIn,
		Projects: &projCtrlOpts,
	})

	public := &http.Server{
		Addr:              envOr("AGENTS_PUBLIC_ADDR", ":8093"),
		Handler:           inbound.Handler(inbound.Options{Clusters: clusters, Store: own, Key: key, Chat: receiver, OAuth: signIn}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		log.Info("Public listener for webhooks and channels", "addr", public.Addr, "url", publicURL)
		if err := listenAndServe(ctx, public); err != nil {
			log.Error(err, "the public listener failed; webhooks and channels receive nothing")
		}
	}()

	// A harness agent configures itself through the mcp resource
	// (mcpserver/selfconfig.go), with its own token.
	selfReview, _ := hooks.Identities.(engine.AccessReviewer)
	selfConfigMCP := mcpserver.SelfConfigOptions{Clusters: clusters, Review: selfReview, Turns: turns}

	// The MCP App HTML the operator reviewed, by exact digest: the add-on's
	// own configuration, never a tenant's object. Empty shows no app.
	appDigests, err := mcpapps.ParseApproved(os.Getenv(mcpapps.EnvApprovedDigests))
	if err != nil {
		return fmt.Errorf("%s: %w", mcpapps.EnvApprovedDigests, err)
	}
	log.Info("MCP App views", "reviewedConnections", len(appDigests))

	// The add-on's server is a virtual-workspace root API server, like the
	// hub's: what kcp forwards is authenticated and authorized there, in the
	// workspace it is for, before a verb, the MCP endpoint or the
	// micro-frontend's files are served.
	reviewer := virtualworkspace.NewReviewer(virtualworkspace.ReviewsFromClusters(clusters))
	server, err := virtualworkspace.New(virtualworkspace.Options{
		Name: addonName,
		Addr: ":" + envOr("PORT", "8089"),
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			agentsvw.New(agentsvw.Options{
				Reviewer:      reviewer,
				Clusters:      clusters,
				Store:         own,
				Turns:         turns,
				Engine:        eng,
				PublicURL:     publicURL,
				Key:           key,
				Attachments:   files,
				OAuth:         signIn,
				Repositories:  repos,
				AppViews:      eng,
				MCPAppDigests: appDigests,
				AddonSkills: func(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, allowGroup func(context.Context, string) (bool, error)) ([]skills.Source, error) {
					return eng.AddonSkillsForAgent(ctx, cluster, agent, allowGroup)
				},
				MCP:   mcpserver.NewHandlerWithSelfConfig(callers, selfConfigMCP, kinds),
				UI:    portalFiles(),
				Ready: ready.Check,
			}).VirtualWorkspace(),
			projMod.VirtualWorkspace(reviewer, ready.Check),
		},
		CertFile: os.Getenv("RAILGRID_AGENTS_TLS_CERT_FILE"),
		KeyFile:  os.Getenv("RAILGRID_AGENTS_TLS_KEY_FILE"),
		// What kcp is known by when it forwards a request (kcp's
		// --virtual-resource-endpoint-client-cert-file): the CA of that
		// certificate. Without it, and TLS, nothing kcp forwards is served.
		ClientCAFile: os.Getenv("RAILGRID_AGENTS_KCP_CLIENT_CA_FILE"),
	})
	if err != nil {
		return err
	}
	return server.Run(ctx)
}

// recoveryInterval is how often a replica looks for turns whose worker
// died; the engine's lease lapses in 30s.
const recoveryInterval = 10 * time.Second

// attachmentSweepInterval is how often a replica collects the attachments
// that expired as drafts or lost their session.
const attachmentSweepInterval = 10 * time.Minute

// newEngine is the assistant turn engine, with the add-on's hooks, on the
// assistant store. A turn reaches the other add-ons' mcp resources through
// the kcp the add-on's kubeconfig names, with the Agent's own token.
func newEngine(config *rest.Config, hooks *engine.Hooks, turns assistantstore.Store) (*engine.Adapter, error) {
	return engine.New(engine.Options{
		Hooks: hooks,
		Store: turns,
		KCP:   config,
		// Where a harness on an edge reaches kcp: its self-configuration
		// tools are the add-on's mcp resource there.
		HubExternalURL: os.Getenv("RAILGRID_HUB_EXTERNAL_URL"),
		Runtimes: map[string]runtime.Runtime{
			modelruntime.Name: modelruntime.New(modelruntime.Options{}),
			harness.Name:      harness.New(harness.Options{}),
		},
	})
}

// openStores opens the add-on's store and the assistant store, both on
// AGENTS_DATABASE_URL, or in memory without one: a single replica that
// forgets everything on restart.
func openStores(ctx context.Context, log logr.Logger) (store.Store, assistantstore.Store, error) {
	dsn := strings.TrimSpace(os.Getenv("AGENTS_DATABASE_URL"))
	if dsn == "" {
		log.Info("AGENTS_DATABASE_URL is not set: deliveries, memories and turns are kept in memory and lost on restart")
		return storememory.New(), assistantmemory.New(), nil
	}
	own, err := storepostgres.Open(ctx, dsn)
	if err != nil {
		return nil, nil, fmt.Errorf("the agents store: %w", err)
	}
	turns, err := assistantpostgres.Open(ctx, dsn, assistantpostgres.Options{})
	if err != nil {
		_ = own.Close()
		return nil, nil, fmt.Errorf("the assistant store: %w", err)
	}
	return own, turns, nil
}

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

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
