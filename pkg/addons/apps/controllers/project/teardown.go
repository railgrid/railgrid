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

// Deleting a project with reference-counted SourceWorkspace & Repository teardown.
//
//  1. settleRepository: never delete a shared Repository while any other
//     non-deleting Project references it. When this is the last referencing
//     Project, release any legacy claim (default) or delete the Repository
//     only if ProjectDeleteRepositoryAnnotation == "true" and not adopted.
//  2. settleSourceWorkspace: never delete a shared SourceWorkspace while any
//     other non-deleting Project references it. Delete only when the last
//     referencing Project is removed.
//  3. Delete owned infrastructure Instances, working copy, and store rows.
//  4. Remove Project finalizer.

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/store"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// finalize runs the teardown of a deleted Project and releases its finalizer.
func (r *Reconciler) finalize(ctx context.Context, c client.Client, scope appsworkspace.Scope, p *appsv1alpha1.Project) error {
	return r.finalizeWithReader(ctx, c, r.APIReader, scope, p)
}

func (r *Reconciler) finalizeWithReader(ctx context.Context, c client.Client, apiReader client.Reader, scope appsworkspace.Scope, p *appsv1alpha1.Project) error {
	if !controllerutil.ContainsFinalizer(p, appsv1alpha1.ProjectFinalizer) {
		return nil
	}
	listReader := client.Reader(c)
	if apiReader != nil {
		listReader = apiReader
	}
	if err := settleRepository(ctx, c, listReader, p); err != nil {
		return err
	}
	if err := settleSourceWorkspace(ctx, c, listReader, p); err != nil {
		return err
	}
	if err := pruneInstances(ctx, c, p, nil); err != nil {
		return err
	}
	if r.Files != nil {
		// Always pass a legacy per-project scope so teardown never removes a
		// shared SourceWorkspace directory owned by the SourceWorkspace finalizer.
		legacyScope := appsworkspace.Scope{Cluster: scope.Cluster, ProjectName: scope.ProjectName, ProjectUID: scope.ProjectUID}
		if err := r.Files.DeleteProject(ctx, legacyScope); err != nil {
			return fmt.Errorf("deleting the working copy: %w", err)
		}
	}
	if r.Store != nil {
		if err := r.Store.DeleteProject(ctx, store.Scope{Cluster: scope.Cluster, ProjectName: scope.ProjectName, ProjectUID: scope.ProjectUID}); err != nil {
			return fmt.Errorf("deleting the project's stored rows: %w", err)
		}
	}
	controllerutil.RemoveFinalizer(p, appsv1alpha1.ProjectFinalizer)
	return c.Update(ctx, p)
}

// settleSourceWorkspace deletes p's SourceWorkspace only when no other
// non-deleting Project references it (checked against the uncached APIReader
// when available to avoid informer-cache TOCTOU races). Also handles early
// deletion before p.Spec.SourceWorkspaceRef was patched.
func settleSourceWorkspace(ctx context.Context, c client.Client, listReader client.Reader, p *appsv1alpha1.Project) error {
	var repo *unstructured.Unstructured
	if p.Spec.Repository != nil && strings.TrimSpace(p.Spec.Repository.RepositoryRef) != "" {
		got := &unstructured.Unstructured{}
		got.SetGroupVersionKind(bindings.RepositoryGVK)
		if err := listReader.Get(ctx, types.NamespacedName{Name: strings.TrimSpace(p.Spec.Repository.RepositoryRef)}, got); err == nil {
			repo = got
		}
	}
	swsName := strings.TrimSpace(p.Spec.SourceWorkspaceRef)
	if swsName == "" {
		swsName = bindings.EffectiveSourceWorkspaceName(p, repo)
	}
	if swsName == "" {
		return nil
	}
	var projects appsv1alpha1.ProjectList
	if err := listReader.List(ctx, &projects); err != nil {
		return fmt.Errorf("listing Projects for SourceWorkspace %q teardown: %w", swsName, err)
	}
	if bindings.HasOtherSourceWorkspaceUsersWithRepo(projects.Items, repo, swsName, p.Name) {
		klog.FromContext(ctx).Info("Keeping shared SourceWorkspace; sibling Projects still reference it", "sourceWorkspace", swsName, "deletingProject", p.Name)
		return nil
	}
	sws := &appsv1alpha1.SourceWorkspace{}
	sws.SetName(swsName)
	if err := c.Delete(ctx, sws); err != nil && !apierrors.IsNotFound(err) && !kindUnavailable(err) {
		return fmt.Errorf("deleting unreferenced SourceWorkspace %q: %w", swsName, err)
	}
	return nil
}

