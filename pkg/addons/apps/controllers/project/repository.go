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

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// ensureRepository ensures the code Repository named by p exists (unless
// adopted) and validates connection compatibility. Multiple Projects may share
// the same Repository CR (N:1): 1:1 ProjectLabel / project-uid exclusive claim
// enforcement is removed, and non-overlapping (repositoryRef, branch, path) is
// enforced instead by ensureSourceWorkspace.
//
// Legacy Repositories carrying a previous 1:1 ProjectLabel or project-uid
// annotation remain valid and are transparently allowed to share N:1 as long
// as paths do not overlap.
//
// A Repository this project created whose name turned out to be taken on the
// git host (RepositoryIdentityConflict, create-only) is replaced by one under
// a new name, at most MaxRepositoryNameAttempts times.
func ensureRepository(ctx context.Context, c client.Client, p *appsv1alpha1.Project) (claimResult, error) {
	if err := releaseSupersededRepository(ctx, c, p); err != nil {
		return claimResult{}, err
	}
	b := p.Spec.Repository
	if b == nil || strings.TrimSpace(b.RepositoryRef) == "" {
		return claimResult{}, nil
	}
	got := &unstructured.Unstructured{}
	got.SetGroupVersionKind(bindings.RepositoryGVK)
	err := c.Get(ctx, types.NamespacedName{Name: b.RepositoryRef}, got)
	if apierrors.IsNotFound(err) {
		if b.Adopted {
			return unclaimed("RepositoryNotFound", fmt.Sprintf("Repository %q to import is not in this workspace", b.RepositoryRef)), nil
		}
		if strings.TrimSpace(b.ConnectionRef) == "" {
			return claimResult{}, nil
		}
		return claimResult{}, createRepository(ctx, c, p)
	}
	if err != nil {
		return claimResult{}, err
	}
	if connection, _, _ := unstructured.NestedString(got.Object, "spec", "connectionRef"); b.ConnectionRef != "" && connection != b.ConnectionRef {
		return unclaimed("ConnectionMismatch", fmt.Sprintf("Repository %q uses another connection", b.RepositoryRef)), nil
	}
	if nameTaken(p, got) {
		return claimResult{}, replaceRepository(ctx, c, p)
	}
	if !b.Adopted {
		return claimResult{}, nil
	}
	return claimResult{condition: &metav1.Condition{
		Type: appsv1alpha1.ProjectConditionRepositoryClaimed, Status: metav1.ConditionTrue, Reason: "Attached",
		Message: fmt.Sprintf("Attached to repository %s", b.RepositoryRef),
	}}, nil
}

