// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package module is the infrastructure add-on as a module.Module: what
// `infrastructure serve` runs on a server of its own, and what the hub runs
// at /services/infrastructure.
package module

import (
	"context"
	"fmt"

	"github.com/go-logr/logr"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/client-go/dynamic"
	"k8s.io/klog/v2"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/assets"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/operators"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/portal"
	krobackend "github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/backend/kro"
	infrascheme "github.com/railgrid/railgrid/pkg/addons/infrastructure/utils/scheme"
	infravw "github.com/railgrid/railgrid/pkg/addons/infrastructure/virtual-workspaces/infrastructure"
	"github.com/railgrid/railgrid/pkg/addons/infrastructure/virtual-workspaces/mcpserver"
	"github.com/railgrid/railgrid/pkg/addons/sdk/module"
	"github.com/railgrid/railgrid/pkg/addons/sdk/readtools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/vwhealth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
	"github.com/railgrid/railgrid/pkg/version"
)

// Name is the add-on's name (assets/addon.yaml).
const Name = "infrastructure"

// Infrastructure is the infrastructure add-on.
type Infrastructure struct{}

// New is the infrastructure add-on as a module.
func New() module.Module { return Infrastructure{} }

// Name is the add-on's name.
func (Infrastructure) Name() string { return Name }

// Start runs the operators and the workspaces' watches until ctx ends, and
// returns what kcp forwards to the add-on.
func (Infrastructure) Start(ctx context.Context, opts module.Options) (module.Mount, error) {
	log := klog.Background().WithName(Name)
	config := opts.Config

	// A release build runs the dev agent, the add-on sandbox toolchain and
	// the access gate published under its own tag. Set here rather than only
	// in the standalone binary: hosted in the hub, this is the only entry
	// point, and without it sandboxes fall back to :latest tags a release
	// never publishes.
	krobackend.SetVersion(version.Version)

	if err := module.WaitForKCP(ctx, log, config); err != nil {
		return module.Mount{}, err
	}

	// The add-on's reach into the workspaces that bound it, as itself, from
	// every replica: kcp is asked about callers through it.
	clusters, err := workspaces.Start(ctx, config, infrav1alpha1.APIExportName, infrascheme.NewScheme())
	if err != nil {
		return module.Mount{}, err
	}

	// Ready means this replica is watching every workspace that bound the
	// export and, while it leads, that the reconcilers are too.
	ready := &vwhealth.Readiness{}
	ready.Attach("workspaces", clusters)
	// TODO(module): the operators read KRO_KUBECONFIG and the rest of their
	// configuration from the process environment.
	if err := operators.Start(ctx, config, ready); err != nil {
		return module.Mount{}, err
	}

	// Callers of the add-on's own workspace are reviewed there directly,
	// everyone else's through the workspaces that bound the export.
	reviews, err := infravw.ReviewsFor(ctx, config, clusters)
	if err != nil {
		return module.Mount{}, err
	}
	// The verbs on an Instance are forwarded to the runtime cluster, with the
	// runtime's credential, which no caller ever holds.
	runtime, executor, err := runtimeCluster(log)
	if err != nil {
		return module.Mount{}, err
	}
	catalog, err := dynamic.NewForConfig(config)
	if err != nil {
		return module.Mount{}, err
	}
	// The workspace's MCP tools act as the caller, with their bearer.
	callers, err := mcpserver.CallersFor(config)
	if err != nil {
		return module.Mount{}, err
	}
	kinds, err := readtools.KindsFromExport(assets.KCP, "kcp/apiexport.yaml", infrav1alpha1.GroupName, infrav1alpha1.Version)
	if err != nil {
		return module.Mount{}, fmt.Errorf("the add-on's kinds: %w", err)
	}
	// A browser sign-in to a private app is the hub's, asked for as the
	// add-on on kcp's address, where the hub is mounted.
	handoffs, err := infravw.NewHubHandoffs(config)
	if err != nil {
		return module.Mount{}, err
	}

	return module.Mount{
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			infravw.New(infravw.Options{
				Reviewer:   virtualworkspace.NewReviewer(reviews),
				Workspaces: workspaces.NewDynamic(clusters),
				Templates:  infravw.NewTemplates(catalog),
				Runtime:    runtime,
				Executor:   executor,
				Handoffs:   handoffs,
				MCP:        mcpserver.NewHandler(mcpserver.Deps{Tenant: callers, Verbs: callers, Kinds: kinds}),
				UI:         portal.Files(),
				Ready:      ready.Check,
				PathPrefix: opts.PathPrefix,
			}).VirtualWorkspace(),
		},
	}, nil
}

// runtimeCluster is the cluster the Instances run on and exec there. Without
// one both are nil and every verb answers 503: there is nothing to forward to.
func runtimeCluster(log logr.Logger) (infravw.Runtime, infravw.Executor, error) {
	_, config, source, err := operators.RuntimeCluster()
	if err != nil {
		log.Info("No runtime cluster; the verbs answer 503", "reason", err.Error())
		return nil, nil, nil
	}
	runtime, err := infravw.NewRuntime(config)
	if err != nil {
		return nil, nil, fmt.Errorf("runtime cluster client: %w", err)
	}
	executor, err := infravw.NewPersistentExecutor(runtime)
	if err != nil {
		return nil, nil, fmt.Errorf("exec on the runtime cluster: %w", err)
	}
	log.Info("Verbs forward to the runtime cluster", "source", source)
	return runtime, executor, nil
}
