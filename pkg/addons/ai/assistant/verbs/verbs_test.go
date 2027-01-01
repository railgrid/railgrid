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

package verbs_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	llm "github.com/railgrid/railgrid/pkg/addons/ai/assistant/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/stream"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/verbs"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// script answers model requests in order.
type script struct {
	mu    sync.Mutex
	steps []func() llm.Response
}

func (s *script) Stream(_ context.Context, _ llm.Request, on func(llm.Delta)) (llm.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.steps) == 0 {
		return llm.Response{}, errors.New("script exhausted")
	}
	resp := s.steps[0]()
	s.steps = s.steps[1:]
	if resp.Reasoning != "" {
		on(llm.Delta{Reasoning: resp.Reasoning})
	}
	if resp.Content != "" {
		on(llm.Delta{Text: resp.Content})
	}
	return resp, nil
}

func (s *script) ContextWindow() int64 { return 0 }

const (
	group    = "agents.railgrid.ai"
	version  = "v1alpha1"
	resource = "agents"
)

var scope = assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "helper", OwnerUID: "uid-1"}

// server serves the verbs the way the add-on's Workspaces hands them over:
// the route parsed into a Request, the caller authenticated.
func server(t *testing.T, s *script, deploys *atomic.Int32) *httptest.Server {
	t.Helper()
	deploy := tools.Tool{Name: "deploy", Effect: assistant.ToolWrite, Approval: tools.ApprovalOnRequest,
		Exec: func(context.Context, json.RawMessage) (string, error) { deploys.Add(1); return "deployed to prod", nil }}
	e, err := engine.New(engine.Config{
		Store:    memory.New(),
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: modelruntime.New(modelruntime.Options{NewClient: func([]resolve.Settings) (modelruntime.Client, error) { return s, nil }})},
		Hooks: engine.Hooks{PrepareTurn: func(context.Context, engine.TurnContext) (engine.Plan, error) {
			return engine.Plan{
				Model: "m", Resolve: func(context.Context, string) (resolve.Settings, error) { return resolve.Settings{Model: "m"}, nil },
				Sources: []tools.Source{tools.Static(deploy)},
			}, nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	handler := verbs.New(verbs.Options{
		Engine: e, AddOn: "agents", Group: group, Version: version, Resource: resource, Kind: "Agent",
		Scope: func(_ context.Context, req virtualworkspace.Request) (assistant.Scope, error) {
			if req.Name != scope.Owner {
				return assistant.Scope{}, store.ErrNotFound
			}
			return scope, nil
		},
		Stream: streamOptions,
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if len(parts) != 8 {
			http.NotFound(w, r)
			return
		}
		ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
			Cluster: parts[1], Group: parts[3], Version: parts[4], Resource: parts[5], Name: parts[6], Verb: parts[7],
		})
		ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: r.Header.Get("X-Test-User")})
		handler.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// streamOptions keeps a quiet stream talking, so the test also reads past
// keepalives.
var streamOptions = stream.Options{Keepalive: 20 * time.Millisecond}

func path(srv *httptest.Server, verb string) string {
	return fmt.Sprintf("%s/clusters/c1/apis/%s/%s/%s/%s/%s", srv.URL, group, version, resource, scope.Owner, verb)
}

// invoke posts a verb and decodes its result into out; it returns the
// envelope's error code, "" on success.
func invoke(t *testing.T, srv *httptest.Server, who, verb string, input, out any) (int, string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"input": input})
	req, _ := http.NewRequest(http.MethodPost, path(srv, verb), bytes.NewReader(body))
	req.Header.Set("X-Test-User", who)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var env verbs.Envelope
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("%s: %v", verb, err)
	}
	if env.Error != nil {
		return resp.StatusCode, env.Error.Code
	}
	if out != nil {
		if err := json.Unmarshal(env.Result, out); err != nil {
			t.Fatalf("%s result %s: %v", verb, env.Result, err)
		}
	}
	return resp.StatusCode, ""
}

type sse struct {
	id    int64
	event string
	data  assistant.Event
}

// subscribe streams a session's events into a channel until the test ends.
func subscribe(t *testing.T, srv *httptest.Server, sessionID string, after int64, lastEventID string) <-chan sse {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	url := path(srv, verbs.Events) + "?sessionID=" + sessionID
	if after > 0 {
		url += "&afterSequence=" + strconv.FormatInt(after, 10)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	req.Header.Set("X-Test-User", "alice")
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("events: %s %s", resp.Status, resp.Header.Get("Content-Type"))
	}
	out := make(chan sse, 256)
	go func() {
		defer func() { _ = resp.Body.Close() }()
		defer close(out)
		reader := bufio.NewReader(resp.Body)
		var cur sse
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\n")
			switch {
			case strings.HasPrefix(line, "id: "):
				cur.id, _ = strconv.ParseInt(strings.TrimPrefix(line, "id: "), 10, 64)
			case strings.HasPrefix(line, "event: "):
				cur.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &cur.data)
			case line == "" && cur.event != "":
				out <- cur
				cur = sse{}
			}
		}
	}()
	return out
}

