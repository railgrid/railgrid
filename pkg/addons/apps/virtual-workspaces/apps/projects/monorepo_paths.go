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

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// normalizeRepoPath delegates to workspace.NormalizeRepoPath so all add-on
// packages share one canonical normalization rule.
func normalizeRepoPath(raw string) (string, error) {
	return workspace.NormalizeRepoPath(raw)
}

// normalizeIncludePattern cleans a closure include path or glob pattern.
// Trailing slashes are treated as recursive directory patterns (<dir>/**).
func normalizeIncludePattern(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if strings.ContainsRune(raw, '\\') {
		return "", fmt.Errorf("includePath %q must use forward slashes", raw)
	}
	if strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("includePath %q cannot contain NUL", raw)
	}
	if strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("includePath %q must be repository-relative", raw)
	}
	for _, seg := range strings.Split(raw, "/") {
		if strings.EqualFold(seg, ".git") {
			return "", fmt.Errorf("includePath %q cannot reference .git", raw)
		}
	}
	trailingSlash := strings.HasSuffix(raw, "/")
	cleaned := path.Clean(raw)
	if cleaned == "." || cleaned == "" {
		return "**", nil
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("includePath %q must not escape the repository root", raw)
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if strings.EqualFold(seg, ".git") {
			return "", fmt.Errorf("includePath %q cannot reference .git", raw)
		}
	}
	if trailingSlash && !strings.ContainsAny(cleaned, "*?[") {
		cleaned += "/**"
	}
	return cleaned, nil
}

