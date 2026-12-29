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

// Seeding a project's working copy with what it was created with.
//
// create-project and set-template write the Project only; this lays down its
// source, once per Template and once per imported Repository, recorded in
// status.seed and reported by the SourceSeeded condition:
//
//   - a project that imports a Repository gets its default branch's tree,
//     once the project holds the claim and the Repository is Ready, into a
//     working copy never written (a later import is hydrate-workspace's, a
//     person's request); then, when its Template has one, the Template's
//     build workflow;
//   - any other project with a Template gets the Template's scaffold, when
//     its working copy holds nothing but repository boilerplate.
//
// Every step is idempotent and one working-copy transaction, so a pass that
// dies half way is repaired by the next. A failure is the condition and the
// controller's backoff; nothing is rolled back.

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/seed"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// The SourceSeeded reasons. SeedPendingReason is a seed still under way;
// create-project-stream follows the condition until it is something else.
const (
	SeedPendingReason   = "Seeding"
	seedDoneReason      = "Seeded"
	seedNothingReason   = "NothingToSeed"
	seedFailedReason    = "SeedFailed"
	seedNoClaimReason   = "RepositoryNotClaimed"
	seedNoTemplateFound = "TemplateNotFound"
)

// seedResult is what one seeding pass found and did.
type seedResult struct {
	// seed is status.seed after the pass; nil leaves it as it is.
	seed *appsv1alpha1.ProjectSeedStatus
	// condition is SourceSeeded; nil leaves it as it is.
	condition *metav1.Condition
}

func (s seedResult) apply(status *appsv1alpha1.ProjectStatus, generation int64) {
	if s.seed != nil {
		status.Seed = s.seed
	}
	if s.condition != nil {
		condition := *s.condition
		condition.ObservedGeneration = generation
		apimeta.SetStatusCondition(&status.Conditions, condition)
	}
}

func seedCondition(status metav1.ConditionStatus, reason, message string) *metav1.Condition {
	return &metav1.Condition{Type: appsv1alpha1.ProjectConditionSourceSeeded, Status: status, Reason: reason, Message: message}
}

// seed lays down what p was created with, as far as it can now. An error is
// a call that failed (the condition says which), and is retried.
func (r *Reconciler) seed(ctx context.Context, c client.Client, cluster string, scope appsworkspace.Scope, p *appsv1alpha1.Project, repo *unstructured.Unstructured, claimed claimResult) (seedResult, error) {
	if r.Files == nil {
		return seedResult{}, nil
	}
	subPath, err := bindings.RepositorySubPath(p)
	if err != nil {
		return seedResult{condition: seedCondition(metav1.ConditionFalse, seedFailedReason, "Invalid repository subPath: "+err.Error())}, nil
	}
	recorded := appsv1alpha1.ProjectSeedStatus{}
	if p.Status.Seed != nil {
		recorded = *p.Status.Seed
	}
	next := recorded
	template := ""
	if p.Spec.Template != nil {
		template = strings.TrimSpace(p.Spec.Template.Name)
	}
	adopted := p.Spec.Repository != nil && p.Spec.Repository.Adopted
	var messages []string

	if adopted {
		if repo == nil || !claimed.ok() || !claimedBy(p, repo) {
			message := "Waiting for the project's claim on the repository to import"
			if claimed.condition != nil && claimed.condition.Status == metav1.ConditionFalse {
				return seedResult{condition: seedCondition(metav1.ConditionFalse, seedNoClaimReason, claimed.condition.Message)}, nil
			}
			return seedResult{condition: seedCondition(metav1.ConditionFalse, SeedPendingReason, message)}, nil
		}
		if next.RepositoryUID != string(repo.GetUID()) {
			if in := next.Importing; in != nil && in.RepositoryUID == string(repo.GetUID()) && p.Status.Workspace != nil && p.Status.Workspace.SourceRevision > 0 {
				// The import landed and its record did not: it is recorded now.
				next.RepositoryUID, next.CommitSHA, next.Importing = in.RepositoryUID, in.CommitSHA, nil
				messages = append(messages, "Imported the repository")
			} else if p.Status.Workspace != nil && p.Status.Workspace.SourceRevision > 0 {
				// Someone wrote the working copy first: their work is not
				// overwritten. hydrate-workspace loads the tree on request.
				next.RepositoryUID = string(repo.GetUID())
				messages = append(messages, "The working copy already has content; load the repository from project settings")
			} else {
				if !repositoryReady(repo) {
					return seedResult{condition: seedCondition(metav1.ConditionFalse, SeedPendingReason, "Waiting for the repository to be ready")}, nil
				}
				imported, err := r.importRepository(ctx, c, cluster, scope, p, repo, subPath)
				if err != nil {
					return seedResult{condition: seedCondition(metav1.ConditionFalse, seedFailedReason, "Repository import incomplete: "+err.Error())}, err
				}
				next.RepositoryUID, next.CommitSHA, next.Importing = string(repo.GetUID()), imported.CommitSHA, nil
				messages = append(messages, fmt.Sprintf("Imported %d repository files", len(imported.Written)))
			}
		}
	}

	if template != "" && next.Template != template {
		t, err := seed.ReadTemplate(ctx, c, template)
		if apierrors.IsNotFound(err) {
			return seedResult{seed: &next, condition: seedCondition(metav1.ConditionFalse, seedNoTemplateFound, fmt.Sprintf("Template %q is not in the catalog", template))}, nil
		}
		if err != nil {
			return seedResult{seed: &next}, fmt.Errorf("reading template %q: %w", template, err)
		}
		if adopted {
			// An imported tree rarely has the Template's build workflow, and
			// without it nothing builds an image: that one file is added.
			// Monorepo subPath projects skip this because GitHub Actions
			// workflows live at the repository root outside subPath.
			if subPath == "" {
				workflow, err := seed.BuildWorkflow(ctx, r.Files, scope, t, r.Fetch)
				if err != nil {
					return seedResult{seed: &next, condition: seedCondition(metav1.ConditionFalse, seedFailedReason, "Build workflow not added: "+err.Error())}, err
				}
				if workflow != "" {
					messages = append(messages, "Added the template's build workflow "+workflow)
				}
			}
		} else {
			seeded, err := seed.Scaffold(ctx, r.Files, scope, t, r.Fetch)
			if err != nil {
				return seedResult{seed: &next, condition: seedCondition(metav1.ConditionFalse, seedFailedReason, "Scaffold unavailable: "+err.Error())}, err
			}
			if seeded > 0 {
				messages = append(messages, fmt.Sprintf("Scaffold attached (%d files)", seeded))
			}
		}
		next.Template = template
	}

	if next == recorded && apimeta.IsStatusConditionTrue(p.Status.Conditions, appsv1alpha1.ProjectConditionSourceSeeded) {
		return seedResult{}, nil
	}
	reason, message := seedDoneReason, strings.Join(messages, "; ")
	if message == "" {
		reason, message = seedNothingReason, "Nothing to seed: the working copy is as the project was created"
		if template != "" {
			message = "The working copy already has content"
		}
	}
	return seedResult{seed: &next, condition: seedCondition(metav1.ConditionTrue, reason, message)}, nil
}

