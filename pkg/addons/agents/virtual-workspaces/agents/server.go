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

// Package agents is the virtual workspace kcp forwards the agents add-on's
// API to: its verbs, the workspace's mcp resource and the add-on's
// micro-frontend.
//
//	a verb      /clusters/{id}/apis/agents.ai.railgrid.ai/v1alpha1/agents/{name}/run
//	a resource  /clusters/{id}/apis/agents.ai.railgrid.ai/v1alpha1/mcp
//
// The add-on's server (sdk/virtualworkspace) has decided who the caller is
// and that they may use the verb and get the object before anything here
// runs. A verb then acts as the add-on, through its export's virtual
// workspace; it carries no caller credential. Bodies and answers are the
// plain JSON the console speaks, errors a Status.
//
// The chat verbs on an Agent (sessions, turn, respond, ...; assistant/verbs)
// are the assistant engine's, mounted next to these (engine.Engine.Verbs).
package agents

import (
	"context"
	"io/fs"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels/oauth"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/mcpapps"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantverbs "github.com/railgrid/railgrid/pkg/addons/ai/assistant/verbs"
	"github.com/railgrid/railgrid/pkg/addons/ai/skills"
	"github.com/railgrid/railgrid/pkg/addons/apps/preview"
	"github.com/railgrid/railgrid/pkg/addons/sdk/presence"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Name is the virtual workspace's name.
const Name = "agents"

// ResourceMCP is the workspace's MCP endpoint.
const ResourceMCP = "mcp"

// verb is one served verb.
type verb struct {
	methods []string
	// tail allows segments after the verb (deliveries/{id}).
	tail    bool
	handler func(s *Server, w http.ResponseWriter, r *http.Request, call *call)
}

var (
	methodGet  = []string{http.MethodGet}
	methodPost = []string{http.MethodPost}
	// methodGetDelete allows reading or dismissing a resource on the verb.
	methodGetDelete = []string{http.MethodGet, http.MethodDelete}
	// methodAny leaves the method to the handler, which says what it takes.
	methodAny = []string{http.MethodGet, http.MethodPost, http.MethodDelete}
)

// verbs is every verb the add-on answers, by resource. The APIExport has one
// "<resource>/<verb>" entry for each (verbs_test.go at the add-on's root keeps
// them equal).
var verbs = map[string]map[string]verb{
	"agents": {
		"run":                {methods: methodPost, handler: (*Server).runAgent},
		"inbox":              {methods: methodGet, handler: (*Server).inbox},
		"attachments":        {methods: methodAny, tail: true, handler: (*Server).attachments},
		"annotation-capture": {methods: methodPost, handler: (*Server).annotationCapture},
		"skill-catalog":      {methods: methodGet, handler: (*Server).skillCatalog},
		"skill-detail":       {methods: methodGet, handler: (*Server).skillDetail},
		// An attended MCP App result view (mcp_app_verbs.go).
		"mcp-app": {methods: methodPost, handler: (*Server).mcpApp},
		// Local folder workspace git status/diff & worktree discard (edge_workspace_verbs.go).
		"workspace": {methods: methodAny, tail: true, handler: (*Server).edgeWorkspace},
		// Generic delegated subagent verbs (subagent_verbs.go).
		"resolve-turn":          {methods: methodPost, handler: (*Server).resolveTurn},
		"wake":                  {methods: methodPost, handler: (*Server).wakeAgent},
		"update-subagent-group": {methods: methodPost, handler: (*Server).updateSubagentGroup},
		"children":              {methods: methodGet, handler: (*Server).listChildren},
		// Server-tracked pull requests per session (pull_request_verbs.go).
		"pull-requests": {methods: methodGetDelete, handler: (*Server).sessionPullRequests},
		// Shared session ephemeral viewer presence and typing indicators (presence_verbs.go).
		"presence-stream": {methods: methodPost, handler: (*Server).presenceStream},
		"presence":        {methods: methodPost, handler: (*Server).updatePresence},
	},
	"runs": {
		"cancel": {methods: methodPost, handler: (*Server).cancelRun},
		"trace":  {methods: methodGet, handler: (*Server).traceRun},
		"wait":   {methods: methodGet, handler: (*Server).waitRun},
		// What a repository run handed back (artifact_verbs.go).
		"artifacts": {methods: methodGet, handler: (*Server).runArtifacts},
		"artifact":  {methods: methodPost, handler: (*Server).runArtifact},
	},
	"schedules": {
		"run":    {methods: methodPost, handler: (*Server).runSchedule},
		"enable": {methods: methodPost, handler: (*Server).enableSchedule},
	},
	"triggers": {
		"run":      {methods: methodPost, handler: (*Server).runTrigger},
		"enable":   {methods: methodPost, handler: (*Server).enableTrigger},
		"evaluate": {methods: methodPost, handler: (*Server).evaluateTrigger},
	},
	"webhooks": {
		"deliveries": {methods: methodGet, tail: true, handler: (*Server).deliveries},
		"run":        {methods: methodPost, handler: (*Server).runWebhook},
	},
	"channels": {
		"test":           {methods: methodPost, handler: (*Server).testChannel},
		"enable-inbound": {methods: methodPost, handler: (*Server).enableInbound},
		"authorize":      {methods: methodPost, handler: (*Server).authorizeChannel},
	},
}

// chatResource is the resource the engine's chat verbs are on.
const chatResource = "agents"

// Served is every verb the add-on answers, by resource: its own and the
// engine's chat verbs.
func Served() map[string][]string {
	out := map[string][]string{}
	for resource, vs := range verbs {
		out[resource] = slices.Sorted(maps.Keys(vs))
	}
	out[chatResource] = slices.Sorted(slices.Values(append(out[chatResource], assistantverbs.Verbs()...)))
	return out
}

// Options configures the virtual workspace.
type Options struct {
	// Reviewer asks kcp who a caller is and what they may do.
	Reviewer *virtualworkspace.Reviewer
	// Clusters acts as the add-on in the workspaces that bound it.
	Clusters virtualworkspace.Clusters
	// DirectSharedSkills reads the platform's skills straight from the
	// workspace instead of through the add-on's cache, which cannot hold
	// them: kcp serves them one workspace at a time, and that cache lists
	// across all of them. Set wherever the add-on runs against kcp.
	DirectSharedSkills bool
	// Store is the add-on's own; Turns the assistant store.
	Store store.Store
	Turns assistantstore.Store
	// Engine is the turn engine: its chat verbs are mounted next to these,
	// and a run is cancelled through it. Nil answers the chat verbs 503.
	Engine engine.Engine
	// PublicURL and Key are the add-on's public address and what signs it.
	PublicURL string
	Key       []byte
	// Attachments keeps the files attached to chats; nil answers the
	// attachments verb 501.
	Attachments *attachments.Service
	// AnnotationCapture takes a cropped screenshot of an annotated element in
	// a project's development preview; nil answers annotation-capture 501.
	AnnotationCapture func(ctx context.Context, cluster, projectName string, region preview.Region) ([]byte, error)
	// OAuth is the Channels' OAuth sign-in; nil answers the authorize verb
	// 501.
	OAuth *oauth.Flow
	// MCP answers the workspace's mcp resource.
	MCP http.Handler
	// UI is the micro-frontend, served as the workspace's ui resource.
	UI fs.FS
	// Repositories admits repository runs and reads what they kept; nil
	// refuses them.
	Repositories Repositories
	// AppViews reads a tool item and its MCP App for the mcp-app verb; nil
	// answers it 501.
	AppViews AppViews
	// EdgeWorkspaces serves git status/diff and worktree discard for folder-bound sessions.
	EdgeWorkspaces EdgeWorkspaces
	// Subagents serves resolve-turn, wake, update-subagent-group, children, and granted steer.
	Subagents Subagents
	// PullRequests serves GET/DELETE agents/{name}/pull-requests.
	PullRequests SessionPullRequests
	// Presence tracks ephemeral viewer presence and typing focus on shared
	// sessions (agents/{name}/presence-stream and agents/{name}/presence).
	Presence *presence.Hub
	// ShutdownCtx optionally cancels long-lived SSE presence streams on shutdown.
	ShutdownCtx context.Context
	// MCPAppDigests are the app HTML digests the operator reviewed, by
	// ToolConnection; empty shows no app.
	MCPAppDigests mcpapps.Approved
	// AddonSkills optionally provides bundled ScopeSystem skills from bound
	// add-ons accessible to the Agent and allowed by allowGroup.
	AddonSkills func(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, allowGroup func(context.Context, string) (bool, error)) ([]skills.Source, error)
	// Ready reports whether the add-on can serve.
	Ready func() error
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// PathPrefix is where the add-on is mounted on its server
	// (virtualworkspace.WorkspacesOptions.PathPrefix).
	PathPrefix string
}

// Server answers what kcp forwards to the agents add-on.
type Server struct {
	opts            Options
	// chat serves the engine's verbs.
	chat            http.Handler
	presenceLimiter presenceRateLimiter
}

// New builds the server.
func New(opts Options) *Server {
	s := &Server{opts: opts}
	if opts.Engine != nil {
		s.chat = opts.Engine.Verbs()
	}
	return s
}

func (s *Server) now() time.Time {
	if s.opts.Now != nil {
		return s.opts.Now().UTC()
	}
	return time.Now().UTC()
}

// VirtualWorkspace is the agents add-on's API, as kcp forwards it.
func (s *Server) VirtualWorkspace() rootapiserver.NamedVirtualWorkspace {
	return virtualworkspace.Workspaces(Name, s, virtualworkspace.WorkspacesOptions{
		Group:      agentsv1alpha1.GroupName,
		Resources:  []string{ResourceMCP, ResourceAgentTemplates},
		UI:         s.opts.UI,
		Reviewer:   s.opts.Reviewer,
		Ready:      s.opts.Ready,
		PathPrefix: s.opts.PathPrefix,
	})
}

// call is one verb's request, with the add-on's client in its workspace.
type call struct {
	virtualworkspace.Request
	client client.Client
	// config addresses the workspace with no cache in between, for what the
	// add-on's cache cannot hold (the platform's skills).
	config             *rest.Config
	directSharedSkills bool
	caller             string
	// runChanges wakes a wait on the workspace's Runs (runs.Wait), from the
	// add-on's watch-backed cache of it.
	runChanges runs.Changes
}

// ServeHTTP hands a verb to its handler, the engine's verbs to the engine and
// the mcp resource to the MCP server. Anything else is a 404, whoever asks.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req, ok := virtualworkspace.RequestFrom(r.Context())
	if !ok || req.Group != agentsv1alpha1.GroupName || req.Version != agentsv1alpha1.Version {
		http.NotFound(w, r)
		return
	}
	if req.IsResource() {
		if req.Resource == ResourceMCP && s.opts.MCP != nil {
			s.opts.MCP.ServeHTTP(w, r)
			return
		}
		if req.Resource == ResourceAgentTemplates {
			s.agentTemplates(w, r)
			return
		}
		http.NotFound(w, r)
		return
	}
	if req.Resource == chatResource && slices.Contains(assistantverbs.Verbs(), req.Verb) {
		if req.Verb == assistantverbs.Steer && s.maybeSteerGrantedSubagent(w, r, req) {
			return
		}
		if s.blockUngrantedServiceAccountOnSubagent(w, r, req) {
			return
		}
		if s.chat == nil {
			writeStatus(w, http.StatusServiceUnavailable, "Unavailable", "the add-on runs without the assistant turn engine")
			return
		}
		if s.opts.Presence != nil && (req.Verb == assistantverbs.Turn || req.Verb == assistantverbs.Steer) {
			s.serveChatAndClearTyping(w, r, req)
			return
		}
		s.chat.ServeHTTP(w, r)
		return
	}
	v, ok := verbs[req.Resource][req.Verb]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if req.Tail != "" && !v.tail {
		http.NotFound(w, r)
		return
	}
	if !slices.Contains(v.methods, r.Method) {
		allowed := strings.Join(v.methods, ", ")
		w.Header().Set("Allow", allowed)
		writeStatus(w, http.StatusMethodNotAllowed, "MethodNotAllowed", "this verb answers "+allowed)
		return
	}
	ws, err := s.opts.Clusters.GetCluster(r.Context(), multicluster.ClusterName(req.Cluster))
	if err != nil {
		writeStatus(w, http.StatusServiceUnavailable, "Unavailable", "the add-on cannot reach the workspace")
		return
	}
	c := &call{Request: req, client: ws.GetClient(), config: ws.GetConfig(), directSharedSkills: s.opts.DirectSharedSkills, runChanges: func(ctx context.Context) (<-chan struct{}, func(), error) {
		return runs.InformerChanges(ws.GetCache())(ctx)
	}}
	if who, ok := virtualworkspace.CallerFrom(r.Context()); ok {
		c.caller = who.GetName()
	}
	v.handler(s, w, r, c)
}

// read reads the object the verb is on, as the add-on, answering 404 itself
// when it is not there.
func read[T client.Object](ctx context.Context, w http.ResponseWriter, c *call, obj T) bool {
	if err := c.client.Get(ctx, types.NamespacedName{Name: c.Name}, obj); err != nil {
		writeError(w, err)
		return false
	}
	return true
}