// settleRepository releases any legacy claim on p's Repository, or deletes it
// only when p is the last referencing Project, deletion was explicitly
// requested via annotation, and the Repository was not adopted.
func settleRepository(ctx context.Context, c client.Client, listReader client.Reader, p *appsv1alpha1.Project) error {
	if err := releaseSupersededRepository(ctx, c, p); err != nil {
		if !kindUnavailable(err) {
			return err
		}
		return nil
	}
	if p.Spec.Repository == nil || strings.TrimSpace(p.Spec.Repository.RepositoryRef) == "" {
		return nil
	}
	ref := strings.TrimSpace(p.Spec.Repository.RepositoryRef)

	var projects appsv1alpha1.ProjectList
	if err := listReader.List(ctx, &projects); err != nil {
		return fmt.Errorf("listing Projects for Repository %q teardown: %w", ref, err)
	}
	shared := bindings.HasOtherRepositoryUsers(projects.Items, ref, p.Name)

	repo := &unstructured.Unstructured{}
	repo.SetGroupVersionKind(bindings.RepositoryGVK)
	if err := c.Get(ctx, types.NamespacedName{Name: ref}, repo); err != nil {
		if apierrors.IsNotFound(err) || kindUnavailable(err) {
			return nil
		}
		return fmt.Errorf("reading Repository %q: %w", ref, err)
	}

	if shared {
		// Release legacy 1:1 claim metadata if this project happened to hold
		// it, but never delete a Repository still used by sibling Projects.
		if claimedBy(p, repo) {
			release(repo)
			if err := c.Update(ctx, repo); err != nil && !apierrors.IsNotFound(err) && !kindUnavailable(err) {
				return fmt.Errorf("releasing shared Repository %q: %w", ref, err)
			}
		}
		klog.FromContext(ctx).Info("Keeping shared Repository; sibling Projects still reference it", "repository", ref, "deletingProject", p.Name)
		return nil
	}

	if deleteRepositoryRequested(p) && !strings.EqualFold(repo.GetAnnotations()[bindings.RepositoryAdoptedAnnotation], "true") {
		if uid := strings.TrimSpace(repo.GetAnnotations()[bindings.RepositoryProjectUIDAnnotation]); uid != "" && uid != string(p.UID) {
			return nil
		}
		if policy, _, _ := unstructured.NestedString(repo.Object, "spec", "deletionPolicy"); policy != "Delete" {
			if err := unstructured.SetNestedField(repo.Object, "Delete", "spec", "deletionPolicy"); err != nil {
				return fmt.Errorf("setting deletionPolicy on Repository %q: %w", ref, err)
			}
			if err := c.Update(ctx, repo); err != nil {
				if apierrors.IsNotFound(err) || kindUnavailable(err) {
					return nil
				}
				return fmt.Errorf("setting deletionPolicy on Repository %q: %w", ref, err)
			}
		}
		if err := c.Delete(ctx, repo); err != nil && !apierrors.IsNotFound(err) && !kindUnavailable(err) {
			return fmt.Errorf("deleting Repository %q: %w", ref, err)
		}
		klog.FromContext(ctx).Info("Deleted the project's Repository, as its deletion asked", "repository", ref)
		return nil
	}

	if claimedBy(p, repo) {
		release(repo)
		if err := c.Update(ctx, repo); err != nil && !apierrors.IsNotFound(err) && !kindUnavailable(err) {
			return fmt.Errorf("releasing Repository %q: %w", ref, err)
		}
	}
	return nil
}

// deleteRepositoryRequested reads the deletion's opt-in off the Project.
func deleteRepositoryRequested(p *appsv1alpha1.Project) bool {
	if p.Spec.Repository != nil && p.Spec.Repository.Adopted {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(p.Annotations[appsv1alpha1.ProjectDeleteRepositoryAnnotation]), "true")
}
