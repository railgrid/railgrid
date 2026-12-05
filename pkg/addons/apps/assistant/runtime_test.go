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

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/development"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// sandbox is a development sandbox of one component, web, whose exec verb
// answers a run under its Idempotency-Key, still running for the first
// pending asks.
type sandbox struct {
	f        *fixture
	mu       sync.Mutex
	runs     map[string]int
	keys     []string
	pending  int
	restarts int
	// serves is what PreviewServes answers; servesAsked the revisions it
	// was asked about.
	serves      error
	servesAsked []uint64
	// cutOff is how many asks of a run are cut off on the way (504).
	cutOff int
}

func (s *sandbox) ScheduleSync(context.Context, verbs.Call, *appsv1alpha1.Project) { s.f.synced.Add(1) }

func (s *sandbox) PreviewServes(_ context.Context, _ verbs.Call, _ *appsv1alpha1.Project, revision uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.servesAsked = append(s.servesAsked, revision)
	return s.serves
}

func (s *sandbox) PreviewOf(context.Context, verbs.Call, *appsv1alpha1.Project) (development.AuthorizePreviewResponse, bool, error) {
	return development.AuthorizePreviewResponse{
		Target: development.Target{ResourceName: "shop-dev", Components: map[string]templateinfo.Component{"web": {}}},
		Ready:  true, PreviewURL: "https://shop.preview.example",
	}, true, nil
}

func (s *sandbox) Runtime(_ context.Context, call verbs.Call, _ *appsv1alpha1.Project, rc development.RuntimeCall) (development.RuntimeAnswer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if call.Cluster != testCluster {
		return development.RuntimeAnswer{}, fmt.Errorf("a call in %s", call.Cluster)
	}
	switch rc.Verb {
	case "exec":
		var req execRequest
		if err := json.Unmarshal(rc.Body, &req); err != nil || req.Action != "run" {
			return development.RuntimeAnswer{Status: http.StatusBadRequest, Body: []byte("bad exec")}, nil
		}
		key := rc.Header.Get("Idempotency-Key")
		if _, seen := s.runs[key]; !seen {
			s.keys = append(s.keys, key)
		}
		s.runs[key]++
		if s.runs[key] <= s.cutOff {
			// The run goes on; the request carrying it was cut off on the
			// way, the way kcp answers a request past its deadline.
			return development.RuntimeAnswer{Component: "web", Status: http.StatusGatewayTimeout,
				Body: []byte(`{"kind":"Status","status":"Failure","message":"Timeout: request did not complete within the allotted timeout","reason":"Timeout","code":504}`)}, nil
		}
		state := `"succeeded","exitCode":0,"stdout":"ran ` + strings.Join(req.Argv, " ") + `"`
		if s.runs[key] <= s.pending {
			state = `"running"`
		}
		return development.RuntimeAnswer{Component: "web", Status: http.StatusOK, Body: []byte(`{"requestID":"` + key + `","state":` + state + `}`)}, nil
	case "log":
		return development.RuntimeAnswer{Component: "web", Status: http.StatusOK, Body: []byte("listening on :8080\nGET / 200\n")}, nil
	}
	return development.RuntimeAnswer{Status: http.StatusNotFound}, nil
}

func (s *sandbox) Restart(context.Context, verbs.Call, *appsv1alpha1.Project, string) (map[string]json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.restarts++
	return map[string]json.RawMessage{"web": json.RawMessage(`{"restarted":true}`)}, nil
}