// ensureSourceWorkspace validates non-overlapping (repositoryRef, branch, path)
// across all Projects in the workspace, validates includePaths globs, creates
// or resolves the matching SourceWorkspace CR (unattached when repo-less), and
// persists p.Spec.SourceWorkspaceRef.
func ensureSourceWorkspace(ctx context.Context, c client.Client, p *appsv1alpha1.Project, repo *unstructured.Unstructured) (sourceWorkspaceResult, error) {
	if p.Spec.Repository != nil {
		if _, err := appsworkspace.NormalizeRepoPath(p.Spec.Repository.Path); err != nil {
			return sourceWorkspaceResult{condition: &metav1.Condition{
				Type: appsv1alpha1.ProjectConditionSourceWorkspaceReady, Status: metav1.ConditionFalse, Reason: "InvalidPath",
				Message: err.Error(),
			}}, nil
		}
		if err := appsworkspace.ValidateIncludePaths(p.Spec.Repository.IncludePaths); err != nil {
			return sourceWorkspaceResult{condition: &metav1.Condition{
				Type: appsv1alpha1.ProjectConditionSourceWorkspaceReady, Status: metav1.ConditionFalse, Reason: "InvalidIncludePath",
				Message: err.Error(),
			}}, nil
		}
		var projects appsv1alpha1.ProjectList
		if err := c.List(ctx, &projects); err != nil {
			return sourceWorkspaceResult{}, err
		}
		sib, sibPath, err := bindings.FindPathOverlap(projects.Items, p, repo)
		if err != nil {
			return sourceWorkspaceResult{condition: &metav1.Condition{
				Type: appsv1alpha1.ProjectConditionSourceWorkspaceReady, Status: metav1.ConditionFalse, Reason: "InvalidPath",
				Message: err.Error(),
			}}, nil
		}
		if sib != "" {
			myPath, _ := bindings.EffectiveProjectPath(p)
			branch := bindings.ResolveRepositoryBranch(p, repo)
			msg := fmt.Sprintf("Path %q on %s@%s overlaps project %q (owns %q)", myPath, p.Spec.Repository.RepositoryRef, branch, sib, sibPath)
			return sourceWorkspaceResult{condition: &metav1.Condition{
				Type: appsv1alpha1.ProjectConditionSourceWorkspaceReady, Status: metav1.ConditionFalse, Reason: "PathOverlap",
				Message: msg,
			}}, nil
		}
	}

	swsName := bindings.EffectiveSourceWorkspaceName(p, repo)
	if swsName == "" {
		return sourceWorkspaceResult{}, nil
	}

	wantSpec := appsv1alpha1.SourceWorkspaceSpec{}
	if p.Spec.Repository != nil && strings.TrimSpace(p.Spec.Repository.RepositoryRef) != "" {
		wantSpec.RepositoryRef = strings.TrimSpace(p.Spec.Repository.RepositoryRef)
		wantSpec.ConnectionRef = strings.TrimSpace(p.Spec.Repository.ConnectionRef)
		if wantSpec.ConnectionRef == "" && repo != nil {
			wantSpec.ConnectionRef, _, _ = unstructured.NestedString(repo.Object, "spec", "connectionRef")
		}
		wantSpec.Branch = bindings.ResolveRepositoryBranch(p, repo)
		wantSpec.PublishMode = strings.TrimSpace(p.Spec.Repository.PublishMode)
		if wantSpec.PublishMode == "" {
			wantSpec.PublishMode = appsv1alpha1.SourcePublishModeDirect
		}
		wantSpec.BaseBranch = strings.TrimSpace(p.Spec.Repository.BaseBranch)
	} else {
		wantSpec.PublishMode = appsv1alpha1.SourcePublishModeDirect
	}

	sws := &appsv1alpha1.SourceWorkspace{}
	err := c.Get(ctx, types.NamespacedName{Name: swsName}, sws)
	if apierrors.IsNotFound(err) {
		sws = &appsv1alpha1.SourceWorkspace{
			ObjectMeta: metav1.ObjectMeta{
				Name: swsName,
			},
			Spec: wantSpec,
		}
		if err := c.Create(ctx, sws); err != nil && !apierrors.IsAlreadyExists(err) {
			return sourceWorkspaceResult{}, err
		}
	} else if err != nil {
		if kindUnavailable(err) {
			return sourceWorkspaceResult{}, nil
		}
		return sourceWorkspaceResult{}, err
	} else if p.Spec.Repository != nil {
		// Propagate explicit publishMode / baseBranch changes to the existing SourceWorkspace.
		updated := false
		next := sws.DeepCopy()
		if pm := strings.TrimSpace(p.Spec.Repository.PublishMode); pm != "" && next.Spec.PublishMode != pm {
			next.Spec.PublishMode = pm
			updated = true
		}
		if bb := strings.TrimSpace(p.Spec.Repository.BaseBranch); bb != "" && next.Spec.BaseBranch != bb {
			next.Spec.BaseBranch = bb
			updated = true
		}
		if updated {
			if err := c.Update(ctx, next); err != nil {
				return sourceWorkspaceResult{}, err
			}
			sws = next
		}
	}

	// Transparently populate/update p.Spec.SourceWorkspaceRef, cleaning up an
	// unreferenced old sws-local-* CR when binding a repo-less Project to a repo.
	previousSWS := strings.TrimSpace(p.Spec.SourceWorkspaceRef)
	if previousSWS != swsName {
		patch := client.MergeFromWithOptions(p.DeepCopy(), client.MergeFromWithOptimisticLock{})
		p.Spec.SourceWorkspaceRef = swsName
		if err := c.Patch(ctx, p, patch); err != nil {
			return sourceWorkspaceResult{}, err
		}
		if strings.HasPrefix(previousSWS, "sws-local-") {
			var projects appsv1alpha1.ProjectList
			if listErr := c.List(ctx, &projects); listErr == nil && !bindings.HasOtherSourceWorkspaceUsers(projects.Items, previousSWS, p.Name) {
				old := &appsv1alpha1.SourceWorkspace{}
				old.SetName(previousSWS)
				_ = c.Delete(ctx, old)
			}
		}
	}

	// Mirror SourceWorkspace readiness/conflict state into Project condition.
	if apimeta.IsStatusConditionTrue(sws.Status.Conditions, appsv1alpha1.SourceWorkspaceConditionSyncConflict) {
		return sourceWorkspaceResult{condition: &metav1.Condition{
			Type: appsv1alpha1.ProjectConditionSourceWorkspaceReady, Status: metav1.ConditionFalse, Reason: "SyncConflict",
			Message: fmt.Sprintf("SourceWorkspace %s has sync conflicts: %s", swsName, strings.Join(sws.Status.ConflictPaths, ", ")),
		}}, nil
	}
	if sws.Status.Phase == appsv1alpha1.SourceWorkspacePhaseError {
		return sourceWorkspaceResult{condition: &metav1.Condition{
			Type: appsv1alpha1.ProjectConditionSourceWorkspaceReady, Status: metav1.ConditionFalse, Reason: "SourceWorkspaceError",
			Message: sws.Status.LastSyncError,
		}}, nil
	}
	return sourceWorkspaceResult{condition: &metav1.Condition{
		Type: appsv1alpha1.ProjectConditionSourceWorkspaceReady, Status: metav1.ConditionTrue, Reason: "Ready",
		Message: fmt.Sprintf("Attached to SourceWorkspace %s", swsName),
	}}, nil
}

