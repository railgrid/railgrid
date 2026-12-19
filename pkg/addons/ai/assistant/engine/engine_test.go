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

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	llm "github.com/railgrid/railgrid/pkg/addons/ai/assistant/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/postgres"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/postgres/pgtest"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
)

// step is one scripted model response.
type step func(ctx context.Context, req llm.Request, on func(llm.Delta)) (llm.Response, error)

type script struct {
	mu    sync.Mutex
	steps []step
	reqs  []llm.Request
}

func (s *script) add(steps ...step) {
	s.mu.Lock()
	s.steps = append(s.steps, steps...)
	s.mu.Unlock()
}

func (s *script) requests() []llm.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]llm.Request(nil), s.reqs...)
}

func (s *script) Stream(ctx context.Context, req llm.Request, on func(llm.Delta)) (llm.Response, error) {
	s.mu.Lock()
	s.reqs = append(s.reqs, req)
	if len(s.steps) == 0 {
		s.mu.Unlock()
		return llm.Response{}, errors.New("script exhausted")
	}
	next := s.steps[0]
	s.steps = s.steps[1:]
	s.mu.Unlock()
	resp, err := next(ctx, req, on)
	resp.Usage = assistant.Usage{InputTokens: 5, OutputTokens: 2, Completeness: assistant.UsageComplete, CostBasis: assistant.CostCatalogEstimate}
	return resp, err
}

func (s *script) ContextWindow() int64 { return 0 }

func say(text string) step {
	return func(_ context.Context, _ llm.Request, on func(llm.Delta)) (llm.Response, error) {
		on(llm.Delta{Text: text})
		return llm.Response{Content: text}, nil
	}
}

func call(id, name, args string) step {
	return func(context.Context, llm.Request, func(llm.Delta)) (llm.Response, error) {
		return llm.Response{ToolCalls: []runtime.ToolCall{{ID: id, Name: name, Arguments: args}}}, nil
	}
}

// block waits for release, or for the turn's context to end.
func block(release <-chan struct{}, then step) step {
	return func(ctx context.Context, req llm.Request, on func(llm.Delta)) (llm.Response, error) {
		select {
		case <-release:
			return then(ctx, req, on)
		case <-ctx.Done():
			return llm.Response{}, ctx.Err()
		}
	}
}

type harness struct {
	t      *testing.T
	store  store.Store
	script *script
	a, b   *Engine
	scope  assistant.Scope
	runs   map[string]*atomic.Int32
	gate   chan struct{}
}

var (
	alice = assistant.Viewer{User: "alice"}
	bob   = assistant.Viewer{User: "bob"}
)

// newStore is the store each test runs on; TestOnPostgres swaps it.
var newStore = func(*testing.T) store.Store { return memory.New() }

