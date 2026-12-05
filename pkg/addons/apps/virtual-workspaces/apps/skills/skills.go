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

// Package skills serves a project's skill catalog: the skills its assistant
// may use, and their lifecycle.
//
//	projects/{project}  skills, skill-detail, skills-create, skills-import,
//	                    skills-activation, skill-export/{name}, skill/{name}
//
// The catalog is two sources (pkg/addons/ai/skills). The skills the add-on
// bundles (builtinskills) are files in the binary: read-only, on for a
// project until it turns one off. The workspace's skills are ai.railgrid.ai
// Skill objects, shared by every project and agent there: off for a project
// until it turns one on, for the content it turned on. Creating or importing
// a skill through a project writes a Skill, as the add-on once the caller is
// allowed to, and turns it on for that project.
//
// Which skills a project uses is its activations: a file of its working copy
// (MetadataPath), where App Studio kept them, committed with its source.
package skills

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/authentication/user"
	"sigs.k8s.io/controller-runtime/pkg/client"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	aiskills "github.com/railgrid/railgrid/pkg/addons/ai/skills"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/builtinskills"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// skillsResource is the Skill's resource, which the export claims.
const skillsResource = "skills"

// Reviewer asks kcp what a caller may do in a workspace
// (virtualworkspace.Reviewer).
type Reviewer interface {
	Allowed(ctx context.Context, cluster string, who user.Info, attrs authorizationv1.ResourceAttributes) (bool, error)
}

// Options configures the skill verbs.
type Options struct {
	// Files is the projects' working copies, where their activations are.
	// Nil answers the verbs that change a catalog 501, and lists the
	// workspace's skills as off.
	Files *workspace.FileStore
	// Reviewer checks that a caller may write the Skill a verb writes for
	// them. Nil refuses every such write.
	Reviewer Reviewer
}

// Server answers the verbs.
type Server struct{ opts Options }

// New builds the server.
func New(opts Options) *Server { return &Server{opts: opts} }

// Table is the skill verbs on projects.
func (s *Server) Table() verbs.Table {
	return verbs.Table{verbs.ProjectsResource: {
		"skills":            verbs.Get(s.list),
		"skill-detail":      verbs.Get(s.detailByID),
		"skills-create":     verbs.Post(s.create),
		"skills-import":     verbs.Post(s.importSkill),
		"skills-activation": verbs.Post(s.activate),
		"skill-export":      verbs.Get(s.export),
		"skill": {
			http.MethodGet:    s.detail,
			http.MethodPut:    s.update,
			http.MethodDelete: s.remove,
		},
	}}
}

// skillView is one catalog entry, as the console shows it.
type skillView struct {
	ID            string         `json:"id"`
	Name          string         `json:"name"`
	Description   string         `json:"description"`
	Scope         aiskills.Scope `json:"scope"`
	PackagePath   string         `json:"packagePath,omitempty"`
	PackageName   string         `json:"packageName,omitempty"`
	Enabled       bool           `json:"enabled"`
	Editable      bool           `json:"editable"`
	Version       string         `json:"version,omitempty"`
	Digest        string         `json:"digest,omitempty"`
	ContentDigest string         `json:"contentDigest,omitempty"`
	Resources     []resourceView `json:"resources,omitempty"`
}

type resourceView struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Digest  string `json:"digest,omitempty"`
	Content string `json:"content,omitempty"`
}

type listView struct {
	Skills        []skillView `json:"skills"`
	CatalogDigest string      `json:"catalogDigest"`
	Warnings      []string    `json:"warnings,omitempty"`
}

func viewOf(entry aiskills.Entry) skillView {
	resources := make([]resourceView, 0, len(entry.Resources))
	for _, resource := range entry.Resources {
		resources = append(resources, resourceView{Path: resource.Path, Size: resource.Size, Digest: resource.Digest})
	}
	return skillView{
		ID: entry.QualifiedName, Name: entry.Name, Description: entry.Description, Scope: entry.Scope,
		PackagePath: entry.PackagePath, PackageName: entry.PackagePath, Enabled: entry.Enabled, Editable: entry.Editable,
		Version: entry.Version, Digest: entry.Digest, ContentDigest: entry.ContentDigest, Resources: resources,
	}
}

func scopeOf(call verbs.Call, p *appsv1alpha1.Project) workspace.Scope {
	return workspace.Scope{Cluster: call.Cluster, ProjectName: p.Name, ProjectUID: string(p.UID)}
}