// A turn runs a command in the development component and waits for it,
// reads the logs and restarts the runtime; the command runs once, under the
// turn's and the call's key, and the action feed discloses it.
func TestRuntimeTools(t *testing.T) {
	f := newFixture(t)
	f.sandbox.pending = 1
	s := f.createSession("alice", nil)
	f.model.script(
		call(tc("x1", toolExecCommand, `{"argv":["npm","test"]}`)),
		call(tc("l1", toolRuntimeLogs, `{"tailLines":1}`)),
		call(tc("r1", toolRestart, `{}`)),
		say("done"),
	)
	turn := f.startTurn("alice", s.ID, turnRequest{Content: "test it"})
	f.wait(f.a, turn, assistant.TurnCompleted)

	exec := f.toolCall(turn.ID, "x1")
	if exec.State != assistant.ToolCallSucceeded || exec.Attempts != 1 || !strings.Contains(exec.Result, `"state":"succeeded"`) || !strings.Contains(exec.Result, "ran npm test") {
		t.Fatalf("exec %+v", exec)
	}
	if want := turn.ID + "/x1"; !slices.Equal(f.sandbox.keys, []string{want}) || f.sandbox.runs[want] != 2 {
		t.Fatalf("the sandbox saw runs %v under %v", f.sandbox.runs, f.sandbox.keys)
	}
	if logs := f.toolCall(turn.ID, "l1"); !strings.Contains(logs.Result, `"lines":["GET / 200"]`) {
		t.Fatalf("logs %+v", logs)
	}
	if f.sandbox.restarts != 1 {
		t.Fatalf("%d restarts", f.sandbox.restarts)
	}
	offered := f.model.offered(0)
	for _, want := range []string{toolExecCommand, toolRuntimeLogs, toolRestart, "get_preview_url", "plan_project_changes", "web_search", "web_fetch", "download_file", "inspect_development_preview", "interact_development_preview"} {
		if !slices.Contains(offered, want) {
			t.Errorf("the turn was not offered %s: %v", want, offered)
		}
	}

	var items struct{ Items []assistant.Item }
	f.result(f.serve("alice", http.MethodGet, verbs.SessionsResource, s.ID, "items", "", nil), &items)
	i := slices.IndexFunc(items.Items, func(it assistant.Item) bool { return it.ID == "t-"+turn.ID+"-x1" })
	if i < 0 || !strings.Contains(string(items.Items[i].Data), `"argv":["npm","test"]`) {
		t.Fatalf("the feed's exec item %+v", items.Items)
	}
}

// The preview tools ask whether the preview serves the working copy at the
// revision on the Project's ledger, which a turn's tool carries; a preview
// behind it is not_current, and a check that fails says why.
func TestPreviewCurrentReadsTheLedger(t *testing.T) {
	f := newFixture(t)
	revision, err := f.files.SourceRevision(f.ledgerCtx(), f.scope())
	if err != nil {
		t.Fatal(err)
	}
	s := f.createSession("alice", nil)
	f.model.script(
		call(tc("i1", "inspect_development_preview", `{}`)),
		say("looked"),
	)
	turn := f.startTurn("alice", s.ID, turnRequest{Content: "look"})
	f.wait(f.a, turn, assistant.TurnCompleted)
	inspect := f.toolCall(turn.ID, "i1")
	if strings.Contains(inspect.Result+inspect.Error, "ledger") {
		t.Fatalf("the preview check had no ledger: %+v", inspect)
	}
	if !slices.Equal(f.sandbox.servesAsked, []uint64{revision}) {
		t.Fatalf("the sandbox was asked about revisions %v, want [%d]", f.sandbox.servesAsked, revision)
	}

	f.sandbox.serves = fmt.Errorf("%w: component web is serving workspace revision 1, want 2", development.ErrPreviewBehind)
	f.model.script(call(tc("i2", "inspect_development_preview", `{}`)), say("behind"))
	turn = f.startTurn("alice", s.ID, turnRequest{Content: "look again"})
	f.wait(f.a, turn, assistant.TurnCompleted)
	if behind := f.toolCall(turn.ID, "i2"); !strings.Contains(behind.Result, `"failureKind":"not_current"`) || !strings.Contains(behind.Result, "serving workspace revision 1") {
		t.Fatalf("a preview behind the working copy: %+v", behind)
	}

	f.sandbox.serves = errors.New("component web process status returned 403")
	f.model.script(call(tc("i3", "inspect_development_preview", `{}`)), say("broken"))
	turn = f.startTurn("alice", s.ID, turnRequest{Content: "and again"})
	f.wait(f.a, turn, assistant.TurnCompleted)
	if failed := f.toolCall(turn.ID, "i3"); strings.Contains(failed.Result, "not_current") || !strings.Contains(failed.Result+failed.Error, "returned 403") {
		t.Fatalf("a check that failed: %+v", failed)
	}
}

// A Plan turn is offered none of the runtime's or the preview's effects.
func TestRuntimeToolsReadOnly(t *testing.T) {
	f := newFixture(t)
	s := f.createSession("alice", nil)
	f.model.script(say("a plan"))
	turn := f.startTurn("alice", s.ID, turnRequest{Content: "plan", CollaborationMode: "plan"})
	f.wait(f.a, turn, assistant.TurnCompleted)
	offered := f.model.offered(0)
	for _, effect := range []string{toolExecCommand, toolRestart, "interact_development_preview", "download_file"} {
		if slices.Contains(offered, effect) {
			t.Errorf("a plan turn was offered %s", effect)
		}
	}
	if !slices.Contains(offered, toolRuntimeLogs) || !slices.Contains(offered, "inspect_development_preview") {
		t.Errorf("a plan turn was not offered the runtime's reads: %v", offered)
	}
}

