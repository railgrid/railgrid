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
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// background is a development part with a short provisioning wait, on e's
// workspace.
func (e *env) background(opts Options) (*Server, verbs.Call) {
	d := New(opts)
	d.s.readyTimeout, d.s.readyBackoff, d.s.readyMax = 5*time.Second, 10*time.Millisecond, 10*time.Millisecond
	return d, verbs.Call{Request: virtualworkspace.Request{Cluster: testCluster, Resource: verbs.ProjectsResource, Name: "shop"}, Workspace: e.ws.ws}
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

// A change schedules a sync that waits for the sandbox the reconciler has not
// created yet, and reaches every component once it is there.
func TestScheduledSyncWaitsForTheSandbox(t *testing.T) {
	wc := &tree{revision: 2, files: map[string]string{"api/go.mod": "m", "web/package.json": "{}"}}
	e := newEnv(t, Options{}, project(t), template())
	e.runtime.answer = func(call) (int, string) { return http.StatusOK, `{"phase":"Synced"}` }
	d, c := e.background(Options{SourceTree: wc})

	d.ScheduleSync(t.Context(), c, project(t))
	time.Sleep(50 * time.Millisecond)
	if n := syncsTo(e.runtime.recorded()); n != 0 {
		t.Fatalf("%d syncs before the Instance exists", n)
	}
	if err := e.client.Create(context.Background(), instance(map[string]any{}, nil)); err != nil {
		t.Fatal(err)
	}
	d.s.workers.Wait()
	sent := sentSyncs(t, e.runtime.recorded())
	if sent["api"].SourceRevision != 2 || sent["web"].SourceRevision != 2 {
		t.Errorf("syncs %+v, want revision 2 to both components", sent)
	}
	if len(wc.checkpoints) != 1 {
		t.Errorf("checkpoints %+v, want one", wc.checkpoints)
	}
}

// A sync the sandbox refuses is not retried: the next change is.
func TestScheduledSyncDoesNotRetryARefusal(t *testing.T) {
	wc := &tree{revision: 1, files: map[string]string{"api/go.mod": "m", "web/package.json": "{}"}}
	e := newEnv(t, Options{}, project(t), template(), instance(map[string]any{}, nil))
	e.runtime.answer = func(call) (int, string) { return http.StatusUnprocessableEntity, "bad payload" }
	d, c := e.background(Options{SourceTree: wc})

	d.ScheduleSync(t.Context(), c, project(t))
	d.ScheduleSync(t.Context(), c, project(t))
	d.s.workers.Wait()
	if n := syncsTo(e.runtime.recorded()); n != 2 {
		t.Errorf("%d syncs, want one per change", n)
	}
}

// Nothing is scheduled for a project being deleted, or without a working
// copy store.
func TestScheduledSyncSkips(t *testing.T) {
	e := newEnv(t, Options{}, project(t), template(), instance(map[string]any{}, nil))
	d, c := e.background(Options{})
	d.ScheduleSync(t.Context(), c, project(t))

	deleting := project(t)
	now := deleting.CreationTimestamp
	deleting.DeletionTimestamp = &now
	d, c = e.background(Options{SourceTree: &tree{}})
	d.ScheduleSync(t.Context(), c, deleting)
	d.ScheduleSync(t.Context(), c, (*appsv1alpha1.Project)(nil))
	d.s.workers.Wait()
	if calls := e.runtime.recorded(); len(calls) != 0 {
		t.Errorf("the sandbox was reached: %+v", calls)
	}
}

// The preview serves a revision when every component's process reports it.
func TestPreviewServes(t *testing.T) {
	e := newEnv(t, Options{}, project(t), template(), instance(map[string]any{}, nil))
	serving := map[string]string{"api": `{"sourceRevision":4}`, "web": `{"sourceRevision":4}`}
	e.runtime.answer = func(c call) (int, string) { return http.StatusOK, serving[c.Component] }
	d, c := e.background(Options{})
	if err := d.PreviewServes(t.Context(), c, project(t), 4); err != nil {
		t.Errorf("revision 4: %v", err)
	}
	serving["web"] = `{"sourceRevision":3}`
	if err := d.PreviewServes(t.Context(), c, project(t), 4); !errors.Is(err, ErrPreviewBehind) || !strings.Contains(err.Error(), "component web") {
		t.Errorf("web at 3: %v", err)
	}
}

// A preview check right after a change waits for the sync the change
// scheduled, rather than reporting the preview behind while it is on its
// way; a sync that failed is in the answer when the preview stays behind.
func TestPreviewServesWaitsForTheScheduledSync(t *testing.T) {
	wc := &tree{revision: 5, files: map[string]string{"api/go.mod": "m", "web/package.json": "{}"}}
	e := newEnv(t, Options{}, project(t), template(), instance(map[string]any{}, nil))
	var mu sync.Mutex
	applied := uint64(4)
	release := make(chan struct{})
	e.runtime.answer = func(c call) (int, string) {
		if c.Verb == verbSync {
			<-release
			mu.Lock()
			applied = 5
			mu.Unlock()
			return http.StatusOK, `{"phase":"Synced","sourceRevision":5}`
		}
		mu.Lock()
		defer mu.Unlock()
		return http.StatusOK, fmt.Sprintf(`{"sourceRevision":%d}`, applied)
	}
	d, c := e.background(Options{SourceTree: wc})
	d.ScheduleSync(t.Context(), c, project(t))
	time.AfterFunc(50*time.Millisecond, func() { close(release) })
	if err := d.PreviewServes(t.Context(), c, project(t), 5); err != nil {
		t.Fatalf("a check right after the change: %v", err)
	}
	d.s.workers.Wait()

	// The next change's sync is refused: the preview stays at 5, and the
	// check says why.
	wc.mu.Lock()
	wc.revision = 6
	wc.mu.Unlock()
	e.runtime.mu.Lock()
	e.runtime.answer = func(c call) (int, string) {
		if c.Verb == verbSync {
			return http.StatusUnprocessableEntity, "package.json is not valid JSON"
		}
		return http.StatusOK, `{"sourceRevision":5}`
	}
	e.runtime.mu.Unlock()
	d.ScheduleSync(t.Context(), c, project(t))
	err := d.PreviewServes(t.Context(), c, project(t), 6)
	if !errors.Is(err, ErrPreviewBehind) || !strings.Contains(err.Error(), "package.json is not valid JSON") {
		t.Fatalf("a check after a failed sync: %v", err)
	}
}
