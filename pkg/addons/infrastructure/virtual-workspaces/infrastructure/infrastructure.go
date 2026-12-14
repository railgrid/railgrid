// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package infrastructure is the virtual workspace kcp forwards the
// infrastructure add-on's API to: the verbs on an Instance, the workspace's
// mcp resource and the add-on's micro-frontend.
//
//	a verb      /clusters/{id}/apis/infrastructure.railgrid.ai/v1alpha1/instances/{name}/{verb}[/{tail}][?component={c}]
//	a resource  /clusters/{id}/apis/infrastructure.railgrid.ai/v1alpha1/mcp
//
// The add-on's server (sdk/virtualworkspace) has decided who the caller is
// and that they may use the verb and see the Instance before anything here
// runs. A verb then reads the Instance as the add-on, resolves itself against
// the Template's verbs contract and is forwarded to the runtime cluster
// with the runtime's credential (verbs.go). The mcp resource's tools act as
// the caller, with their bearer.
package infrastructure

import (
	"context"
	"io/fs"
	"net/http"
	"slices"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Name is the virtual workspace's name.
const Name = "infrastructure"

// ResourceMCP is the workspace's MCP endpoint, a resource of the workspace
// rather than a verb on one object.
const ResourceMCP = "mcp"

// served is every verb the add-on answers, by resource. The APIExport has one
// "<resource>/<verb>" entry for each (verbs_test.go at the add-on's root keeps
// them equal); what a verb does on a given Instance is its Template's
// verbs contract.
var served = map[string][]string{
	infrav1alpha1.InstancesResource: {
		AccessVerb,
		infrav1alpha1.ActionsCredentialVerb,
		"env",
		"exec",
		infrav1alpha1.ImagePullCredentialVerb,
		"log",
		"process",
		"proxy",
		"restart",
		"runtime-status",
		"sync",
		"workspace",
	},
}

// Served is every verb the add-on answers, by resource.
func Served() map[string][]string {
	out := make(map[string][]string, len(served))
	for resource, verbs := range served {
		out[resource] = slices.Clone(verbs)
	}
	return out
}

// Serves reports whether the add-on answers verb on resource.
func Serves(resource, verb string) bool {
	return slices.Contains(served[resource], verb)
}

// Workspaces hands out clients that act as the add-on in one workspace that
// bound it (workspaces.Dynamic).
type Workspaces interface {
	For(ctx context.Context, cluster string) (dynamic.Interface, error)
}

// Reviewer asks kcp what a caller may do in a workspace
// (virtualworkspace.Reviewer).
type Reviewer interface {
	Allowed(ctx context.Context, cluster string, who user.Info, attrs authorizationv1.ResourceAttributes) (bool, error)
}

// Options configures the virtual workspace.
type Options struct {
	// Reviewer asks kcp who a caller is and what they may do.
	Reviewer *virtualworkspace.Reviewer
	// Workspaces acts as the add-on in the workspaces that bound it.
	Workspaces Workspaces
	// Templates reads the catalog in the add-on's own workspace.
	Templates Templates
	// Runtime is the cluster the Instances run on. Unset, every verb
	// answers 503.
	Runtime Runtime
	// Executor runs exec sessions on the runtime. Unset, exec answers 503.
	Executor Executor
	// Handoffs asks the hub for a browser sign-in to a private app. Unset,
	// the access verb cannot open one.
	Handoffs Handoffs
	// MCP answers the workspace's mcp resource.
	MCP http.Handler
	// UI is the micro-frontend, served as the workspace's ui resource.
	UI fs.FS
	// Ready reports whether the add-on can serve.
	Ready func() error
	// PathPrefix is where the add-on is mounted on its server
	// (virtualworkspace.WorkspacesOptions.PathPrefix).
	PathPrefix string
}

// Server answers what kcp forwards to the infrastructure add-on.
type Server struct {
	opts       Options
	reviewer   Reviewer
	workspaces Workspaces
	templates  Templates
	runtime    Runtime
	executor   Executor
	handoffs   Handoffs
}

// New builds the server.
func New(opts Options) *Server {
	s := &Server{
		opts:       opts,
		workspaces: opts.Workspaces,
		templates:  opts.Templates,
		runtime:    opts.Runtime,
		executor:   opts.Executor,
		handoffs:   opts.Handoffs,
	}
	if opts.Reviewer != nil {
		s.reviewer = opts.Reviewer
	}
	return s
}

// VirtualWorkspace is the infrastructure add-on's API, as kcp forwards it.
func (h *Server) VirtualWorkspace() rootapiserver.NamedVirtualWorkspace {
	return virtualworkspace.Workspaces(Name, h, virtualworkspace.WorkspacesOptions{
		Group:      infrav1alpha1.GroupName,
		Resources:  []string{ResourceMCP},
		UI:         h.opts.UI,
		Reviewer:   h.opts.Reviewer,
		Ready:      h.opts.Ready,
		PathPrefix: h.opts.PathPrefix,
	})
}

// ServeHTTP hands a verb the add-on serves to the verbs and the mcp resource
// to the MCP server. Both read the request, the caller and the bearer from
// the context the add-on's server put them in. Anything else is a 404,
// whoever asks.
func (h *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req, ok := virtualworkspace.RequestFrom(r.Context())
	if !ok || req.Group != infrav1alpha1.GroupName || req.Version != infrav1alpha1.Version {
		http.NotFound(w, r)
		return
	}
	switch {
	case !req.IsResource() && Serves(req.Resource, req.Verb):
		if h.runtime == nil {
			http.Error(w, "the add-on runs without a runtime cluster", http.StatusServiceUnavailable)
			return
		}
		h.serveVerb(w, r)
	case req.IsResource() && req.Resource == ResourceMCP && h.opts.MCP != nil:
		h.opts.MCP.ServeHTTP(w, r)
	default:
		http.NotFound(w, r)
	}
}
