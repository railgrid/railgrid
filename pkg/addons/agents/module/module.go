// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package module is the agents add-on as a module.Module: what `agents serve`
// runs on a server of its own, and what the hub runs at /services/agents.
package module

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/assets"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels/oauth"
	"github.com/railgrid/railgrid/pkg/addons/agents/chat"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers"
	"github.com/railgrid/railgrid/pkg/addons/agents/discord"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/inbound"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/inboundtoken"
	"github.com/railgrid/railgrid/pkg/addons/agents/mcpapps"
	"github.com/railgrid/railgrid/pkg/addons/agents/portal"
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
	appsbackend "github.com/railgrid/railgrid/pkg/addons/apps/backend"
	"github.com/railgrid/railgrid/pkg/addons/sdk/module"
	"github.com/railgrid/railgrid/pkg/addons/sdk/presence"
	"github.com/railgrid/railgrid/pkg/addons/sdk/readtools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/turnauth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

// Name is the add-on's name (assets/addon.yaml).
const Name = "agents"

// recoveryInterval is how often a replica looks for turns whose worker
// died; the engine's lease lapses in 30s.
const recoveryInterval = 10 * time.Second

// attachmentSweepInterval is how often a replica collects the attachments
// that expired as drafts or lost their session.
const attachmentSweepInterval = 10 * time.Minute

// Agents is the agents add-on.
type Agents struct{}

// New is the agents add-on as a module.
func New() module.Module { return Agents{} }

// Name is the add-on's name.
func (Agents) Name() string { return Name }

