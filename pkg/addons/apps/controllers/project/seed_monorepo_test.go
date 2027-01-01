// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package project

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	appsworkspace "github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

func testMonorepoTemplate() *unstructured.Unstructured {
	tmpl := &unstructured.Unstructured{}
	tmpl.SetAPIVersion(templateinfo.InstanceAPIVersion)
	tmpl.SetKind("Template")
	tmpl.SetName("simple-webapp")
	_ = unstructured.SetNestedField(tmpl.Object, "Simple Webapp", "spec", "displayName")
	_ = unstructured.SetNestedField(tmpl.Object, "https://github.com/railgrid/scaffold-webapp", "spec", "development", "scaffold", "repository")
	_ = unstructured.SetNestedField(tmpl.Object, "main", "spec", "development", "scaffold", "ref")
	_ = unstructured.SetNestedField(tmpl.Object, ".github/workflows/build.yaml", "spec", "development", "build", "workflowPath")
	return tmpl
}

func testMonorepoScaffoldFiles() []appsworkspace.File {
	return []appsworkspace.File{
		{Path: "Dockerfile", Content: "FROM node:22\nCOPY . .\n"},
		{Path: "index.html", Content: "<h1>hello</h1>\n"},
		{Path: ".github/workflows/build.yaml", Content: strings.Join([]string{
			"name: build",
			"on:",
			"  push:",
			"    branches: [main]",
			"jobs:",
			"  build:",
			"    steps:",
			"      - uses: docker/build-push-action@v6",
			"        with:",
			"          context: .",
			"          file: Dockerfile",
			"          tags: ghcr.io/${{ github.repository_owner }}/${{ github.event.repository.name }}/web:sha-${{ github.sha }}",
			"",
		}, "\n")},
	}
}

func TestSeedAdoptedSubpathWritesDisambiguatedWorkflow(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := appsv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	sw := &appsv1alpha1.SourceWorkspace{ObjectMeta: metav1.ObjectMeta{Name: "sws-mono-main", UID: types.UID("sw-uid")}}
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "mono-api", UID: types.UID("api-uid")},
		Spec: appsv1alpha1.ProjectSpec{
			Template:           &appsv1alpha1.ProjectTemplateSpec{Name: "simple-webapp"},
			SourceWorkspaceRef: sw.Name,
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "mono-cr",
				Name:          "mono",
				Branch:        "main",
				Path:          "apps/api",
				IncludePaths:  []string{"pnpm-workspace.yaml", "packages/ui/**"},
				Adopted:       true,
			},
		},
	}
	repo := &unstructured.Unstructured{}
	repo.SetGroupVersionKind(bindings.RepositoryGVK)
	repo.SetName("mono-cr")
	repo.SetUID("repo-uid")
	_ = unstructured.SetNestedField(repo.Object, "True", "status", "ready")

	cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(sw, p).WithObjects(sw, p, testMonorepoTemplate()).Build()
	files := appsworkspace.NewFileStore(t.TempDir())
	files.RequireContextLedger()
	ctx := appsworkspace.ContextWithLedger(context.Background(), projectledger.FromControllerClient(cl))
	scope := appsworkspace.Scope{Cluster: "c1", ProjectName: p.Name, ProjectUID: string(p.UID), SourceWorkspaceName: sw.Name, SourceWorkspaceUID: string(sw.UID)}

	// Seed existing root build.yaml and sibling apps/web content.
	if _, err := files.PutFile(ctx, scope, appsworkspace.PutOptions{Path: ".github/workflows/build.yaml", Data: []byte("name: root-existing\n"), CreateOnly: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := files.PutFile(ctx, scope, appsworkspace.PutOptions{Path: "apps/web/index.ts", Data: []byte("export const web = true;\n"), CreateOnly: true}); err != nil {
		t.Fatal(err)
	}
	if err := cl.Get(ctx, types.NamespacedName{Name: p.Name}, p); err != nil {
		t.Fatal(err)
	}

	r := &Reconciler{
		Files: files,
		Fetch: func(context.Context, string, string) ([]appsworkspace.File, error) {
			return testMonorepoScaffoldFiles(), nil
		},
	}
	res, err := r.seed(ctx, cl, "c1", scope, p, repo, claimResult{condition: &metav1.Condition{Type: appsv1alpha1.ProjectConditionRepositoryClaimed, Status: metav1.ConditionTrue}})
	if err != nil {
		t.Fatalf("seed adopted subpath: %v", err)
	}
	if res.condition == nil || res.condition.Status != metav1.ConditionTrue {
		t.Fatalf("expected SourceSeeded=True, got %+v", res.condition)
	}

	wf, err := files.ReadFile(ctx, scope, appsworkspace.ReadOptions{Path: ".github/workflows/build-mono-api.yaml"})
	if err != nil {
		t.Fatalf("expected disambiguated workflow build-mono-api.yaml: %v", err)
	}
	for _, want := range []string{"apps/api/**", "packages/ui/**", "apps/api/Dockerfile", "mono-api"} {
		if !strings.Contains(wf.Content, want) {
			t.Fatalf("expected workflow to contain %q, got:\n%s", want, wf.Content)
		}
	}
	// Existing root workflow and sibling file must be untouched.
	rootWF, err := files.ReadFile(ctx, scope, appsworkspace.ReadOptions{Path: ".github/workflows/build.yaml"})
	if err != nil || rootWF.Content != "name: root-existing\n" {
		t.Fatalf("root build.yaml modified: %q err=%v", rootWF.Content, err)
	}
	sibling, err := files.ReadFile(ctx, scope, appsworkspace.ReadOptions{Path: "apps/web/index.ts"})
	if err != nil || sibling.Content != "export const web = true;\n" {
		t.Fatalf("sibling file modified: %q err=%v", sibling.Content, err)
	}
}

func TestSeedNonAdoptedSubpathScaffoldsIntoSubpath(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := appsv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	sw := &appsv1alpha1.SourceWorkspace{ObjectMeta: metav1.ObjectMeta{Name: "sws-mono-main", UID: types.UID("sw-uid")}}
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "mono-new", UID: types.UID("new-uid")},
		Spec: appsv1alpha1.ProjectSpec{
			Template:           &appsv1alpha1.ProjectTemplateSpec{Name: "simple-webapp"},
			SourceWorkspaceRef: sw.Name,
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "mono",
				Branch:        "main",
				Path:          "apps/new-service",
				IncludePaths:  []string{"pnpm-workspace.yaml"},
				Adopted:       false,
			},
		},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(sw, p).WithObjects(sw, p, testMonorepoTemplate()).Build()
	files := appsworkspace.NewFileStore(t.TempDir())
	files.RequireContextLedger()
	ctx := appsworkspace.ContextWithLedger(context.Background(), projectledger.FromControllerClient(cl))
	scope := appsworkspace.Scope{Cluster: "c1", ProjectName: p.Name, ProjectUID: string(p.UID), SourceWorkspaceName: sw.Name, SourceWorkspaceUID: string(sw.UID)}

	r := &Reconciler{
		Files: files,
		Fetch: func(context.Context, string, string) ([]appsworkspace.File, error) {
			return testMonorepoScaffoldFiles(), nil
		},
	}
	if _, err := r.seed(ctx, cl, "c1", scope, p, nil, claimResult{}); err != nil {
		t.Fatalf("seed non-adopted subpath: %v", err)
	}
	if _, err := files.ReadFile(ctx, scope, appsworkspace.ReadOptions{Path: "apps/new-service/Dockerfile"}); err != nil {
		t.Fatalf("expected apps/new-service/Dockerfile: %v", err)
	}
	if _, err := files.ReadFile(ctx, scope, appsworkspace.ReadOptions{Path: "apps/new-service/index.html"}); err != nil {
		t.Fatalf("expected apps/new-service/index.html: %v", err)
	}
	wf, err := files.ReadFile(ctx, scope, appsworkspace.ReadOptions{Path: ".github/workflows/build-mono-new.yaml"})
	if err != nil {
		t.Fatalf("expected .github/workflows/build-mono-new.yaml: %v", err)
	}
	if !strings.Contains(wf.Content, "apps/new-service/Dockerfile") {
		t.Fatalf("expected subpath Dockerfile in workflow:\n%s", wf.Content)
	}
	if exists, _ := files.FileExists(ctx, scope, ".github/workflows/build.yaml"); exists {
		t.Fatalf("non-adopted subpath project must not write root .github/workflows/build.yaml")
	}
}

