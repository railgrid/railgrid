// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package projects folds the Project/Studio module (files, templates,
// repositories, development sandbox, thumbnails, sharing, integrations, and
// releases) cleanly into the agents add-on, without any separate assistant
// engine or Session resource.
package projects

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-logr/logr"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/rest"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/backend"
	"github.com/railgrid/railgrid/pkg/addons/apps/preview"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/store"
	storememory "github.com/railgrid/railgrid/pkg/addons/apps/store/memory"
	storepostgres "github.com/railgrid/railgrid/pkg/addons/apps/store/postgres"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
	appintegrations "github.com/railgrid/railgrid/pkg/addons/apps/utils/integrations"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/addonflow"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/development"
	appsembed "github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/embed"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/integrations"
	appsprojects "github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/projects"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/release"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/sharing"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/skills"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/thumbnail"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	appsmcp "github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/mcpserver"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

// Name is the virtual workspace name for the folded Project API group.
const Name = "projects"

// ResourceMCP is the workspace's Project MCP endpoint resource.
const ResourceMCP = "mcp"

// ProjectIdentityPrefix starts the name of every Project's ServiceAccount.
const ProjectIdentityPrefix = "project"

// Module holds the folded Project runtime components owned by railgrid-agents.
type Module struct {
	Files              *workspace.FileStore
	Git                *workspace.GitFileStore
	Store              store.Store
	Workspaces         verbs.Workspaces
	Development        development.Options
	devServer          *development.Server
	Thumbnails         *thumbnail.Server
	Backends           backend.Backends
	Integrations       *integrations.Server
	Callers            addonrequests.Callers
	AddonFlow          *addonflow.Server
	MCP                http.Handler
	ActionsExternalURL string
	ActionsCABundle    string
	// OnBehalf is the person an agent acts for in one of its live chat
	// turns (agents mcpserver PersonOfTurn), for the Apps add-on to ask for a
	// development add-on as; nil asks for none on an agent's behalf.
	OnBehalf func(ctx context.Context, cluster string, caller user.Info, turn string) (user.Info, error)
}

// Open initializes the folded Project runtime components alongside agents.
func Open(ctx context.Context, log logr.Logger, config *rest.Config, clusters workspaces.Clusters, studioBackends backend.Backends) (*Module, error) {
	store, err := openStore(ctx, log)
	if err != nil {
		return nil, err
	}
	files := openWorkingCopies(log)
	git := workspace.NewGitFileStore(files.Root())
	actionsURL, actionsCA, err := actionsAddress(config)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	intServer, err := newIntegrations(clusters, config, actionsURL)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	callers := addonrequests.CallersFor(config)
	flow := addonflow.New(callers)
	mcpCallers, err := appsmcp.CallersFor(config)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	devOpts := development.Options{
		SourceTree:                   development.FileStoreAndGitTree(files, git),
		PreviewInsecureSkipTLSVerify: os.Getenv("RAILGRID_AGENTS_PREVIEW_INSECURE_SKIP_TLS_VERIFY") == "true",
	}
	dev := development.New(devOpts)
	thumbs := thumbnail.New(thumbnail.Options{
		Store:   store,
		Files:   files,
		Capture: preview.CaptureThumbnail(preview.NewThumbnailOptions(dev, studioBackends.Browser)),
		Serves:  dev.PreviewServes,
	})
	return &Module{
		Files:              files,
		Git:                git,
		Store:              store,
		Workspaces:         verbs.FromClusters(clusters, appsscheme.NewScheme()),
		Development:        devOpts,
		devServer:          dev,
		Thumbnails:         thumbs,
		Backends:           studioBackends,
		Integrations:       intServer,
		Callers:            callers,
		AddonFlow:          flow,
		MCP:                appsmcp.NewHandler(mcpCallers),
		ActionsExternalURL: actionsURL,
		ActionsCABundle:    actionsCA,
	}, nil
}

// Close releases the Project store.
func (m *Module) Close() error {
	if m == nil || m.Store == nil {
		return nil
	}
	return m.Store.Close()
}

func (m *Module) dev() *development.Server {
	if m != nil && m.devServer != nil {
		return m.devServer
	}
	return development.New(m.Development)
}

// CaptureAnnotationRegion opens projectName's development preview in the
// Studio's browser and returns a cropped PNG of the requested region.
func (m *Module) CaptureAnnotationRegion(ctx context.Context, cluster, projectName string, region preview.Region) ([]byte, error) {
	if m == nil || m.Workspaces == nil {
		return nil, fmt.Errorf("project module is not configured")
	}
	ws, err := m.Workspaces.For(ctx, cluster)
	if err != nil {
		return nil, err
	}
	var proj appsv1alpha1.Project
	if err := ws.Client.Get(ctx, types.NamespacedName{Name: projectName}, &proj); err != nil {
		return nil, err
	}
	call := verbs.Call{Workspace: ws}
	return preview.CaptureRegion(ctx, call, &proj, preview.NewRegionOptions(m.dev(), m.Backends.Browser), region)
}

// ControllerOptions builds the controller configuration derived from this module.
func (m *Module) ControllerOptions(hasInfra, hasCode bool) ControllerOptions {
	if m == nil {
		return ControllerOptions{}
	}
	return ControllerOptions{
		Files:              m.Files,
		Git:                m.Git,
		Store:              m.Store,
		ActionsExternalURL: m.ActionsExternalURL,
		ActionsCABundle:    m.ActionsCABundle,
		Development:        development.NewSyncer(m.Development.SourceTree),
		Thumbnails:         m.Thumbnails,
		Backends:           m.Backends,
		HasInfra:           hasInfra,
		HasCode:            hasCode,
	}
}

