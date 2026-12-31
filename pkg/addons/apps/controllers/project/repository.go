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
	"errors"
	"fmt"
	"slices"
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

const pendingSourceWorkspaceGCAnnotation = "apps.ai.railgrid.ai/pending-sourceworkspace-gc"

// ensureSourceWorkspace validates non-overlapping (repositoryRef, branch, path)
// across all Projects in the workspace, validates includePaths globs, creates
// or resolves the matching SourceWorkspace CR (unattached when repo-less), and
// persists p.Spec.SourceWorkspaceRef.
func (r *Reconciler) ensureSourceWorkspace(ctx context.Context, c client.Client, cluster string, p *appsv1alpha1.Project, repo *unstructured.Unstructured) (sourceWorkspaceResult, error) {
	if err := r.gcPendingSourceWorkspace(ctx, c, p); err != nil {
		return sourceWorkspaceResult{}, err
	}
	var projects appsv1alpha1.ProjectList
	haveProjects := false
	listProjects := func() error {
		if haveProjects {
			return nil
		}
		if err := c.List(ctx, &projects); err != nil {
			return err
		}
		haveProjects = true
		return nil
	}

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
		if err := listProjects(); err != nil {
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
		createErr := c.Create(ctx, sws)
		if apierrors.IsAlreadyExists(createErr) {
			if gerr := c.Get(ctx, types.NamespacedName{Name: swsName}, sws); gerr != nil {
				return sourceWorkspaceResult{}, gerr
			}
		} else if createErr != nil {
			return sourceWorkspaceResult{}, createErr
		}
	} else if err != nil {
		if kindUnavailable(err) {
			return sourceWorkspaceResult{}, nil
		}
		return sourceWorkspaceResult{}, err
	} else if p.Spec.Repository != nil {
		// Propagate explicit publishMode / baseBranch changes to the existing
		// SourceWorkspace only when no sibling Project explicitly requests a
		// conflicting setting (preventing hot-loop fighting).
		if err := listProjects(); err != nil {
			return sourceWorkspaceResult{}, err
		}
		wantPM := strings.TrimSpace(p.Spec.Repository.PublishMode)
		wantBB := strings.TrimSpace(p.Spec.Repository.BaseBranch)
		if conflictMsg := siblingPublishSettingConflict(sws, projects.Items, p, wantPM, wantBB); conflictMsg != "" {
			return sourceWorkspaceResult{condition: &metav1.Condition{
				Type: appsv1alpha1.ProjectConditionSourceWorkspaceReady, Status: metav1.ConditionFalse, Reason: "PublishModeConflict",
				Message: conflictMsg,
			}}, nil
		}
		updated := false
		next := sws.DeepCopy()
		if wantPM != "" && next.Spec.PublishMode != wantPM {
			next.Spec.PublishMode = wantPM
			updated = true
		}
		if wantBB != "" && next.Spec.BaseBranch != wantBB {
			next.Spec.BaseBranch = wantBB
			updated = true
		}
		if updated {
			if err := c.Update(ctx, next); err != nil {
				return sourceWorkspaceResult{}, err
			}
			sws = next
		}
	}

	swsReady := sws.Status.Phase == appsv1alpha1.SourceWorkspacePhaseReady ||
		sws.Status.Phase == appsv1alpha1.SourceWorkspacePhaseUnattached

	// Transparently populate/update p.Spec.SourceWorkspaceRef. Before switching
	// away from a legacy 1:1 Project dir or an old SourceWorkspace dir that
	// holds working-tree files, wait until the target SourceWorkspace is
	// initialized (Ready/Unattached), migrate non-.git files safely, advance
	// revision + tree-revision.json, and only then switch the ref and GC the
	// old unreferenced SourceWorkspace.
	previousSWS := strings.TrimSpace(p.Spec.SourceWorkspaceRef)
	if previousSWS != swsName {
		if r.Files != nil && cluster != "" {
			oldScope := appsworkspace.Scope{
				Cluster:     cluster,
				ProjectName: p.Name,
				ProjectUID:  string(p.UID),
			}
			if previousSWS != "" {
				var oldSW appsv1alpha1.SourceWorkspace
				if gerr := c.Get(ctx, types.NamespacedName{Name: previousSWS}, &oldSW); gerr == nil && oldSW.UID != "" {
					oldScope = appsworkspace.Scope{
						Cluster:             cluster,
						SourceWorkspaceName: oldSW.Name,
						SourceWorkspaceUID:  string(oldSW.UID),
					}
				}
			}
			hasFiles, herr := r.Files.HasWorkingFiles(ctx, oldScope)
			if herr != nil {
				return sourceWorkspaceResult{}, herr
			}
			var projRev int64
			if p.Status.Workspace != nil {
				projRev = p.Status.Workspace.SourceRevision
			}
			needsRevBump := projRev > sws.Status.SourceRevision
			if hasFiles || needsRevBump {
				if !swsReady || sws.UID == "" {
					return sourceWorkspaceResult{condition: &metav1.Condition{
						Type: appsv1alpha1.ProjectConditionSourceWorkspaceReady, Status: metav1.ConditionFalse, Reason: "SourceWorkspacePending",
						Message: fmt.Sprintf("Waiting for SourceWorkspace %s to initialize before migrating working-tree files", swsName),
					}}, nil
				}
				newScope := appsworkspace.Scope{
					Cluster:             cluster,
					SourceWorkspaceName: sws.Name,
					SourceWorkspaceUID:  string(sws.UID),
				}
				var migrated []string
				if hasFiles {
					var cerr error
					migrated, cerr = r.Files.CopyTree(ctx, oldScope, newScope)
					if cerr != nil {
						return sourceWorkspaceResult{}, cerr
					}
				}
				targetRev := max(int64(1), projRev, sws.Status.SourceRevision)
				if len(migrated) > 0 && sws.Status.SourceRevision > 0 && targetRev <= sws.Status.SourceRevision {
					targetRev = sws.Status.SourceRevision + 1
				}
				if targetRev > sws.Status.SourceRevision || len(migrated) > 0 {
					if err := r.bumpSourceWorkspaceRevision(ctx, c, sws, targetRev, migrated); err != nil {
						return sourceWorkspaceResult{}, err
					}
				}
				if curLocal, lerr := r.Files.LocalTreeRevision(ctx, newScope); lerr == nil && curLocal < uint64(targetRev) {
					if err := r.Files.SetLocalTreeRevision(ctx, newScope, uint64(targetRev)); err != nil {
						return sourceWorkspaceResult{}, err
					}
				}
			}
		}

		// Patch SourceWorkspaceRef (retrying only the patch on conflict so
		// CopyTree is never re-run over newer destination edits) and record
		// previousSWS for durable GC until deletion succeeds.
		for attempt := 0; attempt < convergeAttempts; attempt++ {
			base := p.DeepCopy()
			p.Spec.SourceWorkspaceRef = swsName
			if previousSWS != "" {
				if p.Annotations == nil {
					p.Annotations = map[string]string{}
				}
				p.Annotations[pendingSourceWorkspaceGCAnnotation] = previousSWS
			}
			patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
			perr := c.Patch(ctx, p, patch)
			if perr == nil {
				break
			}
			if !apierrors.IsConflict(perr) || attempt+1 >= convergeAttempts {
				return sourceWorkspaceResult{}, perr
			}
			if gerr := c.Get(ctx, client.ObjectKeyFromObject(p), p); gerr != nil {
				return sourceWorkspaceResult{}, gerr
			}
			if strings.TrimSpace(p.Spec.SourceWorkspaceRef) == swsName {
				break
			}
		}
		// Garbage-collect the unreferenced previous SourceWorkspace using
		// uncached APIReader and its own Repository reference.
		if previousSWS != "" {
			if err := r.gcPendingSourceWorkspace(ctx, c, p); err != nil {
				return sourceWorkspaceResult{}, err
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
	if !swsReady {
		return sourceWorkspaceResult{condition: &metav1.Condition{
			Type: appsv1alpha1.ProjectConditionSourceWorkspaceReady, Status: metav1.ConditionFalse, Reason: "SourceWorkspacePending",
			Message: fmt.Sprintf("Waiting for SourceWorkspace %s to become ready", swsName),
		}}, nil
	}
	return sourceWorkspaceResult{condition: &metav1.Condition{
		Type: appsv1alpha1.ProjectConditionSourceWorkspaceReady, Status: metav1.ConditionTrue, Reason: "Ready",
		Message: fmt.Sprintf("Attached to SourceWorkspace %s", swsName),
	}}, nil
}

func (r *Reconciler) gcPendingSourceWorkspace(ctx context.Context, c client.Client, p *appsv1alpha1.Project) error {
	pending := strings.TrimSpace(p.Annotations[pendingSourceWorkspaceGCAnnotation])
	if pending == "" {
		return nil
	}
	clearAnnotation := func() error {
		patch := client.MergeFromWithOptions(p.DeepCopy(), client.MergeFromWithOptimisticLock{})
		delete(p.Annotations, pendingSourceWorkspaceGCAnnotation)
		return c.Patch(ctx, p, patch)
	}
	if strings.TrimSpace(p.Spec.SourceWorkspaceRef) == pending {
		return clearAnnotation()
	}
	listReader := client.Reader(c)
	if r.APIReader != nil {
		listReader = r.APIReader
	}
	oldSW := &appsv1alpha1.SourceWorkspace{}
	if err := listReader.Get(ctx, types.NamespacedName{Name: pending}, oldSW); err != nil {
		if apierrors.IsNotFound(err) || kindUnavailable(err) {
			return clearAnnotation()
		}
		return err
	}
	var oldRepo *unstructured.Unstructured
	if repoRef := strings.TrimSpace(oldSW.Spec.RepositoryRef); repoRef != "" {
		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(bindings.RepositoryGVK)
		if err := listReader.Get(ctx, types.NamespacedName{Name: repoRef}, got); err == nil {
			oldRepo = got
		}
	}
	var allProjects appsv1alpha1.ProjectList
	if err := listReader.List(ctx, &allProjects); err != nil {
		return err
	}
	if !bindings.HasOtherSourceWorkspaceUsersWithRepo(allProjects.Items, oldRepo, pending, p.Name) {
		if err := c.Delete(ctx, oldSW); err != nil && !apierrors.IsNotFound(err) && !kindUnavailable(err) {
			return fmt.Errorf("delete unreferenced SourceWorkspace %q: %w", pending, err)
		}
	}
	return clearAnnotation()
}

func siblingPublishSettingConflict(sws *appsv1alpha1.SourceWorkspace, projects []appsv1alpha1.Project, candidate *appsv1alpha1.Project, wantPM, wantBB string) string {
	if sws == nil || candidate == nil {
		return ""
	}
	swsName := sws.Name
	establishedPM := strings.TrimSpace(sws.Spec.PublishMode)
	establishedBB := strings.TrimSpace(sws.Spec.BaseBranch)
	for i := range projects {
		other := &projects[i]
		if other.Name == candidate.Name || other.DeletionTimestamp != nil || other.Spec.Repository == nil {
			continue
		}
		if strings.TrimSpace(other.Spec.SourceWorkspaceRef) != swsName {
			continue
		}
		otherPM := strings.TrimSpace(other.Spec.Repository.PublishMode)
		if wantPM != "" && otherPM != "" && otherPM != wantPM {
			// If candidate already matches the established SourceWorkspace spec
			// and the sibling diverges, do not disrupt the established Project.
			if establishedPM != "" && wantPM == establishedPM && otherPM != establishedPM {
				continue
			}
			// If neither matches the established spec, break ties deterministically.
			if (establishedPM == "" || otherPM != establishedPM) && projectPrecedes(candidate, other) {
				continue
			}
			return fmt.Sprintf("publishMode %q conflicts with sibling project %q (%q) on SourceWorkspace %s", wantPM, other.Name, otherPM, swsName)
		}
		otherBB := strings.TrimSpace(other.Spec.Repository.BaseBranch)
		if wantBB != "" && otherBB != "" && otherBB != wantBB {
			if establishedBB != "" && wantBB == establishedBB && otherBB != establishedBB {
				continue
			}
			if (establishedBB == "" || otherBB != establishedBB) && projectPrecedes(candidate, other) {
				continue
			}
			return fmt.Sprintf("baseBranch %q conflicts with sibling project %q (%q) on SourceWorkspace %s", wantBB, other.Name, otherBB, swsName)
		}
	}
	return ""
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

func (r *Reconciler) bumpSourceWorkspaceRevision(ctx context.Context, c client.Client, sws *appsv1alpha1.SourceWorkspace, targetRev int64, changedPaths []string) error {
	if len(changedPaths) > 4096 {
		changedPaths = changedPaths[:4096]
	}
	for attempt := 0; attempt < 3; attempt++ {
		cur := &appsv1alpha1.SourceWorkspace{}
		if err := c.Get(ctx, types.NamespacedName{Name: sws.Name}, cur); err != nil {
			if apierrors.IsNotFound(err) {
				return errors.New("target SourceWorkspace vanished during file migration")
			}
			return err
		}
		if cur.Status.SourceRevision >= targetRev && len(changedPaths) == 0 {
			*sws = *cur
			return nil
		}
		nextRev := targetRev
		if len(changedPaths) > 0 && cur.Status.SourceRevision >= nextRev {
			nextRev = cur.Status.SourceRevision + 1
		} else if cur.Status.SourceRevision > nextRev {
			nextRev = cur.Status.SourceRevision
		}
		cur.Status.SourceRevision = nextRev
		if len(changedPaths) > 0 {
			cur.Status.LastChangedPaths = changedPaths
			merged := append([]string(nil), cur.Status.UncommittedPaths...)
			for _, p := range changedPaths {
				if !slices.Contains(merged, p) {
					merged = append(merged, p)
				}
			}
			slices.Sort(merged)
			if len(merged) > 4096 {
				merged = merged[:4096]
			}
			cur.Status.UncommittedPaths = merged
		}
		err := c.Status().Update(ctx, cur)
		if err == nil {
			*sws = *cur
			return nil
		}
		if !apierrors.IsConflict(err) {
			return err
		}
	}
	return fmt.Errorf("failed to advance SourceWorkspace %s revision during migration", sws.Name)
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
