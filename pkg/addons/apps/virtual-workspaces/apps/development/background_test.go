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

package development

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// sandboxCall is a call on e's workspace, for the development part d.
func (e *env) sandboxCall() verbs.Call {
	return verbs.Call{Request: virtualworkspace.Request{Cluster: testCluster, Resource: verbs.ProjectsResource, Name: "shop"}, Workspace: e.ws.ws}
}

func syncsTo(calls []call) int {
	n := 0
	for _, c := range calls {
		if c.Verb == verbSync {
			n++
		}
	}
	return n
}

// The Syncer reaches every component with the working copy's revision, and
// says which revision and which sandbox incarnation it synced.
func TestSyncerSyncsEveryComponent(t *testing.T) {
	wc := &tree{revision: 2, files: map[string]string{"api/go.mod": "m", "web/package.json": "{}"}}
	inst := instance(map[string]any{}, nil)
	inst.SetUID("inst-uid")
	e := newEnv(t, Options{}, project(t), template(), inst)
	e.runtime.answer = func(call) (int, string) { return http.StatusOK, `{"phase":"Synced"}` }
	synced, err := NewSyncer(wc).Sync(t.Context(), testCluster, e.client, e.ws.ws.Config, project(t))
	if err != nil {
		t.Fatal(err)
	}
	if synced.Revision != 2 || synced.InstanceUID != "inst-uid" || synced.Instance != "shop-dev" {
		t.Errorf("synced %+v", synced)
	}
	sent := sentSyncs(t, e.runtime.recorded())
	if sent["api"].SourceRevision != 2 || sent["web"].SourceRevision != 2 {
		t.Errorf("syncs %+v, want revision 2 to both components", sent)
	}
	if len(wc.checkpoints) != 1 {
		t.Errorf("checkpoints %+v, want one", wc.checkpoints)
	}
}

// A sandbox not there yet is provisioning: the reconciler waits for it. A
// refusal of what was sent is not.
func TestSyncerTellsProvisioningFromRefusal(t *testing.T) {
	wc := &tree{revision: 1, files: map[string]string{"api/go.mod": "m", "web/package.json": "{}"}}
	e := newEnv(t, Options{}, project(t), template())
	_, err := NewSyncer(wc).Sync(t.Context(), testCluster, e.client, e.ws.ws.Config, project(t))
	if err == nil || !Provisioning(err) {
		t.Fatalf("no Instance: %v, want provisioning", err)
	}
	if err := e.client.Create(t.Context(), instance(map[string]any{}, nil)); err != nil {
		t.Fatal(err)
	}
	e.runtime.answer = func(call) (int, string) { return http.StatusUnprocessableEntity, "bad payload" }
	_, err = NewSyncer(wc).Sync(t.Context(), testCluster, e.client, e.ws.ws.Config, project(t))
	if err == nil || Provisioning(err) {
		t.Fatalf("a refusal: %v, want an error that is not provisioning", err)
	}
	if n := syncsTo(e.runtime.recorded()); n != 1 {
		t.Errorf("%d syncs, want one", n)
	}
}

// The offsets a sync starts from are the Project's, and the raised ones come
// back to be recorded.
func TestSyncerNumbersFromTheRecordedOffsets(t *testing.T) {
	wc := &tree{revision: 4, files: map[string]string{"api/go.mod": "m", "web/package.json": "{}"}}
	p := project(t)
	p.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{Components: []appsv1alpha1.ProjectDevelopmentComponentStatus{{Name: "web", RevisionOffset: 2}}}
	e := newEnv(t, Options{}, p, template(), instance(map[string]any{}, nil))
	e.runtime.answer = func(c call) (int, string) {
		if c.Component == "api" {
			return http.StatusOK, `{"phase":"Synced","sourceRevision":9}`
		}
		return http.StatusOK, `{"phase":"Synced"}`
	}
	synced, err := NewSyncer(wc).Sync(t.Context(), testCluster, e.client, e.ws.ws.Config, p)
	if err != nil {
		t.Fatal(err)
	}
	sent := sentSyncs(t, e.runtime.recorded())
	if sent["web"].SourceRevision != 6 || sent["api"].SourceRevision != 4 {
		t.Errorf("syncs %+v, want web at 6 and api at 4", sent)
	}
	if synced.Offsets["web"] != 2 || synced.Offsets["api"] != 5 {
		t.Errorf("offsets %v, want web 2 and api raised to 5", synced.Offsets)
	}
}

// The preview serves a revision when every component's process reports it.
func TestPreviewServes(t *testing.T) {
	p := project(t)
	p.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{SyncedRevision: 4}
	e := newEnv(t, Options{}, p, template(), instance(map[string]any{}, nil))
	serving := map[string]string{"api": `{"sourceRevision":4}`, "web": `{"sourceRevision":4}`}
	e.runtime.answer = func(c call) (int, string) { return http.StatusOK, serving[c.Component] }
	d := New(Options{})
	if err := d.PreviewServes(t.Context(), e.sandboxCall(), p, 4); err != nil {
		t.Errorf("revision 4: %v", err)
	}
	serving["web"] = `{"sourceRevision":3}`
	if err := d.PreviewServes(t.Context(), e.sandboxCall(), p, 4); !errors.Is(err, ErrPreviewBehind) || !strings.Contains(err.Error(), "component web") {
		t.Errorf("web at 3: %v", err)
	}
}

// A preview check right after a change waits for the development
// reconciler's sync of it, on the Project's status; a sync that failed is in
// the answer when the preview stays behind.
func TestPreviewServesWaitsForTheReconcilersSync(t *testing.T) {
	p := project(t)
	p.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{SyncedRevision: 4}
	e := newEnv(t, Options{}, p, template(), instance(map[string]any{}, nil))
	applied := make(chan int, 1)
	applied <- 4
	e.runtime.answer = func(call) (int, string) {
		revision := <-applied
		applied <- revision
		return http.StatusOK, fmt.Sprintf(`{"sourceRevision":%d}`, revision)
	}
	d := New(Options{})
	time.AfterFunc(100*time.Millisecond, func() {
		<-applied
		applied <- 5
		current := &appsv1alpha1.Project{}
		if err := e.client.Get(t.Context(), client.ObjectKeyFromObject(p), current); err == nil {
			current.Status.Development.SyncedRevision = 5
			_ = e.client.Update(t.Context(), current)
		}
	})
	if err := d.PreviewServes(t.Context(), e.sandboxCall(), p, 5); err != nil {
		t.Fatalf("a check right after the change: %v", err)
	}

	// The next change's sync failed: the preview stays at 5, and the check
	// says why.
	current := &appsv1alpha1.Project{}
	if err := e.client.Get(t.Context(), client.ObjectKeyFromObject(p), current); err != nil {
		t.Fatal(err)
	}
	current.Status.Development.LastSyncError = "package.json is not valid JSON"
	if err := e.client.Update(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	err := d.PreviewServes(t.Context(), e.sandboxCall(), current, 6)
	if !errors.Is(err, ErrPreviewBehind) || !strings.Contains(err.Error(), "package.json is not valid JSON") {
		t.Fatalf("a check after a failed sync: %v", err)
	}
}
