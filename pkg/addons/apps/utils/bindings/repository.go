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

package bindings

import (
	"context"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// RepositoryGVK is the code add-on's Repository.
var RepositoryGVK = schema.GroupVersionKind{Group: "code.railgrid.ai", Version: "v1alpha1", Kind: "Repository"}

// Legacy Repository claim annotations kept as constants for compatibility with
// existing objects during transparent N:1 migration. New N:1 Projects do not
// enforce exclusive 1:1 ProjectLabel / project-uid ownership on Repositories.
const (
	RepositoryProjectUIDAnnotation = "apps.ai.railgrid.ai/project-uid"
	// RepositoryAdoptedAnnotation marks a Repository a project imported
	// rather than created. It is never deleted with the project.
	RepositoryAdoptedAnnotation = "apps.ai.railgrid.ai/adopted"
	// RepositoryCreateOnlyAnnotation asks the code add-on to create the
	// remote and never to take over one that exists: a name already taken
	// on the host is a RepositoryIdentityConflict rather than someone
	// else's code.
	RepositoryCreateOnlyAnnotation = "code.railgrid.ai/create-only"
)

// On the Project.
const (
	// SupersededRepositoryAnnotation names a Repository the project moved
	// away from and still has to release. It survives a failure between the
	// Project write and the Repository write.
	SupersededRepositoryAnnotation = "apps.ai.railgrid.ai/superseded-repository"
	// RepositoryNameAttemptsAnnotation counts the automatic renames after a
	// name conflict on the git host, up to MaxRepositoryNameAttempts.
	RepositoryNameAttemptsAnnotation = "apps.ai.railgrid.ai/repository-name-attempts"
	// InitializeRepositoryAnnotation asks for the project's working copy to
	// be committed whole into the named, new Repository, after a rename
	// replaced the one it was going to go to.
	InitializeRepositoryAnnotation = "apps.ai.railgrid.ai/initialize-repository"
)

// MaxRepositoryNameAttempts bounds the automatic renames.
const MaxRepositoryNameAttempts = 5

// DefaultRepositoryBranch is the fallback branch when neither Project nor
// Repository status specifies one.
const DefaultRepositoryBranch = "main"

// ResolveRepositoryBranch returns the effective branch for a Project binding:
// spec.repository.branch, else repo.status.defaultBranch, else "main".
func ResolveRepositoryBranch(p *appsv1alpha1.Project, repo *unstructured.Unstructured) string {
	if p != nil && p.Spec.Repository != nil {
		if br := strings.TrimSpace(p.Spec.Repository.Branch); br != "" {
			return br
		}
	}
	if repo != nil {
		if br, _, _ := unstructured.NestedString(repo.Object, "status", "defaultBranch"); strings.TrimSpace(br) != "" {
			return strings.TrimSpace(br)
		}
		if br, _, _ := unstructured.NestedString(repo.Object, "spec", "defaultBranch"); strings.TrimSpace(br) != "" {
			return strings.TrimSpace(br)
		}
	}
	return DefaultRepositoryBranch
}

// EffectiveProjectPath returns the normalized repo-relative owned path for a
// Project (default ".").
func EffectiveProjectPath(p *appsv1alpha1.Project) (string, error) {
	if p == nil || p.Spec.Repository == nil {
		return ".", nil
	}
	return appsworkspace.NormalizeRepoPath(p.Spec.Repository.Path)
}

// EffectiveSourceWorkspaceName returns the deterministic SourceWorkspace CR
// name for p given its resolved Repository (may be nil when unattached).
func EffectiveSourceWorkspaceName(p *appsv1alpha1.Project, repo *unstructured.Unstructured) string {
	if p == nil {
		return ""
	}
	if p.Spec.Repository == nil || strings.TrimSpace(p.Spec.Repository.RepositoryRef) == "" {
		return appsv1alpha1.UnattachedSourceWorkspaceName(p.Name)
	}
	branch := ResolveRepositoryBranch(p, repo)
	return appsv1alpha1.SourceWorkspaceName(strings.TrimSpace(p.Spec.Repository.RepositoryRef), branch)
}

// FindPathOverlap checks whether candidate's spec.repository.path overlaps any
// other non-deleting Project sharing the same (repositoryRef, branch).
// Overlapping IncludePaths across sibling Projects are intentionally allowed.
func FindPathOverlap(projects []appsv1alpha1.Project, candidate *appsv1alpha1.Project, repo *unstructured.Unstructured) (siblingName, siblingPath string, err error) {
	if candidate == nil || candidate.Spec.Repository == nil {
		return "", "", nil
	}
	candRepo := strings.TrimSpace(candidate.Spec.Repository.RepositoryRef)
	if candRepo == "" {
		return "", "", nil
	}
	candBranch := ResolveRepositoryBranch(candidate, repo)
	candPath, err := appsworkspace.NormalizeRepoPath(candidate.Spec.Repository.Path)
	if err != nil {
		return "", "", err
	}
	// Deterministic winner tie-break so two concurrently created overlapping
	// Projects never deadlock each other in PathOverlap forever.
	targetSWS := appsv1alpha1.SourceWorkspaceName(candRepo, candBranch)
	candAttached := strings.TrimSpace(candidate.Spec.SourceWorkspaceRef) == targetSWS
	for i := range projects {
		other := &projects[i]
		if other.Name == candidate.Name || other.DeletionTimestamp != nil || other.Spec.Repository == nil {
			continue
		}
		if strings.TrimSpace(other.Spec.Repository.RepositoryRef) != candRepo {
			continue
		}
		if ResolveRepositoryBranch(other, repo) != candBranch {
			continue
		}
		otherAttached := strings.TrimSpace(other.Spec.SourceWorkspaceRef) == targetSWS
		// Never let an unattached newcomer block an already-attached Project.
		if candAttached && !otherAttached {
			continue
		}
		otherPath, err := appsworkspace.NormalizeRepoPath(other.Spec.Repository.Path)
		if err != nil {
			continue
		}
		overlap, err := appsworkspace.PathsOverlap(candPath, otherPath)
		if err != nil {
			continue
		}
		if !overlap {
			continue
		}
		// Break ties deterministically when both are unattached OR both are
		// already attached (CreationTimestamp, Name): the earlier Project wins.
		if candAttached == otherAttached && ProjectPrecedes(candidate, other) {
			continue
		}
		return other.Name, otherPath, nil
	}
	return "", "", nil
}

// ProjectPrecedes reports whether a wins deterministic tie-breaking over b
// (older CreationTimestamp first, then lexicographically smaller Name).
// ProjectPrecedes defines a deterministic tie-break ordering between two
// Projects (earliest CreationTimestamp first, then lexicographical Name).
func ProjectPrecedes(a, b *appsv1alpha1.Project) bool {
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

// EffectiveProjectClosure returns the canonical ClosureSpec for p, deriving
// the default subpath workflow file when p owns a non-root subpath.
func EffectiveProjectClosure(p *appsv1alpha1.Project) appsworkspace.ClosureSpec {
	if p == nil || p.Spec.Repository == nil {
		return appsworkspace.ClosureSpec{Path: "."}
	}
	sub, err := EffectiveProjectPath(p)
	if err != nil || sub == "" {
		sub = "."
	}
	rawWF := strings.TrimSpace(p.Spec.Repository.WorkflowFile)
	wf := ""
	if rawWF != "" {
		if validated, err := appsworkspace.ValidateWorkflowFile(rawWF); err == nil && validated != "" {
			wf = validated
		}
	}
	if wf == "" && sub != "." && strings.TrimSpace(p.Name) != "" {
		wf = ".github/workflows/build-" + strings.TrimSpace(p.Name) + ".yaml"
	} else if wf == "" && rawWF != "" {
		wf = ".github/workflows/build.yaml"
	}
	return appsworkspace.ClosureSpec{
		Path:         sub,
		IncludePaths: p.Spec.Repository.IncludePaths,
		WorkflowFile: wf,
	}
}

// ClosurePatterns returns the deduplicated git pathspec-style patterns for closure.
func ClosurePatterns(closure appsworkspace.ClosureSpec) []string {
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	p := closure.Path
	if p == "" {
		p = "."
	}
	if p == "." {
		add(".")
	} else {
		add(p + "/**")
	}
	for _, inc := range closure.IncludePaths {
		add(inc)
	}
	if closure.WorkflowFile != "" {
		add(closure.WorkflowFile)
	}
	return out
}

// ProjectsForRepository returns all non-deleting Projects referencing repoRef.
func ProjectsForRepository(projects []appsv1alpha1.Project, repoRef string) []appsv1alpha1.Project {
	ref := strings.TrimSpace(repoRef)
	if ref == "" {
		return nil
	}
	var out []appsv1alpha1.Project
	for _, p := range projects {
		if p.DeletionTimestamp != nil {
			continue
		}
		if p.Spec.Repository != nil && strings.TrimSpace(p.Spec.Repository.RepositoryRef) == ref {
			out = append(out, p)
		}
	}
	return out
}

// HasOtherRepositoryUsers reports whether any non-deleting Project other than
// excludeName references repoRef.
func HasOtherRepositoryUsers(projects []appsv1alpha1.Project, repoRef, excludeName string) bool {
	ref := strings.TrimSpace(repoRef)
	if ref == "" {
		return false
	}
	for _, p := range projects {
		if p.Name == excludeName || p.DeletionTimestamp != nil {
			continue
		}
		if p.Spec.Repository != nil && strings.TrimSpace(p.Spec.Repository.RepositoryRef) == ref {
			return true
		}
	}
	return false
}

// HasOtherSourceWorkspaceUsersWithRepo reports whether any non-deleting Project
// other than excludeName references swsName (either via Spec.SourceWorkspaceRef
// or via EffectiveSourceWorkspaceName for newborn Projects whose ref isn't
// patched yet), resolving default branches using repo when available.
func HasOtherSourceWorkspaceUsersWithRepo(projects []appsv1alpha1.Project, repo *unstructured.Unstructured, swsName, excludeName string) bool {
	name := strings.TrimSpace(swsName)
	if name == "" {
		return false
	}
	for i := range projects {
		p := &projects[i]
		if p.Name == excludeName || p.DeletionTimestamp != nil {
			continue
		}
		if strings.TrimSpace(p.Spec.SourceWorkspaceRef) == name {
			return true
		}
		var effectiveRepo *unstructured.Unstructured
		if repo != nil && p.Spec.Repository != nil && strings.TrimSpace(p.Spec.Repository.RepositoryRef) == repo.GetName() {
			effectiveRepo = repo
		}
		if EffectiveSourceWorkspaceName(p, effectiveRepo) == name {
			return true
		}
	}
	return false
}

// SourceWorkspaceMatchesProject reports whether sws legitimately belongs to p
// (matching EffectiveSourceWorkspaceName, or matching p's RepositoryRef +
// resolved branch, or UnattachedSourceWorkspaceName when repo-less). This
// prevents a mutated spec.sourceWorkspaceRef patch from hijacking another
// repository's SourceWorkspace checkout.
func SourceWorkspaceMatchesProject(p *appsv1alpha1.Project, repo *unstructured.Unstructured, sws *appsv1alpha1.SourceWorkspace) bool {
	if p == nil || sws == nil {
		return false
	}
	if p.Spec.Repository == nil || strings.TrimSpace(p.Spec.Repository.RepositoryRef) == "" {
		return strings.TrimSpace(sws.Spec.RepositoryRef) == "" &&
			sws.Name == appsv1alpha1.UnattachedSourceWorkspaceName(p.Name)
	}
	repoRef := strings.TrimSpace(p.Spec.Repository.RepositoryRef)
	branch := ResolveRepositoryBranch(p, repo)
	if sws.Name == appsv1alpha1.SourceWorkspaceName(repoRef, branch) {
		return strings.TrimSpace(sws.Spec.RepositoryRef) == "" || strings.TrimSpace(sws.Spec.RepositoryRef) == repoRef
	}
	return strings.TrimSpace(sws.Spec.RepositoryRef) == repoRef &&
		strings.TrimSpace(sws.Spec.Branch) == branch
}

// ResolveProjectScope builds a workspace.Scope for p, populating
// SourceWorkspaceName and SourceWorkspaceUID when p references a matching
// SourceWorkspace CR so FileStore and GitFileStore share one working tree.
func ResolveProjectScope(ctx context.Context, r client.Reader, cluster string, p *appsv1alpha1.Project) appsworkspace.Scope {
	scope := appsworkspace.Scope{
		Cluster:     cluster,
		ProjectName: p.Name,
		ProjectUID:  string(p.UID),
	}
	if r == nil || p == nil {
		return scope
	}
	swsName := strings.TrimSpace(p.Spec.SourceWorkspaceRef)
	if swsName == "" {
		return scope
	}
	sws := &appsv1alpha1.SourceWorkspace{}
	if err := r.Get(ctx, client.ObjectKey{Name: swsName}, sws); err != nil || sws.UID == "" {
		return scope
	}
	var repo *unstructured.Unstructured
	if p.Spec.Repository != nil && strings.TrimSpace(p.Spec.Repository.RepositoryRef) != "" {
		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(RepositoryGVK)
		if err := r.Get(ctx, client.ObjectKey{Name: strings.TrimSpace(p.Spec.Repository.RepositoryRef)}, got); err == nil {
			repo = got
		}
	}
	if !SourceWorkspaceMatchesProject(p, repo, sws) {
		return scope
	}
	scope.SourceWorkspaceName = sws.Name
	scope.SourceWorkspaceUID = string(sws.UID)
	return scope
}
