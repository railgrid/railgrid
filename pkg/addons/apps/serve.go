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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/blobs"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	assistantpostgres "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/postgres"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsassistant "github.com/railgrid/railgrid/pkg/addons/apps/assistant"
	"github.com/railgrid/railgrid/pkg/addons/apps/assistant/preview"
	"github.com/railgrid/railgrid/pkg/addons/apps/controllers"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/store"
	storememory "github.com/railgrid/railgrid/pkg/addons/apps/store/memory"
	storepostgres "github.com/railgrid/railgrid/pkg/addons/apps/store/postgres"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	appsvw "github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/addonflow"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/development"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/projects"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/release"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/thumbnail"
	appsverbs "github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	appsmcp "github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/mcpserver"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

// addonName is the add-on's name (assets/addon.yaml).
const addonName = appsv1alpha1.Owner

// runServe runs the add-on until ctx ends: the reconcilers, and the server
// kcp forwards the add-on's verbs to.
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

	// What the add-on keeps outside kcp, and the projects' working copies.
	appsStore, err := openStore(ctx, log)
	if err != nil {
		return err
	}
	defer func() { _ = appsStore.Close() }()
	files := openWorkingCopies(log)

	// The add-on's reach into the workspaces that bound it, as itself, from
	// every replica: kcp is asked about callers through it.
	clusters, err := workspaces.Start(ctx, config, appsv1alpha1.APIExportName, appsscheme.NewScheme())
	if err != nil {
		return err
	}

	// The assistant's conversations, and the files attached to them and the
	// screenshots turns take: receipts in the assistant store, bytes in the
	// blob store (APPS_BLOB_STORE). Every replica collects what expired.
	turns, err := openAssistantStore(ctx, log)
	if err != nil {
		return err
	}
	defer func() { _ = turns.Close() }()
	blobStore, where, err := blobs.FromEnv(ctx, "APPS")
	if err != nil {
		return fmt.Errorf("the attachments' blob store: %w", err)
	}
	log.Info("Attachments", "store", where)
	uploads := &attachments.Service{Turns: turns, Blobs: blobStore}
	// Drafts (uploads no message has bound yet) expire by the clock, and are
	// rows with no object in kcp to watch: every replica collects them. An
	// attachment that loses its session is collected by the Session's and the
	// Project's finalizers (controllers/session, controllers/project).
	go uploads.Sweep(ctx, attachmentSweepInterval)

	// A project's integrations with other add-ons' objects: its verbs and
	// the assistant's tools, as the Project through kcp.
	projectIntegrations, err := newIntegrations(clusters, config)
	if err != nil {
		return err
	}

	// The project assistant, on every replica: any of them runs the turns
	// whose lease it holds, and recovers the ones whose worker died.

	// Turning a project into an add-on of the organization, as the person
	// it is for: its development add-on when it is created, and the
	// assistant's add-on tools.
	callers := addonrequests.CallersFor(config)
	addonFlow := addonflow.New(callers)
	projectAssistant, err := appsassistant.New(appsassistant.Options{
		Store:       turns,
		Attachments: uploads,
		Workspaces:  appsverbs.FromClusters(clusters, appsscheme.NewScheme()),
		Identities:  workloadidentity.NewIdentities(clusters, controllers.ProjectIdentityPrefix),
		Files:       files,
		// The other add-ons' tools, reached through kcp as the Project.
		KCP: config,
		// The project's integrations and their approved actions, and
		// turning the project into an add-on of the organization, as the
		// session's person.
		Sources: []appsassistant.Source{
			projectIntegrations.AssistantSource(),
			addonFlow.AssistantSource(),
		},
	})
	if err != nil {
		return err
	}
	defer projectAssistant.Close()
	// A turn whose worker died leaves only a lease in the store lapsing; that
	// is no event anyone can watch, so every replica looks for lapsed leases
	// on a clock and resumes those turns.
	go projectAssistant.RunRecovery(ctx, assistantRecoveryInterval)

	// The development sandbox as the reconcilers reach it: the working copy
	// synced into it, and the thumbnails taken of its preview.
	devOpts := development.Options{
		SourceTree:                   development.FileStoreTree(files),
		PreviewInsecureSkipTLSVerify: os.Getenv("RAILGRID_APPS_PREVIEW_INSECURE_SKIP_TLS_VERIFY") == "true",
	}
	thumbnails := thumbnail.New(thumbnail.Options{
		Store: appsStore, Files: files,
		// A project card's thumbnail is taken by the Studio's browser,
		// signed in to a private preview through a one-use handoff.
		Capture: preview.CaptureThumbnail(preview.ThumbnailOptions{
			Preview: projectAssistant.ThumbnailPreview, Handoff: projectAssistant.ThumbnailHandoff,
		}),
		Serves: development.New(devOpts).PreviewServes,
	})

	// Ready means this replica is watching every workspace that bound the
	// export and, while it leads, that the reconcilers are too. A deleted
	// project's conversations go with it.
	ready := &vwhealth.Readiness{}
	ready.Attach("workspaces", clusters)
	actionsURL, actionsCA, err := actionsAddress(config)
	if err != nil {
		return err
	}
	controllers.Start(ctx, config, ready, controllers.Options{
		Files: files, Store: appsStore, Purge: appsassistant.PurgeProject(turns, uploads),
		ActionsExternalURL: actionsURL, ActionsCABundle: actionsCA,
		Development:   development.NewSyncer(devOpts.SourceTree),
		Thumbnails:    thumbnails,
		Conversations: projectAssistant.Conversations(),
	})

	// The workspace's MCP server, acting strictly as the caller.
	mcpCallers, err := appsmcp.CallersFor(config)
	if err != nil {
		return err
	}

	// The add-on's server is a virtual-workspace root API server, like the
	// hub's: what kcp forwards is authenticated and authorized there, in the
	// workspace it is for, before a verb is served.
	server, err := virtualworkspace.New(virtualworkspace.Options{
		Name: addonName,
		Addr: ":" + envOr("PORT", "8087"),
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			appsvw.New(appsvw.Options{
				Reviewer: virtualworkspace.NewReviewer(virtualworkspace.ReviewsFromClusters(clusters)),
				Ready:    ready.Check,
				// Verbs act as the add-on in the workspace they address.
				Workspaces: appsverbs.FromClusters(clusters, appsscheme.NewScheme()),
				Projects:   projects.Options{Files: files, DevelopmentAddon: addonFlow.DevelopmentAddon},
				// A promotion of an add-on project asks for its production
				// add-on as the person promoting.
				Release:     release.Options{Callers: callers},
				Development: devOpts,
				Store:       appsStore,
				Thumbnails:  thumbnails,
				Assistant:   projectAssistant,
				// A project's integrations with other add-ons' objects.
				Integrations: projectIntegrations,
				// The workspace's MCP resource.
				MCP: appsmcp.NewHandler(mcpCallers),
				// The micro-frontend, the workspace's ui resource.
				UI: portalFiles(),
			}).VirtualWorkspace(),
		},
		CertFile: os.Getenv("RAILGRID_APPS_TLS_CERT_FILE"),
		KeyFile:  os.Getenv("RAILGRID_APPS_TLS_KEY_FILE"),
		// What kcp is known by when it forwards a request (kcp's
		// --virtual-resource-endpoint-client-cert-file): the CA of that
		// certificate. Without it, and TLS, nothing kcp forwards is served.
		ClientCAFile: os.Getenv("RAILGRID_APPS_KCP_CLIENT_CA_FILE"),
	})
	if err != nil {
		return err
	}
	return server.Run(ctx)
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