// until reads events until one of type want arrives, and returns them all.
func until(t *testing.T, events <-chan sse, want assistant.EventType) []sse {
	t.Helper()
	var seen []sse
	timeout := time.After(10 * time.Second)
	for {
		select {
		case e, ok := <-events:
			if !ok {
				t.Fatalf("stream ended before %s; saw %v", want, seen)
			}
			seen = append(seen, e)
			if e.event == string(want) {
				return seen
			}
		case <-timeout:
			t.Fatalf("no %s; saw %v", want, seen)
		}
	}
}

func TestTurnRespondCompleteOverTheWire(t *testing.T) {
	var deploys atomic.Int32
	s := &script{steps: []func() llm.Response{
		func() llm.Response {
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "d1", Name: "deploy", Arguments: `{}`}}}
		},
		func() llm.Response { return llm.Response{Content: "it is deployed"} },
	}}
	srv := server(t, s, &deploys)

	var session assistant.Session
	if status, code := invoke(t, srv, "alice", verbs.CreateSession, map[string]any{"title": "ops"}, &session); code != "" {
		t.Fatalf("create-session: %d %s", status, code)
	}
	events := subscribe(t, srv, session.ID, 0, "")

	var started struct {
		Turn assistant.Turn
		Item *assistant.Item
	}
	if _, code := invoke(t, srv, "alice", verbs.Turn, map[string]any{"sessionID": session.ID, "content": "deploy", "clientRequestID": "c-1"}, &started); code != "" {
		t.Fatalf("turn: %s", code)
	}
	if started.Item == nil || started.Item.ID != "u-"+started.Turn.ID || started.Item.TurnID != started.Turn.ID ||
		started.Item.Type != assistant.ItemUserMessage || started.Item.Content != "deploy" || started.Item.Seq <= 0 {
		t.Fatalf("unexpected opening item on turn response: %+v", started.Item)
	}
	var again struct {
		Turn assistant.Turn
		Item *assistant.Item
	}
	if _, code := invoke(t, srv, "alice", verbs.Turn, map[string]any{"sessionID": session.ID, "content": "deploy", "clientRequestID": "c-1"}, &again); code != "" || again.Turn.ID != started.Turn.ID {
		t.Fatalf("retried turn: %s %s", code, again.Turn.ID)
	}
	if again.Item == nil || again.Item.ID != started.Item.ID || again.Item.Seq != started.Item.Seq {
		t.Fatalf("unexpected opening item on idempotent turn retry: %+v (want %+v)", again.Item, started.Item)
	}

	seen := until(t, events, assistant.EventApprovalRequested)
	asked := seen[len(seen)-1]
	var payload struct{ Request assistant.Request }
	if err := json.Unmarshal(asked.data.Data, &payload); err != nil || payload.Request.CallID != "d1" {
		t.Fatalf("approval.requested %s: %v", asked.data.Data, err)
	}

	var status struct {
		Turn     assistant.Turn
		Requests []assistant.Request
	}
	until(t, events, assistant.EventTurnWaiting)
	if _, code := invoke(t, srv, "alice", verbs.TurnStatus, map[string]any{"sessionID": session.ID, "turnID": started.Turn.ID}, &status); code != "" ||
		status.Turn.Status != assistant.TurnWaiting || len(status.Requests) != 1 || len(status.Turn.Checkpoint) != 0 {
		t.Fatalf("turn-status %s %+v", code, status)
	}

	if httpStatus, code := invoke(t, srv, "bob", verbs.Respond, map[string]any{"sessionID": session.ID, "requestID": payload.Request.ID, "approved": true}, nil); code != "not_found" || httpStatus != http.StatusNotFound {
		t.Fatalf("bob's respond: %d %s", httpStatus, code)
	}
	if _, code := invoke(t, srv, "alice", verbs.Respond, map[string]any{"sessionID": session.ID, "requestID": payload.Request.ID, "approved": true}, nil); code != "" {
		t.Fatalf("respond: %s", code)
	}
	if httpStatus, code := invoke(t, srv, "alice", verbs.Respond, map[string]any{"sessionID": session.ID, "requestID": payload.Request.ID, "approved": false}, nil); code != "already_resolved" || httpStatus != http.StatusConflict {
		t.Fatalf("second respond: %d %s", httpStatus, code)
	}
	rest := until(t, events, assistant.EventTurnCompleted)
	if deploys.Load() != 1 {
		t.Fatalf("deployed %d times", deploys.Load())
	}
	all := append(seen, rest...)
	for i := 1; i < len(all); i++ {
		if all[i].id <= all[i-1].id || all[i].id != all[i].data.Seq {
			t.Fatalf("event ids out of order at %d: %d after %d", i, all[i].id, all[i-1].id)
		}
	}

	// A client that reconnects after the approval request sees only what
	// followed it, by query or by Last-Event-ID.
	for _, resume := range []struct {
		after int64
		last  string
	}{{after: asked.id}, {last: strconv.FormatInt(asked.id, 10)}} {
		replay := until(t, subscribe(t, srv, session.ID, resume.after, resume.last), assistant.EventTurnCompleted)
		if replay[0].id <= asked.id || replay[0].event == string(assistant.EventApprovalRequested) {
			t.Fatalf("resumed stream starts at %d %s", replay[0].id, replay[0].event)
		}
		if replay[len(replay)-1].id != rest[len(rest)-1].id {
			t.Fatalf("resumed stream ends at %d, the live one at %d", replay[len(replay)-1].id, rest[len(rest)-1].id)
		}
	}

	var items struct {
		Session  assistant.Session
		Items    []assistant.Item
		Turns    []assistant.Turn
		Requests []assistant.Request
		EventSeq int64
	}
	if _, code := invoke(t, srv, "alice", verbs.Items, map[string]any{"sessionID": session.ID}, &items); code != "" {
		t.Fatalf("items: %s", code)
	}
	last := items.Items[len(items.Items)-1]
	if last.Type != assistant.ItemAgentMessage || last.Content != "it is deployed" || last.Phase != assistant.PhaseFinal {
		t.Fatalf("last item %+v", last)
	}
	if items.Session.ID != session.ID || items.EventSeq == 0 || len(items.Turns) != 1 || items.Turns[0].Status != assistant.TurnCompleted {
		t.Fatalf("items snapshot metadata missing: seq=%d turns=%+v sess=%+v", items.EventSeq, items.Turns, items.Session)
	}
	if len(items.Turns[0].Checkpoint) != 0 {
		t.Fatalf("items snapshot leaked turn checkpoint: %s", items.Turns[0].Checkpoint)
	}
}

