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

package projects

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

func TestPublishedProjectViewSetupOK(t *testing.T) {
	digestA := "sha256:" + strings.Repeat("a", 64)
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "billing", UID: "uid-pub", Generation: 1},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Billing",
			Published: &appsv1alpha1.ProjectPublishedSpec{
				Template: "addon",
				Image:    "ghcr.io/acme/billing/addon@" + digestA,
			},
		},
	}
	f := newFixture(t, p)
	var view projectView
	result(t, f.call(http.MethodGet, "projects", "billing", "view", "", "", nil), &view)
	if view.Setup.State != setupOK {
		t.Errorf("published project view setup = %+v, want ok", view.Setup)
	}
	if view.Published == nil || view.Published.Template != "addon" || view.Published.Image != "ghcr.io/acme/billing/addon@"+digestA {
		t.Errorf("view.Published = %+v", view.Published)
	}
	if view.Template != "addon" {
		t.Errorf("view.Template = %q, want addon", view.Template)
	}
	if view.Repository != nil || view.DevelopmentAddon != nil {
		t.Errorf("published project should have no repo/dev-addon: repo=%+v devAddon=%+v", view.Repository, view.DevelopmentAddon)
	}
}

func TestHydrateScopesToSubPathAndRejectsTraversal(t *testing.T) {
	repo := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"connectionRef": "github", "name": "mono"},
	}}
	repo.SetGroupVersionKind(bindings.RepositoryGVK)
	repo.SetName("mono")
	repo.SetUID("repo-uid-mono")

	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "billing", UID: "uid-sub"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Billing",
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "mono",
				ConnectionRef: "github",
				SubPath:       "addons/billing",
			},
		},
	}
	f := newFixture(t, p, repo)
	f.checkout = codecommit.Checkout{
		Ref:       "main",
		CommitSHA: "abcdef",
		Files: []codecommit.CheckoutFile{
			{Path: "README.md", Content: "root"},
			{Path: "addons/billing/main.go", Content: "package main"},
			{Path: "addons/other/main.go", Content: "package other"},
		},
	}
	var got hydrateResponse
	result(t, f.call(http.MethodPost, "projects", "billing", "hydrate-workspace", "", input(hydrateRequest{}), nil), &got)
	if !slices.Equal(got.Written, []string{"main.go"}) {
		t.Fatalf("hydrate written = %v, want [main.go]", got.Written)
	}

	// Traversal subPath is rejected with 400 before checking out.
	p = f.project("billing")
	p.Spec.Repository.SubPath = "../escape"
	if err := f.client.Update(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	if verr := failure(t, f.call(http.MethodPost, "projects", "billing", "hydrate-workspace", "", input(hydrateRequest{}), nil)); verr.Status != http.StatusBadRequest {
		t.Errorf("traversal hydrate answered %+v, want 400", verr)
	}
}

// Both hydrate-workspace and restore-workspace fail closed with 502 Bad
// Gateway when a monorepo subPath checkout reports global truncation, leaving
// the existing working copy intact.
func TestHydrateAndRestoreSubPathFailClosedOnTruncation(t *testing.T) {
	sha := strings.Repeat("b", 40)
	repo := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"connectionRef": "github", "name": "mono"},
	}}
	repo.SetGroupVersionKind(bindings.RepositoryGVK)
	repo.SetName("mono")
	repo.SetUID("repo-uid-mono")

	commit := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"repositoryRef": "mono"},
		"status": map[string]any{"phase": "Succeeded", "commitSHA": sha},
	}}
	commit.SetGroupVersionKind(repositoryCommitGVK)
	commit.SetName("commit-b")
	commit.SetLabels(map[string]string{repositoryLabel: "mono"})

	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "billing", UID: "uid-trunc"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Billing",
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "mono",
				ConnectionRef: "github",
				SubPath:       "addons/billing",
			},
		},
	}
	f := newFixture(t, p, repo, commit)
	// Seed one existing file via clean hydrate so we can verify neither
	// truncated hydrate nor truncated restore overwrites or deletes it.
	f.checkout = codecommit.Checkout{
		Ref:       "main",
		CommitSHA: sha,
		Files:     []codecommit.CheckoutFile{{Path: "addons/billing/keep.go", Content: "package billing\n"}},
	}
	var seeded hydrateResponse
	result(t, f.call(http.MethodPost, "projects", "billing", "hydrate-workspace", "", input(hydrateRequest{}), nil), &seeded)

	for name, skipped := range map[string][]string{
		"tree truncated": {"(tree truncated by the host: repository has more entries than the tree API returns)"},
		"file-count cap": {"addons/other/file501.go (file-count cap)"},
		"total-size cap": {"addons/other/huge.txt (total-size cap)"},
	} {
		t.Run(name, func(t *testing.T) {
			f.checkout = codecommit.Checkout{
				Ref:       "main",
				CommitSHA: sha,
				Files:     []codecommit.CheckoutFile{{Path: "addons/billing/partial.go", Content: "package partial\n"}},
				Skipped:   skipped,
			}
			verr := failure(t, f.call(http.MethodPost, "projects", "billing", "hydrate-workspace", "", input(hydrateRequest{}), nil))
			if verr.Status != http.StatusBadGateway || !strings.Contains(verr.Message, "truncated") {
				t.Errorf("truncated hydrate (%s) = %+v, want 502 mentioning truncated", name, verr)
			}
			verr = failure(t, f.call(http.MethodPost, "projects", "billing", "restore-workspace", "", input(map[string]any{
				"commitSHA":              sha,
				"expectedSourceRevision": seeded.SourceRevision,
			}), nil))
			if verr.Status != http.StatusBadGateway || !strings.Contains(verr.Message, "truncated") {
				t.Errorf("truncated restore (%s) = %+v, want 502 mentioning truncated", name, verr)
			}
			var list workspace.FileList
			result(t, f.call(http.MethodGet, "projects", "billing", "files", "", "", nil), &list)
			if len(list.Files) != 1 || list.Files[0].Path != "keep.go" {
				t.Errorf("working copy mutated after truncated checkout (%s): %+v", name, list.Files)
			}
		})
	}
}
