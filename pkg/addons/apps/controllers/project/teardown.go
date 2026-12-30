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

// Deleting a project.
//
// A Project is deleted like any object, by whoever may: the console, kubectl,
// the assistant. What it owns outside itself is settled behind its
// finalizer, in dependency order, every step idempotent because a failure
// runs the chain again from the top:
//
//  1. release (or, when the deletion asked for it, delete) the code
//     Repository, first, because it is the one step that can still be
//     undone;
//  2. delete the infrastructure Instances it owns (label and owner);
//  3. delete its working copy and what the add-on's store keeps for it;
//  4. release the finalizer.
//
// The ServiceAccount of the project's identity, the Secrets the add-on wrote
// for it, and its development AddonRequest carry an owner reference to it, so
// kcp's garbage collector removes them; nothing here has to. A production
// AddonRequest intentionally carries no owner reference so the released add-on
// outlives the project (addon.go, utils/addonrequests). The export also claims
// extensions.railgrid.ai/addonrequests read-only (get, list, watch), so
// finalize never deletes AddonRequests.
//
// A workspace that stopped serving a claimed kind answers with a mapping
// error rather than NotFound, so nothing below mistakes it for "already
// gone": the error is returned and the finalizer stays.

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

// finalize runs the teardown of a deleted Project and releases its
// finalizer.
func (r *Reconciler) finalize(ctx context.Context, c client.Client, scope appsworkspace.Scope, p *appsv1alpha1.Project) error {
	if !controllerutil.ContainsFinalizer(p, appsv1alpha1.ProjectFinalizer) {
		return nil
	}
	if err := settleRepository(ctx, c, p); err != nil {
		return err
	}
	// Every Instance the project owns, found by its label and owner, not by
	// what the spec says now: a binding whose object can no longer be
	// described (its Template cleared, say) still had one.
	if err := pruneInstances(ctx, c, p, nil); err != nil {
		return err
	}
	if r.Files != nil {
		if err := r.Files.DeleteProject(ctx, scope); err != nil {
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

// settleRepository releases the project's code Repository, or deletes it.
//
// Release is the default: git is the durable copy of the user's work, and
// deleting a project must not destroy code. Released, the Repository can be
// imported into another project. It is deleted only when the deletion asked
// for it (ProjectDeleteRepositoryAnnotation) and the project created it
// rather than adopted it. Either way, only a Repository this project
// incarnation claims is touched.
func settleRepository(ctx context.Context, c client.Client, p *appsv1alpha1.Project) error {
	if err := releaseSupersededRepository(ctx, c, p); err != nil {
		return err
	}
	if p.Spec.Repository == nil || strings.TrimSpace(p.Spec.Repository.RepositoryRef) == "" {
		return nil
	}
	ref := strings.TrimSpace(p.Spec.Repository.RepositoryRef)
	repo := &unstructured.Unstructured{}
	repo.SetGroupVersionKind(bindings.RepositoryGVK)
	if err := c.Get(ctx, types.NamespacedName{Name: ref}, repo); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("reading Repository %q: %w", ref, err)
	}
	if !claimedBy(p, repo) {
		return nil
	}
	if deleteRepositoryRequested(p) && !strings.EqualFold(repo.GetAnnotations()[bindings.RepositoryAdoptedAnnotation], "true") {
		// Opt into remote deletion explicitly: Repository defaults to Retain.
		if policy, _, _ := unstructured.NestedString(repo.Object, "spec", "deletionPolicy"); policy != "Delete" {
			if err := unstructured.SetNestedField(repo.Object, "Delete", "spec", "deletionPolicy"); err != nil {
				return fmt.Errorf("setting deletionPolicy on Repository %q: %w", ref, err)
			}
			if err := c.Update(ctx, repo); err != nil {
				if apierrors.IsNotFound(err) {
					return nil
				}
				return fmt.Errorf("setting deletionPolicy on Repository %q: %w", ref, err)
			}
		}
		if err := c.Delete(ctx, repo); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting Repository %q: %w", ref, err)
		}
		klog.FromContext(ctx).Info("Deleted the project's Repository, as its deletion asked", "repository", ref)
		return nil
	}
	release(repo)
	if err := c.Update(ctx, repo); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("releasing Repository %q: %w", ref, err)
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