func TestWireErrors(t *testing.T) {
	var deploys atomic.Int32
	srv := server(t, &script{}, &deploys)
	var session assistant.Session
	invoke(t, srv, "alice", verbs.CreateSession, nil, &session)

	for _, tc := range []struct {
		who, verb string
		input     any
		status    int
		code      string
	}{
		{"bob", verbs.Items, map[string]any{"sessionID": session.ID}, http.StatusNotFound, "not_found"},
		{"alice", verbs.Steer, map[string]any{"sessionID": session.ID, "content": "x"}, http.StatusConflict, "no_active_turn"},
		{"alice", verbs.Turn, map[string]any{"sessionID": session.ID, "content": ""}, http.StatusBadRequest, "invalid_input"},
		{"alice", verbs.Turn, map[string]any{"sessionID": session.ID, "content": "x", "surprise": 1}, http.StatusBadRequest, "invalid_input"},
	} {
		if status, code := invoke(t, srv, tc.who, tc.verb, tc.input, nil); status != tc.status || code != tc.code {
			t.Errorf("%s %s: %d %s, want %d %s", tc.who, tc.verb, status, code, tc.status, tc.code)
		}
	}
	var page struct{ Items []assistant.Session }
	if _, code := invoke(t, srv, "bob", verbs.Sessions, nil, &page); code != "" || len(page.Items) != 0 {
		t.Fatalf("bob listed %+v (%s)", page.Items, code)
	}

	get, _ := http.NewRequest(http.MethodGet, path(srv, verbs.Turn), nil)
	get.Header.Set("X-Test-User", "alice")
	resp, err := http.DefaultClient.Do(get)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET of a verb: %s", resp.Status)
	}
	unknown, _ := http.NewRequest(http.MethodPost, path(srv, "explode"), strings.NewReader(`{"input":null}`))
	unknown.Header.Set("X-Test-User", "alice")
	if resp, err = http.DefaultClient.Do(unknown); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown verb: %s", resp.Status)
	}
	if code := streamStatus(t, srv, "bob", session.ID); code != http.StatusNotFound {
		t.Fatalf("bob's stream: %d", code)
	}
}

func TestContinueVerbRemoved(t *testing.T) {
	if slices.Contains(verbs.Verbs(), "continue") {
		t.Fatalf("verbs.Verbs() still includes removed continue verb: %v", verbs.Verbs())
	}
	var deploys atomic.Int32
	srv := server(t, &script{}, &deploys)
	req, _ := http.NewRequest(http.MethodPost, path(srv, "continue"), strings.NewReader(`{"input":{"sessionID":"s1","turnID":"t1"}}`))
	req.Header.Set("X-Test-User", "alice")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("POST continue verb: got %s, want 404 Not Found", resp.Status)
	}
}