// importRepository loads the Repository's default branch into a working copy
// never written, fenced on its revision. The import is recorded in
// status.seed.importing before the tree is written, so a pass that dies
// after the write knows what landed. ctx carries the working copy's ledger
// (Reconcile).
func (r *Reconciler) importRepository(ctx context.Context, c client.Client, cluster string, scope appsworkspace.Scope, p *appsv1alpha1.Project, repo *unstructured.Unstructured, subPath string) (seed.Imported, error) {
	expected, err := r.Files.SourceRevision(ctx, scope)
	if err != nil {
		return seed.Imported{}, fmt.Errorf("reading the working copy's revision: %w", err)
	}
	checkout := r.Checkout
	if checkout == nil {
		checkout = r.code().Checkout
	}
	out, err := checkout(ctx, codecommit.CheckoutRequest{Cluster: cluster, RepositoryRef: repo.GetName(), RepositoryUID: string(repo.GetUID())})
	if err != nil {
		return seed.Imported{}, fmt.Errorf("checking out repository %q: %w", repo.GetName(), err)
	}
	if subPath != "" {
		if reason, truncated := seed.CheckoutTruncated(out); truncated {
			return seed.Imported{}, fmt.Errorf("repository %q checkout was truncated (%s); cannot safely import monorepo subPath %q", repo.GetName(), reason, subPath)
		}
	}
	out, err = seed.ScopeCheckout(out, subPath)
	if err != nil {
		return seed.Imported{}, fmt.Errorf("scoping repository %q to subPath %q: %w", repo.GetName(), subPath, err)
	}
	intent := &appsv1alpha1.ProjectSeedImport{RepositoryUID: string(repo.GetUID()), CommitSHA: out.CommitSHA}
	if err := r.updateStatus(ctx, c, p, func(status *appsv1alpha1.ProjectStatus) {
		if status.Seed == nil {
			status.Seed = &appsv1alpha1.ProjectSeedStatus{}
		}
		status.Seed.Importing = intent
	}); err != nil {
		return seed.Imported{}, fmt.Errorf("recording the import: %w", err)
	}
	return seed.Import(ctx, r.Files, scope, expected, out)
}
