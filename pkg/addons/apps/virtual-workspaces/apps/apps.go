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

// Package apps is the virtual workspace kcp forwards the apps add-on's API
// to: its verbs, each a custom subresource of a Project, a Session or the
// Studio.
//
//	/clusters/{id}/apis/apps.ai.railgrid.ai/v1alpha1/{projects|sessions|studios}/{name}/{verb}
//
// The add-on's server (sdk/virtualworkspace) has decided who the caller is
// and that they may use the verb and get the object before anything here
// runs. A verb then acts as the add-on, through its export's virtual
// workspace, in the workspace the request is for.
//
// Each part of the add-on serves its verbs from a table of its own
// (verbs.Table), registered in tables below; the assistant's are
// pkg/addons/apps/assistant's, on the shared assistant
// (pkg/addons/ai/assistant).
package apps

import (
	"context"
	"io/fs"
	"net/http"
	"slices"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsassistant "github.com/railgrid/railgrid/pkg/addons/apps/assistant"
	"github.com/railgrid/railgrid/pkg/addons/apps/store"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/development"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/integrations"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/projects"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/release"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/sharing"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/skills"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/thumbnail"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Name is the virtual workspace's name.
const Name = "apps"

// The resources verbs are on.
const (
	ProjectsResource = verbs.ProjectsResource
	SessionsResource = verbs.SessionsResource
	StudiosResource  = verbs.StudiosResource
)

// tables is every part of the add-on's verbs, built with opts. A part adds
// its table here and nowhere else, and is handed here what it uses of
// another: a write to a working copy schedules a development sync, and a
// project's view reports its thumbnail, which is taken of what the
// development preview serves.
func tables(opts Options) []verbs.Table {
	if opts.Context == nil {
		opts.Context = context.Background()
	}
	devOpts := opts.Development
	devOpts.Context = opts.Context
	dev := development.New(devOpts)
	thumbnails := thumbnail.New(thumbnail.Options{
		Store: opts.Store, Files: opts.Projects.Files, Capture: opts.CaptureThumbnail,
		Serves: dev.PreviewServes, Context: opts.Context,
	})
	projectOpts := opts.Projects
	if projectOpts.AfterSourceChange == nil {
		projectOpts.AfterSourceChange = dev.ScheduleSync
	}
	projectOpts.Thumbnails = thumbnails
	if opts.Reviewer != nil && projectOpts.Reviewer == nil {
		// A plan asks whether the caller may use the Model it runs on.
		projectOpts.Reviewer = opts.Reviewer
	}
	skillOpts := opts.Skills
	skillOpts.Files = opts.Projects.Files
	if opts.Reviewer != nil {
		skillOpts.Reviewer = opts.Reviewer
	}
	// The assistant's turns change working copies too, and sync them the
	// same way.
	assistantTable := appsassistant.Unavailable()
	if opts.Assistant != nil {
		opts.Assistant.UseSandbox(dev)
		assistantTable = opts.Assistant.Table()
	}
	// A project's integrations; the assistant's tools share the server, and
	// with it the catalog it reads.
	integrationsServer := opts.Integrations
	if integrationsServer == nil {
		integrationsServer = integrations.New(integrations.Options{})
	}
	return []verbs.Table{
		dev.Table(),
		release.Table(opts.Release),
		projects.New(projectOpts).Table(),
		thumbnails.Table(),
		skills.New(skillOpts).Table(),
		assistantTable,
		integrationsServer.Table(),
		sharing.Table(),
	}
}

// served is every verb the add-on answers, by resource. The APIExport has one
// "<resource>/<verb>" entry for each (verbs_test.go at the add-on's root keeps
// them equal).
var served = verbs.Merge(tables(Options{})...).Verbs()

// AssistantVerbs are the Session verbs of the assistant: a turn, steering and
// interrupting it, its approvals and questions, reading its transcript and
// journal, and the session itself. pkg/addons/apps/assistant serves them,
// aliases of the shared assistant verbs it serves on projects.
var AssistantVerbs = appsassistant.SessionVerbs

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

// Options configures the virtual workspace.
type Options struct {
	// Reviewer asks kcp who a caller is and what they may do.
	Reviewer *virtualworkspace.Reviewer
	// Ready reports whether the add-on can serve.
	Ready func() error
	// Workspaces is what a verb acts through in a workspace, as the add-on.
	Workspaces verbs.Workspaces
	// Development configures the development sandbox and preview verbs.
	Development development.Options
	// Release configures the release and promotion verbs.
	Release release.Options
	// Projects configures the verbs that create projects and keep their
	// source: templates, the repository, the working copy and its files.
	Projects projects.Options
	// Skills configures the skill catalog verbs. Its Files and Reviewer are
	// the projects' and the server's.
	Skills skills.Options
	// Store is what the add-on keeps outside kcp: the projects' thumbnails.
	Store store.Store
	// CaptureThumbnail takes a screenshot of a project's preview. Nil takes
	// none: stored thumbnails are served and none is refreshed.
	CaptureThumbnail thumbnail.Capturer
	// Context bounds the work verbs leave running in the background: a
	// development sync after a change, a thumbnail capture.
	Context context.Context
	// Assistant is the project assistant. Nil answers its verbs 503.
	Assistant *appsassistant.Assistant
	// Integrations serves a project's integrations. Nil answers what needs
	// kcp or a review 503.
	Integrations *integrations.Server
	// UI is the micro-frontend, served as the workspace's ui resource.
	UI fs.FS
}

// Server answers what kcp forwards to the apps add-on.
type Server struct {
	opts  Options
	verbs verbs.Table
}

// New builds the server.
func New(opts Options) *Server { return &Server{opts: opts, verbs: verbs.Merge(tables(opts)...)} }

// VirtualWorkspace is the apps add-on's API, as kcp forwards it.
func (s *Server) VirtualWorkspace() rootapiserver.NamedVirtualWorkspace {
	return virtualworkspace.Workspaces(Name, s, virtualworkspace.WorkspacesOptions{
		Group:    appsv1alpha1.GroupName,
		UI:       s.opts.UI,
		Reviewer: s.opts.Reviewer,
		Ready:    s.opts.Ready,
	})
}

// ServeHTTP hands a verb to its handler. Anything else is a 404, whoever
// asks.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req, ok := virtualworkspace.RequestFrom(r.Context())
	if !ok || req.Group != appsv1alpha1.GroupName || req.Version != appsv1alpha1.Version ||
		req.IsResource() || !Serves(req.Resource, req.Verb) {
		http.NotFound(w, r)
		return
	}
	s.verbs.Serve(w, r, s.opts.Workspaces)
}