// openStore opens the add-on's store on APPS_DATABASE_URL, or in memory
// without one: a single replica that forgets it on restart.
func openStore(ctx context.Context, log logr.Logger) (store.Store, error) {
	dsn := strings.TrimSpace(os.Getenv("APPS_DATABASE_URL"))
	if dsn == "" {
		log.Info("APPS_DATABASE_URL is not set: project thumbnails are kept in memory and lost on restart")
		return storememory.New(), nil
	}
	s, err := storepostgres.Open(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("the apps store: %w", err)
	}
	return s, nil
}

// openWorkingCopies is the projects' working copies, under
// APPS_WORKSPACE_ROOT (a volume in a deployment), else the temporary
// directory. The directory holds the files and nothing else: each working
// copy's ledger is its Project's status, carried on every call's context.
func openWorkingCopies(log logr.Logger) *workspace.FileStore {
	root := strings.TrimSpace(os.Getenv("APPS_WORKSPACE_ROOT"))
	if root == "" {
		root = filepath.Join(os.TempDir(), "railgrid-apps-workspaces")
	}
	log.Info("Working copies", "root", root)
	files := workspace.NewFileStore(root)
	files.RequireContextLedger()
	return files
}

// attachmentSweepInterval is how often a replica collects the attachments
// that expired as drafts or lost their session.
const attachmentSweepInterval = 10 * time.Minute

// assistantRecoveryInterval is how often a replica looks for turns whose
// worker died; a turn's lease lapses in 30s.
const assistantRecoveryInterval = 10 * time.Second

// openAssistantStore opens the assistant store on APPS_DATABASE_URL, beside
// the add-on's own, or in memory without one: a single replica that forgets
// its conversations on restart.
func openAssistantStore(ctx context.Context, log logr.Logger) (assistantstore.Store, error) {
	dsn := strings.TrimSpace(os.Getenv("APPS_DATABASE_URL"))
	if dsn == "" {
		log.Info("APPS_DATABASE_URL is not set: the assistant's conversations are kept in memory and lost on restart")
		return assistantmemory.New(), nil
	}
	s, err := assistantpostgres.Open(ctx, dsn, assistantpostgres.Options{})
	if err != nil {
		return nil, fmt.Errorf("the assistant store: %w", err)
	}
	return s, nil
}