type sourceWorkspaceResult struct {
	condition *metav1.Condition
}

func (r sourceWorkspaceResult) apply(status *appsv1alpha1.ProjectStatus, generation int64) {
	if r.condition == nil {
		return
	}
	cond := *r.condition
	cond.ObservedGeneration = generation
	if len(cond.Message) > 1024 {
		cond.Message = cond.Message[:1024]
	}
	apimeta.SetStatusCondition(&status.Conditions, cond)
}

// claimResult is what ensureRepository found of the project's repository binding.
type claimResult struct {
	// condition is RepositoryClaimed; nil for a project that imports
	// nothing, whose condition is removed.
	condition *metav1.Condition
}

// unclaimed is a repository binding that cannot proceed, and why.
func unclaimed(reason, message string) claimResult {
	return claimResult{condition: &metav1.Condition{
		Type: appsv1alpha1.ProjectConditionRepositoryClaimed, Status: metav1.ConditionFalse, Reason: reason, Message: message,
	}}
}

// ok reports whether the Repository is usable by the project.
func (r claimResult) ok() bool {
	return r.condition == nil || r.condition.Status == metav1.ConditionTrue
}

// apply writes the condition into status.
func (r claimResult) apply(status *appsv1alpha1.ProjectStatus, generation int64) {
	if r.condition == nil {
		apimeta.RemoveStatusCondition(&status.Conditions, appsv1alpha1.ProjectConditionRepositoryClaimed)
		return
	}
	condition := *r.condition
	condition.ObservedGeneration = generation
	apimeta.SetStatusCondition(&status.Conditions, condition)
}

// createRepository creates the project's Repository without locking it to 1:1
// ProjectLabel / project-uid so additional Projects can share it (N:1).
func createRepository(ctx context.Context, c client.Client, p *appsv1alpha1.Project) error {
	b := p.Spec.Repository
	name := strings.TrimSpace(b.Name)
	if name == "" {
		name = b.RepositoryRef
	}
	repo := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": bindings.RepositoryGVK.GroupVersion().String(),
		"kind":       bindings.RepositoryGVK.Kind,
		"metadata": map[string]any{
			"name": b.RepositoryRef,
			"annotations": map[string]any{
				bindings.RepositoryCreateOnlyAnnotation: "true",
			},
		},
		"spec": map[string]any{
			"connectionRef": b.ConnectionRef,
			"name":          name,
			"visibility":    "private",
			"description":   "Created by Railgrid for " + p.Spec.DisplayName,
			"autoInit":      true,
		},
	}}
	if err := c.Create(ctx, repo); err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	return nil
}

