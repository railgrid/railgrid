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

package project

// The CI run of a project's current commit, for promotion.
//
// The code add-on reads a run from the git host when asked by a
// RepositoryBuildStatus, a request object it answers once. The project keeps
// one for its current commit and workflow, named after the project's UID,
// the commit and the workflow, labelled for it and owned by it, so it goes
// with the project; it is watched, its answer mirrored into status.build and
// then deleted, and any other one the project owns is deleted. The git host
// cannot be watched, so a run still in progress, and one it has not
// registered yet (for buildNotFoundBound after the commit was first asked
// about), are asked about again every buildPollInterval; a lookup that failed
// on every workflow is retried from the first one, backing off. The
// promotion verb reads status.build and writes nothing.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/buildrun"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
)

// repositoryBuildStatusGVK is the code add-on's RepositoryBuildStatus.
var repositoryBuildStatusGVK = buildrun.RequestGVK

const (
	// buildPollInterval paces asking the git host again about a run still
	// in progress.
	buildPollInterval = 30 * time.Second
	// buildRetryInterval backs off a lookup that failed, doubling up to
	// buildMaxRetryInterval.
	buildRetryInterval    = time.Minute
	buildMaxRetryInterval = 30 * time.Minute
	// buildNotFoundBound is how long after the first lookup a run the git
	// host does not know is asked about again; after it, the commit has no
	// run.
	buildNotFoundBound = 10 * time.Minute
	// BuildUnavailable is status.build.error of a lookup that failed.
	BuildUnavailable = "Build status temporarily unavailable."
)

// buildResult is status.build after one pass.
type buildResult struct {
	set    bool
	status *appsv1alpha1.ProjectBuildStatus
	// pollIn is when the git host is to be asked again; zero when nothing
	// waits on it.
	pollIn time.Duration
}

func (b buildResult) apply(status *appsv1alpha1.ProjectStatus) {
	if b.set {
		status.Build = b.status
	}
}

// reconcileBuild converges the request of the current commit's run, and
// what status.build says of it.
func (r *Reconciler) reconcileBuild(ctx context.Context, c client.Client, p *appsv1alpha1.Project) (buildResult, error) {
	return r.reconcileBuildInCluster(ctx, c, "", p)
}

func (r *Reconciler) reconcileBuildInCluster(ctx context.Context, c client.Client, cluster string, p *appsv1alpha1.Project) (buildResult, error) {
	repository := ""
	if p.Spec.Repository != nil {
		repository = strings.TrimSpace(p.Spec.Repository.RepositoryRef)
	}
	if repository == "" || p.Spec.Template == nil || strings.TrimSpace(p.Spec.Template.Name) == "" {
		return buildResult{set: true}, pruneBuildRequests(ctx, c, p, "")
	}
	branch := ""
	closure := appsworkspace.ClosureSpec{Path: "."}
	if p.Spec.Repository != nil {
		branch = strings.TrimSpace(p.Spec.Repository.Branch)
		normPath, normErr := appsworkspace.NormalizeRepoPath(p.Spec.Repository.Path)
		if normErr != nil || normPath == "" {
			normPath = "."
		}
		wf := strings.TrimSpace(p.Spec.Repository.WorkflowFile)
		if wf == "" && normPath != "." {
			wf = ".github/workflows/build-" + p.Name + ".yaml"
		}
		closure = appsworkspace.ClosureSpec{
			Path:         normPath,
			IncludePaths: p.Spec.Repository.IncludePaths,
			WorkflowFile: wf,
		}
	}
	commit, err := r.resolveCurrentCommitForClosure(ctx, c, cluster, p, repository, branch, closure)
	if err != nil {
		return buildResult{}, err
	}
	if commit == "" {
		return buildResult{set: true}, pruneBuildRequests(ctx, c, p, "")
	}
	candidates, err := buildrun.WorkflowCandidates(ctx, c, p)
	if err != nil {
		return buildResult{}, fmt.Errorf("reading the build workflow: %w", err)
	}

	now := metav1.NewTime(r.now())
	next := &appsv1alpha1.ProjectBuildStatus{CommitSHA: commit, Workflow: candidates[0], RequestedAt: &now}
	if current := p.Status.Build; current != nil && current.CommitSHA == commit && slices.Contains(candidates, current.Workflow) {
		next = current.DeepCopy()
		if next.Request == "" && (next.Run != nil || next.Error != "") {
			// Answered: asked again only about a run still going, or a
			// lookup that failed, once its interval passed.
			wait := r.buildWait(next)
			if wait >= 0 {
				return buildResult{set: true, status: next, pollIn: wait}, pruneBuildRequests(ctx, c, p, "")
			}
		}
	}

	name := buildrun.RequestName(p, commit, next.Workflow)
	request := &unstructured.Unstructured{}
	request.SetGroupVersionKind(repositoryBuildStatusGVK)
	err = c.Get(ctx, types.NamespacedName{Name: name}, request)
	switch {
	case apierrors.IsNotFound(err):
		if err := c.Create(ctx, buildrun.Request(p, repository, next.Workflow, commit)); err != nil && !apierrors.IsAlreadyExists(err) {
			return buildResult{}, fmt.Errorf("asking for the build of %s: %w", commit, err)
		}
		next.Request = name
		return buildResult{set: true, status: next}, pruneBuildRequests(ctx, c, p, name)
	case err != nil:
		return buildResult{}, err
	}
	if !ownedBy(request, p) {
		return buildResult{}, fmt.Errorf("RepositoryBuildStatus %q is not this project's", name)
	}
	if !buildrun.Answered(request) {
		// Its answer is an event.
		next.Request = name
		return buildResult{set: true, status: next}, pruneBuildRequests(ctx, c, p, name)
	}

	next.Request, next.ObservedAt = "", &now
	if next.RequestedAt == nil {
		next.RequestedAt = &now
	}
	result := buildResult{set: true, status: next}
	if buildrun.Phase(request) == codev1alpha1.RepositoryBuildStatusPhaseSucceeded {
		next.Run, next.Error, next.FailedLookups = buildrun.RunOf(request), "", 0
	} else if i := slices.Index(candidates, next.Workflow); i >= 0 && i+1 < len(candidates) {
		// The next workflow is asked about on the next pass.
		next.Workflow, next.ObservedAt, next.Run, next.Error = candidates[i+1], nil, nil, ""
		result.pollIn = time.Second
		return result, pruneBuildRequests(ctx, c, p, "")
	} else {
		// Every workflow failed: retried from the first, backing off.
		next.Workflow, next.Error = candidates[0], BuildUnavailable
		next.FailedLookups++
	}
	result.pollIn = max(r.buildWait(next), 0)
	// The answer is mirrored; the request is done.
	return result, pruneBuildRequests(ctx, c, p, "")
}