// TestOnPostgres runs the engine's tests on Postgres, where leases, the
// revision CAS and watches go through the database.
func TestOnPostgres(t *testing.T) {
	newStore = func(t *testing.T) store.Store {
		s := pgtest.New(t, postgres.Options{})
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	defer func() { newStore = func(*testing.T) store.Store { return memory.New() } }()
	for name, test := range map[string]func(*testing.T){
		"TurnCompletesAndIsJournaled":      TestTurnCompletesAndIsJournaled,
		"SingleActiveTurnAndIdempotent":    TestSingleActiveTurnAndIdempotentStart,
		"InterruptFromAnotherEngine":       TestInterruptFromAnotherEngine,
		"ParkRespondCompleteAcrossEngines": TestParkRespondCompleteAcrossEngines,
		"RecoverAfterWorkerDies":           TestRecoverAfterWorkerDies,
		"SteerReachesTheRunningTurn":       TestSteerReachesTheRunningTurn,
		"TurnCarriesItsAttachments":        TestATurnCarriesItsAttachments,
	} {
		t.Run(name, test)
	}
}

func newHarness(t *testing.T, policy Policy) *harness {
	t.Helper()
	h := &harness{
		t: t, store: newStore(t), script: &script{},
		scope: assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "helper", OwnerUID: "uid-1"},
		runs:  map[string]*atomic.Int32{"look": {}, "deploy": {}, "slow": {}},
		gate:  make(chan struct{}),
	}
	exec := func(name string) func(context.Context, json.RawMessage) (string, error) {
		return func(ctx context.Context, args json.RawMessage) (string, error) {
			h.runs[name].Add(1)
			if name == "look" {
				tools.Record(ctx, tools.Receipt{Sources: []mcpsources.Reference{lookedAt}})
			}
			if name == "slow" {
				select {
				case <-h.gate:
				case <-ctx.Done():
					return "", ctx.Err()
				}
			}
			return name + " did " + string(args), nil
		}
	}
	toolset := []tools.Tool{
		{Name: "look", Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: exec("look")},
		{Name: "deploy", Effect: assistant.ToolWrite, Approval: tools.ApprovalOnRequest, Exec: exec("deploy")},
		{Name: "slow", Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: exec("slow")},
	}
	ask, _ := tools.AskUser().Open(context.Background(), tools.TurnInfo{})
	toolset = append(toolset, ask.Tools...)
	engine := func(worker string) *Engine {
		rt := modelruntime.New(modelruntime.Options{NewClient: func([]resolve.Settings) (modelruntime.Client, error) { return h.script, nil }})
		e, err := New(Config{
			Store: h.store, Worker: worker, LeaseTTL: 300 * time.Millisecond, CoalesceInterval: 20 * time.Millisecond,
			Runtimes: map[string]runtime.Runtime{modelruntime.Name: rt},
			Hooks: Hooks{
				Policy: func(assistant.Scope) Policy { return policy },
				PrepareTurn: func(_ context.Context, tc TurnContext) (Plan, error) {
					return Plan{
						Model: "m",
						Resolve: func(_ context.Context, name string) (resolve.Settings, error) {
							return resolve.Settings{Model: name}, nil
						},
						System:  []string{"you are " + tc.Session.Scope.Owner},
						Sources: []tools.Source{tools.Static(toolset...)},
					}, nil
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(e.Close)
		return e
	}
	h.a, h.b = engine("a"), engine("b")
	return h
}

func (h *harness) ctx() context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	h.t.Cleanup(cancel)
	return ctx
}

func (h *harness) session(e *Engine, v assistant.Viewer) assistant.Session {
	h.t.Helper()
	s, err := e.CreateSession(h.ctx(), h.scope, v, SessionSpec{Title: "t"})
	if err != nil {
		h.t.Fatal(err)
	}
	return s
}

func (h *harness) start(e *Engine, s assistant.Session, content, clientID string) assistant.Turn {
	h.t.Helper()
	turn, err := e.StartTurn(h.ctx(), h.scope, alice, s.ID, TurnRequest{Content: content, ClientRequestID: clientID})
	if err != nil {
		h.t.Fatal(err)
	}
	return turn
}

func (h *harness) wait(turn assistant.Turn, want assistant.TurnStatus) assistant.Turn {
	h.t.Helper()
	got, err := h.a.Wait(h.ctx(), h.scope.Cluster, turn.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	if got.Status != want {
		h.t.Fatalf("turn is %s (error %s), want %s", got.Status, got.Error, want)
	}
	// The journal says so just after the turn does.
	event := assistant.EventType("turn." + string(want))
	waitFor(h.t, func() bool {
		events, _ := h.store.ListEvents(h.ctx(), h.scope.Cluster, got.SessionID, 0, store.MaxLimit)
		for _, e := range events {
			if e.Type == event && e.TurnID == got.ID {
				return true
			}
		}
		return false
	})
	return got
}

func (h *harness) events(s assistant.Session) []assistant.Event {
	h.t.Helper()
	events, err := h.store.ListEvents(h.ctx(), h.scope.Cluster, s.ID, 0, store.MaxLimit)
	if err != nil {
		h.t.Fatal(err)
	}
	return events
}

func types(events []assistant.Event) string {
	var out []string
	for _, e := range events {
		out = append(out, string(e.Type))
	}
	return strings.Join(out, " ")
}

func TestTurnCompletesAndIsJournaled(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("1", "look", `{"at":"x"}`), say("all good"))
	s := h.session(h.a, alice)
	started := h.start(h.a, s, "check x", "")
	if started.Status != assistant.TurnRunning || started.StartedAt.IsZero() {
		t.Fatalf("started turn %+v: want running with startedAt", started)
	}
	turn := h.wait(started, assistant.TurnCompleted)
	if answer(turn) != "all good" || turn.Usage.InputTokens != 10 || turn.StartedAt.IsZero() || turn.FinishedAt.IsZero() {
		t.Fatalf("turn %+v", turn)
	}
	events := h.events(s)
	got := types(events)
	want := "session.created turn.started item.completed item.completed item.started item.completed item.started item.completed usage turn.completed"
	if got != want {
		t.Fatalf("journal\n got %s\nwant %s", got, want)
	}
	var turnStartedPayload struct {
		Turn assistant.Turn `json:"turn"`
	}
	if err := json.Unmarshal(events[1].Data, &turnStartedPayload); err != nil {
		t.Fatalf("unmarshal turn.started: %v", err)
	}
	if turnStartedPayload.Turn.Status != assistant.TurnRunning || turnStartedPayload.Turn.StartedAt.IsZero() {
		t.Fatalf("turn.started payload %+v: want running with startedAt", turnStartedPayload.Turn)
	}
	items, _ := h.a.Items(h.ctx(), h.scope, alice, s.ID, store.ListOptions{})
	if len(items) != 4 || items[1].Type != assistant.ItemAgentMessage || items[1].Phase != assistant.PhaseCommentary ||
		items[2].Type != assistant.ItemToolCall || items[2].Content != `look did {"at":"x"}` || items[3].Phase != assistant.PhaseFinal {
		t.Fatalf("items %+v", items)
	}
	if req := h.script.requests()[0]; req.System[0] != "you are helper" || len(req.Tools) != 4 {
		t.Fatalf("first request %+v", req)
	}

	// The next turn sees the first as conversation, its call paired.
	h.script.add(say("again"))
	h.wait(h.start(h.a, s, "and now?", ""), assistant.TurnCompleted)
	msgs := h.script.requests()[2].Messages
	if len(msgs) != 5 || msgs[1].ToolCalls[0].ID != "1" || msgs[2].ToolCallID != "1" || msgs[4].Content != "and now?" {
		t.Fatalf("second turn's conversation %+v", msgs)
	}
}

func TestSingleActiveTurnAndIdempotentStart(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	release := make(chan struct{})
	h.script.add(block(release, say("done")))
	s := h.session(h.a, alice)
	first := h.start(h.a, s, "go", "req-1")
	again := h.start(h.b, s, "go", "req-1")
	if again.ID != first.ID {
		t.Fatalf("a retried start made turn %s, not %s", again.ID, first.ID)
	}
	if _, err := h.b.StartTurn(h.ctx(), h.scope, alice, s.ID, TurnRequest{Content: "other", ClientRequestID: "req-2"}); !errors.Is(err, store.ErrTurnActive) {
		t.Fatalf("second active turn: %v", err)
	}
	close(release)
	h.wait(first, assistant.TurnCompleted)
	if n := len(h.script.requests()); n != 1 {
		t.Fatalf("%d model requests for one turn", n)
	}
}

func TestInterruptFromAnotherEngine(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(block(make(chan struct{}), say("never")))
	s := h.session(h.a, alice)
	turn := h.start(h.a, s, "go", "")
	waitFor(t, func() bool { return len(h.script.requests()) == 1 })
	if _, err := h.b.Interrupt(h.ctx(), h.scope, alice, s.ID, ""); err != nil {
		t.Fatal(err)
	}
	h.wait(turn, assistant.TurnInterrupted)
	if got := types(h.events(s)); !strings.HasSuffix(got, "turn.interrupted") {
		t.Fatalf("journal %s", got)
	}
	if _, err := h.a.Interrupt(h.ctx(), h.scope, alice, s.ID, ""); !errors.Is(err, ErrNoActiveTurn) {
		t.Fatalf("interrupt with nothing running: %v", err)
	}
}

func TestParkRespondCompleteAcrossEngines(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("d1", "deploy", `{"env":"prod"}`), say("deployed"))
	s := h.session(h.a, alice)
	turn := h.wait(h.start(h.a, s, "deploy it", ""), assistant.TurnWaiting)
	waitFor(t, func() bool {
		got, err := h.store.GetTurn(h.ctx(), h.scope.Cluster, turn.ID)
		return err == nil && got.LeaseOwner == ""
	})
	pending, err := h.b.Requests(h.ctx(), h.scope, alice, s.ID, assistant.RequestPending)
	if err != nil || len(pending) != 1 || pending[0].Kind != assistant.RequestApproval || pending[0].CallID != "d1" {
		t.Fatalf("pending %+v: %v", pending, err)
	}
	if h.runs["deploy"].Load() != 0 {
		t.Fatal("deploy ran before approval")
	}
	if _, err := h.b.Respond(h.ctx(), h.scope, bob, s.ID, pending[0].ID, Response{Approved: true}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("bob answered alice's private session: %v", err)
	}
	if _, err := h.b.Respond(h.ctx(), h.scope, alice, s.ID, pending[0].ID, Response{Approved: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.a.Respond(h.ctx(), h.scope, alice, s.ID, pending[0].ID, Response{Approved: false}); !errors.Is(err, store.ErrAlreadyResolved) {
		t.Fatalf("second answer: %v", err)
	}
	done := h.wait(turn, assistant.TurnCompleted)
	if answer(done) != "deployed" || h.runs["deploy"].Load() != 1 {
		t.Fatalf("turn %+v after %d deploys", done, h.runs["deploy"].Load())
	}
	got := types(h.events(s))
	for _, want := range []string{"approval.requested", "turn.waiting", "approval.resolved", "turn.running", "turn.completed"} {
		if !strings.Contains(got, want) {
			t.Fatalf("journal %s lacks %s", got, want)
		}
	}
	if strings.Index(got, "approval.resolved") > strings.Index(got, "turn.running") ||
		strings.Index(got, "turn.running") > strings.Index(got, "turn.completed") {
		t.Fatalf("expected approval.resolved -> turn.running -> turn.completed in %q", got)
	}
}

func TestAskUser(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("q", tools.AskUserName, `{"question":"which env?"}`), func(_ context.Context, req llm.Request, _ func(llm.Delta)) (llm.Response, error) {
		return llm.Response{Content: "using " + req.Messages[len(req.Messages)-1].Content}, nil
	})
	s := h.session(h.a, alice)
	turn := h.wait(h.start(h.a, s, "deploy", ""), assistant.TurnWaiting)
	pending, _ := h.a.Requests(h.ctx(), h.scope, alice, s.ID, assistant.RequestPending)
	if len(pending) != 1 || pending[0].Kind != assistant.RequestInput || pending[0].Prompt != "which env?" {
		t.Fatalf("pending %+v", pending)
	}
	if _, err := h.a.Respond(h.ctx(), h.scope, alice, s.ID, pending[0].ID, Response{Answer: "staging"}); err != nil {
		t.Fatal(err)
	}
	if done := h.wait(turn, assistant.TurnCompleted); answer(done) != "using staging" {
		t.Fatalf("turn %+v", done)
	}
}

// TestRecoverAfterWorkerDies closes the Engine running a turn mid-request;
// the other recovers it from the checkpoint once the lease lapses, without
// running the settled call again.
func TestRecoverAfterWorkerDies(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("w", "deploy", `{}`), block(make(chan struct{}), say("never")), say("recovered"))
	s := h.session(h.a, alice)
	turn := h.start(h.a, s, "go", "")
	h.wait(turn, assistant.TurnWaiting)
	pending, _ := h.a.Requests(h.ctx(), h.scope, alice, s.ID, assistant.RequestPending)
	if _, err := h.a.Respond(h.ctx(), h.scope, alice, s.ID, pending[0].ID, Response{Approved: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(h.script.requests()) == 2 })
	h.a.Close()
	if got, _ := h.store.GetTurn(h.ctx(), h.scope.Cluster, turn.ID); got.Status != assistant.TurnRunning {
		t.Fatalf("a closing engine wrote its turn as %s", got.Status)
	}
	if n, err := h.b.Recover(h.ctx(), 10); err != nil || n != 0 {
		t.Fatalf("recovered %d turns with the lease still held: %v", n, err)
	}
	time.Sleep(400 * time.Millisecond)
	if n, err := h.b.Recover(h.ctx(), 10); err != nil || n != 1 {
		t.Fatalf("recovered %d turns: %v", n, err)
	}
	done, err := h.b.Wait(h.ctx(), h.scope.Cluster, turn.ID)
	if err != nil || done.Status != assistant.TurnCompleted || answer(done) != "recovered" {
		t.Fatalf("turn %+v: %v", done, err)
	}
	if h.runs["deploy"].Load() != 1 {
		t.Fatalf("deploy ran %d times", h.runs["deploy"].Load())
	}
	last := h.script.requests()[2].Messages
	if last[len(last)-1].Role != runtime.RoleTool || last[len(last)-1].Content != "deploy did {}" {
		t.Fatalf("recovered conversation %+v", last)
	}
}

// slowly takes d before it answers, as a slow model does.
func slowly(d time.Duration, then step) step {
	return func(ctx context.Context, req llm.Request, on func(llm.Delta)) (llm.Response, error) {
		select {
		case <-time.After(d):
			return then(ctx, req, on)
		case <-ctx.Done():
			return llm.Response{}, ctx.Err()
		}
	}
}

// TestWorkedTimeSurvivesARestart: an Engine that closes mid-turn has saved
// the work done so far, and the Engine that recovers the turn adds its own,
// not the gap between them.
func TestWorkedTimeSurvivesARestart(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	const slow, gap = 300 * time.Millisecond, 400 * time.Millisecond
	h.script.add(slowly(slow, call("l", "look", `{}`)), block(make(chan struct{}), say("never")), say("recovered"))
	s := h.session(h.a, alice)
	turn := h.start(h.a, s, "go", "")
	waitFor(t, func() bool { return len(h.script.requests()) == 2 })
	saved, err := h.store.GetTurn(h.ctx(), h.scope.Cluster, turn.ID)
	if err != nil || saved.WorkedMS < slow.Milliseconds() {
		t.Fatalf("mid-turn the turn has saved %dms of work: %v", saved.WorkedMS, err)
	}
	h.a.Close()
	time.Sleep(gap)
	if n, err := h.b.Recover(h.ctx(), 10); err != nil || n != 1 {
		t.Fatalf("recovered %d turns: %v", n, err)
	}
	done, err := h.b.Wait(h.ctx(), h.scope.Cluster, turn.ID)
	if err != nil || done.Status != assistant.TurnCompleted || answer(done) != "recovered" {
		t.Fatalf("turn %+v: %v", done, err)
	}
	if done.WorkedMS < saved.WorkedMS || done.WorkedMS >= (slow+gap).Milliseconds() {
		t.Fatalf("the recovered turn worked %dms, want at least the %dms saved before the restart and without the %s gap", done.WorkedMS, saved.WorkedMS, gap)
	}
}

// TestWaitingIsNotWork: the time a turn waits on an approval is not work.
func TestWaitingIsNotWork(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	const slow, wait = 100 * time.Millisecond, 400 * time.Millisecond
	h.script.add(slowly(slow, call("d1", "deploy", `{}`)), say("deployed"))
	s := h.session(h.a, alice)
	turn := h.wait(h.start(h.a, s, "deploy it", ""), assistant.TurnWaiting)
	time.Sleep(wait)
	pending, err := h.a.Requests(h.ctx(), h.scope, alice, s.ID, assistant.RequestPending)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending %+v: %v", pending, err)
	}
	if _, err := h.a.Respond(h.ctx(), h.scope, alice, s.ID, pending[0].ID, Response{Approved: true}); err != nil {
		t.Fatal(err)
	}
	done := h.wait(turn, assistant.TurnCompleted)
	if done.WorkedMS < slow.Milliseconds() || done.WorkedMS >= (slow+wait).Milliseconds() {
		t.Fatalf("the turn worked %dms, want at least %s and without the %s wait", done.WorkedMS, slow, wait)
	}
}

func TestSteerReachesTheRunningTurn(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("s", "slow", `{}`), func(_ context.Context, req llm.Request, _ func(llm.Delta)) (llm.Response, error) {
		return llm.Response{Content: "heard: " + req.Messages[len(req.Messages)-1].Content}, nil
	})
	s := h.session(h.a, alice)
	turn := h.start(h.a, s, "start", "")
	waitFor(t, func() bool { return h.runs["slow"].Load() == 1 })
	if _, err := h.b.Steer(h.ctx(), h.scope, alice, s.ID, SteerRequest{Content: "also b"}); err != nil {
		t.Fatal(err)
	}
	close(h.gate)
	if done := h.wait(turn, assistant.TurnCompleted); answer(done) != "heard: also b" {
		t.Fatalf("turn %+v", done)
	}
	if _, err := h.a.Steer(h.ctx(), h.scope, alice, s.ID, SteerRequest{Content: "late"}); !errors.Is(err, ErrNoActiveTurn) {
		t.Fatalf("steer with no turn: %v", err)
	}
}

