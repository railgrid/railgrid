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
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/store"
	storememory "github.com/railgrid/railgrid/pkg/addons/apps/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/thumbnail"
)

func checkpointsOf(t *testing.T, f *fixture, name string) map[string]checkpoint {
	t.Helper()
	var view checkpointsView
	result(t, f.call(http.MethodGet, "projects", name, "checkpoint-list", "", "", nil), &view)
	out := map[string]checkpoint{}
	var keys []string
	for _, cp := range view.Items {
		out[cp.Key] = cp
		keys = append(keys, cp.Key)
	}
	if strings.Join(keys, ",") != "template,git,ci,production" {
		t.Fatalf("checkpoints %v, want template, git, ci, production in order", keys)
	}
	return out
}

// A project with nothing yet: a Template is the assistant's to pick, Git a
// person's, and nothing else can move.
func TestCheckpointsOfANewProject(t *testing.T) {
	f := newFixture(t, &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "blank", UID: "uid-blank"}, Spec: appsv1alpha1.ProjectSpec{DisplayName: "Blank"}})
	got := checkpointsOf(t, f, "blank")
	if cp := got[checkpointTemplate]; cp.State != checkpointPending || cp.Remediation == nil || cp.Remediation.Tool != toolSelectTemplate {
		t.Errorf("template %+v", cp)
	}
	if cp := got[checkpointGit]; cp.State != checkpointPending || cp.Remediation == nil || cp.Remediation.Kind != fixManual {
		t.Errorf("git %+v", cp)
	}
	if cp := got[checkpointCI]; cp.State != checkpointBlocked {
		t.Errorf("source %+v", cp)
	}
	if cp := got[checkpointProduction]; cp.State != checkpointBlocked || !strings.Contains(cp.Reason, "Select a template") {
		t.Errorf("production %+v", cp)
	}
}

// A project on a Template with a committed Repository is done up to
// production, which waits for a green build; its source is blocked again
// once the working copy loses the workflow the Template builds with.
func TestCheckpointsOfACommittedProject(t *testing.T) {
	f := newFixture(t, previewTemplate("web", nil), repository("shop", "github", nil), validatedConnection("github"))
	commit := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"repositoryRef": "shop"},
		"status": map[string]any{"phase": "Succeeded", "commitSHA": strings.Repeat("c", 40)},
	}}
	commit.SetGroupVersionKind(repositoryCommitGVK)
	commit.SetName("commit-1")
	commit.SetLabels(map[string]string{repositoryLabel: "shop"})
	if err := f.client.Create(context.Background(), commit); err != nil {
		t.Fatal(err)
	}
	createProject(t, f, map[string]any{"name": "shop", "displayName": "Shop", "templateName": "web", "existingRepositoryRef": "shop"})
	// What the Project reconciler does for an import: the claim, and the
	// Template's build workflow in the working copy.
	repo, err := getObject(context.Background(), f.client, bindings.RepositoryGVK, "shop")
	if err != nil {
		t.Fatal(err)
	}
	repo.SetLabels(map[string]string{bindings.ProjectLabel: "shop"})
	if err := f.client.Update(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
	result(t, f.call(http.MethodPost, "projects", "shop", "scaffold", "", "", nil), nil)

	got := checkpointsOf(t, f, "shop")
	for _, key := range []string{checkpointTemplate, checkpointGit, checkpointCI} {
		if got[key].State != checkpointDone {
			t.Errorf("%s %+v, want done", key, got[key])
		}
	}
	if cp := got[checkpointProduction]; cp.State != checkpointBlocked || cp.Remediation == nil || cp.Remediation.Tool != toolCheckProjectBuild {
		t.Errorf("production %+v", cp)
	}

	var read struct {
		Version string `json:"version"`
	}
	result(t, f.call(http.MethodGet, "projects", "shop", "files-content", "path=.github/workflows/build.yaml", "", nil), &read)
	result(t, f.call(http.MethodDelete, "projects", "shop", "files-content", "path=.github/workflows/build.yaml", "", http.Header{"If-Match": {read.Version}}), nil)
	if cp := checkpointsOf(t, f, "shop")[checkpointCI]; cp.State != checkpointBlocked || !strings.Contains(cp.Reason, ".github/workflows/build.yaml") || cp.Remediation == nil {
		t.Errorf("source without the workflow %+v", cp)
	}
}

// The view reports the project's stored thumbnail.
func TestViewReportsTheThumbnail(t *testing.T) {
	f := newFixture(t, &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-shop"}, Spec: appsv1alpha1.ProjectSpec{DisplayName: "Shop"}})
	thumbnails := storememory.New()
	if err := thumbnails.PutProjectThumbnail(context.Background(), store.Scope{Cluster: testCluster, ProjectName: "shop", ProjectUID: "uid-shop"}, store.ProjectThumbnail{
		PreviewRevision: 4, Variant: thumbnail.Variant, ContentType: store.ContentTypePNG, SHA256: "d1", Data: []byte{1}, CapturedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	f.table = New(Options{Files: f.files, Thumbnails: thumbnail.New(thumbnail.Options{Store: thumbnails})}).Table()
	var view projectView
	result(t, f.call(http.MethodGet, "projects", "shop", "view", "", "", nil), &view)
	if view.Thumbnail == nil || !view.Thumbnail.Available || view.Thumbnail.Revision != "d1" || view.Thumbnail.PreviewRevision != 4 {
		t.Errorf("thumbnail %+v", view.Thumbnail)
	}
}
