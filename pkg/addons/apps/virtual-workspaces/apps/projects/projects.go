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

// Package projects serves the verbs that make a project and keep its
// source: creating one from a Template, its Repository, and its working
// copy and the files in it.
//
//	studios/{studio}    create-project, create-project-stream, create-readiness,
//	                    development-template-list, import-repository-list, plan
//	projects/{project}  view, checkpoint-list, set-template, set-repository,
//	                    scaffold, file-list, files-content, files-raw,
//	                    files-upload, hydrate-workspace, restore-workspace
//
// They keep their names, methods and shapes
// (the verbs package is the wire). Each acts as the add-on in the workspace
// the request is for: the Project, the Template it runs, the Repository its
// source is in. The working copy is this replica's files under
// Options.Files, with its ledger on the Project's status
// (utils/projectledger): a write marks paths uncommitted there, and the
// Project reconciler commits them (controllers/project/commit.go).
package projects

import (
	"context"
	"net/http"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilcache "k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/apiserver/pkg/authentication/user"
	"sigs.k8s.io/controller-runtime/pkg/client"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/scaffold"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/thumbnail"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// Options configures the verbs.
type Options struct {
	// Files is the working copy of every project this replica serves. Nil
	// answers the working-copy verbs 503, and creation seeds no scaffold.
	Files *workspace.FileStore
	// History optionally provides git-backed path-scoped commit log, tree
	// reads (for monorepo discovery), and subpath-only restores.
	History workspace.HistoryReader
	// Fetch fetches a Template's scaffold; nil is scaffold.Fetch.
	Fetch func(ctx context.Context, repository, ref string) ([]workspace.File, error)
	// Checkout reads a Repository's tree through the code add-on's checkout
	// verb; nil calls it on the workspace's client config (utils/codecommit).
	Checkout func(ctx context.Context, call verbs.Call, req codecommit.CheckoutRequest) (codecommit.Checkout, error)
	// Thumbnails reports a project's thumbnail in its view, and keeps it
	// current. Nil reports none.
	Thumbnails *thumbnail.Server
	// Reviewer checks that the caller may use the Model a plan is asked
	// of. Nil plans nothing from a prompt.
	Reviewer Reviewer
	// ModelReader reads the workspace's Models, their providers and Secrets
	// as the add-on; nil reads them on the workspace's client config.
	ModelReader func(ctx context.Context, call verbs.Call) (client.Reader, error)
	// PlanModel builds the client a plan is asked of; nil is model.New.
	PlanModel func(resolve.Settings) (PlanModel, error)
	// DevelopmentAddon asks, as caller, for the development add-on of a
	// project created from the add-on Template, and answers the request once
	// the hub has named the add-on (utils/addonrequests EnsureDevelopment).
	// Nil asks for none: the sandbox then serves nothing.
	DevelopmentAddon func(ctx context.Context, cluster string, caller user.Info, p *appsv1alpha1.Project) (*extensionsv1alpha1.AddonRequest, error)
	// OnBehalf is the person an agent caller (a ServiceAccount) acts for in
	// turn: one of the agent's own chat turns, still running, started by a
	// person. A project an agent creates there gets its development add-on
	// asked for as that person, who must be a workspace admin; for nothing
	// else. Nil, or an error, asks for none on an agent's behalf.
	OnBehalf func(ctx context.Context, cluster string, caller user.Info, turn string) (user.Info, error)
}

const (
	addonTemplateCacheTTL  = 30 * time.Second
	addonTemplateCacheSize = 512
)

// Server answers the verbs.
type Server struct {
	opts Options
	// followTimeout and createWaitTimeout bound how long the create verbs
	// follow the reconciler.
	followTimeout, createWaitTimeout time.Duration
	addonTemplateCache               *utilcache.LRUExpireCache
}

// New builds the server.
func New(opts Options) *Server {
	if opts.Fetch == nil {
		opts.Fetch = scaffold.Fetch
	}
	if opts.Checkout == nil {
		opts.Checkout = checkout
	}
	return &Server{
		opts:               opts,
		followTimeout:      seedFollowTimeout,
		createWaitTimeout:  createWaitTimeout,
		addonTemplateCache: utilcache.NewLRUExpireCache(addonTemplateCacheSize),
	}
}

// Verbs is every verb this package serves, by resource.
func Verbs() map[string][]string {
	return New(Options{}).Table().Verbs()
}

// Table is the verbs and their handlers.
func (s *Server) Table() verbs.Table {
	return verbs.Table{
		verbs.StudiosResource: {
			"create-project":            verbs.Post(s.createProject),
			"create-project-stream":     verbs.Post(s.createProjectStream),
			"create-readiness":          verbs.Get(s.createReadiness),
			"development-template-list": verbs.Get(s.developmentTemplates),
			"import-repository-list":    verbs.Get(s.importRepositories),
			"discover-monorepo":         verbs.Post(s.discoverMonorepo),
			"plan":                      verbs.Post(s.plan),
		},
		verbs.ProjectsResource: {
			"view":                      verbs.Get(s.view),
			"checkpoint-list":           verbs.Get(s.checkpoints),
			"set-template":              verbs.Post(s.setTemplate),
			"request-development-addon": verbs.Post(s.requestDevelopmentAddonVerb),
			"set-repository":            verbs.Post(s.setRepository),
			"scaffold":                  verbs.Post(s.reseedScaffold),
			"file-list":                 verbs.Get(s.listFiles),
			"files-content": verbs.Route{
				"GET":    s.readFile,
				"PUT":    s.writeFile,
				"DELETE": s.deleteFile,
			},
			"files-raw": verbs.Route{
				http.MethodGet:  s.readFileRaw,
				http.MethodHead: s.readFileRaw,
			},
			"files-upload":      verbs.Post(s.uploadFiles),
			"hydrate-workspace": verbs.Post(s.hydrateWorkspace),
			"restore-workspace": verbs.Post(s.restoreWorkspace),
		},
	}
}

// scopeOf is the working copy of p in the workspace the call is for.
// When p references a SourceWorkspace CR, it resolves the shared
// <root>/sourceworkspaces/<cluster>/<sws>/<uid> directory so sibling Projects
// share one tree with GitFileStore.
func scopeOf(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) workspace.Scope {
	return bindings.ResolveProjectScope(ctx, call.Workspace.Client, call.Cluster, p)
}

// sourceWorkspaceScope resolves the SourceWorkspaceScope for p by looking up
// its SourceWorkspace CR (if present). Returns ok=false when no CR is found
// or when spec.sourceWorkspaceRef does not match p's repository/branch binding.
func sourceWorkspaceScope(ctx context.Context, r client.Reader, cluster string, p *appsv1alpha1.Project) (workspace.SourceWorkspaceScope, *appsv1alpha1.SourceWorkspace, bool) {
	if p == nil || r == nil {
		return workspace.SourceWorkspaceScope{}, nil, false
	}
	repoRef := linkedRepository(p)
	var repo *unstructured.Unstructured
	if repoRef != "" {
		repo, _ = getObject(ctx, r, bindings.RepositoryGVK, repoRef)
	}
	expectedName := bindings.EffectiveSourceWorkspaceName(p, repo)
	name := strings.TrimSpace(p.Spec.SourceWorkspaceRef)
	if name == "" {
		name = expectedName
	}
	if name == "" {
		return workspace.SourceWorkspaceScope{}, nil, false
	}
	if expectedName != "" && name != expectedName {
		return workspace.SourceWorkspaceScope{}, nil, false
	}
	sw := &appsv1alpha1.SourceWorkspace{}
	if err := r.Get(ctx, client.ObjectKey{Name: name}, sw); err != nil {
		return workspace.SourceWorkspaceScope{}, nil, false
	}
	if repoRef != "" {
		if strings.TrimSpace(sw.Spec.RepositoryRef) != repoRef {
			return workspace.SourceWorkspaceScope{}, nil, false
		}
		wantBranch := bindings.ResolveRepositoryBranch(p, repo)
		if swBranch := strings.TrimSpace(sw.Spec.Branch); swBranch != "" && swBranch != wantBranch {
			return workspace.SourceWorkspaceScope{}, nil, false
		}
	} else if strings.TrimSpace(sw.Spec.RepositoryRef) != "" {
		return workspace.SourceWorkspaceScope{}, nil, false
	}
	return workspace.SourceWorkspaceScope{Cluster: cluster, Name: sw.Name, UID: string(sw.UID)}, sw, true
}

// withLedger carries the working copy's ledger, on the Project's status, on
// ctx: every ledger write the store makes goes there, as the add-on.
func withLedger(ctx context.Context, c client.Client) context.Context {
	return workspace.ContextWithLedger(ctx, projectledger.FromControllerClient(c))
}

// requireFiles is the working copy store, or the verb's 503.
func (s *Server) requireFiles() (*workspace.FileStore, *verbs.Error) {
	if s.opts.Files == nil {
		return nil, unavailable("project workspace store is not configured")
	}
	return s.opts.Files, nil
}

// checkout reads a tree through the code add-on's checkout verb, as the
// add-on, on the call's workspace.
func checkout(ctx context.Context, call verbs.Call, req codecommit.CheckoutRequest) (codecommit.Checkout, error) {
	return call.CheckoutRepository(ctx, req)
}

// The errors the verbs answer with, by reason.

func notFound(format string, args ...any) *verbs.Error {
	return verbs.Errorf(404, "NotFound", format, args...)
}

func conflict(format string, args ...any) *verbs.Error {
	return verbs.Errorf(409, "Conflict", format, args...)
}

func unavailable(format string, args ...any) *verbs.Error {
	return verbs.Errorf(503, "ServiceUnavailable", format, args...)
}

func badGateway(format string, args ...any) *verbs.Error {
	return verbs.Errorf(502, "BadGateway", format, args...)
}
