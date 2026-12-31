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

package buildrun

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
)

func testCommit(name, repo, branch, sha string, paths []string, created time.Time) *unstructured.Unstructured {
	status := map[string]any{"phase": "Succeeded", "commitSHA": sha, "branch": branch}
	if len(paths) > 0 {
		files := make([]any, 0, len(paths))
		for _, p := range paths {
			files = append(files, map[string]any{"path": p})
		}
		status["files"] = files
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"repositoryRef": repo, "branch": branch},
		"status": status,
	}}
	obj.SetGroupVersionKind(codev1alpha1.SchemeGroupVersion.WithKind("RepositoryCommit"))
	obj.SetName(name)
	obj.SetLabels(map[string]string{codev1alpha1.LabelRepository: repo})
	obj.SetCreationTimestamp(metav1.NewTime(created))
	return obj
}

func TestListCommitsForClosureAndBranch(t *testing.T) {
	now := time.Now()
	c := fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithObjects(
		testCommit("c1-web", "mono", "main", "sha-web", []string{"apps/web/src/App.tsx"}, now.Add(-3*time.Hour)),
		testCommit("c2-api", "mono", "main", "sha-api", []string{"apps/api/main.go"}, now.Add(-2*time.Hour)),
		testCommit("c3-shared", "mono", "main", "sha-shared", []string{"packages/ui/Button.tsx"}, now.Add(-time.Hour)),
		testCommit("c4-dev-branch", "mono", "dev", "sha-dev", []string{"apps/web/index.html"}, now),
	).Build()

	closure := workspace.ClosureSpec{
		Path:         "apps/web",
		IncludePaths: []string{"packages/ui/**"},
		WorkflowFile: ".github/workflows/build-web.yaml",
	}
	sha, err := CurrentCommitSHAForClosure(t.Context(), c, "mono", "main", closure)
	if err != nil {
		t.Fatal(err)
	}
	if sha != "sha-shared" {
		t.Fatalf("got current sha %q, want sha-shared", sha)
	}
	commits, err := ListCommitsForClosure(t.Context(), c, "mono", "main", closure)
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 2 || CommitSHA(&commits[0]) != "sha-shared" || CommitSHA(&commits[1]) != "sha-web" {
		t.Fatalf("unexpected closure commits: %d", len(commits))
	}
}

func TestWorkflowCandidatesDisambiguation(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).Build()
	sub := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web"},
		Spec: appsv1alpha1.ProjectSpec{
			Repository: &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", Path: "apps/web"},
		},
	}
	got, err := WorkflowCandidates(t.Context(), c, sub)
	if err != nil || len(got) != 1 || got[0] != "build-web.yaml" {
		t.Fatalf("subpath default candidates = %v, err=%v", got, err)
	}

	explicit := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web"},
		Spec: appsv1alpha1.ProjectSpec{
			Repository: &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", Path: "apps/web", WorkflowFile: ".github/workflows/custom-ci.yaml"},
		},
	}
	got, err = WorkflowCandidates(t.Context(), c, explicit)
	if err != nil || len(got) != 1 || got[0] != "custom-ci.yaml" {
		t.Fatalf("explicit candidates = %v, err=%v", got, err)
	}
}
