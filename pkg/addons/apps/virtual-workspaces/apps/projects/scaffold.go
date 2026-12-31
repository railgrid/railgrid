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

package projects

// The scaffold verb: a Template's starter code, laid into a project's working
// copy again on request (the Project reconciler seeds a new project's,
// controllers/project/seed.go). The files are uncommitted like any other
// write, so the Project reconciler makes them the Repository's first commit,
// and the development sandbox syncs them.

import (
	"context"
	"net/http"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/seed"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// seedTemplate is t as package seed reads it.
func seedTemplate(t template) seed.Template {
	return seed.Template{Info: t.Info, ScaffoldRepo: t.ScaffoldRepo, ScaffoldRef: t.ScaffoldRef}
}

// subpathOptionsOf builds seed.SubpathOptions from p's repository binding.
func subpathOptionsOf(p *appsv1alpha1.Project) seed.SubpathOptions {
	if p == nil || p.Spec.Repository == nil {
		return seed.SubpathOptions{}
	}
	repoName := p.Spec.Repository.Name
	if repoName == "" {
		repoName = p.Spec.Repository.RepositoryRef
	}
	return seed.SubpathOptions{
		ProjectName:   p.Name,
		Repository:    repoName,
		Branch:        p.Spec.Repository.Branch,
		Path:          projectPathOf(p),
		IncludePaths:  p.Spec.Repository.IncludePaths,
		WorkflowFile:  p.Spec.Repository.WorkflowFile,
		PackagePrefix: p.Spec.Repository.PackagePrefix,
	}
}

// seedScaffold lays the Template's scaffold into a working copy that holds
// nothing but repository boilerplate (or an empty subpath in a monorepo), and
// returns how many files it wrote.
func (s *Server) seedScaffold(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, t template) (int, error) {
	if s.opts.Files == nil || p == nil {
		return 0, nil
	}
	return seed.ScaffoldSubpath(withLedger(ctx, call.Workspace.Client), s.opts.Files, scopeOf(ctx, call, p), seedTemplate(t), s.opts.Fetch, subpathOptionsOf(p))
}

// seedBuildWorkflow writes the Template's build workflow (disambiguated for
// subpath Projects) into a working copy that has content but not that file.
func (s *Server) seedBuildWorkflow(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, t template) (string, error) {
	if s.opts.Files == nil || p == nil {
		return "", nil
	}
	return seed.BuildWorkflowSubpath(withLedger(ctx, call.Workspace.Client), s.opts.Files, scopeOf(ctx, call, p), seedTemplate(t), s.opts.Fetch, subpathOptionsOf(p))
}

// reseedScaffold is POST projects/{project}/scaffold: lay the Template's
// scaffold into an empty working copy (after a fetch failed at creation),
// or, into one with content, its build workflow alone.
func (s *Server) reseedScaffold(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	ctx := r.Context()
	p, err := call.Project(ctx)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if p.Spec.Template == nil || p.Spec.Template.Name == "" {
		verbs.WriteError(w, r, call, verbs.BadRequest("project has no template; select one before attaching a scaffold"))
		return
	}
	if _, verr := s.requireFiles(); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	t, err := readTemplate(ctx, call.Workspace.Client, p.Spec.Template.Name)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if t.ScaffoldRepo == "" {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusUnprocessableEntity, "NoScaffold", "template %q ships no scaffold", t.Name))
		return
	}
	if p.Spec.Repository != nil {
		if _, err := normalizeIncludePaths(p.Spec.Repository.IncludePaths); err != nil {
			verbs.WriteError(w, r, call, verbs.BadRequest("includePaths: %v", err))
			return
		}
	}
	seeded, err := s.seedScaffold(ctx, call, p, t)
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	resp := map[string]any{
		"template": t.Name,
		"scaffold": map[string]string{"repository": t.ScaffoldRepo, "ref": t.ScaffoldRef},
		"seeded":   seeded,
	}
	if seeded == 0 {
		workflow, err := s.seedBuildWorkflow(ctx, call, p, t)
		if err != nil {
			verbs.WriteError(w, r, call, err)
			return
		}
		if workflow != "" {
			resp["seeded"] = 1
			resp["seededWorkflow"] = workflow
		}
	}
	verbs.WriteResult(w, r, call, resp)
}