// normalizeIncludePaths cleans and deduplicates includePatterns preserving order.
func normalizeIncludePaths(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, entry := range raw {
		norm, err := normalizeIncludePattern(entry)
		if err != nil {
			return nil, err
		}
		if norm == "" || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// pathsOverlap delegates to workspace.PathsOverlap.
func pathsOverlap(a, b string) bool {
	overlap, err := workspace.PathsOverlap(a, b)
	return err == nil && overlap
}

// fileUnderPath reports whether filePath is equal to dir or nested under dir/.
// When dir is ".", every non-empty clean relative path matches.
func fileUnderPath(dir, filePath string) bool {
	filePath = path.Clean(strings.TrimPrefix(strings.TrimSpace(filePath), "./"))
	if filePath == "" || filePath == "." {
		return false
	}
	dir = path.Clean(strings.TrimSuffix(strings.TrimSpace(dir), "/"))
	if dir == "" || dir == "." {
		return true
	}
	return filePath == dir || strings.HasPrefix(filePath, dir+"/")
}

// matchClosureGlob matches a clean repo-relative file path against a closure
// pattern supporting exact matches, `dir/**`, `**/*.ext`, `**/name`, and
// standard path.Match globs.
func matchClosureGlob(pattern, filePath string) bool {
	return workspace.MatchesClosure(filePath, workspace.ClosureSpec{Path: "__never__", IncludePaths: []string{pattern}})
}

func matchDoubleStar(patParts, pathParts []string) bool {
	if len(patParts) == 0 {
		return len(pathParts) == 0
	}
	if patParts[0] == "**" {
		for len(patParts) > 1 && patParts[1] == "**" {
			patParts = patParts[1:]
		}
		if len(patParts) == 1 {
			return true
		}
		for i := 0; i <= len(pathParts); i++ {
			if matchDoubleStar(patParts[1:], pathParts[i:]) {
				return true
			}
		}
		return false
	}
	if len(pathParts) == 0 {
		return false
	}
	matched, err := path.Match(patParts[0], pathParts[0])
	if err != nil || !matched {
		return false
	}
	return matchDoubleStar(patParts[1:], pathParts[1:])
}

// projectClosure describes the files a Project owns, includes, and may write.
type projectClosure struct {
	Path         string
	IncludePaths []string
	WorkflowFile string
}

func projectPathOf(p *appsv1alpha1.Project) string {
	if p == nil || p.Spec.Repository == nil {
		return "."
	}
	norm, err := workspace.NormalizeRepoPath(p.Spec.Repository.Path)
	if err != nil || norm == "" {
		return "."
	}
	return norm
}

func projectBranchOf(p *appsv1alpha1.Project) string {
	if p == nil || p.Spec.Repository == nil {
		return ""
	}
	return strings.TrimSpace(p.Spec.Repository.Branch)
}

func projectClosureOf(p *appsv1alpha1.Project) projectClosure {
	if p == nil || p.Spec.Repository == nil {
		return projectClosure{Path: "."}
	}
	sub := projectPathOf(p)
	wf := strings.TrimSpace(p.Spec.Repository.WorkflowFile)
	if wf != "" {
		wf = effectiveWorkflowFile(wf, p.Name, sub)
	} else if sub != "." && p.Name != "" {
		wf = effectiveWorkflowFile("", p.Name, sub)
	}
	return projectClosure{
		Path:         sub,
		IncludePaths: p.Spec.Repository.IncludePaths,
		WorkflowFile: wf,
	}
}

func (c projectClosure) spec() workspace.ClosureSpec {
	return workspace.ClosureSpec{
		Path:         c.Path,
		IncludePaths: c.IncludePaths,
		WorkflowFile: c.WorkflowFile,
	}
}

// effectiveWorkflowFile returns the workflow file path for a project.
func effectiveWorkflowFile(configured, projectName, projectPath string) string {
	configured = strings.TrimSpace(configured)
	if configured != "" {
		clean := path.Clean(strings.TrimPrefix(configured, "/"))
		if !strings.Contains(clean, "/") {
			return ".github/workflows/" + clean
		}
		return clean
	}
	if projectPath == "" || projectPath == "." {
		return ".github/workflows/build.yaml"
	}
	return ".github/workflows/build-" + projectName + ".yaml"
}

// Owns reports whether filePath is strictly inside the Project's primary path.
func (c projectClosure) Owns(filePath string) bool {
	return fileUnderPath(c.Path, filePath)
}

// Includes reports whether filePath matches any of the Project's includePaths.
func (c projectClosure) Includes(filePath string) bool {
	for _, pat := range c.IncludePaths {
		if matchClosureGlob(pat, filePath) {
			return true
		}
	}
	return false
}

// IsWorkflow reports whether filePath is the Project's configured workflowFile.
func (c projectClosure) IsWorkflow(filePath string) bool {
	if c.WorkflowFile == "" {
		return false
	}
	return path.Clean(strings.TrimPrefix(strings.TrimSpace(filePath), "./")) == path.Clean(strings.TrimPrefix(c.WorkflowFile, "./"))
}

// InClosure reports whether filePath is owned, included, or the workflowFile.
func (c projectClosure) InClosure(filePath string) bool {
	return c.Owns(filePath) || c.Includes(filePath) || c.IsWorkflow(filePath)
}

// Patterns returns the git pathspec-style patterns representing this closure.
func (c projectClosure) Patterns() []string {
	var out []string
	p := c.Path
	if p == "" {
		p = "."
	}
	if p == "." {
		out = append(out, ".")
	} else {
		out = append(out, p+"/**")
	}
	for _, inc := range c.IncludePaths {
		if inc != "" && !slices.Contains(out, inc) {
			out = append(out, inc)
		}
	}
	if c.WorkflowFile != "" && !slices.Contains(out, c.WorkflowFile) {
		out = append(out, c.WorkflowFile)
	}
	return out
}

// siblingProject identifies another Project sharing the same (repositoryRef, branch).
type siblingProject struct {
	Name        string
	DisplayName string
	Path        string
	Branch      string
}

const (
	ownershipOwned     = string(workspace.OwnershipOwned)
	ownershipShared    = string(workspace.OwnershipShared)
	ownershipSibling   = string(workspace.OwnershipSibling)
	ownershipWorkspace = string(workspace.OwnershipWorkspace)
)

// classifyOwnership determines a file's relationship to the active Project.
// Sibling owned paths take precedence over shared/workspace so UI and write
// checks always identify sibling ownership clearly.
func classifyOwnership(closure projectClosure, siblings []siblingProject, filePath string) (ownership, ownerProject string) {
	if closure.Owns(filePath) {
		return ownershipOwned, ""
	}
	for _, sib := range siblings {
		if fileUnderPath(sib.Path, filePath) {
			return ownershipSibling, sib.Name
		}
	}
	if closure.Includes(filePath) || closure.IsWorkflow(filePath) {
		return ownershipShared, ""
	}
	return ownershipWorkspace, ""
}

// checkSiblingWriteOwner returns the owning sibling Project name if filePath
// targets a sibling's owned path, or "" if allowed.
func checkSiblingWriteOwner(closure projectClosure, siblings []siblingProject, filePath string) string {
	if closure.Owns(filePath) {
		return ""
	}
	for _, sib := range siblings {
		if fileUnderPath(sib.Path, filePath) {
			return sib.Name
		}
	}
	return ""
}

// allowsWrite checks whether the active Project may write filePath.
// Returns (allowed, ownerProject, reason).
func (c projectClosure) allowsWrite(siblings []siblingProject, filePath string) (bool, string, string) {
	if owner := checkSiblingWriteOwner(c, siblings, filePath); owner != "" {
		return false, owner, fmt.Sprintf("path %q is owned by sibling project %q; target project %q to edit it", filePath, owner, owner)
	}
	if c.InClosure(filePath) {
		return true, "", ""
	}
	return false, "", fmt.Sprintf("path %q is outside this project's write closure (%s, includePaths, and %s); add it to includePaths or target the owning project", filePath, c.Path, c.WorkflowFile)
}

// listProjectsOnRepository returns all non-deleting Projects referencing repoRef.
// When branch != "", only Projects matching that branch (or empty default branch
// when defaultBranch matches) are returned.
func listProjectsOnRepository(ctx context.Context, reader client.Reader, repoRef, branch, defaultBranch string) ([]siblingProject, error) {
	if strings.TrimSpace(repoRef) == "" || reader == nil {
		return nil, nil
	}
	list := &appsv1alpha1.ProjectList{}
	if err := reader.List(ctx, list); err != nil {
		return nil, err
	}
	wantBranch := normalizeBranchForCompare(branch, defaultBranch)
	var out []siblingProject
	for i := range list.Items {
		p := &list.Items[i]
		if p.DeletionTimestamp != nil || p.Spec.Repository == nil {
			continue
		}
		if strings.TrimSpace(p.Spec.Repository.RepositoryRef) != repoRef {
			continue
		}
		pb := normalizeBranchForCompare(p.Spec.Repository.Branch, defaultBranch)
		if branch != "" && pb != wantBranch {
			continue
		}
		out = append(out, siblingProject{
			Name:        p.Name,
			DisplayName: p.Spec.DisplayName,
			Path:        projectPathOf(p),
			Branch:      pb,
		})
	}
	return out, nil
}

func listSiblingProjects(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) ([]siblingProject, error) {
	repoRef := linkedRepository(p)
	if repoRef == "" {
		return nil, nil
	}
	defaultBranch := repoDefaultBranch(ctx, reader, repoRef)
	all, err := listProjectsOnRepository(ctx, reader, repoRef, normalizeBranchForCompare(projectBranchOf(p), defaultBranch), defaultBranch)
	if err != nil {
		return nil, err
	}
	var siblings []siblingProject
	for _, entry := range all {
		if entry.Name != p.Name {
			siblings = append(siblings, entry)
		}
	}
	return siblings, nil
}

func repoDefaultBranch(ctx context.Context, reader client.Reader, repoRef string) string {
	if strings.TrimSpace(repoRef) == "" || reader == nil {
		return ""
	}
	repo, err := getObject(ctx, reader, bindings.RepositoryGVK, repoRef)
	if err != nil {
		return ""
	}
	for _, field := range [][]string{{"status", "defaultBranch"}, {"spec", "defaultBranch"}} {
		if val, _, _ := unstructured.NestedString(repo.Object, field...); strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
	}
	return ""
}

func normalizeBranchForCompare(branch, defaultBranch string) string {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		if strings.TrimSpace(defaultBranch) != "" {
			return strings.TrimSpace(defaultBranch)
		}
		return "main"
	}
	return branch
}

// checkPathOverlap rejects creating a Project whose (repoRef, branch, path)
// duplicates or nests inside an existing Project on the same repository+branch.
func checkPathOverlap(ctx context.Context, reader client.Reader, repoRef, branch, rawPath, excludeProject string) *verbs.Error {
	if strings.TrimSpace(repoRef) == "" {
		return nil
	}
	normPath, err := workspace.NormalizeRepoPath(rawPath)
	if err != nil {
		return verbs.BadRequest("%v", err)
	}
	defaultBranch := repoDefaultBranch(ctx, reader, repoRef)
	existing, err := listProjectsOnRepository(ctx, reader, repoRef, normalizeBranchForCompare(branch, defaultBranch), defaultBranch)
	if err != nil {
		return verbs.AsError(fmt.Errorf("checking repository path overlaps: %w", err))
	}
	for _, ex := range existing {
		if excludeProject != "" && ex.Name == excludeProject {
			continue
		}
		if overlap, _ := workspace.PathsOverlap(normPath, ex.Path); overlap {
			return conflict("path %q on repository %q (branch %q) overlaps existing project %q (path %q); choose a non-overlapping subdirectory",
				normPath, repoRef, normalizeBranchForCompare(branch, defaultBranch), ex.Name, ex.Path)
		}
	}
	return nil
}
