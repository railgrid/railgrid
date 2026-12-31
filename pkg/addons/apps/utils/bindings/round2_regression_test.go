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

package bindings

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// P0 #5: A repo-less Project (sws-local-b) binding an overlapping path must NOT
// deadlock a healthy attached Project (targetSWS), and two attached siblings
// break ties deterministically.
func TestFindPathOverlapAttachedVsUnattachedAndBothAttached(t *testing.T) {
	targetSWS := appsv1alpha1.SourceWorkspaceName("mono", "main")
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	projA := appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "proj-a", CreationTimestamp: metav1.NewTime(now)},
		Spec: appsv1alpha1.ProjectSpec{
			SourceWorkspaceRef: targetSWS,
			Repository:         &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", Branch: "main", Path: "apps/web"},
		},
	}
	projB := appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "proj-b", CreationTimestamp: metav1.NewTime(now.Add(time.Minute))},
		Spec: appsv1alpha1.ProjectSpec{
			SourceWorkspaceRef: appsv1alpha1.UnattachedSourceWorkspaceName("proj-b"),
			Repository:         &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", Branch: "main", Path: "apps/web"},
		},
	}
	// Attached projA must NOT be blocked by repo-less newcomer projB.
	if sib, _, err := FindPathOverlap([]appsv1alpha1.Project{projA, projB}, &projA, nil); err != nil || sib != "" {
		t.Fatalf("healthy attached projA blocked by unattached projB: sib=%q err=%v", sib, err)
	}
	// Unattached projB MUST be blocked by attached projA.
	if sib, _, err := FindPathOverlap([]appsv1alpha1.Project{projA, projB}, &projB, nil); err != nil || sib != "proj-a" {
		t.Fatalf("expected unattached projB blocked by proj-a, got sib=%q err=%v", sib, err)
	}
	// Even if both are already attached, earlier projA wins deterministically.
	projB.Spec.SourceWorkspaceRef = targetSWS
	if sib, _, err := FindPathOverlap([]appsv1alpha1.Project{projA, projB}, &projA, nil); err != nil || sib != "" {
		t.Fatalf("earlier attached projA should win tie-break, got sib=%q err=%v", sib, err)
	}
	if sib, _, err := FindPathOverlap([]appsv1alpha1.Project{projA, projB}, &projB, nil); err != nil || sib != "proj-a" {
		t.Fatalf("later attached projB should lose tie-break, got sib=%q err=%v", sib, err)
	}
}

// P1 #1: ResolveProjectScope rejects a mutated spec.sourceWorkspaceRef pointing
// at another repository's or another project's SourceWorkspace.
func TestResolveProjectScopeRejectsHijackedSourceWorkspaceRef(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := appsv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	swsA := appsv1alpha1.SourceWorkspaceName("repo-a", "main")
	swsB := appsv1alpha1.SourceWorkspaceName("repo-b", "main")
	repoA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "code.railgrid.ai/v1alpha1", "kind": "Repository",
		"metadata": map[string]any{"name": "repo-a", "uid": "uid-ra"},
		"status":   map[string]any{"defaultBranch": "main"},
	}}
	swA := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swsA, UID: "sws-uid-a"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "repo-a", Branch: "main"},
	}
	swB := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: swsB, UID: "sws-uid-b"},
		Spec:       appsv1alpha1.SourceWorkspaceSpec{RepositoryRef: "repo-b", Branch: "main"},
	}
	hijack := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "proj-a", UID: "p-uid-a"},
		Spec: appsv1alpha1.ProjectSpec{
			SourceWorkspaceRef: swsB,
			Repository:         &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "repo-a", Branch: "main"},
		},
	}
	legit := hijack.DeepCopy()
	legit.Spec.SourceWorkspaceRef = swsA
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(repoA, swA, swB, hijack).Build()

	if sc := ResolveProjectScope(t.Context(), cl, "c1", hijack); sc.SourceWorkspaceName != "" {
		t.Fatalf("expected hijacked sourceWorkspaceRef ignored, got %+v", sc)
	}
	if sc := ResolveProjectScope(t.Context(), cl, "c1", legit); sc.SourceWorkspaceName != swsA || sc.SourceWorkspaceUID != "sws-uid-a" {
		t.Fatalf("expected legitimate sourceWorkspaceRef resolved, got %+v", sc)
	}
}