// withLedger carries the working copy's ledger, on the Project's status.
func withLedger(ctx context.Context, c client.Client) context.Context {
	return workspace.ContextWithLedger(ctx, projectledger.FromControllerClient(c))
}

// listSkills is the workspace's Skills, read as the add-on.
func listSkills(ctx context.Context, c client.Reader) ([]aiv1alpha1.Skill, error) {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(aiv1alpha1.SchemeGroupVersion.WithKind("SkillList"))
	if err := c.List(ctx, list); err != nil {
		return nil, fmt.Errorf("list the workspace's skills: %w", err)
	}
	out := make([]aiv1alpha1.Skill, 0, len(list.Items))
	for _, item := range list.Items {
		var skill aiv1alpha1.Skill
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(item.Object, &skill); err != nil {
			return nil, fmt.Errorf("read skill %s: %w", item.GetName(), err)
		}
		out = append(out, skill)
	}
	return out, nil
}

// catalog is p's catalog, as its activations have it.
func (s *Server) catalog(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) (aiskills.Snapshot, error) {
	return Catalog(ctx, s.opts.Files, call.Workspace.Client, call.Cluster, p)
}

// Catalog is p's catalog in the workspace c reaches as the add-on, as its
// activations in files have it: what the skills verbs list, and what a turn
// of the project's assistant may use. Nil files has the default
// activations: every bundled skill on, every workspace skill off.
func Catalog(ctx context.Context, files *workspace.FileStore, c client.Client, cluster string, p *appsv1alpha1.Project) (aiskills.Snapshot, error) {
	activations := newMetadata()
	disable := false
	if files != nil {
		var err error
		activations, _, err = readMetadata(withLedger(ctx, c), files, workspace.Scope{Cluster: cluster, ProjectName: p.Name, ProjectUID: string(p.UID)})
		disable = err != nil
	}
	bundled, err := aiskills.NewBundledSource(builtinskills.FS)
	if err != nil {
		return aiskills.Snapshot{}, fmt.Errorf("the bundled skills: %w", err)
	}
	if bundled, err = aiskills.NewActivationSource(bundled, activations.System, disable); err != nil {
		return aiskills.Snapshot{}, err
	}
	objects, err := listSkills(ctx, c)
	if err != nil {
		return aiskills.Snapshot{}, err
	}
	shared, err := aiskills.NewOptInSource(aiskills.NewSkillSource(objects), activations.Packages, disable)
	if err != nil {
		return aiskills.Snapshot{}, err
	}
	return aiskills.Build(ctx, aiskills.CatalogOptions{Sources: []aiskills.Source{bundled, shared}})
}

// list is GET projects/{project}/skills: the catalog, without the
// instructions.
func (s *Server) list(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	snapshot, err := s.catalog(r.Context(), call, p)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	out := listView{Skills: make([]skillView, 0, len(snapshot.Entries)), CatalogDigest: snapshot.CatalogDigest}
	for _, entry := range snapshot.Entries {
		out.Skills = append(out.Skills, viewOf(entry))
	}
	for _, warning := range snapshot.Warnings {
		out.Warnings = append(out.Warnings, string(warning.Scope)+": "+warning.Message)
	}
	verbs.WriteResult(w, r, call, out)
}

// detailByID is GET projects/{project}/skill-detail?id=: one entry of any
// scope, by its exact qualified ID, with its instructions and its resources'
// metadata.
func (s *Server) detailByID(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" || len(id) > 512 {
		verbs.WriteError(w, r, call, verbs.BadRequest("id is required and must be bounded"))
		return
	}
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	snapshot, err := s.catalog(r.Context(), call, p)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	entry, err := snapshot.Get(id)
	if err != nil || entry.QualifiedName != id {
		verbs.WriteError(w, r, call, notFound("assistant skill qualified ID not found"))
		return
	}
	verbs.WriteResult(w, r, call, detailWithoutContents(entry))
}

func notFound(message string) *verbs.Error {
	return verbs.Errorf(http.StatusNotFound, "NotFound", "%s", message)
}

func conflict(message string) *verbs.Error {
	return verbs.Errorf(http.StatusConflict, "Conflict", "%s", message)
}

func forbidden(message string) *verbs.Error {
	return verbs.Errorf(http.StatusForbidden, "Forbidden", "%s", message)
}
