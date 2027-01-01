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

package projectledger_test

import (
	"context"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// P1 #4 & P1 #13:
//   - Reservation (new SourceMutationID) never leaks paths into sw.Status.UncommittedPaths.
//   - Mirroring never bumps sw.Status.SourceRevision past next.SourceRevision.
//   - Sibling SourceDeletions are mirrored onto SourceWorkspace.status.sourceDeletions
//     and surfaced to sibling Read calls.
func TestLedgerMirrorReservationIsolationNoPlusOneAndSharedDeletions(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := appsv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	sw := &appsv1alpha1.SourceWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: "sws-r2", UID: types.UID("sws-uid-r2")},
		Status:     appsv1alpha1.SourceWorkspaceStatus{SourceRevision: 3},
	}
	api := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "api", UID: types.UID("uid-api")},
		Spec:       appsv1alpha1.ProjectSpec{SourceWorkspaceRef: sw.Name},
	}
	web := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "web", UID: types.UID("uid-web")},
		Spec:       appsv1alpha1.ProjectSpec{SourceWorkspaceRef: sw.Name},
	}
	cl := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(sw, api, web).WithObjects(sw, api, web).Build()
	l := projectledger.FromControllerClient(cl)

	apiScope := workspace.Scope{
		Cluster: "c1", ProjectName: api.Name, ProjectUID: string(api.UID),
		SourceWorkspaceName: sw.Name, SourceWorkspaceUID: string(sw.UID),
	}
	webScope := workspace.Scope{
		Cluster: "c1", ProjectName: web.Name, ProjectUID: string(web.UID),
		SourceWorkspaceName: sw.Name, SourceWorkspaceUID: string(sw.UID),
	}

	// 1. Reservation step: new SourceMutationID, rev 4 (must NOT bump to 5 or leak paths).
	if _, err := l.Update(context.Background(), apiScope, func(rec *workspace.LedgerRecord) (bool, error) {
		rec.SourceRevision = 4
		rec.SourceMutationID = "mut-1"
		rec.SourcePathAttributions = []workspace.SourcePathAttribution{{Path: "packages/ui/tmp.ts", SourceRevision: 4}}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	var gotSW appsv1alpha1.SourceWorkspace
	_ = cl.Get(context.Background(), types.NamespacedName{Name: sw.Name}, &gotSW)
	if gotSW.Status.SourceRevision != 4 {
		t.Fatalf("expected SourceRevision=4 (never +1 past next.SourceRevision), got %d", gotSW.Status.SourceRevision)
	}
	if len(gotSW.Status.UncommittedPaths) != 0 || len(gotSW.Status.LastChangedPaths) != 0 {
		t.Fatalf("reservation leaked dirty paths into SourceWorkspace: %+v", gotSW.Status)
	}

	// 2. Completion step: same SourceMutationID, records deletion.
	if _, err := l.Update(context.Background(), apiScope, func(rec *workspace.LedgerRecord) (bool, error) {
		rec.UncommittedPaths = []string{"packages/ui/tmp.ts"}
		rec.SourceDeletions = []workspace.SourceDeletion{{Path: "packages/ui/tmp.ts", Revision: 4}}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = cl.Get(context.Background(), types.NamespacedName{Name: sw.Name}, &gotSW)
	if !slices.Contains(gotSW.Status.UncommittedPaths, "packages/ui/tmp.ts") {
		t.Fatalf("expected completion path mirrored, got %v", gotSW.Status.UncommittedPaths)
	}
	if len(gotSW.Status.SourceDeletions) != 1 || gotSW.Status.SourceDeletions[0].Path != "packages/ui/tmp.ts" {
		t.Fatalf("expected deletion mirrored onto SourceWorkspace.status.sourceDeletions, got %+v", gotSW.Status.SourceDeletions)
	}

	// 3. Sibling web reads shared deletion through overlaySourceWorkspaceRevision.
	webRec, err := l.Read(context.Background(), webScope)
	if err != nil {
		t.Fatal(err)
	}
	if len(webRec.SourceDeletions) != 1 || webRec.SourceDeletions[0].Path != "packages/ui/tmp.ts" || webRec.SourceDeletions[0].Revision != 4 {
		t.Fatalf("expected sibling web to see mirrored deletion, got %+v", webRec.SourceDeletions)
	}
}