func TestSteerWaitingInputReturns409(t *testing.T) {
	s := &script{steps: []func() llm.Response{
		func() llm.Response {
			return llm.Response{ToolCalls: []runtime.ToolCall{{ID: "ask-1", Name: tools.AskUserName, Arguments: `{"question":"Which env?"}`}}}
		},
		func() llm.Response { return llm.Response{Content: "ok"} },
	}}
	e, err := engine.New(engine.Config{
		Store:    memory.New(),
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: modelruntime.New(modelruntime.Options{NewClient: func([]resolve.Settings) (modelruntime.Client, error) { return s, nil }})},
		Hooks: engine.Hooks{PrepareTurn: func(context.Context, engine.TurnContext) (engine.Plan, error) {
			return engine.Plan{
				Model:   "m",
				Resolve: func(context.Context, string) (resolve.Settings, error) { return resolve.Settings{Model: "m"}, nil },
				Sources: []tools.Source{tools.AskUser()},
			}, nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	handler := verbs.New(verbs.Options{
		Engine: e, AddOn: "agents", Group: group, Version: version, Resource: resource, Kind: "Agent",
		Scope: func(_ context.Context, req virtualworkspace.Request) (assistant.Scope, error) {
			return scope, nil
		},
		Stream: streamOptions,
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
		ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
			Cluster: parts[1], Group: parts[3], Version: parts[4], Resource: parts[5], Name: parts[6], Verb: parts[7],
		})
		ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: r.Header.Get("X-Test-User")})
		handler.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)

	var session assistant.Session
	invoke(t, srv, "alice", verbs.CreateSession, nil, &session)
	var started struct {
		Turn assistant.Turn `json:"turn"`
	}
	invoke(t, srv, "alice", verbs.Turn, map[string]any{"sessionID": session.ID, "content": "deploy"}, &started)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if got, err := e.Wait(ctx, scope.Cluster, started.Turn.ID); err != nil || got.Status != assistant.TurnWaiting {
		t.Fatalf("Wait = %+v (err=%v), want TurnWaiting", got, err)
	}

	status, code := invoke(t, srv, "alice", verbs.Steer, map[string]any{"sessionID": session.ID, "content": "staging"}, nil)
	if status != http.StatusConflict || code != "turn_waiting_input" {
		t.Fatalf("steer while waiting input = %d %s, want 409 turn_waiting_input", status, code)
	}
}

