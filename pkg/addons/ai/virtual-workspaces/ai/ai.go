/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package ai is the virtual workspace kcp forwards the ai add-on's API to:
// its verbs, the workspace's mcp resource and the add-on's micro-frontend.
//
//	a verb      /clusters/{id}/apis/ai.railgrid.ai/v1alpha1/modelproviders/{name}/test
//	a verb      /clusters/{id}/apis/ai.railgrid.ai/v1alpha1/modelproviders/{name}/usage
//	a resource  /clusters/{id}/apis/ai.railgrid.ai/v1alpha1/mcp
//
// The add-on's server (sdk/virtualworkspace) has decided who the caller is
// and that they may use the verb and get the object before anything here
// runs. The verb then acts as the add-on, through its export's virtual
// workspace; the mcp resource's tools act as the caller, with their bearer.
package ai

import (
	"context"
	"io/fs"
	"net/http"
	"slices"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/client-go/dynamic"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/mcpconnect"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Name is the virtual workspace's name.
const Name = "ai"

// ResourceMCP is the workspace's MCP endpoint, a resource of the workspace
// rather than a verb on one object.
const ResourceMCP = "mcp"

// ModelProvidersResource is the resource the test and usage verbs are on.
const ModelProvidersResource = "modelproviders"

// ToolConnectionsResource is the resource the oauth verb is on.
const ToolConnectionsResource = "toolconnections"

// TestVerb tries a provider's credential.
const TestVerb = "test"

// UsageVerb asks a provider how much of its credential's allowance is left.
const UsageVerb = "usage"

// OAuthVerb discovers, exchanges, checks status of, and disconnects OAuth
// grants on a ToolConnection.
const OAuthVerb = "oauth"

// served is every verb the add-on answers, by resource. The APIExport has one
// "<resource>/<verb>" entry for each (verbs_test.go at the add-on's root keeps
// them equal).
var served = map[string][]string{
	ModelProvidersResource:  {TestVerb, UsageVerb},
	ToolConnectionsResource: {OAuthVerb},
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

// Options configures the virtual workspace.
type Options struct {
	// Reviewer asks kcp who a caller is and what they may do.
	Reviewer *virtualworkspace.Reviewer
	// Workspaces acts as the add-on in the workspaces that bound it.
	Workspaces Workspaces
	// Probe lists a provider's models; nil is probe.Models.
	Probe Prober
	// Usage asks a provider for its credential's allowance; nil is
	// probe.AskUsage.
	Usage UsageProber
	// HTTPClient is used for Remote MCP OAuth discovery and token exchange;
	// nil builds mcpconnect.NewHTTPClient(AllowPrivateEndpoints).
	HTTPClient *http.Client
	// ConsoleURL is the console's public origin used to derive the OAuth
	// callback URL (/addons/ai/oauth-callback).
	ConsoleURL string
	// AllowPrivateEndpoints lets the test, usage and oauth verbs dial loopback and
	// private addresses (probe.EnvAllowPrivateEndpoints); link-local never.
	AllowPrivateEndpoints bool
	// MCP answers the workspace's mcp resource.
	MCP http.Handler
	// UI is the micro-frontend, served as the workspace's ui resource.
	UI fs.FS
	// UIHandlers serve objects of UIResource that are not files (oauth-callback).
	UIHandlers map[string]http.Handler
	// Ready reports whether the add-on can serve.
	Ready func() error
	// PathPrefix is where the add-on is mounted on its server
	// (virtualworkspace.WorkspacesOptions.PathPrefix).
	PathPrefix string
}

// Server answers what kcp forwards to the ai add-on.
type Server struct {
	opts        Options
	oauthClient *http.Client
}

// New builds the server.
func New(opts Options) *Server {
	client := opts.HTTPClient
	if client == nil {
		client = mcpconnect.NewHTTPClient(opts.AllowPrivateEndpoints)
	}
	return &Server{opts: opts, oauthClient: client}
}

// VirtualWorkspace is the ai add-on's API, as kcp forwards it.
func (s *Server) VirtualWorkspace() rootapiserver.NamedVirtualWorkspace {
	return virtualworkspace.Workspaces(Name, s, virtualworkspace.WorkspacesOptions{
		Group:      aiv1alpha1.GroupName,
		Resources:  []string{ResourceMCP},
		UI:         s.opts.UI,
		UIHandlers: s.opts.UIHandlers,
		Reviewer:   s.opts.Reviewer,
		Ready:      s.opts.Ready,
		PathPrefix: s.opts.PathPrefix,
	})
}

// ServeHTTP hands each verb to its handler and the mcp resource to the MCP
// server. Anything else is a 404, whoever asks.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req, ok := virtualworkspace.RequestFrom(r.Context())
	if !ok || req.Group != aiv1alpha1.GroupName || req.Version != aiv1alpha1.Version {
		http.NotFound(w, r)
		return
	}
	switch {
	case !req.IsResource() && req.Resource == ModelProvidersResource && req.Verb == TestVerb && req.Tail == "":
		s.serveTest(w, r, req)
	case !req.IsResource() && req.Resource == ModelProvidersResource && req.Verb == UsageVerb && req.Tail == "":
		s.serveUsage(w, r, req)
	case !req.IsResource() && req.Resource == ToolConnectionsResource && req.Verb == OAuthVerb && req.Tail == "":
		s.serveToolConnectionOAuth(w, r, req)
	case req.IsResource() && req.Resource == ResourceMCP && s.opts.MCP != nil:
		s.opts.MCP.ServeHTTP(w, r)
	default:
		http.NotFound(w, r)
	}
}
