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
)

// ensureRepository creates the code Repository the project names, unless it
// is there or the project adopted it, claims an adopted one, and checks that
// one that is there is this project's.
//
// An adopted Repository is never created on the project's behalf: it existed
// before the project. The project's claim on it (its label and UID
// annotation) is put here, once the Repository is unclaimed; one another
// project holds is reported, not taken. None is ever deleted here, either: a
// Repository holds the user's code, and only the project's deletion may ask
// for that (teardown.go).
//
// A Repository this project created whose name turned out to be taken on the
// git host (the code add-on reports RepositoryIdentityConflict, and creates
// only) is replaced by one under a new name, at most
// MaxRepositoryNameAttempts times, and released.
//
// What it finds is the RepositoryClaimed condition; an error is a call that
// failed and is retried.
func ensureRepository(ctx context.Context, c client.Client, p *appsv1alpha1.Project) (claimResult, error) {
	if err := releaseSupersededRepository(ctx, c, p); err != nil {
		return claimResult{}, err
	}
	b := p.Spec.Repository
	if b == nil || strings.TrimSpace(b.RepositoryRef) == "" {
		return claimResult{}, nil
	}
	if _, err := bindings.ValidateSubPath(b.SubPath); err != nil {
		return unclaimed("InvalidSubPath", err.Error()), nil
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
	owner := strings.TrimSpace(got.GetLabels()[bindings.ProjectLabel])
	if b.Adopted && owner == "" && got.GetDeletionTimestamp() == nil {
		if err := claim(ctx, c, p, got); err != nil {
			return claimResult{}, fmt.Errorf("claiming Repository %q: %w", b.RepositoryRef, err)
		}
		owner = p.Name
	}
	if owner != p.Name {
		return unclaimed("ClaimedByAnotherProject", fmt.Sprintf("Repository %q already backs project %q", b.RepositoryRef, owner)), nil
	}
	if uid := got.GetAnnotations()[bindings.RepositoryProjectUIDAnnotation]; uid != "" && uid != string(p.UID) {
		return unclaimed("ClaimedByEarlierProject", fmt.Sprintf("Repository %q belongs to an earlier project of this name", b.RepositoryRef)), nil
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
		Type: appsv1alpha1.ProjectConditionRepositoryClaimed, Status: metav1.ConditionTrue, Reason: "Claimed",
		Message: fmt.Sprintf("Importing repository %s", b.RepositoryRef),
	}}, nil
}

// claim puts this project incarnation's claim on an adopted Repository.
func claim(ctx context.Context, c client.Client, p *appsv1alpha1.Project, repo *unstructured.Unstructured) error {
	labels := repo.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[bindings.ProjectLabel] = p.Name
	repo.SetLabels(labels)
	annotations := repo.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[bindings.RepositoryProjectUIDAnnotation] = string(p.UID)
	annotations[bindings.RepositoryAdoptedAnnotation] = "true"
	repo.SetAnnotations(annotations)
	// Under the version read: two projects claiming one Repository at once
	// cannot both win.
	return c.Update(ctx, repo)
}

// claimResult is what ensureRepository found of the project's claim.
type claimResult struct {
	// condition is RepositoryClaimed; nil for a project that imports
	// nothing, whose condition is removed.
	condition *metav1.Condition
}

// unclaimed is a claim the project does not hold, and why.
func unclaimed(reason, message string) claimResult {
	return claimResult{condition: &metav1.Condition{
		Type: appsv1alpha1.ProjectConditionRepositoryClaimed, Status: metav1.ConditionFalse, Reason: reason, Message: message,
	}}
}

// ok reports whether the Repository is the project's to commit to.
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

// createRepository creates the project's Repository, claimed for it.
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
			"name":   b.RepositoryRef,
			"labels": map[string]any{bindings.ProjectLabel: p.Name},
			"annotations": map[string]any{
				bindings.RepositoryProjectUIDAnnotation: string(p.UID),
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
// concurrency, so two passes never pick different names. The next pass
// creates the new one.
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

// nameTaken reports whether repo is this project incarnation's own,
// create-only Repository that the code add-on could not create because its
// name is someone else's on the git host. An adopted Repository, or one
// another incarnation created, is never renamed: the project's source must
// not move without someone asking.
func nameTaken(p *appsv1alpha1.Project, repo *unstructured.Unstructured) bool {
	if p.Spec.Repository.Adopted || p.UID == "" || p.DeletionTimestamp != nil || repo.GetDeletionTimestamp() != nil ||
		repo.GetAnnotations()[bindings.RepositoryProjectUIDAnnotation] != string(p.UID) ||
		repo.GetAnnotations()[bindings.RepositoryCreateOnlyAnnotation] != "true" {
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

// releaseSupersededRepository takes the project's claim off the Repository
// it moved away from, and keeps the Repository and its remote. The marker
// survives a failure between the two writes; teardown drains it too.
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

// claimedBy reports whether repo carries this project incarnation's claim.
func claimedBy(p *appsv1alpha1.Project, repo *unstructured.Unstructured) bool {
	if strings.TrimSpace(repo.GetLabels()[bindings.ProjectLabel]) != strings.TrimSpace(p.Name) {
		return false
	}
	uid := strings.TrimSpace(repo.GetAnnotations()[bindings.RepositoryProjectUIDAnnotation])
	return uid == "" || uid == string(p.UID)
}

// release takes a project's claim off repo, so another project can import it.
func release(repo *unstructured.Unstructured) {
	labels := repo.GetLabels()
	delete(labels, bindings.ProjectLabel)
	repo.SetLabels(labels)
	annotations := repo.GetAnnotations()
	delete(annotations, bindings.RepositoryProjectUIDAnnotation)
	delete(annotations, bindings.RepositoryAdoptedAnnotation)
	repo.SetAnnotations(annotations)
}