func TestContinue(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(say("part one"), say("part two"))
	s := h.session(h.a, alice)
	first := h.wait(h.start(h.a, s, "write", ""), assistant.TurnCompleted)
	next, err := h.b.Continue(h.ctx(), h.scope, alice, s.ID, ContinueRequest{TurnID: first.ID})
	if err != nil {
		t.Fatal(err)
	}
	if next.Status != assistant.TurnRunning || next.StartedAt.IsZero() {
		t.Fatalf("continued turn %+v: want running with startedAt", next)
	}
	done := h.wait(next, assistant.TurnCompleted)
	events := h.events(s)
	if done.ParentTurnID != first.ID || !strings.Contains(types(events), "turn.continued") {
		t.Fatalf("continued turn %+v", done)
	}
	foundContinued := false
	for _, ev := range events {
		if ev.Type != assistant.EventTurnContinued {
			continue
		}
		var payload struct {
			Turn assistant.Turn `json:"turn"`
		}
		if err := json.Unmarshal(ev.Data, &payload); err != nil {
			t.Fatalf("unmarshal turn.continued: %v", err)
		}
		if payload.Turn.Status != assistant.TurnRunning {
			t.Fatalf("turn.continued status %q, want running", payload.Turn.Status)
		}
		foundContinued = true
	}
	if !foundContinued {
		t.Fatal("turn.continued event not found")
	}
	if msgs := h.script.requests()[1].Messages; msgs[len(msgs)-1].Content != continuePrompt {
		t.Fatalf("continue sent %+v", msgs)
	}
}