// Start runs the turn engine, the reconcilers and the workspaces' watches
// until ctx ends, and returns the verbs and the MCP endpoint kcp forwards,
// the pages, and the public listener for webhooks and channels. What it
// opens is closed when ctx ends, or at once if it fails.
func (Agents) Start(ctx context.Context, opts module.Options) (mount module.Mount, err error) {
	log := klog.Background().WithName(Name)
	config := opts.Config

	// What is open, closed in reverse once ctx ends, or now on failure.
	var closers []func()
	defer func() {
		closeAll := func() {
			for i := len(closers) - 1; i >= 0; i-- {
				closers[i]()
			}
		}
		if err != nil {
			closeAll()
			return
		}
		context.AfterFunc(ctx, closeAll)
	}()

	if err := module.WaitForKCP(ctx, log, config); err != nil {
		return mount, err
	}

	own, turns, err := openStores(ctx, log, opts)
	if err != nil {
		return mount, err
	}
	closers = append(closers, func() { _ = own.Close(); _ = turns.Close() })

	var presenceBus presence.Bus
	if pg, ok := turns.(*assistantpostgres.Store); ok {
		presenceBus = pg.PresenceBus()
	}
	presenceHub := presence.NewHub(presenceBus)
	closers = append(closers, presenceHub.Close)

	// The add-on's reach into the workspaces that bound it, as itself, from
	// every replica: the verbs and the public listener act through it, and
	// kcp is asked about callers through it. The MCP tools act as the caller.
	clusters, err := workspaces.Start(ctx, config, agentsv1alpha1.APIExportName, agentsscheme.NewScheme())
	if err != nil {
		return mount, err
	}
	callers, err := mcpserver.CallersFor(config)
	if err != nil {
		return mount, err
	}
	kinds, err := readtools.KindsFromExport(assets.KCP, "kcp/apiexport.yaml", agentsv1alpha1.GroupName, agentsv1alpha1.Version)
	if err != nil {
		return mount, fmt.Errorf("the add-on's kinds: %w", err)
	}

	// The inbound key is the add-on's own: AGENTS_INBOUND_KEY, or derived
	// from the add-on's kubeconfig, never from another add-on's or the hub's.
	publicURL := strings.TrimSpace(opts.Env("AGENTS_PUBLIC_URL"))
	key := inboundtoken.Key(opts.Env("AGENTS_INBOUND_KEY"), opts.KubeconfigPath)
	if publicURL == "" || key == nil {
		log.Info("No public address: Webhooks and Channels get no URL (set AGENTS_PUBLIC_URL, and AGENTS_INBOUND_KEY without a kubeconfig file)")
	}

	// The files attached to chats: receipts in the assistant store, bytes in
	// the blob store. Every replica collects what expired.
	// TODO(module): blobs.FromEnv reads AGENTS_* from the process environment.
	blobStore, where, err := blobs.FromEnv(ctx, "AGENTS")
	if err != nil {
		return mount, fmt.Errorf("the attachments' blob store: %w", err)
	}
	log.Info("Attachments", "store", where)
	files := &attachments.Service{Turns: turns, Blobs: blobStore}
	go files.Sweep(ctx, attachmentSweepInterval)

	// The turn engine, built on every replica: any of them runs the turns
	// whose lease it holds, and recovers the ones whose worker died.
	hooks := &engine.Hooks{
		Clusters:           clusters,
		DirectSharedSkills: true,
		Identities:         workloadidentity.NewIdentities(clusters, controllers.IdentityPrefix),
		Store:              own,
		Turns:              turns,
		Attachments:        files,
	}
	// Repository runs: the clone source of each dispatch, and the result
	// published through the code add-on, as the Agent; their artifacts are
	// kept in the blob store.
	agentConfigs, err := repository.WorkspaceConfigs(config)
	if err != nil {
		return mount, err
	}
	repos := &repository.Results{Identities: hooks.Identities, Config: agentConfigs, Blobs: blobStore}
	hooks.Repositories = repos
	studioBackends, err := appsbackend.FromEnv(opts.Env)
	if err != nil {
		return mount, err
	}
	if opts.TurnSigner == nil {
		agentTurnKeys, err := turnauth.NewSecretKeySource(config, "default", turnauth.TurnKeysSecretName)
		if err != nil {
			return mount, fmt.Errorf("turn identity keys: %w", err)
		}
		if err := ensureTurnKeysWithRetry(ctx, log, agentTurnKeys); err != nil {
			return mount, fmt.Errorf("ensuring turn identity keys: %w", err)
		}
		if _, err := agentTurnKeys.Keys(ctx); err != nil {
			return mount, fmt.Errorf("validating turn identity keys: %w", err)
		}
		go keepTurnKeysEnsured(ctx, log, agentTurnKeys, time.Minute)
		opts.TurnSigner = turnauth.NewSigner(agentTurnKeys, nil)
		log.Info("Turn identity signing enabled", "mode", "dedicated", "secret", "default/"+turnauth.TurnKeysSecretName)
	} else {
		log.Info("Turn identity signing enabled", "mode", "hosted")
	}
	var turnKey []byte
	if len(key) > 0 {
		sum := sha256.Sum256(append([]byte("railgrid-agents-turn-token:"), key...))
		turnKey = sum[:]
	}
	eng, err := newEngine(config, hooks, turns, studioBackends, opts, turnKey)
	if err != nil {
		return mount, err
	}
	closers = append(closers, eng.Close)
	go eng.RunRecovery(ctx, recoveryInterval)

	// Folded Project module (files, templates, sandbox, publishing, releases,
	// project MCP tools): shares this add-on's manager, turn engine, and
	// process without running any second assistant engine.
	projMod, err := agentprojects.Open(ctx, log, config, clusters, studioBackends)
	if err != nil {
		return mount, err
	}
	closers = append(closers, func() { _ = projMod.Close() })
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

	// A harness agent configures itself through the mcp resource
	// (mcpserver/selfconfig.go), with its own token.
	selfReview, _ := hooks.Identities.(engine.AccessReviewer)
	// A harness reaches its workspace's tools through the same resource
	// (mcpserver/gateway.go), opened by the engine as a model turn's are.
	gwCache := mcpserver.NewGatewayCache()
	selfConfigMCP := mcpserver.SelfConfigOptions{
		Clusters:   clusters,
		Review:     selfReview,
		Turns:      turns,
		Workspace:  eng,
		SigningKey: turnKey,
		Gateways:   gwCache,
	}
	eng.SetVisibilityInvalidator(gwCache.InvalidateSession)
	// A project an agent creates in a person's chat gets its development
	// add-on asked for as that person, the same checks of the turn applied.
	projMod.OnBehalf = selfConfigMCP.PersonOfTurn

	// The MCP App HTML the operator reviewed, by exact digest: the add-on's
	// own configuration, never a tenant's object. Empty shows no app.
	appDigests, err := mcpapps.ParseApproved(opts.Env(mcpapps.EnvApprovedDigests))
	if err != nil {
		return mount, fmt.Errorf("%s: %w", mcpapps.EnvApprovedDigests, err)
	}
	log.Info("MCP App views", "reviewedConnections", len(appDigests))

	reviewer := virtualworkspace.NewReviewer(virtualworkspace.ReviewsFromClusters(clusters))
	return module.Mount{
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			agentsvw.New(agentsvw.Options{
				Reviewer:           reviewer,
				Clusters:           clusters,
				DirectSharedSkills: true,
				Store:              own,
				Turns:              turns,
				Engine:             eng,
				Subagents:          eng,
				PullRequests:       eng,
				Presence:           presenceHub,
				ShutdownCtx:        ctx,
				PublicURL:          publicURL,
				Key:                key,
				Attachments:        files,
				AnnotationCapture:  projMod.CaptureAnnotationRegion,
				OAuth:              signIn,
				Repositories:       repos,
				AppViews:           eng,
				EdgeWorkspaces:     eng,
				MCPAppDigests:      appDigests,
				AddonSkills: func(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, allowGroup func(context.Context, string) (bool, error)) ([]skills.Source, error) {
					return eng.AddonSkillsForAgent(ctx, cluster, agent, allowGroup)
				},
				MCP:        mcpserver.NewHandlerWithSelfConfig(callers, selfConfigMCP, kinds),
				UI:         portal.Files(),
				Ready:      ready.Check,
				PathPrefix: opts.PathPrefix,
			}).VirtualWorkspace(),
			projMod.VirtualWorkspace(reviewer, ready.Check, opts.PathPrefix),
		},
		Listeners: []module.Listener{{
			Name:    "public: webhooks and channels",
			Addr:    envOr(opts, "AGENTS_PUBLIC_ADDR", ":8093"),
			Handler: inbound.Handler(inbound.Options{Clusters: clusters, Store: own, Key: key, Chat: receiver, OAuth: signIn}),
		}},
	}, nil
}