func TestSeedRootProjectPreservesDefaultBuildYAML(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := appsv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "root-app", UID: types.UID("root-uid")},
		Spec: appsv1alpha1.ProjectSpec{
			Template: &appsv1alpha1.ProjectTemplateSpec{Name: "simple-webapp"},
			Repository: &appsv1alpha1.ProjectRepositoryBinding{
				RepositoryRef: "root-repo",
				Adopted:       true,
			},
		},
	}
	repo := &unstructured.Unstructured{}
	repo.SetGroupVersionKind(bindings.RepositoryGVK)
	repo.SetName("root-repo")
	repo.SetUID("repo-uid")
	_ = unstructured.SetNestedField(repo.Object, "True", "status", "ready")

	cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(p).WithObjects(p, testMonorepoTemplate()).Build()
	files := appsworkspace.NewFileStore(t.TempDir())
	files.RequireContextLedger()
	ctx := appsworkspace.ContextWithLedger(context.Background(), projectledger.FromControllerClient(cl))
	scope := appsworkspace.Scope{Cluster: "c1", ProjectName: p.Name, ProjectUID: string(p.UID)}
	if _, err := files.PutFile(ctx, scope, appsworkspace.PutOptions{Path: "index.html", Data: []byte("<h1>root</h1>\n"), CreateOnly: true}); err != nil {
		t.Fatal(err)
	}
	if err := cl.Get(ctx, types.NamespacedName{Name: p.Name}, p); err != nil {
		t.Fatal(err)
	}

	r := &Reconciler{
		Files: files,
		Fetch: func(context.Context, string, string) ([]appsworkspace.File, error) {
			return testMonorepoScaffoldFiles(), nil
		},
	}
	if _, err := r.seed(ctx, cl, "c1", scope, p, repo, claimResult{condition: &metav1.Condition{Type: appsv1alpha1.ProjectConditionRepositoryClaimed, Status: metav1.ConditionTrue}}); err != nil {
		t.Fatalf("seed root project: %v", err)
	}
	if _, err := files.ReadFile(ctx, scope, appsworkspace.ReadOptions{Path: ".github/workflows/build.yaml"}); err != nil {
		t.Fatalf("expected root .github/workflows/build.yaml: %v", err)
	}
}