func TestSharedSessionPolicy(t *testing.T) {
	h := newHarness(t, Policy{
		Visibility: assistant.VisibilityShared,
		MayAct:     func(v assistant.Viewer, _ assistant.Session) bool { return v.User == "alice" || v.System },
	})
	s := h.session(h.a, bob)
	if s.Visibility != assistant.VisibilityShared {
		t.Fatalf("session %+v", s)
	}
	if _, err := h.a.Session(h.ctx(), h.scope, alice, s.ID); err != nil {
		t.Fatalf("alice cannot see a shared session: %v", err)
	}
	if _, err := h.a.StartTurn(h.ctx(), h.scope, bob, s.ID, TurnRequest{Content: "hi"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("bob acted against the policy: %v", err)
	}
	h.script.add(say("hello"))
	turn, err := h.a.StartTurn(h.ctx(), h.scope, alice, s.ID, TurnRequest{Content: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	h.wait(turn, assistant.TurnCompleted)
}

func TestVisibilityPromotionAndGuards(t *testing.T) {
	var hookBefore, hookAfter assistant.Visibility
	var hookCalls int
	h := newHarness(t, Policy{
		Visibility: assistant.VisibilityPrivate,
		MayAct: func(v assistant.Viewer, s assistant.Session) bool {
			return v.System || (v.User != "" && (s.Visibility == assistant.VisibilityShared || v.User == s.CreatedBy))
		},
	})
	h.a.cfg.Hooks.OnSessionEdited = func(_ context.Context, _ assistant.Viewer, before, after assistant.Session, _ store.SessionUpdate) error {
		hookCalls++
		hookBefore, hookAfter = before.Visibility, after.Visibility
		return nil
	}

	s := h.session(h.a, alice)
	if s.Visibility != assistant.VisibilityPrivate {
		t.Fatalf("initial visibility = %q, want private", s.Visibility)
	}
	shared := assistant.VisibilityShared
	priv := assistant.VisibilityPrivate

	// Non-creator cannot see a private session, so promotion returns ErrNotFound.
	if _, err := h.a.EditSession(h.ctx(), h.scope, bob, s.ID, store.SessionUpdate{Visibility: &shared}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("bob promoting private session = %v, want ErrNotFound", err)
	}

	// Creator promotes private -> shared.
	promoted, err := h.a.EditSession(h.ctx(), h.scope, alice, s.ID, store.SessionUpdate{Visibility: &shared})
	if err != nil || promoted.Visibility != assistant.VisibilityShared {
		t.Fatalf("promote = %+v, %v", promoted, err)
	}
	if hookCalls != 1 || hookBefore != assistant.VisibilityPrivate || hookAfter != assistant.VisibilityShared {
		t.Fatalf("hook = (%d, %q -> %q)", hookCalls, hookBefore, hookAfter)
	}
	var updatedEvt bool
	for _, ev := range h.events(s) {
		if ev.Type == assistant.EventSessionUpdated {
			updatedEvt = true
		}
	}
	if !updatedEvt {
		t.Fatal("expected session.updated event after visibility promotion")
	}

	// Demoting shared -> private is refused.
	if _, err := h.a.EditSession(h.ctx(), h.scope, alice, s.ID, store.SessionUpdate{Visibility: &priv}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("demote shared -> private = %v, want ErrInvalid", err)
	}

	// Non-creator who can act on a shared session cannot change visibility.
	other := h.session(h.a, alice)
	if _, err := h.a.EditSession(h.ctx(), h.scope, alice, other.ID, store.SessionUpdate{Visibility: &shared}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.a.EditSession(h.ctx(), h.scope, bob, other.ID, store.SessionUpdate{Visibility: &priv}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("bob changing visibility on shared session = %v, want ErrForbidden", err)
	}

	// ForbidShared rejects both create and edit to shared.
	strict := newHarness(t, Policy{Visibility: assistant.VisibilityPrivate, ForbidShared: true})
	if _, err := strict.a.CreateSession(strict.ctx(), strict.scope, alice, SessionSpec{Visibility: assistant.VisibilityShared}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("strict create shared = %v, want ErrInvalid", err)
	}
	strictSess := strict.session(strict.a, alice)
	if _, err := strict.a.EditSession(strict.ctx(), strict.scope, alice, strictSess.ID, store.SessionUpdate{Visibility: &shared}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("strict promote shared = %v, want ErrInvalid", err)
	}
}

func TestContinueEnforcesSessionAccessBeforeTurnLookup(t *testing.T) {
	h := newHarness(t, Policy{
		Visibility: assistant.VisibilityPrivate,
		MayAct: func(v assistant.Viewer, s assistant.Session) bool {
			return v.System || (v.User != "" && (s.Visibility == assistant.VisibilityShared || v.User == s.CreatedBy))
		},
	})
	s := h.session(h.a, alice)
	release := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	h.script.add(block(release, say("done")))
	turn, err := h.a.StartTurn(h.ctx(), h.scope, alice, s.ID, TurnRequest{Content: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		got, err := h.store.GetTurn(h.ctx(), h.scope.Cluster, turn.ID)
		return err == nil && got.Status == assistant.TurnRunning
	})

	// Bob cannot see Alice's private session, so Continue must fail with ErrNotFound
	// rather than checking turn active status and leaking ErrTurnActive.
	if _, err := h.a.Continue(h.ctx(), h.scope, bob, s.ID, ContinueRequest{TurnID: turn.ID}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("bob Continue on private active turn = %v, want store.ErrNotFound", err)
	}
	close(release)
	h.wait(turn, assistant.TurnCompleted)
}

func TestDeltasAreCoalesced(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.a.cfg.CoalesceBytes, h.a.cfg.CoalesceInterval = 8, time.Hour
	var deltas []assistant.Event
	var s assistant.Session
	h.script.add(func(ctx context.Context, _ llm.Request, on func(llm.Delta)) (llm.Response, error) {
		for range 5 {
			on(llm.Delta{Text: "abc"})
		}
		events, _ := h.store.ListEvents(ctx, h.scope.Cluster, s.ID, 0, store.MaxLimit)
		for _, e := range events {
			if e.Type == assistant.EventItemDelta {
				deltas = append(deltas, e)
			}
		}
		return llm.Response{Content: strings.Repeat("abc", 5)}, nil
	})
	s = h.session(h.a, alice)
	h.wait(h.start(h.a, s, "talk", ""), assistant.TurnCompleted)
	if len(deltas) != 1 || string(deltas[0].Data) != `{"delta":"abcabcabc"}` {
		t.Fatalf("delta events %+v", deltas)
	}
	for _, e := range h.events(s) {
		if e.Type == assistant.EventItemDelta {
			t.Fatalf("delta events survived their item's completion")
		}
	}
}

type eventSpyStore struct {
	store.Store
	mu          sync.Mutex
	appended    []assistant.EventType
	onLease     func()
	failTurnEvt error
	failItemEvt error
}

func (s *eventSpyStore) AcquireLease(ctx context.Context, cluster, turnID, owner string, ttl time.Duration) (assistant.Turn, error) {
	t, err := s.Store.AcquireLease(ctx, cluster, turnID, owner, ttl)
	if err == nil && s.onLease != nil {
		s.onLease()
	}
	return t, err
}

func (s *eventSpyStore) AppendEvent(ctx context.Context, event assistant.Event) (assistant.Event, error) {
	s.mu.Lock()
	s.appended = append(s.appended, event.Type)
	failTurnErr := s.failTurnEvt
	failItemErr := s.failItemEvt
	s.mu.Unlock()
	if failTurnErr != nil && (event.Type == assistant.EventTurnStarted || event.Type == assistant.EventTurnContinued) {
		return assistant.Event{}, failTurnErr
	}
	if failItemErr != nil && event.Type == assistant.EventItemCompleted {
		return assistant.Event{}, failItemErr
	}
	if err := ctx.Err(); err != nil {
		return assistant.Event{}, err
	}
	return s.Store.AppendEvent(ctx, event)
}

func TestCloseStreamOmitsFinalDelta(t *testing.T) {
	spy := &eventSpyStore{Store: memory.New()}
	sc := &script{}
	sc.add(say("short answer"))
	rt := modelruntime.New(modelruntime.Options{NewClient: func([]resolve.Settings) (modelruntime.Client, error) { return sc, nil }})
	e, err := New(Config{
		Store: spy, Worker: "a", CoalesceBytes: 4096, CoalesceInterval: time.Hour,
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: rt},
		Hooks: Hooks{
			Policy: func(assistant.Scope) Policy { return DefaultPolicy(assistant.VisibilityPrivate) },
			PrepareTurn: func(_ context.Context, tc TurnContext) (Plan, error) {
				return Plan{
					Model: "m",
					Resolve: func(_ context.Context, name string) (resolve.Settings, error) {
						return resolve.Settings{Model: name}, nil
					},
					System: []string{"sys"},
				}, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)

	scope := assistant.Scope{Cluster: "c", OwnerKind: "Agent", Owner: "helper", OwnerUID: "u-1"}
	ctx := context.Background()
	s, err := e.CreateSession(ctx, scope, assistant.Viewer{User: "alice"}, SessionSpec{Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := e.StartTurn(ctx, scope, assistant.Viewer{User: "alice"}, s.ID, TurnRequest{Content: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if done, err := e.Wait(ctx, scope.Cluster, turn.ID); err != nil || done.Status != assistant.TurnCompleted {
		t.Fatalf("wait turn: %+v err=%v", done, err)
	}
	spy.mu.Lock()
	appended := append([]assistant.EventType(nil), spy.appended...)
	spy.mu.Unlock()
	for _, typ := range appended {
		if typ == assistant.EventItemDelta {
			t.Fatalf("unexpected item.delta appended on short closeStream: %v", appended)
		}
	}
}

func TestStartTurnDetachesJournalContextAndCleansUpOnJournalError(t *testing.T) {
	reqCtx, cancelReq := context.WithCancel(context.Background())
	spy := &eventSpyStore{Store: memory.New(), onLease: cancelReq}
	sc := &script{}
	sc.add(say("done"))
	rt := modelruntime.New(modelruntime.Options{NewClient: func([]resolve.Settings) (modelruntime.Client, error) { return sc, nil }})
	e, err := New(Config{
		Store: spy, Worker: "a",
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: rt},
		Hooks: Hooks{
			Policy: func(assistant.Scope) Policy { return DefaultPolicy(assistant.VisibilityPrivate) },
			PrepareTurn: func(context.Context, TurnContext) (Plan, error) {
				return Plan{
					Model: "m",
					Resolve: func(_ context.Context, name string) (resolve.Settings, error) {
						return resolve.Settings{Model: name}, nil
					},
				}, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)

	scope := assistant.Scope{Cluster: "c", OwnerKind: "Agent", Owner: "helper", OwnerUID: "u-1"}
	s, err := e.CreateSession(context.Background(), scope, assistant.Viewer{User: "alice"}, SessionSpec{Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	started, err := e.StartTurn(reqCtx, scope, assistant.Viewer{User: "alice"}, s.ID, TurnRequest{Content: "hi"})
	if err != nil {
		t.Fatalf("StartTurn failed despite detached launch context: %v", err)
	}
	if done, err := e.Wait(context.Background(), scope.Cluster, started.ID); err != nil || done.Status != assistant.TurnCompleted {
		t.Fatalf("wait turn: %+v err=%v", done, err)
	}

	// If journaling turn.started still fails with a store error, the launched
	// turn is marked failed rather than orphaned in running status.
	spy.mu.Lock()
	spy.onLease = nil
	spy.failTurnEvt = errors.New("journal down")
	spy.mu.Unlock()
	if _, err := e.StartTurn(context.Background(), scope, assistant.Viewer{User: "alice"}, s.ID, TurnRequest{Content: "hi again"}); err == nil {
		t.Fatal("expected StartTurn error when AppendEvent fails")
	}
	if _, err := spy.ActiveTurn(context.Background(), scope.Cluster, s.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected no active turn left behind, got err=%v", err)
	}

	// If turn.started/turn.continued succeeds and the subsequent item.completed
	// journal write fails, a terminal turn.failed event closes the journal so
	// stream watchers do not remain stuck in running.
	beforePartial, err := spy.ListEvents(context.Background(), scope.Cluster, s.ID, 0, store.MaxLimit)
	if err != nil {
		t.Fatal(err)
	}
	var afterSeq int64
	if n := len(beforePartial); n > 0 {
		afterSeq = beforePartial[n-1].Seq
	}
	spy.mu.Lock()
	spy.failTurnEvt = nil
	spy.failItemEvt = errors.New("item event failed")
	spy.mu.Unlock()
	if _, err := e.StartTurn(context.Background(), scope, assistant.Viewer{User: "alice"}, s.ID, TurnRequest{Content: "partial fail"}); err == nil {
		t.Fatal("expected StartTurn error when item.completed AppendEvent fails")
	}
	if _, err := spy.ActiveTurn(context.Background(), scope.Cluster, s.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected no active turn left behind after partial emitStart failure, got err=%v", err)
	}
	afterPartial, err := spy.ListEvents(context.Background(), scope.Cluster, s.ID, afterSeq, store.MaxLimit)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterPartial) != 2 || afterPartial[0].Type != assistant.EventTurnStarted || afterPartial[1].Type != assistant.EventTurnFailed {
		t.Fatalf("expected [turn.started turn.failed] after partial start failure, got %+v", afterPartial)
	}
	if afterPartial[1].TurnID != afterPartial[0].TurnID {
		t.Fatalf("turn.failed turnID=%q, want %q", afterPartial[1].TurnID, afterPartial[0].TurnID)
	}
	var failedPayload struct {
		Turn assistant.Turn `json:"turn"`
	}
	if err := json.Unmarshal(afterPartial[1].Data, &failedPayload); err != nil {
		t.Fatal(err)
	}
	if failedPayload.Turn.Status != assistant.TurnFailed {
		t.Fatalf("turn.failed payload status=%s, want %s", failedPayload.Turn.Status, assistant.TurnFailed)
	}
}

func TestInvalidAndDuplicateToolsIsolatedWithNotice(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	st := memory.New()
	scr := &script{}
	scr.add(
		call("c1", "healthy", `{}`),
		say("done"),
	)
	var healthyRan atomic.Int32
	brokenPredicateSchema := json.RawMessage(`{
		"type":"object",
		"properties":{
			"where":{"$ref":"#/$defs/predicate"}
		},
		"$defs":{
			"predicate":{
				"oneOf":[
					{"type":"object","properties":{"field":{"type":"string"}},"required":["field"]},
					{"type":"object","properties":{"all":{"type":"array","minItems":1,"items":{"$ref":"#/$defs/predicate"}}},"required":["all"]},
					{"type":"object","properties":{"not":{"$ref":"#/$defs/predicate"}},"required":["not"]}
				]
			}
		}
	}`)
	sourceTools := []tools.Tool{
		{Name: "healthy", Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) {
			healthyRan.Add(1)
			return "ok", nil
		}},
		{Name: "healthy", Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) {
			return "duplicate", nil
		}},
		{Name: "bad_root_type", Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Schema: json.RawMessage(`{"type":"string"}`), Exec: func(context.Context, json.RawMessage) (string, error) {
			return "bad", nil
		}},
		{Name: "root_oneof", Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Schema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}},"oneOf":[{"required":["a"]},{"required":["b"]}]}`), Exec: func(context.Context, json.RawMessage) (string, error) {
			return "oneof", nil
		}},
		{Name: "bad_ext_ref", Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Schema: json.RawMessage(`{"type":"object","properties":{"x":{"$ref":"https://example.com/s.json"}}}`), Exec: func(context.Context, json.RawMessage) (string, error) {
			return "bad", nil
		}},
		{Name: "bad name!", Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) {
			return "bad", nil
		}},
		{Name: "repairable_pred", Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Schema: brokenPredicateSchema, Exec: func(context.Context, json.RawMessage) (string, error) {
			return "repaired", nil
		}},
	}
	rt := modelruntime.New(modelruntime.Options{NewClient: func([]resolve.Settings) (modelruntime.Client, error) { return scr, nil }})
	e, err := New(Config{
		Store: st, Worker: "w1", LeaseTTL: 300 * time.Millisecond, CoalesceInterval: 20 * time.Millisecond,
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: rt},
		Hooks: Hooks{
			Policy: func(assistant.Scope) Policy { return DefaultPolicy(assistant.VisibilityPrivate) },
			PrepareTurn: func(context.Context, TurnContext) (Plan, error) {
				return Plan{
					Model: "m",
					Resolve: func(_ context.Context, name string) (resolve.Settings, error) {
						return resolve.Settings{Model: name}, nil
					},
					Sources: []tools.Source{tools.Static(sourceTools...)},
				}, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	scope := assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "helper", OwnerUID: "uid-1"}
	sess, err := e.CreateSession(ctx, scope, alice, SessionSpec{Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	started, err := e.StartTurn(ctx, scope, alice, sess.ID, TurnRequest{Content: "go", ClientRequestID: "req-1"})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := e.Wait(ctx, scope.Cluster, started.ID)
	if err != nil {
		t.Fatal(err)
	}
	if turn.Status != assistant.TurnCompleted || answer(turn) != "done" {
		t.Fatalf("expected turn completed with answer=done, got status=%s err=%s", turn.Status, turn.Error)
	}
	if healthyRan.Load() != 1 {
		t.Fatalf("expected healthy tool to run once, ran %d", healthyRan.Load())
	}
	reqs := scr.requests()
	if len(reqs) == 0 {
		t.Fatal("expected model requests")
	}
	var sentNames []string
	var repairedSchema json.RawMessage
	for _, spec := range reqs[0].Tools {
		sentNames = append(sentNames, spec.Name)
		if spec.Name == "repairable_pred" {
			repairedSchema = spec.Schema
		}
	}
	if len(sentNames) != 3 || sentNames[0] != "healthy" || sentNames[1] != "root_oneof" || sentNames[2] != "repairable_pred" {
		t.Fatalf("unexpected tools sent to model: %v", sentNames)
	}
	if _, err := tools.PrepareSchema(repairedSchema); err != nil {
		t.Fatalf("repaired schema is invalid: %v", err)
	}
	if strings.Contains(string(repairedSchema), `"minItems"`) {
		t.Fatalf("expected minItems removed from repaired predicate schema: %s", repairedSchema)
	}
	items, err := st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var notices []string
	for _, it := range items {
		if it.Type == assistant.ItemNotice {
			notices = append(notices, it.Content)
		}
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "bad_root_type") || !strings.Contains(notices[0], "bad_ext_ref") || !strings.Contains(notices[0], "bad name!") || !strings.Contains(notices[0], "healthy (duplicate tool name)") {
		t.Fatalf("expected one notice listing skipped tools, got %v", notices)
	}
}

func TestInterruptParkedModelTurn(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("d1", "deploy", `{"env":"prod"}`), say("deployed"))
	s := h.session(h.a, alice)
	turn := h.wait(h.start(h.a, s, "deploy it", ""), assistant.TurnWaiting)
	waitFor(t, func() bool {
		got, err := h.store.GetTurn(h.ctx(), h.scope.Cluster, turn.ID)
		return err == nil && got.LeaseOwner == ""
	})
	got, err := h.b.Interrupt(h.ctx(), h.scope, alice, s.ID, turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != assistant.TurnInterrupted {
		t.Fatalf("expected synchronous TurnInterrupted for model runtime, got %s", got.Status)
	}
	pending, err := h.b.Requests(h.ctx(), h.scope, alice, s.ID, assistant.RequestPending)
	if err != nil || len(pending) != 0 {
		t.Fatalf("expected pending requests canceled, got %+v: %v", pending, err)
	}
}

// answer is a completed turn's answer text; Postgres stores the result as
// jsonb, which does not keep the bytes.
func answer(turn assistant.Turn) string {
	var result struct{ Text string }
	_ = json.Unmarshal(turn.Result, &result)
	return result.Text
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSubagentSinkPersistsItemUpdatedAndPrunesOnCompleted(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, Policy{})
	st := h.store
	scope := h.scope
	sess, err := st.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := st.CreateTurn(ctx, assistant.Turn{
		Cluster: scope.Cluster, ID: "t-sub", SessionID: sess.ID, Actor: "alice",
		Status: assistant.TurnRunning, Revision: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := h.a.newRunner(sess, turn)
	if err := r.Subagent(ctx, runtime.Subagent{
		ID: "sub-1", Role: "Researcher", AgentType: "research", Prompt: "Check", Status: "running",
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.Subagent(ctx, runtime.Subagent{
		ID: "sub-1", Role: "Researcher", AgentType: "research", Prompt: "Check", Status: "running",
		Steps: []runtime.SubagentStep{{ID: "tc-1", Kind: "tool", Name: "read_file", Status: "in_progress"}},
	}); err != nil {
		t.Fatal(err)
	}
	liveEvents, err := st.ListEvents(ctx, scope.Cluster, sess.ID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(liveEvents) != 2 || liveEvents[0].Type != assistant.EventItemStarted || liveEvents[1].Type != assistant.EventItemUpdated {
		t.Fatalf("live events = %+v", liveEvents)
	}

	if err := r.Subagent(ctx, runtime.Subagent{
		ID: "sub-1", Role: "Researcher", AgentType: "research", Prompt: "Check", Status: "completed",
		Steps: []runtime.SubagentStep{{ID: "tc-1", Kind: "tool", Name: "read_file", Status: "completed", Result: "ok"}},
		Final: "Found it.",
	}); err != nil {
		t.Fatal(err)
	}
	// Duplicate terminal callback is a no-op and does not re-emit EventItemCompleted.
	if err := r.Subagent(ctx, runtime.Subagent{
		ID: "sub-1", Role: "Researcher", AgentType: "research", Prompt: "Check", Status: "completed",
		Steps: []runtime.SubagentStep{{ID: "tc-1", Kind: "tool", Name: "read_file", Status: "completed", Result: "ok"}},
		Final: "Found it.",
	}); err != nil {
		t.Fatal(err)
	}

	items, err := st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Type != assistant.ItemSubagent || items[0].Status != assistant.ItemCompleted || items[0].Content != "Found it." {
		t.Fatalf("items = %+v", items)
	}
	events, err := st.ListEvents(ctx, scope.Cluster, sess.ID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	// EventItemUpdated is pruned once EventItemCompleted settles the item.
	if len(events) != 2 || events[0].Type != assistant.EventItemStarted || events[1].Type != assistant.EventItemCompleted {
		t.Fatalf("events = %+v", events)
	}
}

func TestSubagentSinkResumePreventsStaleDuplicatesAndRegression(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, Policy{})
	st := h.store
	scope := h.scope
	sess, err := st.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := st.CreateTurn(ctx, assistant.Turn{
		Cluster: scope.Cluster, ID: "t-resume", SessionID: sess.ID, Actor: "alice",
		Status: assistant.TurnRunning, StartedAt: time.Now(), Revision: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	r1 := h.a.newRunner(sess, turn)
	if err := r1.Subagent(ctx, runtime.Subagent{
		ID: "sub-settled", Role: "Worker", Status: "completed", Final: "Already done.",
	}); err != nil {
		t.Fatal(err)
	}
	if err := r1.Subagent(ctx, runtime.Subagent{
		ID: "sub-running", Role: "Runner", Status: "running",
	}); err != nil {
		t.Fatal(err)
	}
	beforeEvents, err := st.ListEvents(ctx, scope.Cluster, sess.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(beforeEvents) != 2 {
		t.Fatalf("beforeEvents = %+v", beforeEvents)
	}

	// Simulate failover/resume onto a fresh runner for the same turn.
	r2 := h.a.newRunner(sess, turn)
	// Crash-recovery replay of an earlier in_progress state must not regress sub-settled or emit stale events.
	if err := r2.Subagent(ctx, runtime.Subagent{
		ID: "sub-settled", Role: "Worker", Status: "running",
	}); err != nil {
		t.Fatal(err)
	}
	if err := r2.Subagent(ctx, runtime.Subagent{
		ID: "sub-settled", Role: "Worker", Status: "completed", Final: "Already done.",
	}); err != nil {
		t.Fatal(err)
	}
	// Replay of identical running state must not emit stale item.started.
	if err := r2.Subagent(ctx, runtime.Subagent{
		ID: "sub-running", Role: "Runner", Status: "running",
	}); err != nil {
		t.Fatal(err)
	}
	// Advancing the running subagent must emit item.updated (not item.started).
	if err := r2.Subagent(ctx, runtime.Subagent{
		ID: "sub-running", Role: "Runner", Status: "running",
		Steps: []runtime.SubagentStep{{ID: "s1", Kind: "tool", Name: "bash", Status: "in_progress"}},
	}); err != nil {
		t.Fatal(err)
	}

	afterEvents, err := st.ListEvents(ctx, scope.Cluster, sess.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterEvents) != 3 || afterEvents[2].Type != assistant.EventItemUpdated || afterEvents[2].ItemID != "sa-t-resume-sub-running" {
		t.Fatalf("afterEvents = %+v", afterEvents)
	}
	items, err := st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.ID == "sa-t-resume-sub-settled" && (it.Status != assistant.ItemCompleted || it.Content != "Already done.") {
			t.Fatalf("sub-settled regressed: %+v", it)
		}
	}
}

func TestRunnerFinishSettlesOrphanedSubagents(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, Policy{})
	st := h.store
	scope := h.scope
	sess, err := st.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := st.CreateTurn(ctx, assistant.Turn{
		Cluster: scope.Cluster, ID: "t-abort", SessionID: sess.ID, Actor: "alice",
		Status: assistant.TurnRunning, Revision: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := h.a.newRunner(sess, turn)
	if err := r.Subagent(ctx, runtime.Subagent{
		ID: "sub-open", Role: "Researcher", Status: "running",
		Steps: []runtime.SubagentStep{{ID: "tc-1", Kind: "tool", Name: "read_file", Status: "in_progress"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate abnormal turn interruption with a canceled context (finish must still settle open subagents).
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	r.finish(canceledCtx, runtime.Outcome{Status: runtime.StatusCanceled}, context.Canceled)

	items, err := st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Status != assistant.ItemFailed {
		t.Fatalf("expected settled failed item, got %+v", items)
	}
	var sub runtime.Subagent
	if err := json.Unmarshal(items[0].Data, &sub); err != nil {
		t.Fatal(err)
	}
	if sub.Status != "cancelled" || len(sub.Steps) != 1 || sub.Steps[0].Status != "cancelled" {
		t.Fatalf("settled subagent = %+v", sub)
	}
}

func TestSubagentSinkPostgresNoDuplicateEventsOnFreshItem(t *testing.T) {
	st := pgtest.New(t, postgres.Options{})
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	scope := assistant.Scope{Cluster: "c-pg-sub", OwnerKind: "User", Owner: "alice", OwnerUID: "u1"}
	sess, err := st.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := st.CreateTurn(ctx, assistant.Turn{
		Cluster: scope.Cluster, ID: "t-pg", SessionID: sess.ID, Actor: "alice",
		Status: assistant.TurnRunning, Revision: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{cfg: Config{Store: st}}
	r := &runner{
		e: e, cluster: turn.Cluster, turnID: turn.ID, session: sess, turn: turn,
		subagents: map[string]*subagentRecord{},
		ctx:       ctx,
	}
	if err := r.Subagent(ctx, runtime.Subagent{
		ID: "sub-1", Role: "Researcher", AgentType: "research", Prompt: "Check", Status: "running",
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.Subagent(ctx, runtime.Subagent{
		ID: "sub-2", Role: "Immediate", Status: "completed", Final: "Done immediately.",
	}); err != nil {
		t.Fatal(err)
	}
	events, err := st.ListEvents(ctx, scope.Cluster, sess.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Type != assistant.EventItemStarted || events[1].Type != assistant.EventItemCompleted {
		t.Fatalf("postgres canonical jsonb should not duplicate fresh subagent events: %+v", events)
	}
}

type failStartedEventStore struct {
	store.Store
	failNext atomic.Bool
}

func (f *failStartedEventStore) AppendEvent(ctx context.Context, event assistant.Event) (assistant.Event, error) {
	if event.Type == assistant.EventItemStarted && f.failNext.CompareAndSwap(true, false) {
		return assistant.Event{}, errors.New("transient append event error")
	}
	return f.Store.AppendEvent(ctx, event)
}

func TestSubagentSinkRecordsSavedItemWhenEventAppendFails(t *testing.T) {
	ctx := context.Background()
	mem := memory.New()
	wrapped := &failStartedEventStore{Store: mem}
	wrapped.failNext.Store(true)
	a := &Engine{cfg: Config{Store: wrapped}, base: ctx}
	scope := assistant.Scope{Cluster: "c-evt-fail", OwnerKind: "User", Owner: "alice", OwnerUID: "u1"}
	sess, err := wrapped.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := wrapped.CreateTurn(ctx, assistant.Turn{
		Cluster: scope.Cluster, ID: "t-evt-fail", SessionID: sess.ID, Actor: "alice",
		Status: assistant.TurnRunning, Revision: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := a.newRunner(sess, turn)
	if err := r.Subagent(ctx, runtime.Subagent{
		ID: "sub-1", Role: "Researcher", Status: "running",
	}); err == nil {
		t.Fatal("expected AppendEvent error on first call")
	}
	// Finish after interruption must still settle the persisted ItemSubagent even though AppendEvent failed.
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	r.finish(canceledCtx, runtime.Outcome{Status: runtime.StatusCanceled}, context.Canceled)

	items, err := mem.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Status != assistant.ItemFailed {
		t.Fatalf("expected persisted subagent settled after event failure + finish, got %+v", items)
	}
}

type countingUpdateStore struct {
	store.Store
	updateItemCalls atomic.Int64
}

func (c *countingUpdateStore) UpdateItem(ctx context.Context, item assistant.Item) (assistant.Item, error) {
	c.updateItemCalls.Add(1)
	return c.Store.UpdateItem(ctx, item)
}

func TestSubagentSinkCoalescesRapidRunningUpdates(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, Policy{})
	counted := &countingUpdateStore{Store: h.store}
	h.a.cfg.Store = counted
	h.a.cfg.CoalesceInterval = 60 * time.Millisecond
	scope := h.scope
	sess, err := counted.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := counted.CreateTurn(ctx, assistant.Turn{
		Cluster: scope.Cluster, ID: "t-coalesce", SessionID: sess.ID, Actor: "alice",
		Status: assistant.TurnRunning, Revision: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := h.a.newRunner(sess, turn)
	defer r.close()

	// Initial spawn -> EventItemStarted (0 UpdateItem calls).
	if err := r.Subagent(ctx, runtime.Subagent{
		ID: "sub-burst", Role: "Researcher", AgentType: "research", Prompt: "Check", Status: "running",
	}); err != nil {
		t.Fatal(err)
	}

	// Burst 100 rapid running updates within the coalesce window.
	for i := 1; i <= 100; i++ {
		if err := r.Subagent(ctx, runtime.Subagent{
			ID: "sub-burst", Role: "Researcher", AgentType: "research", Prompt: "Check", Status: "running",
			Steps: []runtime.SubagentStep{{ID: "m1", Kind: "message", Text: fmt.Sprintf("chunk-%03d", i)}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if got := counted.updateItemCalls.Load(); got > 2 {
		t.Fatalf("burst triggered %d UpdateItem calls before coalesce timer, want <= 2", got)
	}

	// Wait for the trailing coalesce timer to flush update #100.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		items, err := counted.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(items) == 1 && strings.Contains(string(items[0].Data), "chunk-100") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	items, err := counted.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || !strings.Contains(string(items[0].Data), "chunk-100") {
		t.Fatalf("coalesced trailing update did not flush latest chunk-100: %+v", items)
	}
	events, err := counted.ListEvents(ctx, scope.Cluster, sess.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	var updatedCount int
	for _, ev := range events {
		if ev.Type == assistant.EventItemUpdated {
			updatedCount++
		}
	}
	if updatedCount != 1 {
		t.Fatalf("updated events = %d (%+v), want 1 superseded snapshot", updatedCount, events)
	}

	// Burst another 50 updates (pending inside coalesce window) and finish turn without settling explicitly;
	// r.finish must flush pending state before settleOpenSubagents.
	for i := 101; i <= 150; i++ {
		if err := r.Subagent(ctx, runtime.Subagent{
			ID: "sub-burst", Role: "Researcher", AgentType: "research", Prompt: "Check", Status: "running",
			Steps: []runtime.SubagentStep{
				{ID: "m1", Kind: "message", Text: fmt.Sprintf("chunk-%03d", i)},
				{ID: "tc-final", Kind: "tool", Name: "grep", Status: "completed"},
			},
		}); err != nil {
			t.Fatal(err)
		}
	}
	r.finish(ctx, runtime.Outcome{Status: runtime.StatusCompleted, Final: "done"}, nil)

	settled, err := counted.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(settled) != 1 || settled[0].Status != assistant.ItemCompleted || !strings.Contains(string(settled[0].Data), "chunk-150") {
		t.Fatalf("finish did not preserve flushed latest state: %+v", settled)
	}
	finalEvents, err := counted.ListEvents(ctx, scope.Cluster, sess.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range finalEvents {
		if ev.ItemID == "sa-t-coalesce-sub-burst" && ev.Type == assistant.EventItemUpdated {
			t.Fatalf("completed subagent retained stale item.updated event: %+v", finalEvents)
		}
	}
}

func TestModelResolutionSkipsUnavailableFallbacksAndUsesReadyFallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	runCase := func(t *testing.T, primary string, fallbacks []string, resolveFn func(context.Context, string) (resolve.Settings, error)) (assistant.Turn, []resolve.Settings, []string) {
		t.Helper()
		st := memory.New()
		scr := &script{}
		scr.add(say("ok"))
		var resolvedModels []resolve.Settings
		rt := modelruntime.New(modelruntime.Options{
			NewClient: func(models []resolve.Settings) (modelruntime.Client, error) {
				resolvedModels = append([]resolve.Settings(nil), models...)
				return scr, nil
			},
		})
		e, err := New(Config{
			Store: st, Worker: "w1", LeaseTTL: 300 * time.Millisecond, CoalesceInterval: 20 * time.Millisecond,
			Runtimes: map[string]runtime.Runtime{modelruntime.Name: rt},
			Hooks: Hooks{
				Policy: func(assistant.Scope) Policy { return DefaultPolicy(assistant.VisibilityPrivate) },
				PrepareTurn: func(context.Context, TurnContext) (Plan, error) {
					return Plan{
						Model:     primary,
						Fallbacks: fallbacks,
						Resolve:   resolveFn,
						System:    []string{"sys"},
					}, nil
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer e.Close()

		scope := assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "helper", OwnerUID: "uid-1"}
		sess, err := e.CreateSession(ctx, scope, alice, SessionSpec{Title: "t"})
		if err != nil {
			t.Fatal(err)
		}
		started, err := e.StartTurn(ctx, scope, alice, sess.ID, TurnRequest{Content: "go", ClientRequestID: "req-1"})
		if err != nil {
			t.Fatal(err)
		}
		turn, err := e.Wait(ctx, scope.Cluster, started.ID)
		if err != nil {
			t.Fatal(err)
		}
		items, err := st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var notices []string
		for _, it := range items {
			if it.Type == assistant.ItemNotice {
				notices = append(notices, it.Content)
			}
		}
		return turn, resolvedModels, notices
	}

	t.Run("primary ready with unready fallback completes using primary without fallback notice", func(t *testing.T) {
		turn, models, notices := runCase(t, "claude-haiku-5-5", []string{"gemini-4-hydrogen"}, func(_ context.Context, name string) (resolve.Settings, error) {
			if name == "gemini-4-hydrogen" {
				return resolve.Settings{}, fmt.Errorf("provider down: %w", resolve.ErrNotReady)
			}
			return resolve.Settings{Model: name}, nil
		})
		if turn.Status != assistant.TurnCompleted || answer(turn) != "ok" {
			t.Fatalf("status=%s err=%s answer=%q", turn.Status, turn.Error, answer(turn))
		}
		if len(models) != 1 || models[0].Model != "claude-haiku-5-5" {
			t.Fatalf("resolved models = %+v, want [claude-haiku-5-5]", models)
		}
		if len(notices) != 0 {
			t.Fatalf("notices = %v, want none", notices)
		}
	})

	t.Run("primary ready with missing fallback completes using primary", func(t *testing.T) {
		turn, models, notices := runCase(t, "claude-haiku-5-5", []string{"missing-fb"}, func(_ context.Context, name string) (resolve.Settings, error) {
			if name == "missing-fb" {
				return resolve.Settings{}, fmt.Errorf("model %q: %w", name, resolve.ErrNotFound)
			}
			return resolve.Settings{Model: name}, nil
		})
		if turn.Status != assistant.TurnCompleted || answer(turn) != "ok" {
			t.Fatalf("status=%s err=%s answer=%q", turn.Status, turn.Error, answer(turn))
		}
		if len(models) != 1 || models[0].Model != "claude-haiku-5-5" {
			t.Fatalf("resolved models = %+v, want [claude-haiku-5-5]", models)
		}
		if len(notices) != 0 {
			t.Fatalf("notices = %v, want none", notices)
		}
	})

	t.Run("primary unready with ready fallback completes using fallback and emits notice", func(t *testing.T) {
		turn, models, notices := runCase(t, "claude-haiku-5-5", []string{"gemini-4-hydrogen"}, func(_ context.Context, name string) (resolve.Settings, error) {
			if name == "claude-haiku-5-5" {
				return resolve.Settings{}, fmt.Errorf("rate limited: %w", resolve.ErrNotReady)
			}
			return resolve.Settings{Model: name}, nil
		})
		if turn.Status != assistant.TurnCompleted || answer(turn) != "ok" {
			t.Fatalf("status=%s err=%s answer=%q", turn.Status, turn.Error, answer(turn))
		}
		if len(models) != 1 || models[0].Model != "gemini-4-hydrogen" {
			t.Fatalf("resolved models = %+v, want [gemini-4-hydrogen]", models)
		}
		if len(notices) != 1 || !strings.Contains(notices[0], "claude-haiku-5-5") || !strings.Contains(notices[0], "gemini-4-hydrogen") {
			t.Fatalf("notices = %v, want notice naming primary and fallback", notices)
		}
	})

	turnErrorMsg := func(turn assistant.Turn) string {
		var payload struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(turn.Error, &payload); err == nil && payload.Message != "" {
			return payload.Message
		}
		return string(turn.Error)
	}

	t.Run("primary and all fallbacks unready fails naming primary", func(t *testing.T) {
		turn, models, _ := runCase(t, "claude-haiku-5-5", []string{"gemini-4-hydrogen"}, func(_ context.Context, name string) (resolve.Settings, error) {
			return resolve.Settings{}, fmt.Errorf("%s down: %w", name, resolve.ErrNotReady)
		})
		if turn.Status != assistant.TurnFailed {
			t.Fatalf("status=%s, want failed", turn.Status)
		}
		if len(models) != 0 {
			t.Fatalf("resolved models = %+v, want empty", models)
		}
		errMsg := turnErrorMsg(turn)
		if !strings.Contains(errMsg, `model "claude-haiku-5-5"`) || !strings.Contains(errMsg, resolve.ErrNotReady.Error()) {
			t.Fatalf("turn.Error = %q, want primary model and ErrNotReady", errMsg)
		}
	})

	t.Run("fallback returning unexpected error fails immediately", func(t *testing.T) {
		turn, _, _ := runCase(t, "claude-haiku-5-5", []string{"gemini-4-hydrogen"}, func(_ context.Context, name string) (resolve.Settings, error) {
			if name == "gemini-4-hydrogen" {
				return resolve.Settings{}, errors.New("boom")
			}
			return resolve.Settings{Model: name}, nil
		})
		if turn.Status != assistant.TurnFailed {
			t.Fatalf("status=%s, want failed", turn.Status)
		}
		errMsg := turnErrorMsg(turn)
		if !strings.Contains(errMsg, `model "gemini-4-hydrogen"`) || !strings.Contains(errMsg, "boom") {
			t.Fatalf("turn.Error = %q, want unexpected fallback error", errMsg)
		}
	})

	t.Run("deduplicates repeated candidates and trims model prefix in notice without repeating on resume", func(t *testing.T) {
		st := memory.New()
		scr := &script{}
		scr.add(call("d1", "deploy", `{"env":"prod"}`), say("deployed"))
		var resolveCalls []string
		rt := modelruntime.New(modelruntime.Options{
			NewClient: func([]resolve.Settings) (modelruntime.Client, error) { return scr, nil },
		})
		e, err := New(Config{
			Store: st, Worker: "w1", LeaseTTL: 300 * time.Millisecond, CoalesceInterval: 20 * time.Millisecond,
			Runtimes: map[string]runtime.Runtime{modelruntime.Name: rt},
			Hooks: Hooks{
				Policy: func(assistant.Scope) Policy { return DefaultPolicy(assistant.VisibilityPrivate) },
				PrepareTurn: func(context.Context, TurnContext) (Plan, error) {
					return Plan{
						Model:     "claude-haiku-5-5",
						Fallbacks: []string{"claude-haiku-5-5", "gemini-4-hydrogen", "gemini-4-hydrogen"},
						Resolve: func(_ context.Context, name string) (resolve.Settings, error) {
							resolveCalls = append(resolveCalls, name)
							if name == "claude-haiku-5-5" {
								return resolve.Settings{}, fmt.Errorf("model %q: provider down: %w", name, resolve.ErrNotReady)
							}
							return resolve.Settings{Model: name}, nil
						},
						Sources: []tools.Source{tools.Static(tools.Tool{
							Name: "deploy", Effect: assistant.ToolWrite, Approval: tools.ApprovalOnRequest,
							Exec: func(context.Context, json.RawMessage) (string, error) { return "ok", nil },
						})},
						System: []string{"sys"},
					}, nil
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer e.Close()

		scope := assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "helper", OwnerUID: "uid-1"}
		sess, err := e.CreateSession(ctx, scope, alice, SessionSpec{Title: "t"})
		if err != nil {
			t.Fatal(err)
		}
		started, err := e.StartTurn(ctx, scope, alice, sess.ID, TurnRequest{Content: "deploy", ClientRequestID: "req-1"})
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool {
			got, err := st.GetTurn(ctx, scope.Cluster, started.ID)
			return err == nil && got.Status == assistant.TurnWaiting && got.LeaseOwner == ""
		})
		pending, err := e.Requests(ctx, scope, alice, sess.ID, assistant.RequestPending)
		if err != nil || len(pending) != 1 {
			t.Fatalf("pending = %+v, err = %v", pending, err)
		}
		if _, err := e.Respond(ctx, scope, alice, sess.ID, pending[0].ID, Response{Approved: true}); err != nil {
			t.Fatal(err)
		}
		done, err := e.Wait(ctx, scope.Cluster, started.ID)
		if err != nil {
			t.Fatal(err)
		}
		if done.Status != assistant.TurnCompleted || answer(done) != "deployed" {
			t.Fatalf("status=%s err=%s answer=%q", done.Status, done.Error, answer(done))
		}
		// 2 unique candidates per preparation * 2 preparations (initial + resume) = 4 Resolve calls.
		wantCalls := []string{"claude-haiku-5-5", "gemini-4-hydrogen", "claude-haiku-5-5", "gemini-4-hydrogen"}
		if len(resolveCalls) != len(wantCalls) {
			t.Fatalf("resolveCalls = %v, want %v", resolveCalls, wantCalls)
		}
		for i := range wantCalls {
			if resolveCalls[i] != wantCalls[i] {
				t.Fatalf("resolveCalls = %v, want %v", resolveCalls, wantCalls)
			}
		}
		items, err := st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		var notices []string
		for _, it := range items {
			if it.Type == assistant.ItemNotice {
				notices = append(notices, it.Content)
			}
		}
		if len(notices) != 1 {
			t.Fatalf("notices = %v, want exactly 1 notice across initial+resume", notices)
		}
		if strings.Contains(notices[0], `model "claude-haiku-5-5":`) {
			t.Fatalf("notice %q still contains redundant model prefix", notices[0])
		}
		if !strings.Contains(notices[0], `Model "claude-haiku-5-5" is unavailable (provider down: not ready); using fallback "gemini-4-hydrogen".`) {
			t.Fatalf("notice = %q, unexpected text", notices[0])
		}
	})
}

func TestReasoningSettlesAcrossPhaseTransitionsAndPark(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, Policy{})
	st := h.store
	scope := h.scope

	sess, err := st.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := st.CreateTurn(ctx, assistant.Turn{
		Cluster: scope.Cluster, ID: "t-reason", SessionID: sess.ID, Actor: "alice",
		Status: assistant.TurnRunning, Revision: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := h.a.newRunner(sess, turn)

	r.Reasoning("Inspecting files...")
	if err := r.ToolStart(ctx, runtime.ToolCall{ID: "tc-1", Name: "read_file", Arguments: `{"path":"a.go"}`}); err != nil {
		t.Fatal(err)
	}
	if err := r.ToolEnd(ctx, runtime.ToolResult{Call: runtime.ToolCall{ID: "tc-1", Name: "read_file"}, Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	r.Reasoning("Summarizing findings...")
	r.Delta("Here is the answer.")
	if err := r.AssistantMessage(ctx, runtime.AssistantMessage{Content: "Here is the answer.", Phase: assistant.PhaseFinal}); err != nil {
		t.Fatal(err)
	}

	items, err := st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		typ     assistant.ItemType
		status  assistant.ItemStatus
		content string
	}{
		{assistant.ItemReasoning, assistant.ItemCompleted, "Inspecting files..."},
		{assistant.ItemToolCall, assistant.ItemCompleted, "ok"},
		{assistant.ItemReasoning, assistant.ItemCompleted, "Summarizing findings..."},
		{assistant.ItemAgentMessage, assistant.ItemCompleted, "Here is the answer."},
	}
	if len(items) != len(want) {
		t.Fatalf("items len = %d (%+v), want %d", len(items), items, len(want))
	}
	for i, w := range want {
		if items[i].Type != w.typ || items[i].Status != w.status || items[i].Content != w.content {
			t.Fatalf("items[%d] = (%s, %s, %q), want (%s, %s, %q)", i, items[i].Type, items[i].Status, items[i].Content, w.typ, w.status, w.content)
		}
	}

	t.Run("parked turn settles open reasoning as completed", func(t *testing.T) {
		sess2, err := st.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
		if err != nil {
			t.Fatal(err)
		}
		turn2, _, err := st.CreateTurn(ctx, assistant.Turn{
			Cluster: scope.Cluster, ID: "t-park", SessionID: sess2.ID, Actor: "alice",
			Status: assistant.TurnRunning, Revision: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		r2 := h.a.newRunner(sess2, turn2)
		r2.Reasoning("Need clarification before continuing.")
		r2.finish(ctx, runtime.Outcome{
			Status: runtime.StatusParked,
			Parked: &runtime.Parked{Kind: assistant.RequestInput, CallID: "q-1", Prompt: "Which file?"},
		}, nil)
		items2, err := st.ListItems(ctx, scope.Cluster, sess2.ID, store.ListOptions{Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		var foundReasoning *assistant.Item
		for i := range items2 {
			if items2[i].Type == assistant.ItemReasoning {
				foundReasoning = &items2[i]
			}
		}
		if foundReasoning == nil || foundReasoning.Status != assistant.ItemCompleted || foundReasoning.Content != "Need clarification before continuing." {
			t.Fatalf("parked reasoning item = %+v, want completed", foundReasoning)
		}
	})
}

func TestToolUpdateStreamsLiveOutputAndIgnoresPostSettle(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, Policy{})
	st := h.store
	scope := h.scope
	sess, err := st.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	tr, _, err := st.CreateTurn(ctx, assistant.Turn{
		Cluster: scope.Cluster, ID: "t-tool-upd", SessionID: sess.ID, Actor: "alice",
		Status: assistant.TurnRunning, Revision: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := h.a.newRunner(sess, tr)
	line := 19
	call := runtime.ToolCall{ID: "c1", Name: "run_command", Arguments: `{"CommandLine":"ls"}`}
	if err := r.ToolStart(ctx, call); err != nil {
		t.Fatal(err)
	}
	call.Kind = "execute"
	call.Locations = []runtime.ToolLocation{{Path: "/repo/app.go", Line: &line}}
	if err := r.ToolUpdate(ctx, runtime.ToolUpdate{Call: call, Result: "line 1\n"}); err != nil {
		t.Fatal(err)
	}
	liveEvents, err := st.ListEvents(ctx, scope.Cluster, sess.ID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	var sawUpdated bool
	for _, ev := range liveEvents {
		if ev.Type == assistant.EventItemUpdated && strings.Contains(string(ev.Data), "line 1") {
			sawUpdated = true
		}
	}
	if !sawUpdated {
		t.Fatalf("expected live item.updated event with output before ToolEnd, got %+v", liveEvents)
	}
	if err := r.ToolEnd(ctx, runtime.ToolResult{Call: call, Result: "final output"}); err != nil {
		t.Fatal(err)
	}
	// Late update after ToolEnd must be ignored.
	if err := r.ToolUpdate(ctx, runtime.ToolUpdate{Call: call, Result: "stale"}); err != nil {
		t.Fatal(err)
	}

	items, err := st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Status != assistant.ItemCompleted || items[0].Content != "final output" {
		t.Fatalf("items = %+v, want settled tool with final output", items)
	}
	var td toolData
	if err := json.Unmarshal(items[0].Data, &td); err != nil {
		t.Fatal(err)
	}
	if td.Kind != "execute" || len(td.Locations) != 1 || td.Locations[0].Path != "/repo/app.go" || *td.Locations[0].Line != 19 {
		t.Fatalf("toolData = %+v", td)
	}
	events, err := st.ListEvents(ctx, scope.Cluster, sess.ID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		if ev.Type == assistant.EventItemUpdated || strings.Contains(string(ev.Data), "stale") {
			t.Fatalf("expected item.updated pruned after ToolEnd and late update ignored, got %+v", events)
		}
	}
}

func TestToolUpdateCoalescesWithTrailingFlushAndSeedsOnResume(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, Policy{})
	h.a.cfg.CoalesceInterval = 40 * time.Millisecond
	st, scope := h.store, h.scope
	sess, err := st.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	tr, _, err := st.CreateTurn(ctx, assistant.Turn{
		Cluster: scope.Cluster, ID: "t-tool-coalesce", SessionID: sess.ID, Actor: "alice",
		Status: assistant.TurnRunning, StartedAt: time.Now(), Revision: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	r := h.a.newRunner(sess, tr)
	defer r.close()
	// Unknown call ID before ToolStart returns nil (no turn abort).
	if err := r.ToolUpdate(ctx, runtime.ToolUpdate{Call: runtime.ToolCall{ID: "missing", Name: "x"}, Result: "early"}); err != nil {
		t.Fatalf("unknown call ID ToolUpdate failed: %v", err)
	}
	call := runtime.ToolCall{ID: "c1", Name: "run_command", Kind: "execute", Arguments: `{"cmd":"echo"}`}
	if err := r.ToolStart(ctx, call); err != nil {
		t.Fatal(err)
	}
	// Immediate update sets lastPersist; burst update within CoalesceInterval must flush trailing output.
	if err := r.ToolUpdate(ctx, runtime.ToolUpdate{Call: call, Result: "first"}); err != nil {
		t.Fatal(err)
	}
	if err := r.ToolUpdate(ctx, runtime.ToolUpdate{Call: call, Result: "trailing-output"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	items, err := st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 10})
	if err != nil || len(items) != 1 || items[0].Content != "trailing-output" {
		t.Fatalf("trailing ToolUpdate was not flushed: items=%+v err=%v", items, err)
	}
	if err := r.ToolEnd(ctx, runtime.ToolResult{Call: call, Result: "done"}); err != nil {
		t.Fatal(err)
	}

	// Resumed runner must seed settled tool items and never regress them to in_progress.
	r2 := h.a.newRunner(sess, tr)
	defer r2.close()
	if err := r2.ToolUpdate(ctx, runtime.ToolUpdate{Call: call, Result: "stale-replay"}); err != nil {
		t.Fatal(err)
	}
	items, err = st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 10})
	if err != nil || len(items) != 1 || items[0].Status != assistant.ItemCompleted || items[0].Content != "done" {
		t.Fatalf("resumed ToolUpdate regressed settled item: %+v err=%v", items, err)
	}

	// seedToolStateLocked hashes canonical toolData (immune to Postgres jsonb formatting) and keeps existing entries.
	sess2, err := st.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	tr2, _, err := st.CreateTurn(ctx, assistant.Turn{
		Cluster: scope.Cluster, ID: "t-tool-jsonb", SessionID: sess2.ID, Actor: "alice",
		Status: assistant.TurnRunning, StartedAt: time.Now(), Revision: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate Postgres jsonb reordered/spaced formatting.
	if _, err := st.AppendItem(ctx, assistant.Item{
		Cluster: scope.Cluster, SessionID: sess2.ID, TurnID: tr2.ID,
		ID: toolItemID(tr2.ID, "c-jsonb"), Type: assistant.ItemToolCall, Status: assistant.ItemInProgress,
		Content: "same", Data: json.RawMessage(`{ "kind": "execute", "name": "bash", "callID": "c-jsonb" }`),
	}); err != nil {
		t.Fatal(err)
	}
	r3 := h.a.newRunner(sess2, tr2)
	defer r3.close()
	if err := r3.ToolUpdate(ctx, runtime.ToolUpdate{Call: runtime.ToolCall{ID: "c-jsonb", Name: "bash", Kind: "execute"}, Result: "same"}); err != nil {
		t.Fatal(err)
	}
	evs, err := st.ListEvents(ctx, scope.Cluster, sess2.ID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if ev.Type == assistant.EventItemUpdated {
			t.Fatalf("expected canonical jsonb digest dedup to suppress duplicate item.updated, got %+v", evs)
		}
	}

	// Reverting A -> B (coalesced) -> A within CoalesceInterval cancels the pending B timer.
	revCall := runtime.ToolCall{ID: "c-rev", Name: "run_command", Kind: "execute"}
	if err := r3.ToolStart(ctx, revCall); err != nil {
		t.Fatal(err)
	}
	if err := r3.ToolUpdate(ctx, runtime.ToolUpdate{Call: revCall, Result: "A"}); err != nil {
		t.Fatal(err)
	}
	if err := r3.ToolUpdate(ctx, runtime.ToolUpdate{Call: revCall, Result: "B"}); err != nil {
		t.Fatal(err)
	}
	if err := r3.ToolUpdate(ctx, runtime.ToolUpdate{Call: revCall, Result: "A"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	revItems, err := st.ListItems(ctx, scope.Cluster, sess2.ID, store.ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range revItems {
		if it.ID == toolItemID(tr2.ID, "c-rev") && it.Content != "A" {
			t.Fatalf("pending stale update overwrote reverted value: got %q, want %q", it.Content, "A")
		}
	}
}
