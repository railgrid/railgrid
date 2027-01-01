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

// Package seed lays what a project starts from into its working copy: a
// Template's scaffold (its starter code), the Template's build workflow alone
// (into an imported tree that lacks it), or a Repository's tree. The Project
// reconciler seeds a new project with it (controllers/project/seed.go); the
// scaffold and hydrate-workspace verbs do it again on request.
//
// Every write is one managed transaction or one tree replacement of the
// working copy, and each marks what it wrote in the same ledger write, so a
// seed that stops half way leaves either nothing or everything.
package seed

import (
	"context"
	"fmt"
	"path"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/railgrid/railgrid/pkg/addons/apps/scaffold"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// Template is what seeding reads off an infrastructure Template.
type Template struct {
	templateinfo.Info
	// ScaffoldRepo and ScaffoldRef pin the starter code; empty when the
	// Template ships none.
	ScaffoldRepo string
	ScaffoldRef  string
}

// TemplateFrom reads a Template object.
func TemplateFrom(obj *unstructured.Unstructured) (Template, error) {
	info, err := templateinfo.FromUnstructured(obj)
	if err != nil {
		return Template{}, err
	}
	repo, _, _ := unstructured.NestedString(obj.Object, "spec", "development", "scaffold", "repository")
	ref, _, _ := unstructured.NestedString(obj.Object, "spec", "development", "scaffold", "ref")
	return Template{Info: info, ScaffoldRepo: strings.TrimSpace(repo), ScaffoldRef: strings.TrimSpace(ref)}, nil
}

// ReadTemplate reads the Template name from the workspace's catalog.
func ReadTemplate(ctx context.Context, reader client.Reader, name string) (Template, error) {
	obj := &unstructured.Unstructured{}
	obj.SetAPIVersion(templateinfo.InstanceAPIVersion)
	obj.SetKind("Template")
	if err := reader.Get(ctx, client.ObjectKey{Name: strings.TrimSpace(name)}, obj); err != nil {
		return Template{}, err
	}
	return TemplateFrom(obj)
}

// WorkspacePaths is each development component's working-copy directory.
func (t Template) WorkspacePaths() map[string]string {
	if len(t.Components) == 0 {
		return nil
	}
	out := make(map[string]string, len(t.Components))
	for name, component := range t.Components {
		out[name] = component.WorkspacePath
	}
	return out
}

// Fetch fetches a scaffold's files; scaffold.Fetch in production.
type Fetch func(ctx context.Context, repository, ref string) ([]workspace.File, error)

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

// Scaffold lays t's scaffold into a working copy that holds nothing but
// repository boilerplate, and returns how many files it wrote. A Template
// without one, or a working copy with content, seeds nothing. ctx carries
// the working copy's ledger.
func Scaffold(ctx context.Context, files *workspace.FileStore, scope workspace.Scope, t Template, fetch Fetch) (int, error) {
	return ScaffoldSubpath(ctx, files, scope, t, fetch, SubpathOptions{})
}

// ScaffoldSubpath lays t's scaffold into either the repo root (when
// !opts.IsSubpath()) or into opts.Path of an existing repository without
// clobbering root files or sibling apps.
func ScaffoldSubpath(ctx context.Context, files *workspace.FileStore, scope workspace.Scope, t Template, fetch Fetch, opts SubpathOptions) (int, error) {
	if files == nil || t.ScaffoldRepo == "" {
		return 0, nil
	}
	if strings.TrimSpace(opts.WorkflowFile) != "" {
		validated, err := ValidateWorkflowFile(opts.WorkflowFile)
		if err != nil {
			return 0, err
		}
		opts.WorkflowFile = validated
	}
	if opts.PackagePrefix != "" {
		validated, err := ValidatePackagePrefix(opts.PackagePrefix)
		if err != nil {
			return 0, err
		}
		opts.PackagePrefix = validated
	}
	if fetch == nil {
		fetch = scaffold.Fetch
	}
	listOpts := workspace.ListOptions{Limit: workspace.MaxListLimit}
	if opts.IsSubpath() {
		sub := normalizePath(opts.Path)
		prefix := sub + "/"
		wf := opts.EffectiveWorkflowFile(t.BuildWorkflowPath)
		listOpts.Filter = func(rel string) bool {
			clean := path.Clean(strings.TrimPrefix(rel, "./"))
			return clean == sub || strings.HasPrefix(clean, prefix) || clean == wf
		}
	}
	existing, err := files.ListFiles(ctx, scope, listOpts)
	if err != nil {
		return 0, fmt.Errorf("listing workspace before scaffold seed: %w", err)
	}
	if existing.Truncated {
		return 0, fmt.Errorf("listing workspace before scaffold seed was truncated at %d files", existing.Limit)
	}
	if opts.IsSubpath() {
		sub := normalizePath(opts.Path)
		if hasFilesUnder(existing.Files, sub) {
			return 0, nil
		}
	} else if !onlyBoilerplate(existing.Files) {
		return 0, nil
	}
	versions := map[string]string{}
	for _, file := range existing.Files {
		clean := path.Clean(file.Path)
		if opts.IsSubpath() || clean != ".gitignore" {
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

	fetched, err := fetch(ctx, t.ScaffoldRepo, t.ScaffoldRef)
	if err != nil {
		return 0, fmt.Errorf("fetching scaffold %s@%s: %w", t.ScaffoldRepo, t.ScaffoldRef, err)
	}
	if err := scaffold.CheckLayout(t.WorkspacePaths(), fetched); err != nil {
		return 0, err
	}
	if opts.IsSubpath() {
		fetched = RewriteScaffoldForSubpath(fetched, opts, t.BuildWorkflowPath)
	}
	// The fetch may take long enough for someone to write the working copy.
	// Look again; past this point the transaction's create-only changes and
	// the versioned .gitignore replacement fence the rest.
	current, err := files.ListFiles(ctx, scope, listOpts)
	if err != nil {
		return 0, fmt.Errorf("listing workspace after scaffold fetch: %w", err)
	}
	if current.Truncated {
		return 0, fmt.Errorf("listing workspace after scaffold fetch was truncated at %d files", current.Limit)
	}
	if opts.IsSubpath() {
		if hasFilesUnder(current.Files, normalizePath(opts.Path)) {
			return 0, nil
		}
	} else if !onlyBoilerplate(current.Files) {
		return 0, nil
	}

	existingPaths := make(map[string]struct{}, len(current.Files))
	for _, file := range current.Files {
		existingPaths[path.Clean(file.Path)] = struct{}{}
	}

	changes := make([]workspace.ManagedFileChange, 0, len(fetched))
	for _, file := range fetched {
		clean := path.Clean(file.Path)
		if clean == "README.md" || clean == "LICENSE" {
			continue
		}
		if _, exists := existingPaths[clean]; exists {
			if opts.IsSubpath() {
				// Never overwrite an existing root workflow or sibling file.
				continue
			}
			if clean != ".gitignore" || versions[clean] == "" {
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
	// One transaction: the bytes, the source revision and the uncommitted
	// paths land together, so the commit and the development sync see all
	// of it or none.
	if _, err := files.ApplyManagedTransaction(ctx, scope, changes); err != nil {
		return 0, fmt.Errorf("seeding workspace: %w", err)
	}
	return len(changes), nil
}

func hasFilesUnder(files []workspace.FileInfo, sub string) bool {
	prefix := sub + "/"
	for _, f := range files {
		clean := path.Clean(strings.TrimPrefix(f.Path, "./"))
		if clean == sub || strings.HasPrefix(clean, prefix) {
			return true
		}
	}
	return false
}

// BuildWorkflow writes t's build workflow, from its scaffold, into a working
// copy that has content but not that file (an imported repository, say):
// without it nothing builds the project's images. Nothing else of the
// scaffold is touched. It returns the path it wrote, or "".
func BuildWorkflow(ctx context.Context, files *workspace.FileStore, scope workspace.Scope, t Template, fetch Fetch) (string, error) {
	return BuildWorkflowSubpath(ctx, files, scope, t, fetch, SubpathOptions{})
}

// BuildWorkflowSubpath writes t's build workflow (rewritten for opts.Path and
// disambiguated to opts.EffectiveWorkflowFile when opts.IsSubpath()) at the
// SourceWorkspace root.
func BuildWorkflowSubpath(ctx context.Context, files *workspace.FileStore, scope workspace.Scope, t Template, fetch Fetch, opts SubpathOptions) (string, error) {
	if files == nil || t.ScaffoldRepo == "" || t.BuildWorkflowPath == "" {
		return "", nil
	}
	if fetch == nil {
		fetch = scaffold.Fetch
	}
	src := path.Clean(strings.TrimPrefix(t.BuildWorkflowPath, "/"))
	if strings.TrimSpace(opts.WorkflowFile) != "" {
		validated, err := ValidateWorkflowFile(opts.WorkflowFile)
		if err != nil {
			return "", err
		}
		opts.WorkflowFile = validated
	}
	if opts.PackagePrefix != "" {
		validated, err := ValidatePackagePrefix(opts.PackagePrefix)
		if err != nil {
			return "", err
		}
		opts.PackagePrefix = validated
	}
	want := opts.EffectiveWorkflowFile(t.BuildWorkflowPath)
	present := func() (bool, error) {
		exists, err := files.FileExists(ctx, scope, want)
		if err != nil {
			return false, fmt.Errorf("checking %s: %w", want, err)
		}
		return exists, nil
	}
	if found, err := present(); err != nil || found {
		return "", err
	}
	fetched, err := fetch(ctx, t.ScaffoldRepo, t.ScaffoldRef)
	if err != nil {
		return "", fmt.Errorf("fetching scaffold %s@%s: %w", t.ScaffoldRepo, t.ScaffoldRef, err)
	}
	for _, f := range fetched {
		if path.Clean(f.Path) != src {
			continue
		}
		if found, err := present(); err != nil || found {
			return "", err
		}
		content := f.Content
		if opts.IsSubpath() {
			content = RewriteWorkflowForSubpath(content, opts, want)
		}
		if _, err := files.ApplyManagedTransaction(ctx, scope, []workspace.ManagedFileChange{{Path: want, Operation: workspace.ManagedFileCreate, Content: content}}); err != nil {
			return "", fmt.Errorf("seeding %s: %w", want, err)
		}
		return want, nil
	}
	return "", fmt.Errorf("scaffold %s@%s has no %s", t.ScaffoldRepo, t.ScaffoldRef, src)
}

// Imported is what an import loaded.
type Imported struct {
	Ref       string
	CommitSHA string
	Written   []string
	// SourceRevision is the working copy's revision after the load.
	SourceRevision uint64
	// Skipped are the repository's paths that did not land.
	Skipped []string
}

// Import loads a checked-out tree into the working copy, fenced on
// expected, the revision read before the checkout: its files overwrite the
// working copy's, and files only the working copy has stay. The loaded paths
// are git's own content, so they come back clean, as one source revision.
func Import(ctx context.Context, files *workspace.FileStore, scope workspace.Scope, expected uint64, out codecommit.Checkout) (Imported, error) {
	if files == nil {
		return Imported{}, fmt.Errorf("project workspace store is not configured")
	}
	result := Imported{Ref: out.Ref, CommitSHA: out.CommitSHA, Skipped: out.Skipped}
	tree := make([]workspace.File, 0, len(out.Files))
	for _, f := range out.Files {
		data, err := codecommit.DecodeContent(f.Content, f.Encoding)
		if err != nil {
			result.Skipped = append(result.Skipped, fmt.Sprintf("%s (checkout: %v)", f.Path, err))
			continue
		}
		tree = append(tree, workspace.File{Path: f.Path, Content: string(data)})
	}
	replaced, err := files.ReplaceTree(ctx, scope, workspace.ReplaceTreeOptions{
		Files:                  tree,
		ExpectedSourceRevision: &expected,
		PreserveOmitted:        true,
		Committed:              true,
	})
	if err != nil {
		return Imported{}, fmt.Errorf("rebuild workspace tree: %w", err)
	}
	result.Written = replaced.Written
	result.SourceRevision = replaced.SourceRevision
	return result, nil
}