// A command the ledger found begun and never settled is asked for again
// under its key: the sandbox answers with the run it has, not a new one.
func TestExecReconcile(t *testing.T) {
	f := newFixture(t)
	rt := &runtimeTools{sandbox: f.sandbox, call: verbs.Call{}, turnID: "turn-1", poll: time.Millisecond,
		project: func(context.Context) (*appsv1alpha1.Project, error) { return f.project(), nil }}
	rt.call.Cluster = testCluster
	unsettled := tools.Tool{Name: toolExecCommand, Effect: assistant.ToolWrite, Approval: tools.ApprovalOnRequest,
		Exec: func(context.Context, json.RawMessage) (string, error) { return "", tools.ErrUnsettled }}
	f.sandbox.runs["turn-1/c1"] = 1
	ctx := tools.WithCall(context.Background(), tools.Call{ID: "c1", Name: toolExecCommand})
	out, err := rt.execReconcile()(unsettled).Exec(ctx, json.RawMessage(`{"argv":["make"]}`))
	if err != nil || !strings.Contains(out, `"state":"succeeded"`) || len(f.sandbox.keys) != 0 {
		t.Fatalf("reconciled %q: %v; new runs %v", out, err, f.sandbox.keys)
	}
}

// A command that outlives one request (kcp cuts a request it does not know
// is long-running off at a minute, with a 504) is asked for again under its
// key until it ends, not reported as failed while it still runs.
func TestExecOutlivesARequest(t *testing.T) {
	f := newFixture(t)
	f.sandbox.cutOff = 2
	rt := &runtimeTools{sandbox: f.sandbox, call: verbs.Call{}, turnID: "turn-1", poll: time.Millisecond,
		project: func(context.Context) (*appsv1alpha1.Project, error) { return f.project(), nil }}
	rt.call.Cluster = testCluster
	out, err := rt.run(context.Background(), execArgs{Argv: []string{"npm", "run", "build"}}, "turn-1/c1")
	if err != nil || !strings.Contains(out, `"state":"succeeded"`) {
		t.Fatalf("a long command answered %q: %v", out, err)
	}
	if f.sandbox.runs["turn-1/c1"] != 3 || len(f.sandbox.keys) != 1 {
		t.Fatalf("the sandbox saw runs %v under %v", f.sandbox.runs, f.sandbox.keys)
	}
}

// A project card's thumbnail is taken of the preview the sandbox resolves.
func TestThumbnailPreview(t *testing.T) {
	f := newFixture(t)
	target, err := f.a.ThumbnailPreview(context.Background(), verbs.Call{}, f.project())
	if err != nil || !target.Ready || target.PreviewURL != "https://shop.preview.example" || target.Private {
		t.Fatalf("target %+v: %v", target, err)
	}
	if _, err := (&Assistant{}).ThumbnailPreview(context.Background(), verbs.Call{}, f.project()); err == nil {
		t.Fatal("an assistant without a sandbox resolved a preview")
	}
}

// An exec_command approval's row shows the command it waits to run, marked
// as waiting for its person.
func TestExecDisclosureOfAnApproval(t *testing.T) {
	approval := assistant.Item{Type: assistant.ItemApproval, Data: json.RawMessage(`{"id":"q-t-c","state":"pending","payload":{"tool":"exec_command","callID":"c","args":{"argv":["npm","run","build"],"component":"web"}}}`)}
	var data struct {
		Action struct {
			Status string          `json:"status"`
			Exec   json.RawMessage `json:"exec"`
		} `json:"action"`
	}
	if err := json.Unmarshal(feed.Item(approval).Data, &data); err != nil {
		t.Fatal(err)
	}
	if data.Action.Status != "waiting" || !strings.Contains(string(data.Action.Exec), `"status":"permission_required"`) || !strings.Contains(string(data.Action.Exec), `"argv":["npm","run","build"]`) {
		t.Errorf("approval row %+v exec %s", data.Action, data.Action.Exec)
	}
}
