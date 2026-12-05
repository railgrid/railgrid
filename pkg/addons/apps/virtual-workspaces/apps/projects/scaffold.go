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

// The scaffold: a Template's starter code, laid into a new project's
// working copy so the project opens on something that runs. The files are
// uncommitted like any other write, so the Project reconciler makes them the
// Repository's first commit, and the development sandbox syncs them.

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"strings"

	"k8s.io/klog/v2"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/scaffold"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// repositoryBoilerplate are the files a git host writes into a new
// repository. A working copy of nothing else has no code of the person's to
// protect, so a scaffold may still be seeded into it. A scaffold never ships
// README.md or LICENSE; its own .gitignore replaces the host's.
var repositoryBoilerplate = map[string]bool{"README.md": true, "LICENSE": true, ".gitignore": true}

func onlyBoilerplate(files []workspace.FileInfo) bool {
	for _, f := range files {
		if !repositoryBoilerplate[f.Path] {
			return false
		}
	}
	return true
}

// seedScaffold lays the Template's scaffold into a working copy that holds
// nothing but repository boilerplate, and returns how many files it wrote.
// A Template without one, or a working copy with content, seeds nothing.
func (s *Server) seedScaffold(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, t template) (int, error) {
	if s.opts.Files == nil || p == nil || t.ScaffoldRepo == "" {
		return 0, nil
	}
	files := s.opts.Files
	ctx = withLedger(ctx, call.Workspace.Client)
	scope := scopeOf(call, p)

	existing, err := files.ListFiles(ctx, scope, workspace.ListOptions{})
	if err != nil {
		return 0, fmt.Errorf("listing workspace before scaffold seed: %w", err)
	}
	if existing.Truncated {
		return 0, fmt.Errorf("listing workspace before scaffold seed was truncated at %d files", existing.Limit)
	}
	if !onlyBoilerplate(existing.Files) {
		return 0, nil
	}
	existingPaths := make(map[string]struct{}, len(existing.Files))
	versions := map[string]string{}
	for _, file := range existing.Files {
		clean := path.Clean(file.Path)
		existingPaths[clean] = struct{}{}
		if clean != ".gitignore" {
			continue
		}
		read, err := files.ReadFile(ctx, scope, workspace.ReadOptions{Path: clean, MaxBytes: workspace.MaxWriteBytes})
		if err != nil {
			return 0, fmt.Errorf("reading repository .gitignore before scaffold seed: %w", err)
		}
		if read.Truncated || read.Binary || strings.TrimSpace(read.Version) == "" {
			return 0, fmt.Errorf("cannot safely replace repository .gitignore without its complete current version")
		}
		versions[clean] = read.Version
	}

	fetched, err := s.opts.Fetch(ctx, t.ScaffoldRepo, t.ScaffoldRef)
	if err != nil {
		return 0, fmt.Errorf("fetching scaffold %s@%s: %w", t.ScaffoldRepo, t.ScaffoldRef, err)
	}
	if err := scaffold.CheckLayout(t.WorkspacePaths(), fetched); err != nil {
		return 0, err
	}
	// The fetch may take long enough for someone to write the working copy.
	// Look again; past this point the transaction's create-only changes and
	// the versioned .gitignore replacement fence the rest.
	current, err := files.ListFiles(ctx, scope, workspace.ListOptions{})
	if err != nil {
		return 0, fmt.Errorf("listing workspace after scaffold fetch: %w", err)
	}
	if current.Truncated {
		return 0, fmt.Errorf("listing workspace after scaffold fetch was truncated at %d files", current.Limit)
	}
	if !onlyBoilerplate(current.Files) {
		return 0, nil
	}

	changes := make([]workspace.ManagedFileChange, 0, len(fetched))
	for _, file := range fetched {
		clean := path.Clean(file.Path)
		if clean == "README.md" || clean == "LICENSE" {
			continue
		}
		if _, exists := existingPaths[clean]; exists {
			if clean != ".gitignore" {
				return 0, nil
			}
			changes = append(changes, workspace.ManagedFileChange{Path: clean, Operation: workspace.ManagedFileReplace, Content: file.Content, ExpectedVersion: versions[clean]})
			continue
		}
		changes = append(changes, workspace.ManagedFileChange{Path: clean, Operation: workspace.ManagedFileCreate, Content: file.Content})
	}
	if len(changes) == 0 {
		return 0, nil
	}
	if _, err := files.ApplyManagedTransaction(ctx, scope, changes); err != nil {
		return 0, fmt.Errorf("seeding workspace: %w", err)
	}
	// A transaction writes bytes and advances the source revision; the
	// paths still have to be marked uncommitted, or neither the commit nor
	// the sync sees them.
	paths := make([]string, 0, len(changes))
	for _, change := range changes {
		paths = append(paths, change.Path)
	}
	if _, err := files.AddUncommittedPaths(ctx, scope, paths); err != nil {
		return 0, fmt.Errorf("tracking seeded files: %w", err)
	}
	s.sourceChanged(ctx, call, p)
	return len(changes), nil
}

