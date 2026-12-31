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

// Package buildrun is a project's commits and the CI run of the current
// one, as the code add-on reports them: its RepositoryCommits, and the
// RepositoryBuildStatus request whose answer is the run. The Project
// reconciler keeps one such request per project and commit
// (controllers/project/build.go); the release verbs read commits and the
// mirrored run.
package buildrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
)

const (
	// DefaultWorkflow is the workflow of projects whose Template declares none.
	DefaultWorkflow = "build.yaml"

	// MaxLogLines bounds the failure log of each failed job.
	MaxLogLines = 200
	// maxFailureLog bounds a job's failure log as the Project mirrors it.
	maxFailureLog = 16 << 10
)

// RequestGVK is the code add-on's RepositoryBuildStatus.
var RequestGVK = codev1alpha1.SchemeGroupVersion.WithKind("RepositoryBuildStatus")

var commitGVK = schema.GroupVersionKind{Group: codev1alpha1.SchemeGroupVersion.Group, Version: codev1alpha1.SchemeGroupVersion.Version, Kind: "RepositoryCommitList"}

// ListCommits is the RepositoryCommits of repository, newest first.
func ListCommits(ctx context.Context, reader client.Reader, repository string) ([]unstructured.Unstructured, error) {
	repository = strings.TrimSpace(repository)
	if repository == "" {
		return nil, nil
	}
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(commitGVK)
	if err := reader.List(ctx, list, client.MatchingLabels{codev1alpha1.LabelRepository: repository}); err != nil {
		return nil, fmt.Errorf("list repository commits: %w", err)
	}
	commits := make([]unstructured.Unstructured, 0, len(list.Items))
	for i := range list.Items {
		if BelongsToRepository(&list.Items[i], repository) {
			commits = append(commits, list.Items[i])
		}
	}
	sort.SliceStable(commits, func(i, j int) bool { return newerCommit(&commits[i], &commits[j]) })
	return commits, nil
}

// BelongsToRepository checks both the label and spec.repositoryRef: a list
// may return what its selector did not ask for.
func BelongsToRepository(obj *unstructured.Unstructured, repository string) bool {
	if obj == nil || repository == "" || obj.GetLabels()[codev1alpha1.LabelRepository] != repository {
		return false
	}
	specRef, _, _ := unstructured.NestedString(obj.Object, "spec", "repositoryRef")
	return strings.TrimSpace(specRef) == repository
}

func newerCommit(candidate, selected *unstructured.Unstructured) bool {
	candidateTime, selectedTime := candidate.GetCreationTimestamp().Time, selected.GetCreationTimestamp().Time
	if !candidateTime.Equal(selectedTime) {
		return candidateTime.After(selectedTime)
	}
	return candidate.GetName() > selected.GetName()
}

// CommitPhase is a RepositoryCommit's phase.
func CommitPhase(commit *unstructured.Unstructured) string {
	phase, _, _ := unstructured.NestedString(commit.Object, "status", "phase")
	return strings.TrimSpace(phase)
}

// CommitSHA is the commit a RepositoryCommit landed as.
func CommitSHA(commit *unstructured.Unstructured) string {
	sha, _, _ := unstructured.NestedString(commit.Object, "status", "commitSHA")
	return strings.TrimSpace(sha)
}

// CommitBranch is the branch a RepositoryCommit landed on (status.branch or spec.branch).
func CommitBranch(commit *unstructured.Unstructured) string {
	if commit == nil {
		return ""
	}
	if branch, _, _ := unstructured.NestedString(commit.Object, "status", "branch"); strings.TrimSpace(branch) != "" {
		return strings.TrimSpace(branch)
	}
	branch, _, _ := unstructured.NestedString(commit.Object, "spec", "branch")
	return strings.TrimSpace(branch)
}

