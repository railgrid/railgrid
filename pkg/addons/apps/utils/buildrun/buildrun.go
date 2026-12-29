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
	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
)

const (
	// DefaultWorkflow and LegacyWorkflow are the workflows of projects
	// whose Template declares none: the canonical one first, the older one
	// only when asking for the first fails.
	DefaultWorkflow = "railgrid-app-studio-build.yml"
	LegacyWorkflow  = "build.yaml"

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

// WorkflowCandidates is the workflow the project's Template declares, or the
// two the projects of a Template that declares none used. When the project
// targets a monorepo subPath, per-subPath workflow names (for example
// "build-addons-billing.yaml") are tried before the shared root workflow name.
func WorkflowCandidates(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) ([]string, error) {
	subPath, err := bindings.RepositorySubPath(p)
	if err != nil {
		return nil, err
	}
	base := []string{DefaultWorkflow, LegacyWorkflow}
	if p != nil && p.Spec.Template != nil && strings.TrimSpace(p.Spec.Template.Name) != "" {
		info, err := templateinfo.Read(ctx, reader, p.Spec.Template.Name)
		if err != nil {
			return nil, err
		}
		if info.BuildWorkflowPath != "" {
			base = []string{path.Base(info.BuildWorkflowPath)}
		}
	}
	if subPath == "" {
		return base, nil
	}
	slug := bindings.SubPathSlug(subPath)
	if slug == "" {
		return base, nil
	}
	out := make([]string, 0, len(base)*2)
	seen := make(map[string]struct{}, len(base)*2)
	add := func(name string) {
		if _, dup := seen[name]; !dup {
			seen[name] = struct{}{}
			out = append(out, name)
		}
	}
	for _, wf := range base {
		ext := path.Ext(wf)
		stem := strings.TrimSuffix(wf, ext)
		if stem != "" {
			add(stem + "-" + slug + ext)
		}
	}
	for _, wf := range base {
		add(wf)
	}
	return out, nil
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
