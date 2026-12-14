// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

// Package code is the virtual workspace kcp forwards the code add-on's API
// to: its verbs, and the workspace's mcp resource.
//
//	a verb      /clusters/{id}/apis/code.railgrid.ai/v1alpha1/{resource}/{name}/{verb}
//	a resource  /clusters/{id}/apis/code.railgrid.ai/v1alpha1/mcp
//
// The add-on's server (sdk/virtualworkspace) has decided who the caller is
// and that they may, before anything here runs. The verbs then act as the
// add-on, through its export's virtual workspace; the mcp resource's tools act
// as the caller, with their bearer.
package code

import (
	"io/fs"
	"net/http"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/virtual-workspaces/actions"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Name is the virtual workspace's name.
const Name = "code"

// ResourceMCP is the workspace's MCP endpoint, a resource of the workspace
// rather than a verb on one object.
const ResourceMCP = "mcp"

// Options configures the virtual workspace.
type Options struct {
	// UI is the micro-frontend, served as the workspace's ui resource.
	UI fs.FS
	// UIHandlers serve the objects of the ui resource that are not files
	// (the GitHub sign-in's).
	UIHandlers map[string]http.Handler
	// Reviewer asks kcp who a caller is and what they may do.
	Reviewer *virtualworkspace.Reviewer
	// Actions answers the verbs.
	Actions http.Handler
	// MCP answers the workspace's mcp resource.
	MCP http.Handler
	// Ready reports whether the add-on can serve.
	Ready func() error
	// PathPrefix is where the add-on is mounted on its server
	// (virtualworkspace.WorkspacesOptions.PathPrefix).
	PathPrefix string
}

// VirtualWorkspace is the code add-on's API, as kcp forwards it.
func VirtualWorkspace(opts Options) rootapiserver.NamedVirtualWorkspace {
	return virtualworkspace.Workspaces(Name, Handler(opts.Actions, opts.MCP), virtualworkspace.WorkspacesOptions{
		Group:      codev1alpha1.GroupName,
		Resources:  []string{ResourceMCP},
		UI:         opts.UI,
		UIHandlers: opts.UIHandlers,
		Reviewer:   opts.Reviewer,
		Ready:      opts.Ready,
		PathPrefix: opts.PathPrefix,
	})
}

// Handler hands a verb to the actions and the mcp resource to the MCP
// server. Both read the request, the caller and the bearer from the context
// the add-on's server put them in.
func Handler(acts, mcp http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, ok := virtualworkspace.RequestFrom(r.Context())
		if !ok || req.Version != codev1alpha1.Version {
			http.NotFound(w, r)
			return
		}
		switch {
		case !req.IsResource():
			// A verb the add-on does not serve is a 404, whoever asks.
			if !actions.Serves(req.Resource, req.Verb) {
				http.NotFound(w, r)
				return
			}
			acts.ServeHTTP(w, r)
		case req.Resource == ResourceMCP:
			mcp.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}
