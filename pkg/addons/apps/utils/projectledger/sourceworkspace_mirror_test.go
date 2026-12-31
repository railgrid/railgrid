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

package projectledger_test

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

func TestSharedSourceWorkspaceFileStoreAndLedgerMirror(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := appsv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add scheme: %v", err)
	}
	sw := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{
			Name: "sws-mono-main",
			UID:  types.UID("sws-uid-1"),
		},
	}
	web := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "mono-web", UID: types.UID("web-uid")},
		Spec:       appsv1alpha1.ProjectSpec{SourceWorkspaceRef: sw.Name},
	}
	api := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "mono-api", UID: types.UID("api-uid")},
		Spec:       appsv1alpha1.ProjectSpec{SourceWorkspaceRef: sw.Name},
	}
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(sw, web, api).
		WithObjects(sw, web, api).
		Build()

	store := workspace.NewFileStore(t.TempDir())
	store.RequireContextLedger()
	ctx := workspace.ContextWithLedger(context.Background(), projectledger.FromControllerClient(cl))

	scopeWeb := workspace.Scope{
		Cluster: "c1", ProjectName: web.Name, ProjectUID: string(web.UID),
		SourceWorkspaceName: sw.Name, SourceWorkspaceUID: string(sw.UID),
	}
	scopeAPI := workspace.Scope{
		Cluster: "c1", ProjectName: api.Name, ProjectUID: string(api.UID),
		SourceWorkspaceName: sw.Name, SourceWorkspaceUID: string(sw.UID),
	}

	if _, err := store.PutFile(ctx, scopeWeb, workspace.PutOptions{
		Path: "packages/ui/Button.tsx", Data: []byte("export const Button = () => null;\n"), CreateOnly: true,
	}); err != nil {
		t.Fatalf("web PutFile shared: %v", err)
	}
	if _, err := store.PutFile(ctx, scopeAPI, workspace.PutOptions{
		Path: "apps/api/server.go", Data: []byte("package main\n"), CreateOnly: true,
	}); err != nil {
		t.Fatalf("api PutFile: %v", err)
	}

	// Cross-project repo-wide reads share the exact same SourceWorkspace dir.
	gotShared, err := store.ReadFile(ctx, scopeAPI, workspace.ReadOptions{Path: "packages/ui/Button.tsx"})
	if err != nil {
		t.Fatalf("api reading web-written shared file: %v", err)
	}
	if gotShared.Content != "export const Button = () => null;\n" {
		t.Fatalf("unexpected shared content: %q", gotShared.Content)
	}
	gotSibling, err := store.ReadFile(ctx, scopeWeb, workspace.ReadOptions{Path: "apps/api/server.go"})
	if err != nil || gotSibling.Content != "package main\n" {
		t.Fatalf("web reading sibling file: got %q err=%v", gotSibling.Content, err)
	}

	// SourceWorkspace.Status mirrored revision, lastChangedPaths, uncommittedPaths.
	var updatedSW appsv1alpha1.SourceWorkspace
	if err := cl.Get(ctx, types.NamespacedName{Name: sw.Name}, &updatedSW); err != nil {
		t.Fatalf("get sws: %v", err)
	}
	if updatedSW.Status.SourceRevision < 2 {
		t.Fatalf("expected SourceRevision >= 2, got %d", updatedSW.Status.SourceRevision)
	}
	if len(updatedSW.Status.LastChangedPaths) != 1 || updatedSW.Status.LastChangedPaths[0] != "apps/api/server.go" {
		t.Fatalf("unexpected LastChangedPaths: %v", updatedSW.Status.LastChangedPaths)
	}
	if len(updatedSW.Status.UncommittedPaths) != 2 {
		t.Fatalf("expected 2 uncommitted paths, got %v", updatedSW.Status.UncommittedPaths)
	}

	// Simulate SourceWorkspace SyncRemote advancing shared revision externally.
	if err := cl.Get(ctx, types.NamespacedName{Name: sw.Name}, &updatedSW); err != nil {
		t.Fatalf("get sws before sync bump: %v", err)
	}
	bumpedRev := uint64(updatedSW.Status.SourceRevision + 3)
	updatedSW.Status.SourceRevision = int64(bumpedRev)
	if err := cl.Status().Update(ctx, &updatedSW); err != nil {
		t.Fatalf("update sws rev: %v", err)
	}
	if err := store.SetLocalTreeRevision(ctx, scopeAPI, bumpedRev); err != nil {
		t.Fatalf("SetLocalTreeRevision: %v", err)
	}
	// Alternating write back on mono-web must succeed without workspace_conflict!
	if _, err := store.PutFile(ctx, scopeWeb, workspace.PutOptions{
		Path: "apps/web/server.mjs", Data: []byte("export default 1;\n"), CreateOnly: true,
	}); err != nil {
		t.Fatalf("web PutFile after api write and SyncRemote bump failed: %v", err)
	}
	if err := cl.Get(ctx, types.NamespacedName{Name: sw.Name}, &updatedSW); err != nil {
		t.Fatalf("get sws after alternating write: %v", err)
	}
	if updatedSW.Status.SourceRevision != int64(bumpedRev+1) {
		t.Fatalf("expected shared revision %d, got %d", bumpedRev+1, updatedSW.Status.SourceRevision)
	}

	// DeleteProject on mono-web must NOT remove the shared SourceWorkspace tree.
	if err := store.DeleteProject(ctx, scopeWeb); err != nil {
		t.Fatalf("DeleteProject web: %v", err)
	}
	if _, err := store.ReadFile(ctx, scopeAPI, workspace.ReadOptions{Path: "apps/api/server.go"}); err != nil {
		t.Fatalf("api file vanished after DeleteProject on sibling web: %v", err)
	}
}

func TestOverlayNeverRegressesDownward(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := appsv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add scheme: %v", err)
	}
	// SourceWorkspace lags at rev 2 while Project.status.workspace is already at rev 5.
	sw := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-lag", UID: types.UID("sws-uid-lag")},
		Status:     appsv1alpha1.SourceWorkspaceStatus{SourceRevision: 2},
	}
	proj := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "proj-ahead", UID: types.UID("proj-uid-ahead")},
		Spec:       appsv1alpha1.ProjectSpec{SourceWorkspaceRef: sw.Name},
		Status: appsv1alpha1.ProjectStatus{
			Workspace: &appsv1alpha1.ProjectWorkspaceStatus{SourceRevision: 5},
		},
	}
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(sw, proj).
		WithObjects(sw, proj).
		Build()
	l := projectledger.FromControllerClient(cl)
	rec, err := l.Read(context.Background(), workspace.Scope{
		Cluster: "c1", ProjectName: proj.Name, ProjectUID: string(proj.UID),
		SourceWorkspaceName: sw.Name, SourceWorkspaceUID: string(sw.UID),
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.SourceRevision != 5 {
		t.Fatalf("overlaySourceWorkspaceRevision regressed SourceRevision from 5 to %d (P0 #4)", rec.SourceRevision)
	}
}