// VirtualWorkspace exposes the apps.ai.railgrid.ai verbs and mcp resource
// inside railgrid-agents. It serves no UI (agents serves the unified portal)
// and no separate assistant/sessions verbs.
func (m *Module) VirtualWorkspace(reviewer *virtualworkspace.Reviewer, ready func() error, prefix string) rootapiserver.NamedVirtualWorkspace {
	dev := m.dev()
	projectOpts := appsprojects.Options{
		Files:            m.Files,
		History:          m.Git,
		Thumbnails:       m.Thumbnails,
		Reviewer:         reviewer,
		DevelopmentAddon: m.AddonFlow.DevelopmentAddon,
		OnBehalf:         m.OnBehalf,
	}
	skillOpts := skills.Options{
		Files:    m.Files,
		Reviewer: reviewer,
	}
	releaseOpts := release.Options{Callers: m.Callers, Files: m.Files, History: m.Git}
	tbl := verbs.Merge(
		dev.Table(),
		release.Table(releaseOpts),
		appsprojects.New(projectOpts).Table(),
		appsembed.New(appsembed.Options{Reviewer: reviewer}).Table(),
		m.Thumbnails.Table(),
		skills.New(skillOpts).Table(),
		m.Integrations.Table(),
		sharing.Table(sharing.Options{Owner: agentsv1alpha1.Owner}),
	)
	handler := &verbServer{verbs: tbl, workspaces: m.Workspaces, mcp: m.MCP}
	return virtualworkspace.Workspaces(Name, handler, virtualworkspace.WorkspacesOptions{
		Group:      appsv1alpha1.GroupName,
		Resources:  []string{ResourceMCP},
		Reviewer:   reviewer,
		Ready:      ready,
		PathPrefix: prefix,
	})
}

// Served returns all folded Project/Studio verbs by resource, matching the
// virtual workspace routing table without any separate assistant/sessions verbs.
func Served() map[string][]string {
	dev := development.New(development.Options{})
	thumbs := thumbnail.New(thumbnail.Options{})
	return verbs.Merge(
		dev.Table(),
		release.Table(release.Options{}),
		appsprojects.New(appsprojects.Options{Thumbnails: thumbs}).Table(),
		appsembed.New(appsembed.Options{}).Table(),
		thumbs.Table(),
		skills.New(skills.Options{}).Table(),
		integrations.New(integrations.Options{}).Table(),
		sharing.Table(sharing.Options{Owner: agentsv1alpha1.Owner}),
	).Verbs()
}

type verbServer struct {
	verbs      verbs.Table
	workspaces verbs.Workspaces
	mcp        http.Handler
}

func (s *verbServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req, ok := virtualworkspace.RequestFrom(r.Context())
	if !ok || req.Group != appsv1alpha1.GroupName || req.Version != appsv1alpha1.Version {
		http.NotFound(w, r)
		return
	}
	if req.IsResource() {
		if req.Resource == ResourceMCP && s.mcp != nil {
			s.mcp.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
		return
	}
	if !s.verbs.Serves(req.Resource, req.Verb) {
		http.NotFound(w, r)
		return
	}
	s.verbs.Serve(w, r, s.workspaces)
}

func openStore(ctx context.Context, log logr.Logger) (store.Store, error) {
	dsn := strings.TrimSpace(os.Getenv("AGENTS_DATABASE_URL"))
	if dsn == "" {
		log.Info("AGENTS_DATABASE_URL is not set: project thumbnails are kept in memory and lost on restart")
		return storememory.New(), nil
	}
	s, err := storepostgres.Open(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("the project store: %w", err)
	}
	return s, nil
}

func openWorkingCopies(log logr.Logger) *workspace.FileStore {
	root := strings.TrimSpace(os.Getenv("AGENTS_WORKSPACE_ROOT"))
	if root == "" {
		root = filepath.Join(os.TempDir(), "railgrid-agents-workspaces")
	}
	log.Info("Project working copies", "root", root)
	files := workspace.NewFileStore(root)
	files.RequireContextLedger()
	return files
}

func newIntegrations(clusters virtualworkspace.Clusters, config *rest.Config, externalURL string) (*integrations.Server, error) {
	kcp, err := appintegrations.NewKCP(config)
	if err != nil {
		return nil, fmt.Errorf("reaching kcp for integrations: %w", err)
	}
	return integrations.New(integrations.Options{
		Identities:     workloadidentity.NewIdentities(clusters, ProjectIdentityPrefix),
		KCP:            kcp,
		Reviewer:       virtualworkspace.NewReviewer(virtualworkspace.ReviewsFromClusters(clusters)),
		IdentityPrefix: ProjectIdentityPrefix,
		ExternalURL:    externalURL,
		SkipGroup:      appsv1alpha1.GroupName,
	}), nil
}

func actionsAddress(config *rest.Config) (string, string, error) {
	external, err := appintegrations.ValidateExternalURL(os.Getenv("RAILGRID_ACTIONS_EXTERNAL_URL"))
	if err != nil || external == "" {
		return "", "", err
	}
	bundle, err := appintegrations.CABundle(config)
	if err != nil {
		return "", "", err
	}
	return external, bundle, nil
}