// CommitPaths returns the repo-relative paths recorded on a RepositoryCommit,
// if present (from status.paths or status.files).
func CommitPaths(commit *unstructured.Unstructured) []string {
	if commit == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		p := strings.TrimSpace(raw)
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	if paths, ok, _ := unstructured.NestedStringSlice(commit.Object, "status", "paths"); ok {
		for _, p := range paths {
			add(p)
		}
	}
	if files, ok, _ := unstructured.NestedSlice(commit.Object, "status", "files"); ok {
		for _, raw := range files {
			switch v := raw.(type) {
			case string:
				add(v)
			case map[string]any:
				if p, _ := v["path"].(string); p != "" {
					add(p)
				}
			}
		}
	}
	return out
}

// BelongsToBranch reports whether commit matches branch. An empty requested
// branch or a commit that records no branch matches.
func BelongsToBranch(commit *unstructured.Unstructured, branch string) bool {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return true
	}
	cb := CommitBranch(commit)
	return cb == "" || cb == branch
}

// CommitMatchesClosure reports whether commit touched any file in closure.
// If closure covers root "." with no overrides, or if commit records no path
// list metadata, it returns true conservatively.
func CommitMatchesClosure(commit *unstructured.Unstructured, closure workspace.ClosureSpec) bool {
	normPath, err := workspace.NormalizeRepoPath(closure.Path)
	if err == nil && normPath == "." {
		return true
	}
	paths := CommitPaths(commit)
	if len(paths) == 0 {
		// Commit CR did not record changed paths; cannot exclude safely.
		return true
	}
	for _, p := range paths {
		if workspace.MatchesClosure(p, closure) {
			return true
		}
	}
	return false
}

// ListCommitsForClosure lists RepositoryCommits for repository filtered to
// branch and closure, newest first.
func ListCommitsForClosure(ctx context.Context, reader client.Reader, repository, branch string, closure workspace.ClosureSpec) ([]unstructured.Unstructured, error) {
	all, err := ListCommits(ctx, reader, repository)
	if err != nil {
		return nil, err
	}
	out := make([]unstructured.Unstructured, 0, len(all))
	for i := range all {
		if !BelongsToBranch(&all[i], branch) {
			continue
		}
		if !CommitMatchesClosure(&all[i], closure) {
			continue
		}
		out = append(out, all[i])
	}
	return out, nil
}

// CurrentCommitSHA is the newest Succeeded RepositoryCommit's SHA: the
// source the user reviewed.
func CurrentCommitSHA(ctx context.Context, reader client.Reader, repository string) (string, error) {
	commits, err := ListCommits(ctx, reader, repository)
	if err != nil {
		return "", err
	}
	for i := range commits {
		if CommitPhase(&commits[i]) == "Succeeded" {
			return CommitSHA(&commits[i]), nil
		}
	}
	return "", nil
}

// CurrentCommitSHAForClosure returns the newest Succeeded RepositoryCommit SHA
// touching closure on branch.
func CurrentCommitSHAForClosure(ctx context.Context, reader client.Reader, repository, branch string, closure workspace.ClosureSpec) (string, error) {
	commits, err := ListCommitsForClosure(ctx, reader, repository, branch, closure)
	if err != nil {
		return "", err
	}
	for i := range commits {
		if CommitPhase(&commits[i]) == "Succeeded" {
			return CommitSHA(&commits[i]), nil
		}
	}
	return "", nil
}

// WorkflowCandidates is the workflow the project declares (or its subpath
// default build-<project>.yaml), else the workflow the project's Template
// declares, else the default workflow.
func WorkflowCandidates(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) ([]string, error) {
	if p != nil && p.Spec.Repository != nil {
		if wf := strings.TrimSpace(p.Spec.Repository.WorkflowFile); wf != "" {
			return []string{path.Base(wf)}, nil
		}
		if norm, err := workspace.NormalizeRepoPath(p.Spec.Repository.Path); err == nil && norm != "." && strings.TrimSpace(p.Name) != "" {
			return []string{"build-" + strings.TrimSpace(p.Name) + ".yaml"}, nil
		}
	}
	if p != nil && p.Spec.Template != nil && strings.TrimSpace(p.Spec.Template.Name) != "" {
		info, err := templateinfo.Read(ctx, reader, p.Spec.Template.Name)
		if err != nil {
			return nil, err
		}
		if info.BuildWorkflowPath != "" {
			return []string{path.Base(info.BuildWorkflowPath)}, nil
		}
	}
	return []string{DefaultWorkflow}, nil
}