func TestItemsVerbSnapshotAndCursorPagination(t *testing.T) {
	var deploys atomic.Int32
	s := &script{steps: []func() llm.Response{
		func() llm.Response { return llm.Response{Content: "first answer"} },
		func() llm.Response { return llm.Response{Content: "second answer"} },
	}}
	srv := server(t, s, &deploys)

	var session assistant.Session
	if status, code := invoke(t, srv, "alice", verbs.CreateSession, map[string]any{"title": "paging"}, &session); code != "" {
		t.Fatalf("create-session: %d %s", status, code)
	}

	for i, content := range []string{"prompt 1", "prompt 2"} {
		var started struct{ Turn assistant.Turn }
		if status, code := invoke(t, srv, "alice", verbs.Turn, map[string]any{
			"sessionID": session.ID, "content": content, "clientRequestID": fmt.Sprintf("req-%d", i+1),
		}, &started); code != "" {
			t.Fatalf("turn %d: %d %s", i+1, status, code)
		}
		// Wait for each turn to finish before starting the next.
		deadline := time.Now().Add(5 * time.Second)
		for {
			var st struct{ Turn assistant.Turn }
			if status, code := invoke(t, srv, "alice", verbs.TurnStatus, map[string]any{
				"sessionID": session.ID, "turnID": started.Turn.ID,
			}, &st); code != "" {
				t.Fatalf("turn-status %d: %d %s", i+1, status, code)
			}
			if !st.Turn.Status.Active() {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("turn %d timed out", i+1)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	type snapshotResp struct {
		Session  assistant.Session   `json:"session"`
		Items    []assistant.Item    `json:"items"`
		Turns    []assistant.Turn    `json:"turns"`
		Requests []assistant.Request `json:"requests"`
		EventSeq int64               `json:"eventSeq"`
	}

	// Default (no cursor) returns the newest Limit items in ascending seq order.
	var tail snapshotResp
	if status, code := invoke(t, srv, "alice", verbs.Items, map[string]any{"sessionID": session.ID, "limit": 2}, &tail); code != "" {
		t.Fatalf("items tail: %d %s", status, code)
	}
	if len(tail.Items) != 2 || tail.Items[0].Content != "prompt 2" || tail.Items[1].Content != "second answer" || tail.Items[0].Seq >= tail.Items[1].Seq {
		t.Fatalf("default snapshot items = %+v, want [prompt 2, second answer] ascending", tail.Items)
	}
	if tail.Session.ID != session.ID || tail.EventSeq == 0 || len(tail.Turns) == 0 || len(tail.Turns[0].Checkpoint) != 0 {
		t.Fatalf("unexpected snapshot metadata: seq=%d turns=%+v sess=%+v", tail.EventSeq, tail.Turns, tail.Session)
	}

	// Before returns the older page immediately preceding tail.Items[0].Seq in ascending order.
	var older snapshotResp
	if status, code := invoke(t, srv, "alice", verbs.Items, map[string]any{
		"sessionID": session.ID, "before": tail.Items[0].Seq, "limit": 2,
	}, &older); code != "" {
		t.Fatalf("items before: %d %s", status, code)
	}
	if len(older.Items) != 2 || older.Items[0].Content != "prompt 1" || older.Items[1].Content != "first answer" || older.Items[0].Seq >= older.Items[1].Seq {
		t.Fatalf("before items = %+v, want [prompt 1, first answer] ascending", older.Items)
	}

	// After returns the next page in ascending order.
	var newer snapshotResp
	if status, code := invoke(t, srv, "alice", verbs.Items, map[string]any{
		"sessionID": session.ID, "after": older.Items[0].Seq, "limit": 2,
	}, &newer); code != "" {
		t.Fatalf("items after: %d %s", status, code)
	}
	if len(newer.Items) != 2 || newer.Items[0].Content != "first answer" || newer.Items[1].Content != "prompt 2" || newer.Items[0].Seq >= newer.Items[1].Seq {
		t.Fatalf("after items = %+v, want [first answer, prompt 2] ascending", newer.Items)
	}
}

func TestLiveOnlyReasoningStreamsWithoutPersisting(t *testing.T) {
	var deploys atomic.Int32
	s := &script{steps: []func() llm.Response{
		func() llm.Response {
			return llm.Response{Reasoning: "thinking carefully", Content: "final answer"}
		},
	}}
	srv := server(t, s, &deploys)

	var session assistant.Session
	if status, code := invoke(t, srv, "alice", verbs.CreateSession, map[string]any{"title": "live"}, &session); code != "" {
		t.Fatalf("create-session: %d %s", status, code)
	}
	events := subscribe(t, srv, session.ID, 0, "")

	var started struct{ Turn assistant.Turn }
	if _, code := invoke(t, srv, "alice", verbs.Turn, map[string]any{"sessionID": session.ID, "content": "hi"}, &started); code != "" {
		t.Fatalf("turn: %s", code)
	}

	seen := until(t, events, assistant.EventTurnCompleted)
	var sawReasoningDelta bool
	var lastDurableID int64
	for _, ev := range seen {
		if ev.id > 0 {
			if ev.id <= lastDurableID {
				t.Fatalf("durable SSE ids out of order: %d after %d", ev.id, lastDurableID)
			}
			lastDurableID = ev.id
		}
		if ev.event == string(assistant.EventItemDelta) && ev.data.Seq == 0 {
			var p struct {
				Delta string             `json:"delta"`
				Type  assistant.ItemType `json:"type"`
			}
			if json.Unmarshal(ev.data.Data, &p) == nil && p.Type == assistant.ItemReasoning && p.Delta == "thinking carefully" {
				if ev.id != 0 {
					t.Fatalf("ephemeral reasoning SSE frame had non-zero id %d", ev.id)
				}
				sawReasoningDelta = true
			}
		}
	}
	if !sawReasoningDelta {
		t.Fatalf("did not observe live ephemeral reasoning delta in SSE stream: %+v", seen)
	}

	var items struct {
		Items []assistant.Item `json:"items"`
	}
	if _, code := invoke(t, srv, "alice", verbs.Items, map[string]any{"sessionID": session.ID}, &items); code != "" {
		t.Fatalf("items: %s", code)
	}
	for _, it := range items.Items {
		if it.Type == assistant.ItemReasoning {
			t.Fatalf("verbs.Items unexpectedly returned reasoning item: %+v", it)
		}
	}
}

func TestEditSessionVisibilityPromotion(t *testing.T) {
	var deploys atomic.Int32
	srv := server(t, &script{}, &deploys)

	var session assistant.Session
	if status, code := invoke(t, srv, "alice", verbs.CreateSession, map[string]any{"title": "draft"}, &session); code != "" {
		t.Fatalf("create-session: %d %s", status, code)
	}
	if session.Visibility != assistant.VisibilityPrivate {
		t.Fatalf("initial visibility = %q, want private", session.Visibility)
	}

	var edited assistant.Session
	if status, code := invoke(t, srv, "alice", verbs.EditSession, map[string]any{"sessionID": session.ID, "visibility": "shared"}, &edited); code != "" {
		t.Fatalf("edit-session promote: %d %s", status, code)
	}
	if edited.Visibility != assistant.VisibilityShared {
		t.Fatalf("edited visibility = %q, want shared", edited.Visibility)
	}

	if status, code := invoke(t, srv, "alice", verbs.EditSession, map[string]any{"sessionID": session.ID, "visibility": "private"}, nil); status != http.StatusBadRequest || code != "invalid_input" {
		t.Fatalf("demote shared -> private: %d %s, want 400 invalid_input", status, code)
	}
}

func TestSessionsSearchOverTheWire(t *testing.T) {
	var deploys atomic.Int32
	s := &script{steps: []func() llm.Response{
		func() llm.Response { return llm.Response{Content: "Updated PR #1446 in private thread."} },
		func() llm.Response { return llm.Response{Content: "Updated PR #1446 in shared thread."} },
	}}
	srv := server(t, s, &deploys)

	var priv, shared assistant.Session
	if status, code := invoke(t, srv, "alice", verbs.CreateSession, map[string]any{"title": "Private ops", "visibility": "private"}, &priv); code != "" {
		t.Fatalf("create private: %d %s", status, code)
	}
	if status, code := invoke(t, srv, "alice", verbs.CreateSession, map[string]any{"title": "Shared ops", "visibility": "shared"}, &shared); code != "" {
		t.Fatalf("create shared: %d %s", status, code)
	}

	for _, sess := range []assistant.Session{priv, shared} {
		var started struct{ Turn assistant.Turn }
		if status, code := invoke(t, srv, "alice", verbs.Turn, map[string]any{
			"sessionID": sess.ID, "content": "status update please",
		}, &started); code != "" {
			t.Fatalf("turn: %d %s", status, code)
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			var st struct{ Turn assistant.Turn }
			if status, code := invoke(t, srv, "alice", verbs.TurnStatus, map[string]any{
				"sessionID": sess.ID, "turnID": started.Turn.ID,
			}, &st); code != "" {
				t.Fatalf("turn-status: %d %s", status, code)
			}
			if !st.Turn.Status.Active() {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("turn timed out for session %s", sess.ID)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	// Without query, matches is omitted from the wire JSON.
	var rawUnfiltered map[string]json.RawMessage
	if status, code := invoke(t, srv, "alice", verbs.Sessions, map[string]any{}, &rawUnfiltered); code != "" {
		t.Fatalf("unfiltered sessions: %d %s", status, code)
	}
	if _, hasMatches := rawUnfiltered["matches"]; hasMatches {
		t.Fatalf("unfiltered sessions unexpectedly included matches: %s", rawUnfiltered["matches"])
	}

	// Alice sees both sessions matching message content "1446" with snippets.
	var aliceSearch struct {
		Items   []assistant.Session           `json:"items"`
		Matches map[string]store.SessionMatch `json:"matches"`
	}
	if status, code := invoke(t, srv, "alice", verbs.Sessions, map[string]any{"query": "1446"}, &aliceSearch); code != "" {
		t.Fatalf("alice search: %d %s", status, code)
	}
	if len(aliceSearch.Items) != 2 {
		t.Fatalf("alice search returned %d items, want 2: %+v", len(aliceSearch.Items), aliceSearch.Items)
	}
	for _, id := range []string{priv.ID, shared.ID} {
		m, ok := aliceSearch.Matches[id]
		if !ok || m.MatchedIn != "content" || m.ItemSeq <= 0 || m.ItemType != assistant.ItemAgentMessage || !strings.Contains(m.Snippet, "1446") {
			t.Fatalf("alice match[%s] = %+v (ok=%v)", id, m, ok)
		}
	}

	// Bob sees only the shared session when searching for the same term.
	var bobSearch struct {
		Items   []assistant.Session           `json:"items"`
		Matches map[string]store.SessionMatch `json:"matches"`
	}
	if status, code := invoke(t, srv, "bob", verbs.Sessions, map[string]any{"query": "1446"}, &bobSearch); code != "" {
		t.Fatalf("bob search: %d %s", status, code)
	}
	if len(bobSearch.Items) != 1 || bobSearch.Items[0].ID != shared.ID {
		t.Fatalf("bob search returned %+v, want [%s]", bobSearch.Items, shared.ID)
	}
}

func TestSessionsIncludeHiddenOverTheWire(t *testing.T) {
	var deploys atomic.Int32
	srv := server(t, &script{}, &deploys)

	var visible, hidden assistant.Session
	if status, code := invoke(t, srv, "alice", verbs.CreateSession, map[string]any{
		"title": "Visible run", "visibility": "private",
	}, &visible); code != "" {
		t.Fatalf("create visible: %d %s", status, code)
	}
	if status, code := invoke(t, srv, "alice", verbs.CreateSession, map[string]any{
		"title": "Hidden run", "visibility": "private", "settings": map[string]any{"hidden": true},
	}, &hidden); code != "" {
		t.Fatalf("create hidden: %d %s", status, code)
	}

	var defaultPage struct {
		Items []assistant.Session `json:"items"`
	}
	if status, code := invoke(t, srv, "alice", verbs.Sessions, map[string]any{}, &defaultPage); code != "" {
		t.Fatalf("default sessions: %d %s", status, code)
	}
	if len(defaultPage.Items) != 1 || defaultPage.Items[0].ID != visible.ID {
		t.Fatalf("default sessions = %+v, want [%s]", defaultPage.Items, visible.ID)
	}

	var falsePage struct {
		Items []assistant.Session `json:"items"`
	}
	if status, code := invoke(t, srv, "alice", verbs.Sessions, map[string]any{"includeHidden": false}, &falsePage); code != "" {
		t.Fatalf("includeHidden=false sessions: %d %s", status, code)
	}
	if len(falsePage.Items) != 1 || falsePage.Items[0].ID != visible.ID {
		t.Fatalf("includeHidden=false sessions = %+v, want [%s]", falsePage.Items, visible.ID)
	}

	var includedPage struct {
		Items []assistant.Session `json:"items"`
	}
	if status, code := invoke(t, srv, "alice", verbs.Sessions, map[string]any{"includeHidden": true}, &includedPage); code != "" {
		t.Fatalf("includeHidden=true sessions: %d %s", status, code)
	}
	if len(includedPage.Items) != 2 {
		t.Fatalf("includeHidden=true sessions = %+v, want 2 items", includedPage.Items)
	}
	seen := map[string]bool{}
	for _, s := range includedPage.Items {
		seen[s.ID] = true
	}
	if !seen[visible.ID] || !seen[hidden.ID] {
		t.Fatalf("includeHidden=true sessions missing expected IDs: %v", seen)
	}

	// IncludeHidden never bypasses session privacy for another viewer.
	var bobPage struct {
		Items []assistant.Session `json:"items"`
	}
	if status, code := invoke(t, srv, "bob", verbs.Sessions, map[string]any{"includeHidden": true}, &bobPage); code != "" {
		t.Fatalf("bob includeHidden=true sessions: %d %s", status, code)
	}
	if len(bobPage.Items) != 0 {
		t.Fatalf("bob includeHidden=true leaked private sessions: %+v", bobPage.Items)
	}
}

func streamStatus(t *testing.T, srv *httptest.Server, who, sessionID string) int {
	req, _ := http.NewRequest(http.MethodGet, path(srv, verbs.Events)+"?sessionID="+sessionID, nil)
	req.Header.Set("X-Test-User", who)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestItemsCapsSnapshotUnderVerbOutputLimitAndPagesEarlier(t *testing.T) {
	st := memory.New()
	e, err := engine.New(engine.Config{
		Store:    st,
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: modelruntime.New(modelruntime.Options{NewClient: func([]resolve.Settings) (modelruntime.Client, error) { return &script{}, nil }})},
		Hooks: engine.Hooks{PrepareTurn: func(context.Context, engine.TurnContext) (engine.Plan, error) {
			return engine.Plan{Model: "m", Resolve: func(context.Context, string) (resolve.Settings, error) { return resolve.Settings{Model: "m"}, nil }}, nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	handler := verbs.New(verbs.Options{
		Engine: e, AddOn: "agents", Group: group, Version: version, Resource: resource, Kind: "Agent",
		Scope: func(_ context.Context, req virtualworkspace.Request) (assistant.Scope, error) {
			if req.Name != scope.Owner {
				return assistant.Scope{}, store.ErrNotFound
			}
			return scope, nil
		},
		Stream: streamOptions,
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
		ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
			Cluster: parts[1], Group: parts[3], Version: parts[4], Resource: parts[5], Name: parts[6], Verb: parts[7],
		})
		ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: r.Header.Get("X-Test-User")})
		handler.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)

	var session assistant.Session
	if status, code := invoke(t, srv, "alice", verbs.CreateSession, map[string]any{"title": "huge"}, &session); code != "" {
		t.Fatalf("create-session: %d %s", status, code)
	}
	// Seed 10 items x 600 KiB (~6 MiB > 4 MiB verb output limit).
	bigPayload := strings.Repeat("a", 600<<10)
	for i := range 10 {
		if _, err := st.AppendItem(context.Background(), assistant.Item{
			Cluster:   scope.Cluster,
			SessionID: session.ID,
			ID:        fmt.Sprintf("big-%d", i+1),
			Type:      assistant.ItemToolCall,
			Status:    assistant.ItemCompleted,
			Content:   bigPayload,
		}); err != nil {
			t.Fatal(err)
		}
	}

	type snapResp struct {
		Items      []assistant.Item `json:"items"`
		HasEarlier bool             `json:"hasEarlier"`
		Truncated  bool             `json:"truncated"`
	}
	var tail snapResp
	if status, code := invoke(t, srv, "alice", verbs.Items, map[string]any{"sessionID": session.ID, "limit": 200}, &tail); status != http.StatusOK || code != "" {
		t.Fatalf("items tail: status=%d code=%s", status, code)
	}
	if !tail.HasEarlier || !tail.Truncated {
		t.Fatalf("expected hasEarlier=true truncated=true, got %+v", tail)
	}
	if len(tail.Items) == 0 || len(tail.Items) >= 10 {
		t.Fatalf("expected trimmed subset of items, got %d", len(tail.Items))
	}
	if tail.Items[len(tail.Items)-1].Seq != 10 {
		t.Fatalf("expected newest item seq 10, got %d", tail.Items[len(tail.Items)-1].Seq)
	}

	var earlier snapResp
	if status, code := invoke(t, srv, "alice", verbs.Items, map[string]any{
		"sessionID": session.ID, "before": tail.Items[0].Seq, "limit": 200,
	}, &earlier); status != http.StatusOK || code != "" {
		t.Fatalf("items earlier: status=%d code=%s", status, code)
	}
	if len(earlier.Items) == 0 || earlier.Items[len(earlier.Items)-1].Seq != tail.Items[0].Seq-1 {
		t.Fatalf("expected contiguous earlier page ending at %d, got %+v", tail.Items[0].Seq-1, len(earlier.Items))
	}
}

type failingParkedCancelRuntime struct {
	err error
}

func (f failingParkedCancelRuntime) Name() string            { return "fake-harness" }
func (f failingParkedCancelRuntime) NeedsRemoteCancel() bool { return true }
func (f failingParkedCancelRuntime) Start(_ context.Context, _ runtime.Turn, _ runtime.Input, _ runtime.Sink) (runtime.Outcome, error) {
	return runtime.Outcome{
		Status: runtime.StatusParked,
		Parked: &runtime.Parked{
			Kind:   assistant.RequestInput,
			CallID: "ask-1",
			Prompt: "Which env?",
			State:  json.RawMessage(`{"epoch":1}`),
		},
	}, nil
}
func (f failingParkedCancelRuntime) Resume(_ context.Context, _ runtime.Turn, _ runtime.Resumption, _ runtime.Sink) (runtime.Outcome, error) {
	return runtime.Outcome{}, errors.New("unexpected resume")
}
func (f failingParkedCancelRuntime) Stop(_ context.Context, _ runtime.Turn) error { return nil }
func (f failingParkedCancelRuntime) CancelParked(_ context.Context, _ runtime.Turn, _ json.RawMessage, _ runtime.Input) error {
	return f.err
}

func TestClassifyCancelParkedReturns503(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "edge offline", err: errors.New("edge offline")},
		{name: "cancel deadline exceeded", err: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := memory.New()
			e, err := engine.New(engine.Config{
				Store:    st,
				Runtimes: map[string]runtime.Runtime{"fake-harness": failingParkedCancelRuntime{err: tc.err}},
				Hooks: engine.Hooks{PrepareTurn: func(context.Context, engine.TurnContext) (engine.Plan, error) {
					return engine.Plan{
						Runtime: "fake-harness",
						Model:   "m",
						Resolve: func(context.Context, string) (resolve.Settings, error) { return resolve.Settings{Model: "m"}, nil },
					}, nil
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(e.Close)
			handler := verbs.New(verbs.Options{
				Engine: e, AddOn: "agents", Group: group, Version: version, Resource: resource, Kind: "Agent",
				Scope: func(_ context.Context, req virtualworkspace.Request) (assistant.Scope, error) {
					if req.Name != scope.Owner {
						return assistant.Scope{}, store.ErrNotFound
					}
					return scope, nil
				},
				Stream: streamOptions,
			})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
				ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
					Cluster: parts[1], Group: parts[3], Version: parts[4], Resource: parts[5], Name: parts[6], Verb: parts[7],
				})
				ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: r.Header.Get("X-Test-User")})
				handler.ServeHTTP(w, r.WithContext(ctx))
			}))
			t.Cleanup(srv.Close)

			var session assistant.Session
			if status, code := invoke(t, srv, "alice", verbs.CreateSession, map[string]any{"title": "cancel-parked", "runtime": "fake-harness"}, &session); status != http.StatusOK || code != "" {
				t.Fatalf("create-session: %d %s", status, code)
			}
			var started struct {
				Turn assistant.Turn `json:"turn"`
			}
			if status, code := invoke(t, srv, "alice", verbs.Turn, map[string]any{"sessionID": session.ID, "content": "deploy", "clientRequestID": "r1"}, &started); status != http.StatusOK || code != "" {
				t.Fatalf("turn 1: %d %s", status, code)
			}
			waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if waited, err := e.Wait(waitCtx, scope.Cluster, started.Turn.ID); err != nil || waited.Status != assistant.TurnWaiting {
				t.Fatalf("wait t1: status=%s err=%v", waited.Status, err)
			}
			status, code := invoke(t, srv, "alice", verbs.Turn, map[string]any{"sessionID": session.ID, "content": "prod", "clientRequestID": "r2"}, nil)
			if status != http.StatusServiceUnavailable || code != "cancel_parked_failed" {
				t.Fatalf("supersede turn status=%d code=%q, want 503 cancel_parked_failed", status, code)
			}
		})
	}
}