// replaceRepository points the project at a new Repository name and records
// the old one for release, in one Project write under optimistic
// concurrency, so two passes never pick different names.
func replaceRepository(ctx context.Context, c client.Client, p *appsv1alpha1.Project) error {
	attempts := 0
	if raw := p.Annotations[bindings.RepositoryNameAttemptsAnnotation]; raw != "" {
		var err error
		if attempts, err = strconv.Atoi(raw); err != nil || attempts < 0 {
			return fmt.Errorf("invalid repository name attempt count %q", raw)
		}
	}
	if attempts >= bindings.MaxRepositoryNameAttempts {
		return fmt.Errorf("repository creation stopped after %d automatic renames; check the Git connection and choose a repository again", bindings.MaxRepositoryNameAttempts)
	}
	base := p.Name
	if len(base) > 50 {
		base = base[:50]
	}
	name := strings.TrimRight(base, "-") + "-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	candidate := &unstructured.Unstructured{}
	candidate.SetGroupVersionKind(bindings.RepositoryGVK)
	if err := c.Get(ctx, types.NamespacedName{Name: name}, candidate); err == nil {
		return fmt.Errorf("replacement repository %q already exists; retrying", name)
	} else if !apierrors.IsNotFound(err) {
		return err
	}
	patch := client.MergeFromWithOptions(p.DeepCopy(), client.MergeFromWithOptimisticLock{})
	previous := p.Spec.Repository.RepositoryRef
	p.Spec.Repository.RepositoryRef, p.Spec.Repository.Name = name, name
	if p.Annotations == nil {
		p.Annotations = map[string]string{}
	}
	p.Annotations[bindings.InitializeRepositoryAnnotation] = name
	p.Annotations[bindings.SupersededRepositoryAnnotation] = previous
	p.Annotations[bindings.RepositoryNameAttemptsAnnotation] = strconv.Itoa(attempts + 1)
	if err := c.Patch(ctx, p, patch); err != nil {
		return err
	}
	return releaseSupersededRepository(ctx, c, p)
}

// nameTaken reports whether repo is a create-only Repository that the code
// add-on could not create because its name is someone else's on the git host.
func nameTaken(p *appsv1alpha1.Project, repo *unstructured.Unstructured) bool {
	if p.Spec.Repository.Adopted || p.UID == "" || p.DeletionTimestamp != nil || repo.GetDeletionTimestamp() != nil ||
		repo.GetAnnotations()[bindings.RepositoryCreateOnlyAnnotation] != "true" {
		return false
	}
	// If another project UID created it explicitly, don't rename underneath them.
	if uid := repo.GetAnnotations()[bindings.RepositoryProjectUIDAnnotation]; uid != "" && uid != string(p.UID) {
		return false
	}
	id, _, _ := unstructured.NestedString(repo.Object, "status", "repoID")
	generation, found, _ := unstructured.NestedInt64(repo.Object, "status", "observedGeneration")
	if id != "" || !found || generation != repo.GetGeneration() {
		return false
	}
	conditions, _, _ := unstructured.NestedSlice(repo.Object, "status", "conditions")
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if ok && condition["type"] == "Ready" {
			return condition["status"] == "False" && condition["reason"] == "RepositoryIdentityConflict"
		}
	}
	return false
}

// releaseSupersededRepository clears any legacy 1:1 claim this Project held on
// a Repository it moved away from, keeping the Repository and its remote.
func releaseSupersededRepository(ctx context.Context, c client.Client, p *appsv1alpha1.Project) error {
	ref := p.Annotations[bindings.SupersededRepositoryAnnotation]
	if ref == "" {
		return nil
	}
	if p.Spec.Repository != nil && ref == p.Spec.Repository.RepositoryRef {
		return fmt.Errorf("cannot release the current repository %q", ref)
	}
	repo := &unstructured.Unstructured{}
	repo.SetGroupVersionKind(bindings.RepositoryGVK)
	err := c.Get(ctx, types.NamespacedName{Name: ref}, repo)
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if err == nil && claimedBy(p, repo) {
		release(repo)
		if err := c.Update(ctx, repo); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	patch := client.MergeFromWithOptions(p.DeepCopy(), client.MergeFromWithOptimisticLock{})
	delete(p.Annotations, bindings.SupersededRepositoryAnnotation)
	return c.Patch(ctx, p, patch)
}

// claimedBy reports whether repo carries a legacy 1:1 claim by this project
// incarnation.
func claimedBy(p *appsv1alpha1.Project, repo *unstructured.Unstructured) bool {
	if strings.TrimSpace(repo.GetLabels()[bindings.ProjectLabel]) != strings.TrimSpace(p.Name) {
		return false
	}
	uid := strings.TrimSpace(repo.GetAnnotations()[bindings.RepositoryProjectUIDAnnotation])
	return uid == "" || uid == string(p.UID)
}

// release removes any legacy 1:1 claim metadata from repo.
func release(repo *unstructured.Unstructured) {
	labels := repo.GetLabels()
	delete(labels, bindings.ProjectLabel)
	repo.SetLabels(labels)
	annotations := repo.GetAnnotations()
	delete(annotations, bindings.RepositoryProjectUIDAnnotation)
	delete(annotations, bindings.RepositoryAdoptedAnnotation)
	repo.SetAnnotations(annotations)
}