// RequestName is the RepositoryBuildStatus of p's run of workflow at commit:
// one per project incarnation, commit and workflow, never inherited by a
// project created again under the same name.
func RequestName(p *appsv1alpha1.Project, commit, workflow string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{string(p.UID), commit, workflow}, "\x00")))
	base := strings.ToLower(p.Name)
	if len(base) > 40 {
		base = strings.TrimRight(base[:40], "-.")
	}
	return base + "-build-" + hex.EncodeToString(sum[:8])
}

// Request is the RepositoryBuildStatus asking for p's run of workflow at
// commit in repository: labelled for the project and owned by it, so it goes
// with the project.
func Request(p *appsv1alpha1.Project, repository, workflow, commit string) *unstructured.Unstructured {
	request := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"repositoryRef":    repository,
			"workflowFileName": workflow,
			"ref":              commit,
			"action":           string(codev1alpha1.RepositoryBuildStatusActionStatus),
			"maxLogLines":      int64(MaxLogLines),
		},
	}}
	request.SetGroupVersionKind(RequestGVK)
	request.SetName(RequestName(p, commit, workflow))
	request.SetLabels(map[string]string{
		codev1alpha1.LabelRepository: repository,
		appsv1alpha1.OwnerLabel:      appsv1alpha1.Owner,
		bindings.ProjectLabel:        p.Name,
	})
	if owner := bindings.OwnerRef(p); owner != nil {
		request.SetOwnerReferences([]metav1.OwnerReference{*owner})
	}
	return request
}

// Phase is a request's phase: Succeeded and Failed are answers.
func Phase(request *unstructured.Unstructured) codev1alpha1.RepositoryBuildStatusPhase {
	phase, _, _ := unstructured.NestedString(request.Object, "status", "phase")
	return codev1alpha1.RepositoryBuildStatusPhase(phase)
}

// Answered reports whether the code add-on answered request.
func Answered(request *unstructured.Unstructured) bool {
	switch Phase(request) {
	case codev1alpha1.RepositoryBuildStatusPhaseSucceeded, codev1alpha1.RepositoryBuildStatusPhaseFailed:
		return true
	}
	return false
}

// RunOf is the run a Succeeded request reports.
func RunOf(request *unstructured.Unstructured) *appsv1alpha1.ProjectBuildRun {
	run := &appsv1alpha1.ProjectBuildRun{}
	raw, found, _ := unstructured.NestedMap(request.Object, "status", "run")
	if !found {
		return run
	}
	run.Found, _, _ = unstructured.NestedBool(raw, "found")
	run.RunID, _, _ = unstructured.NestedInt64(raw, "runID")
	for field, into := range map[string]*string{"htmlURL": &run.URL, "headSHA": &run.HeadSHA, "status": &run.Status, "conclusion": &run.Conclusion} {
		value, _, _ := unstructured.NestedString(raw, field)
		*into = strings.TrimSpace(value)
	}
	jobs, _, _ := unstructured.NestedSlice(raw, "jobs")
	for _, j := range jobs {
		job, ok := j.(map[string]any)
		if !ok || len(run.Jobs) >= 64 {
			continue
		}
		out := appsv1alpha1.ProjectBuildRunJob{}
		out.Name, _, _ = unstructured.NestedString(job, "name")
		out.Status, _, _ = unstructured.NestedString(job, "status")
		out.Conclusion, _, _ = unstructured.NestedString(job, "conclusion")
		out.FailureLog, _, _ = unstructured.NestedString(job, "failureLog")
		if len(out.FailureLog) > maxFailureLog {
			out.FailureLog = out.FailureLog[len(out.FailureLog)-maxFailureLog:]
		}
		run.Jobs = append(run.Jobs, out)
	}
	return run
}
