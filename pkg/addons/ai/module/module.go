// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package module is the ai add-on as a module.Module: what `ai serve` runs on
// a server of its own, and what the hub runs at /services/ai.
package module

import (
	"context"
	"fmt"
	"net/http"
	"os"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/klog/v2"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assets"
	"github.com/railgrid/railgrid/pkg/addons/ai/controllers"
	"github.com/railgrid/railgrid/pkg/addons/ai/mcpconnect"
	"github.com/railgrid/railgrid/pkg/addons/ai/portal"
	"github.com/railgrid/railgrid/pkg/addons/ai/probe"
	aischeme "github.com/railgrid/railgrid/pkg/addons/ai/scheme"
	aivw "github.com/railgrid/railgrid/pkg/addons/ai/virtual-workspaces/ai"
	"github.com/railgrid/railgrid/pkg/addons/ai/virtual-workspaces/mcpserver"
	"github.com/railgrid/railgrid/pkg/addons/sdk/module"
	"github.com/railgrid/railgrid/pkg/addons/sdk/readtools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

// Name is the add-on's name (assets/addon.yaml).
const Name = "ai"

// AI is the ai add-on.
type AI struct{}

// New is the ai add-on as a module.
func New() module.Module { return AI{} }

// Name is the add-on's name.
func (AI) Name() string { return Name }

// Start runs the reconcilers and the workspaces' watches until ctx ends, and
// returns the verb, the MCP endpoint and the pages to serve.
func (AI) Start(ctx context.Context, opts module.Options) (module.Mount, error) {
	log := klog.Background().WithName(Name)
	config := opts.Config

	if err := module.WaitForKCP(ctx, log, config); err != nil {
		return module.Mount{}, err
	}

	// The add-on's reach into the workspaces that bound it, as itself, from
	// every replica: the verb reads a provider and its Secret through it, and
	// kcp is asked about callers through it. The MCP tools act as the caller.
	clusters, err := workspaces.Start(ctx, config, aiv1alpha1.APIExportName, aischeme.NewScheme())
	if err != nil {
		return module.Mount{}, err
	}
	// Callers of the add-on's own workspace are reviewed there directly,
	// everyone else's through the workspaces that bound the export: the own
	// binding never becomes Ready, because the SharedSkill CRD holds the name
	// sharedskills there.
	reviews, err := virtualworkspace.OwnWorkspaceReviews(ctx, config, clusters)
	if err != nil {
		return module.Mount{}, err
	}
	callers, err := mcpserver.CallersFor(config)
	if err != nil {
		return module.Mount{}, err
	}
	kinds, err := readtools.KindsFromExport(assets.KCP, "kcp/apiexport.yaml", aiv1alpha1.GroupName, aiv1alpha1.Version)
	if err != nil {
		return module.Mount{}, fmt.Errorf("the add-on's kinds: %w", err)
	}

	// Ready means this replica is watching every workspace that bound the
	// export and, while it leads, that the reconcilers are too.
	ready := &vwhealth.Readiness{}
	ready.Attach("workspaces", clusters)
	// A provider's base URL is a workspace user's; it is dialed from inside
	// the platform's network, so private addresses are refused unless the
	// add-on was started to allow them (development, e2e).
	// TODO(module): read through opts.Env, not the process environment.
	allowPrivate := probe.AllowPrivateEndpointsFromEnv()
	if allowPrivate {
		log.Info("Model providers at loopback and private addresses are allowed", "env", probe.EnvAllowPrivateEndpoints)
	}
	controllers.Start(ctx, config, ready, allowPrivate)

	return module.Mount{
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			aivw.New(aivw.Options{
				Reviewer:   virtualworkspace.NewReviewer(reviews),
				Workspaces: workspaces.NewDynamic(clusters),
				MCP:        mcpserver.NewHandler(callers, kinds),
				UI:         portal.Files(),
				UIHandlers: map[string]http.Handler{
					mcpconnect.CallbackName:       mcpconnect.CallbackHandler(),
					mcpconnect.CallbackScriptName: mcpconnect.CallbackScriptHandler(),
				},
				ConsoleURL: os.Getenv("RAILGRID_CONSOLE_URL"),
				Ready:      ready.Check,
				// The test and oauth verbs dial what their caller wrote.
				AllowPrivateEndpoints: allowPrivate,
				PathPrefix:            opts.PathPrefix,
			}).VirtualWorkspace(),
		},
	}, nil
}