// resolveCurrentCommitForClosure resolves the newest remote-published commit
// touching closure via git history when SourceWorkspace git history is
// available, falling back to RepositoryCommit CRs when unavailable, unpushed,
// or outside the shallow clone window.
func (r *Reconciler) resolveCurrentCommitForClosure(ctx context.Context, c client.Client, cluster string, p *appsv1alpha1.Project, repository, branch string, closure appsworkspace.ClosureSpec) (string, error) {
	if r.History != nil && strings.TrimSpace(p.Spec.SourceWorkspaceRef) != "" {
		scope := bindings.ResolveProjectScope(ctx, c, cluster, p)
		if scope.SourceWorkspaceName != "" && scope.SourceWorkspaceUID != "" {
			var sw appsv1alpha1.SourceWorkspace
			if gerr := c.Get(ctx, types.NamespacedName{Name: scope.SourceWorkspaceName}, &sw); gerr == nil {
				// Query the remote-published tip (PublishedCommitSHA in PR mode,
				// UpstreamCommitSHA in direct mode) instead of local HEAD so we
				// never poll CI for an unpushed local-only commit.
				ref := strings.TrimSpace(sw.Status.UpstreamCommitSHA)
				if strings.TrimSpace(sw.Spec.PublishMode) == appsv1alpha1.SourcePublishModePullRequest {
					ref = strings.TrimSpace(sw.Status.PublishedCommitSHA)
				}
				if ref != "" {
					swScope := appsworkspace.SourceWorkspaceScope{
						Cluster: scope.Cluster,
						Name:    scope.SourceWorkspaceName,
						UID:     scope.SourceWorkspaceUID,
					}
					var closurePaths []string
					if closure.Path != "" && closure.Path != "." {
						closurePaths = append(closurePaths, closure.Path)
						closurePaths = append(closurePaths, closure.IncludePaths...)
						if wf := strings.TrimSpace(closure.WorkflowFile); wf != "" {
							closurePaths = append(closurePaths, wf)
						}
					}
					commits, lerr := r.History.Log(ctx, swScope, appsworkspace.LogOptions{
						ClosurePaths: closurePaths,
						Limit:        1,
						Ref:          ref,
					})
					if lerr == nil && len(commits) > 0 {
						return commits[0].SHA, nil
					}
				}
			}
		}
	}
	return buildrun.CurrentCommitSHAForClosure(ctx, c, repository, branch, closure)
}

// buildWait is how long until an answered lookup is asked again: positive
// while its interval runs, zero when it is settled, negative when it is due.
func (r *Reconciler) buildWait(b *appsv1alpha1.ProjectBuildStatus) time.Duration {
	var interval time.Duration
	switch {
	case b.Error != "":
		interval = buildRetryInterval
		for i := int32(1); i < b.FailedLookups && interval < buildMaxRetryInterval; i++ {
			interval *= 2
		}
		interval = min(interval, buildMaxRetryInterval)
	case inProgress(b.Run):
		interval = buildPollInterval
	case b.Run != nil && !b.Run.Found && b.RequestedAt != nil && r.now().Sub(b.RequestedAt.Time) < buildNotFoundBound:
		// Not registered yet: the host learns of a push a little after it.
		interval = buildPollInterval
	default:
		return 0
	}
	if b.ObservedAt == nil {
		return -1
	}
	wait := b.ObservedAt.Add(interval).Sub(r.now())
	if wait <= 0 {
		return -1
	}
	return wait
}

// inProgress is a run found and not yet completed.
func inProgress(run *appsv1alpha1.ProjectBuildRun) bool {
	return run != nil && run.Found && !strings.EqualFold(run.Status, "completed")
}

// pruneBuildRequests deletes the RepositoryBuildStatuses p owns, except
// keep.
func pruneBuildRequests(ctx context.Context, c client.Client, p *appsv1alpha1.Project, keep string) error {
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(repositoryBuildStatusGVK.GroupVersion().WithKind(repositoryBuildStatusGVK.Kind + "List"))
	if err := c.List(ctx, list, client.MatchingLabels{bindings.ProjectLabel: p.Name}); err != nil {
		return fmt.Errorf("listing the project's build requests: %w", err)
	}
	for i := range list.Items {
		request := &list.Items[i]
		if request.GetName() == keep || !ownedBy(request, p) || request.GetDeletionTimestamp() != nil {
			continue
		}
		if err := deleteObject(ctx, c, request); err != nil {
			return fmt.Errorf("deleting build request %q: %w", request.GetName(), err)
		}
	}
	return nil
}
