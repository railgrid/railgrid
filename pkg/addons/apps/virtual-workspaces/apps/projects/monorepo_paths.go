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

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/seed"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// normalizeRepoPath delegates to workspace.NormalizeRepoPath so all add-on
// packages share one canonical normalization rule.
func normalizeRepoPath(raw string) (string, error) {
	return workspace.NormalizeRepoPath(raw)
}

// normalizeIncludePattern cleans a closure include path or glob pattern,
// delegating canonical validation to workspace.NormalizeIncludeGlob.
// Trailing slashes are treated as recursive directory patterns (<dir>/**).
func normalizeIncludePattern(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if strings.ContainsRune(raw, '\\') {
		return "", fmt.Errorf("includePath %q must use forward slashes", raw)
	}
	if strings.Contains(raw, "${{") {
		return "", fmt.Errorf("includePath %q must not contain GitHub Actions expressions", raw)
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("includePath %q must not contain control characters", raw)
		}
	}
	trailingSlash := strings.HasSuffix(raw, "/")
	cleaned, err := workspace.NormalizeIncludeGlob(raw)
	if err != nil {
		return "", err
	}
	if cleaned == "." || cleaned == "" {
		return "**", nil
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
// pattern using workspace.MatchesClosure (iterative O(N*M) matcher).
func matchClosureGlob(pattern, filePath string) bool {
	return workspace.MatchesClosure(filePath, workspace.ClosureSpec{Path: "__never_match__", IncludePaths: []string{pattern}})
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

// effectiveWorkflowFile delegates to seed.SubpathOptions.EffectiveWorkflowFile.
func effectiveWorkflowFile(configured, projectName, projectPath string) string {
	return (seed.SubpathOptions{
		ProjectName:  projectName,
		Path:         projectPath,
		WorkflowFile: configured,
	}).EffectiveWorkflowFile("")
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
	Name         string
	DisplayName  string
	Path         string
	Branch       string
	WorkflowFile string
}

const (
	ownershipOwned     = string(workspace.OwnershipOwned)
	ownershipShared    = string(workspace.OwnershipShared)
	ownershipSibling   = string(workspace.OwnershipSibling)
	ownershipWorkspace = string(workspace.OwnershipWorkspace)
)

func siblingOwnsWorkflow(sib siblingProject, filePath string) bool {
	if sib.WorkflowFile == "" {
		return false
	}
	clean := path.Clean(strings.TrimPrefix(strings.TrimSpace(filePath), "./"))
	sibWF := path.Clean(strings.TrimPrefix(strings.TrimSpace(sib.WorkflowFile), "./"))
	return clean == sibWF
}

// classifyOwnership determines a file's relationship to the active Project.
// Sibling owned paths are checked BEFORE closure.Owns so direct CR patches
// creating overlaps cannot bypass sibling ownership. When closure.IsWorkflow
// matches filePath, sibling WorkflowFile matches are ignored so siblings
// intentionally sharing one CI workflow file never deadlock each other.
func classifyOwnership(closure projectClosure, siblings []siblingProject, filePath string) (ownership, ownerProject string) {
	for _, sib := range siblings {
		if fileUnderPath(sib.Path, filePath) {
			return ownershipSibling, sib.Name
		}
	}
	if closure.Owns(filePath) {
		return ownershipOwned, ""
	}
	if !closure.IsWorkflow(filePath) {
		for _, sib := range siblings {
			if siblingOwnsWorkflow(sib, filePath) {
				return ownershipSibling, sib.Name
			}
		}
	}
	if closure.Includes(filePath) || closure.IsWorkflow(filePath) {
		return ownershipShared, ""
	}
	return ownershipWorkspace, ""
}

// checkSiblingWriteOwner returns the owning sibling Project name if filePath
// targets a sibling's owned path or (unless filePath is this Project's own
// workflowFile) a sibling's WorkflowFile, or "" if allowed.
// Sibling owned paths are checked BEFORE closure.Owns so direct CR patches
// setting path: "." or overlapping a sibling cannot bypass write boundaries.
func checkSiblingWriteOwner(closure projectClosure, siblings []siblingProject, filePath string) string {
	isOwnWorkflow := closure.IsWorkflow(filePath)
	for _, sib := range siblings {
		if fileUnderPath(sib.Path, filePath) {
			return sib.Name
		}
		if !isOwnWorkflow && siblingOwnsWorkflow(sib, filePath) {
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
		sub := projectPathOf(p)
		wf := strings.TrimSpace(p.Spec.Repository.WorkflowFile)
		if wf != "" || sub != "." {
			wf = effectiveWorkflowFile(wf, p.Name, sub)
		}
		out = append(out, siblingProject{
			Name:         p.Name,
			DisplayName:  p.Spec.DisplayName,
			Path:         sub,
			Branch:       pb,
			WorkflowFile: wf,
		})
	}
	return out, nil
}

func isProjectSourceBlocked(p *appsv1alpha1.Project) bool {
	if p == nil {
		return false
	}
	cond := apimeta.FindStatusCondition(p.Status.Conditions, appsv1alpha1.ProjectConditionSourceWorkspaceReady)
	if cond == nil || cond.Status != metav1.ConditionFalse {
		return false
	}
	switch cond.Reason {
	case "PathOverlap", "InvalidPath", "InvalidIncludePath":
		return true
	}
	return false
}

func projectPrecedes(a, b *appsv1alpha1.Project) bool {
	at, bt := a.CreationTimestamp.Time, b.CreationTimestamp.Time
	if !at.IsZero() && !bt.IsZero() && !at.Equal(bt) {
		return at.Before(bt)
	}
	if !at.IsZero() && bt.IsZero() {
		return true
	}
	if at.IsZero() && !bt.IsZero() {
		return false
	}
	return a.Name < b.Name
}

func repoDefaultBranchFromObj(repo *unstructured.Unstructured) string {
	if repo == nil {
		return ""
	}
	for _, field := range [][]string{{"status", "defaultBranch"}, {"spec", "defaultBranch"}} {
		if val, _, _ := unstructured.NestedString(repo.Object, field...); strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
	}
	return ""
}

func listSiblingProjectsFromList(items []appsv1alpha1.Project, repo *unstructured.Unstructured, p *appsv1alpha1.Project) []siblingProject {
	repoRef := linkedRepository(p)
	if repoRef == "" {
		return nil
	}
	defaultBranch := repoDefaultBranchFromObj(repo)
	wantBranch := normalizeBranchForCompare(projectBranchOf(p), defaultBranch)
	targetSWS := bindings.EffectiveSourceWorkspaceName(p, repo)
	pAttached := targetSWS != "" && strings.TrimSpace(p.Spec.SourceWorkspaceRef) == targetSWS
	var siblings []siblingProject
	for i := range items {
		other := &items[i]
		if other.Name == p.Name || other.DeletionTimestamp != nil || other.Spec.Repository == nil {
			continue
		}
		if strings.TrimSpace(other.Spec.Repository.RepositoryRef) != repoRef {
			continue
		}
		pb := normalizeBranchForCompare(other.Spec.Repository.Branch, defaultBranch)
		if pb != wantBranch {
			continue
		}
		// Never let a conflicting/blocked or unattached newcomer DoS a healthy attached Project.
		if isProjectSourceBlocked(other) {
			continue
		}
		otherAttached := targetSWS != "" && strings.TrimSpace(other.Spec.SourceWorkspaceRef) == targetSWS
		if pAttached && !otherAttached {
			continue
		}
		if !pAttached && !otherAttached && projectPrecedes(p, other) {
			continue
		}
		sub := projectPathOf(other)
		wf := strings.TrimSpace(other.Spec.Repository.WorkflowFile)
		if wf != "" || sub != "." {
			wf = effectiveWorkflowFile(wf, other.Name, sub)
		}
		siblings = append(siblings, siblingProject{
			Name:         other.Name,
			DisplayName:  other.Spec.DisplayName,
			Path:         sub,
			Branch:       pb,
			WorkflowFile: wf,
		})
	}
	return siblings
}

func listSiblingProjects(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) ([]siblingProject, error) {
	repoRef := linkedRepository(p)
	if repoRef == "" || reader == nil {
		return nil, nil
	}
	repo, _ := getObject(ctx, reader, bindings.RepositoryGVK, repoRef)
	list := &appsv1alpha1.ProjectList{}
	if err := reader.List(ctx, list); err != nil {
		return nil, err
	}
	return listSiblingProjectsFromList(list.Items, repo, p), nil
}

// findAttachedSiblingOverlap reports whether p's normalized path overlaps any
// other healthy Project already attached to the same target SourceWorkspace.
// Used by restoreWorkspace to fail closed even when p wins FindPathOverlap
// tie-breaking after a direct CR patch to path: ".".
func findAttachedSiblingOverlap(items []appsv1alpha1.Project, repo *unstructured.Unstructured, p *appsv1alpha1.Project) (string, string, error) {
	if p == nil || p.Spec.Repository == nil {
		return "", "", nil
	}
	repoRef := linkedRepository(p)
	if repoRef == "" {
		return "", "", nil
	}
	normPath, err := workspace.NormalizeRepoPath(p.Spec.Repository.Path)
	if err != nil {
		return "", "", err
	}
	defaultBranch := repoDefaultBranchFromObj(repo)
	wantBranch := normalizeBranchForCompare(projectBranchOf(p), defaultBranch)
	targetSWS := bindings.EffectiveSourceWorkspaceName(p, repo)
	for i := range items {
		other := &items[i]
		if other.Name == p.Name || other.DeletionTimestamp != nil || other.Spec.Repository == nil {
			continue
		}
		if strings.TrimSpace(other.Spec.Repository.RepositoryRef) != repoRef {
			continue
		}
		if normalizeBranchForCompare(other.Spec.Repository.Branch, defaultBranch) != wantBranch {
			continue
		}
		if isProjectSourceBlocked(other) {
			continue
		}
		if targetSWS == "" || strings.TrimSpace(other.Spec.SourceWorkspaceRef) != targetSWS {
			continue
		}
		otherPath := projectPathOf(other)
		if overlap, _ := workspace.PathsOverlap(normPath, otherPath); overlap {
			return other.Name, otherPath, nil
		}
	}
	return "", "", nil
}

func checkLivePathOverlapWithList(items []appsv1alpha1.Project, repo *unstructured.Unstructured, p *appsv1alpha1.Project) *verbs.Error {
	if p == nil || p.Spec.Repository == nil || linkedRepository(p) == "" {
		return nil
	}
	if sibName, sibPath, err := bindings.FindPathOverlap(items, p, repo); err != nil {
		return verbs.Errorf(409, "InvalidPath", "%v", err)
	} else if sibName != "" {
		return verbs.Errorf(409, "PathOverlap",
			"path %q overlaps sibling project %q (path %q); resolve the path conflict before modifying files",
			projectPathOf(p), sibName, sibPath)
	}
	return nil
}

func repoDefaultBranch(ctx context.Context, reader client.Reader, repoRef string) string {
	if strings.TrimSpace(repoRef) == "" || reader == nil {
		return ""
	}
	repo, err := getObject(ctx, reader, bindings.RepositoryGVK, repoRef)
	if err != nil {
		return ""
	}
	return repoDefaultBranchFromObj(repo)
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
