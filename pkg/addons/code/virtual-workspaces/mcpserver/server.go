/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0
*/

// Package mcpserver is the code add-on's MCP endpoint: the workspace's mcp
// resource, which kcp forwards to the add-on and the hub folds into each
// workspace's MCP endpoint, so MCP clients can manage repositories without the
// browser UI.
//
// Read-only tools query the caller's tenant workspace as the caller. Write tools
// create/delete CRs for reconciled resources; commit_files stores a provider
// bundle and creates a RepositoryCommit CR for the controller to apply.
package mcpserver

import (
	"context"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/railgrid/railgrid/pkg/addons/code/utils/commitbundle"
	"github.com/railgrid/railgrid/pkg/addons/sdk/readtools"
)

// Deps is what the MCP transport needs: clients acting as the caller, and the
// add-on's own bundle store used by commit_files.
type Deps struct {
	Tenant  Callers
	Bundles commitbundle.Store
	// Kinds are the add-on's kinds, each of which gets a list and a get
	// tool (readtools) beside the tools of this package, read as the caller.
	Kinds []readtools.Kind
}

// NewHandler returns the streamable-HTTP MCP handler to mount at /mcp. Builds a
// fresh server per request (Stateless) so each caller's identity is isolated.
func NewHandler(deps Deps) http.Handler {
	return mcp.NewStreamableHTTPHandler(
		func(r *http.Request) *mcp.Server {
			return newPerRequestServer(deps, r)
		},
		&mcp.StreamableHTTPOptions{Stateless: true},
	)
}

func newPerRequestServer(deps Deps, r *http.Request) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "railgrid-code",
		Version: "0.1.0",
		Title:   "railgrid code provider",
	}, &mcp.ServerOptions{
		Instructions: "This MCP endpoint manages source-code repositories in " +
			"your railgrid tenant workspace across git hosting providers " +
			"(GitHub today). A Connection holds the credential for one git " +
			"account; Repositories, DeployKeys, and Collaborators reference a " +
			"Connection. Use list_connections to see configured accounts and " +
			"list_repositories to see managed repos. Tenant identity is taken " +
			"from your bearer token — never ask the user for a tenant path. " +
			"Connecting an account (pasting a token) is done in the portal, " +
			"not here.",
	})

	ident := identityFromRequest(r)
	readtools.Register(srv, deps.Kinds, func(context.Context) (readtools.Reader, error) {
		c, err := tenantClient(deps, ident)
		return readtools.Reader{Client: c}, err
	})
	registerTools(srv, deps, ident)
	return srv
}