// newEngine is the assistant turn engine, with the add-on's hooks, on the
// assistant store. A turn reaches the other add-ons' mcp resources through
// the kcp the add-on's kubeconfig names, with the Agent's own token.
func newEngine(config *rest.Config, hooks *engine.Hooks, turns assistantstore.Store, studioBackends appsbackend.Backends, opts module.Options, turnKey []byte) (*engine.Adapter, error) {
	return engine.New(engine.Options{
		Hooks:    hooks,
		Store:    turns,
		KCP:      config,
		Backends: studioBackends,
		// Where a harness on an edge reaches kcp: its self-configuration
		// tools are the add-on's mcp resource there.
		HubExternalURL: opts.Env("RAILGRID_HUB_EXTERNAL_URL"),
		SigningKey:     turnKey,
		TurnSigner:     opts.TurnSigner,
		Runtimes: map[string]runtime.Runtime{
			modelruntime.Name: modelruntime.New(modelruntime.Options{}),
			harness.Name:      harness.New(harness.Options{}),
		},
	})
}

// openStores opens the add-on's store and the assistant store, both on
// AGENTS_DATABASE_URL, or in memory without one: a single replica that
// forgets everything on restart.
func openStores(ctx context.Context, log logr.Logger, opts module.Options) (store.Store, assistantstore.Store, error) {
	dsn := strings.TrimSpace(opts.Env("AGENTS_DATABASE_URL"))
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

func envOr(opts module.Options, name, fallback string) string {
	if value := opts.Env(name); value != "" {
		return value
	}
	return fallback
}

func ensureTurnKeysWithRetry(ctx context.Context, log logr.Logger, ks *turnauth.SecretKeySource) error {
	const maxWait = 60 * time.Second
	deadline := time.Now().Add(maxWait)
	delay := 500 * time.Millisecond
	for {
		err := ks.Ensure(ctx)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return err
		}
		sleep := min(delay, remaining)
		log.Info("Retrying turn identity key ensure", "err", err.Error(), "retryIn", sleep)
		timer := time.NewTimer(sleep)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		delay = min(delay*2, 5*time.Second)
	}
}

func keepTurnKeysEnsured(ctx context.Context, log logr.Logger, ks *turnauth.SecretKeySource, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := ks.Ensure(ctx); err != nil && ctx.Err() == nil {
				log.Error(err, "Re-ensuring turn identity keys failed")
			}
		}
	}
}