// seedBuildWorkflow writes the Template's build workflow, from its scaffold,
// into a working copy that has content but not that file (an imported
// repository, say): without it nothing builds the project's images. Nothing
// else of the scaffold is touched. It returns the path it wrote, or "".
func (s *Server) seedBuildWorkflow(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, t template) (string, error) {
	if s.opts.Files == nil || p == nil || t.ScaffoldRepo == "" || t.BuildWorkflowPath == "" {
		return "", nil
	}
	files := s.opts.Files
	ctx = withLedger(ctx, call.Workspace.Client)
	scope := scopeOf(call, p)
	want := path.Clean(strings.TrimPrefix(t.BuildWorkflowPath, "/"))
	present := func() (bool, error) {
		list, err := files.ListFiles(ctx, scope, workspace.ListOptions{})
		if err != nil {
			return false, fmt.Errorf("listing workspace: %w", err)
		}
		if list.Truncated {
			return false, fmt.Errorf("listing workspace before build workflow seed was truncated at %d files", list.Limit)
		}
		for _, f := range list.Files {
			if path.Clean(f.Path) == want {
				return true, nil
			}
		}
		return false, nil
	}
	if found, err := present(); err != nil || found {
		return "", err
	}
	fetched, err := s.opts.Fetch(ctx, t.ScaffoldRepo, t.ScaffoldRef)
	if err != nil {
		return "", fmt.Errorf("fetching scaffold %s@%s: %w", t.ScaffoldRepo, t.ScaffoldRef, err)
	}
	for _, f := range fetched {
		if path.Clean(f.Path) != want {
			continue
		}
		if found, err := present(); err != nil || found {
			return "", err
		}
		if _, err := files.ApplyManagedTransaction(ctx, scope, []workspace.ManagedFileChange{{Path: want, Operation: workspace.ManagedFileCreate, Content: f.Content}}); err != nil {
			return "", fmt.Errorf("seeding %s: %w", want, err)
		}
		if _, err := files.AddUncommittedPaths(ctx, scope, []string{want}); err != nil {
			return "", fmt.Errorf("tracking %s: %w", want, err)
		}
		s.sourceChanged(ctx, call, p)
		return want, nil
	}
	return "", fmt.Errorf("scaffold %s@%s has no %s", t.ScaffoldRepo, t.ScaffoldRef, want)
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

// seedOnCreate seeds the scaffold of a new project, reporting the step; a
// failure is a status line, never a failed creation.
func (s *Server) seedOnCreate(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, t template, status statusFunc) {
	if t.ScaffoldRepo == "" {
		return
	}
	_ = status.emit("Attaching scaffold to " + t.Name)
	seeded, err := s.seedScaffold(ctx, call, p, t)
	if err != nil {
		klog.FromContext(ctx).V(1).Info("Scaffold not seeded", "project", p.Name, "template", t.Name, "err", err.Error())
		_ = status.emit("Scaffold unavailable — starting from an empty project")
		return
	}
	if seeded > 0 {
		_ = status.emit(fmt.Sprintf("Scaffold attached (%d files)", seeded))
	}
}
