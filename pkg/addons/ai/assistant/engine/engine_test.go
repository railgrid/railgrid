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
	if failTurnErr != nil && event.Type == assistant.EventTurnStarted {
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

	// If turn.started succeeds and the subsequent item.completed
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
	ephCh, releaseEph, err := st.WatchEphemeral(ctx, scope.Cluster, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseEph()

	drainEph := func() []assistant.Event {
		var out []assistant.Event
		for {
			select {
			case ev := <-ephCh:
				out = append(out, ev)
			default:
				return out
			}
		}
	}
	reassemble := func(evs []assistant.Event) []struct {
		id       string
		status   assistant.ItemStatus
		afterSeq int64
		content  string
	} {
		type acc struct {
			id       string
			status   assistant.ItemStatus
			afterSeq int64
			content  strings.Builder
		}
		var order []string
		byID := map[string]*acc{}
		for _, ev := range evs {
			if ev.Seq != 0 {
				t.Fatalf("ephemeral event had non-zero seq: %+v", ev)
			}
			switch ev.Type {
			case assistant.EventItemStarted:
				var payload struct {
					Item assistant.Item `json:"item"`
				}
				if err := json.Unmarshal(ev.Data, &payload); err != nil {
					t.Fatal(err)
				}
				var meta reasoningMeta
				_ = json.Unmarshal(payload.Item.Data, &meta)
				if _, ok := byID[payload.Item.ID]; !ok {
					order = append(order, payload.Item.ID)
					byID[payload.Item.ID] = &acc{id: payload.Item.ID, status: payload.Item.Status, afterSeq: meta.AfterSeq}
				}
			case assistant.EventItemDelta:
				var payload reasoningDeltaPayload
				if err := json.Unmarshal(ev.Data, &payload); err != nil {
					t.Fatal(err)
				}
				if len(ev.Data) > maxReasoningDeltaJSONBytes {
					t.Fatalf("reasoning delta JSON len = %d, want <= %d", len(ev.Data), maxReasoningDeltaJSONBytes)
				}
				if payload.Type != assistant.ItemReasoning {
					t.Fatalf("reasoning delta type = %q, want %q", payload.Type, assistant.ItemReasoning)
				}
				if a := byID[ev.ItemID]; a != nil {
					a.content.WriteString(payload.Delta)
				}
			case assistant.EventItemCompleted:
				var payload struct {
					Item assistant.Item `json:"item"`
				}
				if err := json.Unmarshal(ev.Data, &payload); err != nil {
					t.Fatal(err)
				}
				if a := byID[payload.Item.ID]; a != nil {
					a.status = payload.Item.Status
				}
			}
		}
		out := make([]struct {
			id       string
			status   assistant.ItemStatus
			afterSeq int64
			content  string
		}, 0, len(order))
		for _, id := range order {
			a := byID[id]
			out = append(out, struct {
				id       string
				status   assistant.ItemStatus
				afterSeq int64
				content  string
			}{id: a.id, status: a.status, afterSeq: a.afterSeq, content: a.content.String()})
		}
		return out
	}

	r := h.a.newRunner(sess, turn)
	large := strings.Repeat("x", 5000)

	r.Reasoning("Inspecting files...")
	if err := r.ToolStart(ctx, runtime.ToolCall{ID: "tc-1", Name: "read_file", Arguments: `{"path":"a.go"}`}); err != nil {
		t.Fatal(err)
	}
	if err := r.ToolEnd(ctx, runtime.ToolResult{Call: runtime.ToolCall{ID: "tc-1", Name: "read_file"}, Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	r.Reasoning(large)
	r.Delta("Here is the answer.")
	if err := r.AssistantMessage(ctx, runtime.AssistantMessage{Content: "Here is the answer.", Phase: assistant.PhaseFinal}); err != nil {
		t.Fatal(err)
	}

	// Durable transcript and event log contain zero reasoning entries.
	items, err := st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		typ     assistant.ItemType
		status  assistant.ItemStatus
		content string
	}{
		{assistant.ItemToolCall, assistant.ItemCompleted, "ok"},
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
	events, err := st.ListEvents(ctx, scope.Cluster, sess.ID, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		if strings.HasPrefix(ev.ItemID, "r-") {
			t.Fatalf("durable assistant_events contains reasoning event: %+v", ev)
		}
	}

	// Live ephemeral stream carried both blocks with correct afterSeq and chunking.
	gotEph := drainEph()
	gotBlocks := reassemble(gotEph)
	if len(gotBlocks) != 2 {
		t.Fatalf("ephemeral reasoning blocks len = %d (%+v), want 2", len(gotBlocks), gotBlocks)
	}
	if gotBlocks[0].status != assistant.ItemCompleted || gotBlocks[0].afterSeq != 0 || gotBlocks[0].content != "Inspecting files..." {
		t.Fatalf("block[0] = %+v", gotBlocks[0])
	}
	if gotBlocks[1].status != assistant.ItemCompleted || gotBlocks[1].afterSeq != 1 || gotBlocks[1].content != large {
		t.Fatalf("block[1] status=%s afterSeq=%d len=%d", gotBlocks[1].status, gotBlocks[1].afterSeq, len(gotBlocks[1].content))
	}

	t.Run("parked turn settles open reasoning ephemerally as completed", func(t *testing.T) {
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
		eph2, rel2, err := st.WatchEphemeral(ctx, scope.Cluster, sess2.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rel2()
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
		for _, it := range items2 {
			if it.Type == assistant.ItemReasoning {
				t.Fatalf("parked reasoning unexpectedly persisted: %+v", it)
			}
		}
		var evs2 []assistant.Event
		for {
			select {
			case ev := <-eph2:
				evs2 = append(evs2, ev)
			default:
				goto done2
			}
		}
	done2:
		blocks2 := reassemble(evs2)
		if len(blocks2) != 1 || blocks2[0].status != assistant.ItemCompleted || blocks2[0].content != "Need clarification before continuing." {
			t.Fatalf("parked ephemeral reasoning = %+v, want 1 completed block", blocks2)
		}
	})

	t.Run("resumed runner anchors to session.ItemSeq, close stops publishing, and flush handles invalid UTF-8 and escapes", func(t *testing.T) {
		sess3, err := st.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
		if err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 4; i++ {
			if _, err := st.AppendItem(ctx, assistant.Item{
				Cluster: scope.Cluster, SessionID: sess3.ID, ID: fmt.Sprintf("pre-%d", i), TurnID: "t-resume",
				Type: assistant.ItemToolCall, Status: assistant.ItemCompleted, Content: "ok",
			}); err != nil {
				t.Fatal(err)
			}
		}
		sess3, err = st.GetSession(ctx, scope, assistant.Viewer{System: true}, sess3.ID)
		if err != nil {
			t.Fatal(err)
		}
		if sess3.ItemSeq != 4 {
			t.Fatalf("sess3.ItemSeq = %d, want 4", sess3.ItemSeq)
		}
		turn3, _, err := st.CreateTurn(ctx, assistant.Turn{
			Cluster: scope.Cluster, ID: "t-resume", SessionID: sess3.ID, Actor: "alice",
			Status: assistant.TurnRunning, Revision: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		eph3, rel3, err := st.WatchEphemeral(ctx, scope.Cluster, sess3.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rel3()

		r3 := h.a.newRunner(sess3, turn3)
		invalid := strings.Repeat("\x80", 3000)
		escaped := strings.Repeat("\x00", 2500)
		r3.Reasoning(invalid)
		r3.Reasoning(escaped)
		r3.mu.Lock()
		r3.closeReasoningLocked(ctx, assistant.ItemCompleted)
		r3.mu.Unlock()

		var evs3 []assistant.Event
		for {
			select {
			case ev := <-eph3:
				evs3 = append(evs3, ev)
			default:
				goto drained3
			}
		}
	drained3:
		blocks3 := reassemble(evs3)
		if len(blocks3) != 1 || blocks3[0].afterSeq != 4 || blocks3[0].status != assistant.ItemCompleted {
			t.Fatalf("resumed block = %+v, want afterSeq=4 completed", blocks3)
		}
		wantInvalid := strings.Repeat("\ufffd", 3000)
		if blocks3[0].content != wantInvalid+escaped {
			t.Fatalf("resumed content len = %d, want %d (invalid UTF-8 and escapes must batch without overflow)", len(blocks3[0].content), len(wantInvalid)+len(escaped))
		}
		if len(evs3) > 16 {
			t.Fatalf("invalid UTF-8 + escapes emitted %d ephemeral events, want batched <= 16", len(evs3))
		}

		// After close(), Reasoning() must neither start a timer nor emit ephemeral events.
		r3.close()
		r3.Reasoning("after close")
		select {
		case ev := <-eph3:
			t.Fatalf("received ephemeral event after runner.close(): %+v", ev)
		case <-time.After(60 * time.Millisecond):
		}
	})
}

func TestEditSessionReconcilesAutoTitleSettings(t *testing.T) {
	h := newHarness(t, Policy{})
	alice := assistant.Viewer{User: "alice"}
	sys := assistant.Viewer{System: true, User: "system"}
	s := h.session(h.a, alice)

	// System writes server-owned autoTitle.
	auto := "Auto Generated Title"
	if _, err := h.a.EditSession(h.ctx(), h.scope, sys, s.ID, store.SessionUpdate{
		Title:    &auto,
		Settings: json.RawMessage(`{"autoTitle":"Auto Generated Title","mode":"plan"}`),
	}); err != nil {
		t.Fatal(err)
	}

	// Non-system settings-only update without autoTitle preserves server-owned autoTitle.
	updated, err := h.a.EditSession(h.ctx(), h.scope, alice, s.ID, store.SessionUpdate{
		Settings: json.RawMessage(`{"folder":"work"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(updated.Settings, &got); err != nil {
		t.Fatal(err)
	}
	if got["autoTitle"] != auto || got["folder"] != "work" {
		t.Fatalf("expected autoTitle preserved alongside folder, got %v", got)
	}

	// Non-system settings-only update attempting to spoof autoTitle keeps the original.
	spoofed, err := h.a.EditSession(h.ctx(), h.scope, alice, s.ID, store.SessionUpdate{
		Settings: json.RawMessage(`{"autoTitle":"Spoofed","folder":"work"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	_ = json.Unmarshal(spoofed.Settings, &got)
	if got["autoTitle"] != auto {
		t.Fatalf("expected spoofed autoTitle overwritten by server value, got %v", got)
	}

	// Invalid JSON settings still fail with store.ErrInvalid.
	if _, err := h.a.EditSession(h.ctx(), h.scope, alice, s.ID, store.SessionUpdate{
		Settings: json.RawMessage(`{invalid`),
	}); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("invalid settings err = %v, want store.ErrInvalid", err)
	}

	// Non-system title edit (even to the exact same text) strips autoTitle.
	renamed, err := h.a.EditSession(h.ctx(), h.scope, alice, s.ID, store.SessionUpdate{
		Title: &auto,
	})
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	_ = json.Unmarshal(renamed.Settings, &got)
	if _, exists := got["autoTitle"]; exists {
		t.Fatalf("expected non-system title edit to strip autoTitle, got %v", got)
	}
	if got["folder"] != "work" {
		t.Fatalf("expected other settings keys preserved on title edit, got %v", got)
	}

	// Non-system settings-only update after autoTitle was stripped cannot forge autoTitle.
	forged, err := h.a.EditSession(h.ctx(), h.scope, alice, s.ID, store.SessionUpdate{
		Settings: json.RawMessage(`{"autoTitle":"Forged","folder":"work"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	_ = json.Unmarshal(forged.Settings, &got)
	if _, exists := got["autoTitle"]; exists {
		t.Fatalf("expected forged autoTitle stripped, got %v", got)
	}

	// Non-system CreateSession strips forged autoTitle while preserving other keys.
	created, err := h.a.CreateSession(h.ctx(), h.scope, alice, SessionSpec{
		Settings: json.RawMessage(`{"autoTitle":"Forged","mode":"plan"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	if err := json.Unmarshal(created.Settings, &got); err != nil {
		t.Fatal(err)
	}
	if _, exists := got["autoTitle"]; exists {
		t.Fatalf("expected forged autoTitle stripped on CreateSession, got %v", got)
	}
	if got["mode"] != "plan" {
		t.Fatalf("expected mode preserved on CreateSession, got %v", got)
	}
}

func TestRunnerToolUpdateTrailingFlushAndSettledGuard(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, Policy{})
	h.a.cfg.CoalesceInterval = 60 * time.Millisecond
	st := h.store
	scope := assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "coder", OwnerUID: "u1"}
	sess, err := st.CreateSession(ctx, assistant.Session{Scope: scope, ID: "s-tool-upd", CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := st.CreateTurn(ctx, assistant.Turn{ID: "t-tool-upd", Cluster: scope.Cluster, SessionID: sess.ID, Trigger: "chat", Status: assistant.TurnRunning, Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	r := h.a.newRunner(sess, turn)
	defer r.close()

	if err := r.ToolStart(ctx, runtime.ToolCall{ID: "tc-u", Name: "bash", Title: "Run tests", Kind: "execute"}); err != nil {
		t.Fatal(err)
	}
	// First output update writes immediately (leading edge).
	if err := r.ToolUpdate(ctx, runtime.ToolCall{ID: "tc-u", Name: "bash", Title: "Run tests", Kind: "execute"}, "line 1\n"); err != nil {
		t.Fatal(err)
	}
	// Output-only update within CoalesceInterval is deferred and flushed on trailing timer.
	if err := r.ToolUpdate(ctx, runtime.ToolCall{ID: "tc-u", Name: "bash", Title: "Run tests", Kind: "execute"}, "line 1\nline 2\n"); err != nil {
		t.Fatal(err)
	}
	items, err := st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 10})
	if err != nil || len(items) != 1 || items[0].Content != "line 1\n" {
		t.Fatalf("expected immediate write before trailing flush, got items=%+v err=%v", items, err)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		items, err = st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 10})
		if err == nil && len(items) == 1 && items[0].Content == "line 1\nline 2\n" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(items) != 1 || items[0].Content != "line 1\nline 2\n" {
		t.Fatalf("expected trailing flush to persist line 2, got %+v", items)
	}

	// Metadata-only update with empty output must preserve prior streamed output.
	if err := r.ToolUpdate(ctx, runtime.ToolCall{ID: "tc-u", Name: "bash", Title: "Run engine tests", Kind: "execute"}, ""); err != nil {
		t.Fatal(err)
	}
	items, err = st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 10})
	if err != nil || len(items) != 1 || items[0].Content != "line 1\nline 2\n" {
		t.Fatalf("expected output preserved on meta update, got %+v err=%v", items, err)
	}

	// Queue a trailing update and settle via ToolEnd before it fires; settled item must not regress.
	if err := r.ToolUpdate(ctx, runtime.ToolCall{ID: "tc-u", Name: "bash", Title: "Run engine tests", Kind: "execute"}, "late throttled\n"); err != nil {
		t.Fatal(err)
	}
	if err := r.ToolEnd(ctx, runtime.ToolResult{Call: runtime.ToolCall{ID: "tc-u", Name: "bash", Title: "Run engine tests"}, Result: "done"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if err := r.ToolUpdate(ctx, runtime.ToolCall{ID: "tc-u", Name: "bash", Title: "Stale"}, "stale"); err != nil {
		t.Fatal(err)
	}
	items, err = st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 10})
	if err != nil || len(items) != 1 || items[0].Status != assistant.ItemCompleted || items[0].Content != "done" {
		t.Fatalf("settled tool regressed: %+v err=%v", items, err)
	}

	// Empty ToolEnd result preserves streamed output, and updateLocked clears RunningSince on terminal status.
	if err := r.ToolStart(ctx, runtime.ToolCall{ID: "tc-preserve", Name: "bash", Title: "Stream"}); err != nil {
		t.Fatal(err)
	}
	if err := r.ToolUpdate(ctx, runtime.ToolCall{ID: "tc-preserve", Name: "bash", Title: "Stream"}, "streamed output\n"); err != nil {
		t.Fatal(err)
	}
	if err := r.ToolEnd(ctx, runtime.ToolResult{Call: runtime.ToolCall{ID: "tc-preserve", Name: "bash", Title: "Stream"}, Result: ""}); err != nil {
		t.Fatal(err)
	}
	items, err = st.ListItems(ctx, scope.Cluster, sess.ID, store.ListOptions{Limit: 10})
	if err != nil || len(items) != 2 || items[1].Status != assistant.ItemCompleted || items[1].Content != "streamed output\n" {
		t.Fatalf("expected ToolEnd to preserve streamed output, got %+v err=%v", items, err)
	}
	r.startWork(ctx)
	if r.current().RunningSince.IsZero() {
		t.Fatalf("expected RunningSince persisted immediately by startWork")
	}
	storedTurn, err := st.GetTurn(ctx, scope.Cluster, turn.ID)
	if err != nil || storedTurn.RunningSince.IsZero() {
		t.Fatalf("expected stored RunningSince set by startWork, got %+v err=%v", storedTurn.RunningSince, err)
	}
	if err := r.update(ctx, func(t *assistant.Turn) { t.Status = assistant.TurnCompleted }); err != nil {
		t.Fatal(err)
	}
	if !r.current().RunningSince.IsZero() {
		t.Fatalf("expected RunningSince cleared on completion, got %v", r.current().RunningSince)
	}
}

func TestRunnerMessageLifecycleAcrossToolsSubagentsAndWhitespace(t *testing.T) {
	ctx := context.Background()
	scope := assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "coder", OwnerUID: "u1"}

	newTurnRunner := func(id string) (*runner, store.Store, string) {
		h := newHarness(t, Policy{})
		sess, err := h.store.CreateSession(ctx, assistant.Session{Scope: scope, ID: "s-" + id, CreatedBy: "alice", Visibility: assistant.VisibilityShared})
		if err != nil {
			t.Fatal(err)
		}
		turn, _, err := h.store.CreateTurn(ctx, assistant.Turn{ID: "t-" + id, Cluster: scope.Cluster, SessionID: sess.ID, Trigger: "chat", Status: assistant.TurnRunning, Actor: "alice"})
		if err != nil {
			t.Fatal(err)
		}
		r := h.a.newRunner(sess, turn)
		t.Cleanup(r.close)
		return r, h.store, sess.ID
	}

	// 1. Leading whitespace-only delta before ToolStart opens no agent_message item.
	r1, st1, sess1 := newTurnRunner("ws-tool")
	r1.Delta("\n")
	if err := r1.ToolStart(ctx, runtime.ToolCall{ID: "tc-1", Name: "bash", Title: "Commit and push"}); err != nil {
		t.Fatal(err)
	}
	if err := r1.ToolEnd(ctx, runtime.ToolResult{Call: runtime.ToolCall{ID: "tc-1", Name: "bash"}, Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	r1.Delta("Opened PR #1464")
	if err := r1.AssistantMessage(ctx, runtime.AssistantMessage{Content: "Opened PR #1464", Phase: assistant.PhaseFinal}); err != nil {
		t.Fatal(err)
	}
	items1, err := st1.ListItems(ctx, scope.Cluster, sess1, store.ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(items1) != 2 {
		t.Fatalf("expected 2 items (tool_call, final agent_message), got %d: %+v", len(items1), items1)
	}
	if items1[0].Type != assistant.ItemToolCall || items1[1].Type != assistant.ItemAgentMessage || items1[1].Phase != assistant.PhaseFinal || items1[1].Content != "Opened PR #1464" {
		t.Fatalf("unexpected item ordering/content: %+v", items1)
	}
	if items1[1].Seq <= items1[0].Seq {
		t.Fatalf("expected final message seq (%d) > tool_call seq (%d)", items1[1].Seq, items1[0].Seq)
	}

	// 2. Non-whitespace commentary before ToolStart settles as PhaseCommentary before tool_call and PhaseFinal.
	r2, st2, sess2 := newTurnRunner("comm-tool")
	r2.Delta("Checking files...")
	if err := r2.ToolStart(ctx, runtime.ToolCall{ID: "tc-1", Name: "bash"}); err != nil {
		t.Fatal(err)
	}
	if err := r2.ToolEnd(ctx, runtime.ToolResult{Call: runtime.ToolCall{ID: "tc-1", Name: "bash"}, Result: "ok"}); err != nil {
		t.Fatal(err)
	}
	r2.Delta("Done.")
	if err := r2.AssistantMessage(ctx, runtime.AssistantMessage{Content: "Done.", Phase: assistant.PhaseFinal}); err != nil {
		t.Fatal(err)
	}
	items2, err := st2.ListItems(ctx, scope.Cluster, sess2, store.ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(items2) != 3 {
		t.Fatalf("expected 3 items (commentary, tool_call, final), got %d: %+v", len(items2), items2)
	}
	if items2[0].Type != assistant.ItemAgentMessage || items2[0].Phase != assistant.PhaseCommentary || items2[0].Content != "Checking files..." {
		t.Fatalf("unexpected commentary item: %+v", items2[0])
	}
	if items2[1].Type != assistant.ItemToolCall {
		t.Fatalf("expected tool_call second, got %+v", items2[1])
	}
	if items2[2].Type != assistant.ItemAgentMessage || items2[2].Phase != assistant.PhaseFinal || items2[2].Content != "Done." {
		t.Fatalf("unexpected final item: %+v", items2[2])
	}
	if items2[0].Seq >= items2[1].Seq || items2[1].Seq >= items2[2].Seq {
		t.Fatalf("expected strictly increasing seqs, got %d, %d, %d", items2[0].Seq, items2[1].Seq, items2[2].Seq)
	}

	// 3. New Subagent closes pre-subagent text as PhaseCommentary, while updates to an already-known
	//    subagent do not close a newly streaming r.message.
	r3, st3, sess3 := newTurnRunner("subagent")
	r3.Delta("Launching helper...")
	if err := r3.Subagent(ctx, runtime.Subagent{ID: "sub-1", Role: "helper", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	r3.Delta("Summarizing")
	if err := r3.Subagent(ctx, runtime.Subagent{ID: "sub-1", Role: "helper", Status: "completed", Final: "Helper done"}); err != nil {
		t.Fatal(err)
	}
	r3.Delta(" result.")
	if err := r3.AssistantMessage(ctx, runtime.AssistantMessage{Content: "Summarizing result.", Phase: assistant.PhaseFinal}); err != nil {
		t.Fatal(err)
	}
	items3, err := st3.ListItems(ctx, scope.Cluster, sess3, store.ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(items3) != 3 {
		t.Fatalf("expected 3 items (commentary, subagent, final), got %d: %+v", len(items3), items3)
	}
	if items3[0].Type != assistant.ItemAgentMessage || items3[0].Phase != assistant.PhaseCommentary || items3[0].Content != "Launching helper..." {
		t.Fatalf("unexpected pre-subagent commentary item: %+v", items3[0])
	}
	if items3[1].Type != assistant.ItemSubagent || items3[1].Status != assistant.ItemCompleted {
		t.Fatalf("unexpected subagent item: %+v", items3[1])
	}
	if items3[2].Type != assistant.ItemAgentMessage || items3[2].Phase != assistant.PhaseFinal || items3[2].Content != "Summarizing result." {
		t.Fatalf("unexpected post-subagent final item: %+v", items3[2])
	}

	// 4. Mid-stream whitespace chunk is preserved once r.message is open.
	r4, st4, sess4 := newTurnRunner("mid-ws")
	r4.Delta("Hello")
	r4.Delta(" ")
	r4.Delta("world")
	r4.mu.Lock()
	streamed := ""
	if r4.message != nil {
		streamed = r4.message.text.String()
	}
	r4.mu.Unlock()
	if streamed != "Hello world" {
		t.Fatalf("streamed text = %q, want %q", streamed, "Hello world")
	}
	if err := r4.AssistantMessage(ctx, runtime.AssistantMessage{Content: streamed, Phase: assistant.PhaseFinal}); err != nil {
		t.Fatal(err)
	}
	items4, err := st4.ListItems(ctx, scope.Cluster, sess4, store.ListOptions{Limit: 10})
	if err != nil || len(items4) != 1 || items4[0].Content != "Hello world" {
		t.Fatalf("unexpected mid-ws items: %+v err=%v", items4, err)
	}
}

func TestStartTurnWithItemReturnsOpeningUserMessageAndIdempotentReplay(t *testing.T) {
	h := newHarness(t, Policy{})
	s, err := h.a.CreateSession(h.ctx(), h.scope, alice, SessionSpec{Title: "turn-item"})
	if err != nil {
		t.Fatal(err)
	}
	turn, item, err := h.a.StartTurnWithItem(h.ctx(), h.scope, alice, s.ID, TurnRequest{
		Content:         "hello world",
		ClientRequestID: "req-item-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if item == nil {
		t.Fatal("expected opening user_message item, got nil")
	}
	if item.ID != "u-"+turn.ID || item.TurnID != turn.ID || item.Type != assistant.ItemUserMessage || item.Content != "hello world" || item.Seq <= 0 {
		t.Fatalf("unexpected opening item: %+v (turn %s)", item, turn.ID)
	}
	for i := 0; i < 35; i++ {
		if _, err := h.store.AppendItem(h.ctx(), assistant.Item{
			Cluster:   h.scope.Cluster,
			SessionID: s.ID,
			ID:        fmt.Sprintf("extra-%d", i),
			TurnID:    turn.ID,
			Type:      assistant.ItemNotice,
			Status:    assistant.ItemCompleted,
			Content:   fmt.Sprintf("extra %d", i),
		}); err != nil {
			t.Fatalf("append extra item %d: %v", i, err)
		}
	}
	replayTurn, replayItem, err := h.a.StartTurnWithItem(h.ctx(), h.scope, alice, s.ID, TurnRequest{
		Content:         "hello world",
		ClientRequestID: "req-item-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if replayTurn.ID != turn.ID {
		t.Fatalf("replay turn ID = %s, want %s", replayTurn.ID, turn.ID)
	}
	if len(replayTurn.Checkpoint) != 0 {
		t.Fatalf("replay turn leaked checkpoint: %s", replayTurn.Checkpoint)
	}
	if replayItem == nil || replayItem.ID != item.ID || replayItem.Seq != item.Seq {
		t.Fatalf("unexpected replay item: %+v (want %+v)", replayItem, item)
	}
}

type funcToolSource func(context.Context, tools.TurnInfo) (tools.Set, error)

func (f funcToolSource) Open(ctx context.Context, info tools.TurnInfo) (tools.Set, error) {
	return f(ctx, info)
}

func TestRunnerInputConcurrentSourcesPrecedenceAndDedupDropped(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, Policy{})
	sess, err := h.store.CreateSession(ctx, assistant.Session{
		Scope:      h.scope,
		ID:         "s-src-precedence",
		CreatedBy:  "alice",
		Visibility: assistant.VisibilityShared,
	})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := h.store.CreateTurn(ctx, assistant.Turn{
		ID:        "t-src-precedence",
		Cluster:   h.scope.Cluster,
		SessionID: sess.ID,
		Trigger:   "chat",
		Status:    assistant.TurnRunning,
		Actor:     "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	r := h.a.newRunner(sess, turn)
	defer r.close()

	src1 := funcToolSource(func(context.Context, tools.TurnInfo) (tools.Set, error) {
		time.Sleep(40 * time.Millisecond)
		return tools.Set{
			Tools: []tools.Tool{{
				Name:     "shared_tool",
				Effect:   assistant.ToolRead,
				Approval: tools.ApprovalNever,
				Exec:     func(context.Context, json.RawMessage) (string, error) { return "first", nil },
			}},
		}, nil
	})
	src2 := funcToolSource(func(context.Context, tools.TurnInfo) (tools.Set, error) {
		return tools.Set{
			Tools: []tools.Tool{
				{
					Name:     "shared_tool",
					Effect:   assistant.ToolRead,
					Approval: tools.ApprovalNever,
					Exec:     func(context.Context, json.RawMessage) (string, error) { return "second", nil },
				},
				{
					Name:     "shared_tool",
					Effect:   assistant.ToolRead,
					Approval: tools.ApprovalNever,
					Exec:     func(context.Context, json.RawMessage) (string, error) { return "second", nil },
				},
			},
		}, nil
	})

	in, closeSources, err := r.input(ctx, Plan{Sources: []tools.Source{src1, src2}})
	defer closeSources()
	if err != nil {
		t.Fatalf("r.input failed: %v", err)
	}
	if len(in.Tools) != 1 || in.Tools[0].Name != "shared_tool" {
		t.Fatalf("expected 1 shared_tool, got %+v", in.Tools)
	}
	callCtx := tools.WithCall(ctx, tools.Call{ID: "call-1", Name: "shared_tool"})
	got, err := in.Tools[0].Exec(callCtx, json.RawMessage(`{}`))
	if err != nil || got != "first" {
		t.Fatalf("shared_tool executed %q (err=%v), want %q", got, err, "first")
	}

	const wantNotice = "These tools are left out because another tool has their name: shared_tool."
	found := false
	for _, s := range in.System {
		if s == wantNotice {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected system prompt to contain %q, got %+v", wantNotice, in.System)
	}
}

func TestRunnerInputTurnSystemAndCacheKey(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, Policy{})

	makeRunner := func(cluster, sessionID, turnID string) *runner {
		scope := h.scope
		scope.Cluster = cluster
		sess := assistant.Session{Scope: scope, ID: sessionID, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate}
		turn := assistant.Turn{ID: turnID, Cluster: cluster, SessionID: sessionID, Trigger: "chat", Status: assistant.TurnRunning, Actor: "alice"}
		return h.a.newRunner(sess, turn)
	}

	src1 := funcToolSource(func(context.Context, tools.TurnInfo) (tools.Set, error) {
		time.Sleep(30 * time.Millisecond)
		return tools.Set{
			Instructions:     []string{"src1-static"},
			TurnInstructions: []string{"src1-turn"},
		}, nil
	})
	src2 := funcToolSource(func(context.Context, tools.TurnInfo) (tools.Set, error) {
		return tools.Set{
			Instructions:     []string{"src2-static"},
			TurnInstructions: []string{"src2-turn"},
		}, nil
	})

	planTurnSys := []string{"plan-turn"}
	plan := Plan{
		System:     []string{"plan-static"},
		TurnSystem: planTurnSys,
		Sources:    []tools.Source{src1, src2},
	}

	r1 := makeRunner("c1", "sess-a", "turn-1")
	defer r1.close()
	in1, close1, err := r1.input(ctx, plan)
	defer close1()
	if err != nil {
		t.Fatalf("r1.input: %v", err)
	}
	// Mutate caller slice to verify defensive copy.
	planTurnSys[0] = "mutated"

	wantSystem := []string{"plan-static", "src1-static", "src2-static"}
	if strings.Join(in1.System, "|") != strings.Join(wantSystem, "|") {
		t.Fatalf("in1.System = %v, want %v", in1.System, wantSystem)
	}
	wantTurnSystem := []string{"plan-turn", "src1-turn", "src2-turn"}
	if strings.Join(in1.TurnSystem, "|") != strings.Join(wantTurnSystem, "|") {
		t.Fatalf("in1.TurnSystem = %v, want %v", in1.TurnSystem, wantTurnSystem)
	}
	if len(in1.CacheKey) != 32 {
		t.Fatalf("in1.CacheKey = %q (len %d), want 32 hex chars", in1.CacheKey, len(in1.CacheKey))
	}

	// Same cluster + session across a second turn produces identical CacheKey.
	r2 := makeRunner("c1", "sess-a", "turn-2")
	defer r2.close()
	in2, close2, err := r2.input(ctx, Plan{System: []string{"plan-static"}})
	defer close2()
	if err != nil {
		t.Fatalf("r2.input: %v", err)
	}
	if in2.CacheKey != in1.CacheKey {
		t.Fatalf("CacheKey changed across turns in same session: %q vs %q", in2.CacheKey, in1.CacheKey)
	}

	// Different session ID or different cluster produces distinct CacheKeys.
	rOtherSess := makeRunner("c1", "sess-b", "turn-1")
	defer rOtherSess.close()
	inOtherSess, close3, err := rOtherSess.input(ctx, Plan{})
	defer close3()
	if err != nil {
		t.Fatalf("rOtherSess.input: %v", err)
	}
	if inOtherSess.CacheKey == in1.CacheKey {
		t.Fatalf("expected distinct CacheKey for different session, both %q", in1.CacheKey)
	}

	rOtherCluster := makeRunner("c2", "sess-a", "turn-1")
	defer rOtherCluster.close()
	inOtherCluster, close4, err := rOtherCluster.input(ctx, Plan{})
	defer close4()
	if err != nil {
		t.Fatalf("rOtherCluster.input: %v", err)
	}
	if inOtherCluster.CacheKey == in1.CacheKey {
		t.Fatalf("expected distinct CacheKey for different cluster, both %q", in1.CacheKey)
	}

	// Empty session ID leaves CacheKey empty.
	rEmpty := makeRunner("c1", "", "turn-1")
	defer rEmpty.close()
	inEmpty, close5, err := rEmpty.input(ctx, Plan{})
	defer close5()
	if err != nil {
		t.Fatalf("rEmpty.input: %v", err)
	}
	if inEmpty.CacheKey != "" {
		t.Fatalf("expected empty CacheKey for empty session ID, got %q", inEmpty.CacheKey)
	}
}

func TestStartTurnSupersedesWaitingQuestion(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	var secondReq llm.Request
	h.script.add(
		call("ask-1", tools.AskUserName, `{"question":"Which storage bucket?"}`),
		func(_ context.Context, req llm.Request, _ func(llm.Delta)) (llm.Response, error) {
			secondReq = req
			return llm.Response{Content: "got it"}, nil
		},
	)
	s := h.session(h.a, alice)
	t1 := h.wait(h.start(h.a, s, "set up exports", "req-1"), assistant.TurnWaiting)

	// StartTurn supersedes the waiting question and starts turn 2 cleanly.
	t2, err := h.a.StartTurn(h.ctx(), h.scope, alice, s.ID, TurnRequest{Content: "Use S3 with 90-day retention", ClientRequestID: "req-2"})
	if err != nil {
		t.Fatalf("StartTurn over waiting question: %v", err)
	}
	done2 := h.wait(t2, assistant.TurnCompleted)
	if answer(done2) != "got it" {
		t.Fatalf("turn 2 answer = %q, want 'got it'", answer(done2))
	}

	// Turn 1 finished cleanly as TurnCompleted with superseded result.
	got1, err := h.store.GetTurn(h.ctx(), h.scope.Cluster, t1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got1.Status != assistant.TurnCompleted || !strings.Contains(string(got1.Result), `"superseded":true`) {
		t.Fatalf("turn 1 = %+v, want completed with superseded:true", got1)
	}

	// Pending request was canceled with superseded:true.
	pending, err := h.a.Requests(h.ctx(), h.scope, alice, s.ID, assistant.RequestPending)
	if err != nil || len(pending) != 0 {
		t.Fatalf("expected 0 pending requests, got %+v (err=%v)", pending, err)
	}
	canceled, err := h.a.Requests(h.ctx(), h.scope, alice, s.ID, assistant.RequestCanceled)
	if err != nil || len(canceled) != 1 || !strings.Contains(string(canceled[0].Response), `"superseded":true`) {
		t.Fatalf("canceled requests = %+v (err=%v), want 1 with superseded:true", canceled, err)
	}

	// Transcript sent to turn 2 pairs assistant[tool_use: ask_user] -> tool[superseded] -> user[turn 2].
	n := len(secondReq.Messages)
	if n < 3 {
		t.Fatalf("turn 2 messages = %+v, want at least 3", secondReq.Messages)
	}
	if secondReq.Messages[n-3].Role != runtime.RoleAssistant || len(secondReq.Messages[n-3].ToolCalls) != 1 || secondReq.Messages[n-3].ToolCalls[0].ID != "ask-1" {
		t.Fatalf("expected ask_user tool call before tool result, got %+v", secondReq.Messages[n-3:])
	}
	if secondReq.Messages[n-2].Role != runtime.RoleTool || secondReq.Messages[n-2].ToolCallID != "ask-1" || secondReq.Messages[n-2].Content != supersededQuestionToolResult {
		t.Fatalf("expected superseded tool result, got %+v", secondReq.Messages[n-2])
	}
	if secondReq.Messages[n-1].Role != runtime.RoleUser || secondReq.Messages[n-1].Content != "Use S3 with 90-day retention" {
		t.Fatalf("expected turn 2 user message last, got %+v", secondReq.Messages[n-1])
	}
}

func TestStartTurnDoesNotSupersedeApproval(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("d1", "deploy", `{}`), say("deployed"))
	s := h.session(h.a, alice)
	h.wait(h.start(h.a, s, "deploy it", "req-1"), assistant.TurnWaiting)

	if _, err := h.a.StartTurn(h.ctx(), h.scope, alice, s.ID, TurnRequest{Content: "also check logs", ClientRequestID: "req-2"}); !errors.Is(err, store.ErrTurnActive) {
		t.Fatalf("StartTurn over approval = %v, want ErrTurnActive", err)
	}
	// Steer during approval still works.
	if _, err := h.a.Steer(h.ctx(), h.scope, alice, s.ID, SteerRequest{Content: "be careful"}); err != nil {
		t.Fatalf("Steer during approval: %v", err)
	}
}

func TestStartTurnDoesNotSupersedeTriggeredTurn(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("ask-1", tools.AskUserName, `{"question":"Which cluster?"}`), say("ok"))
	s := h.session(h.a, alice)
	t1, err := h.a.StartTurn(h.ctx(), h.scope, alice, s.ID, TurnRequest{Content: "deploy", Trigger: "channel", ClientRequestID: "req-1"})
	if err != nil {
		t.Fatal(err)
	}
	h.wait(t1, assistant.TurnWaiting)
	if _, err := h.a.StartTurn(h.ctx(), h.scope, alice, s.ID, TurnRequest{Content: "staging", ClientRequestID: "req-2"}); !errors.Is(err, store.ErrTurnActive) {
		t.Fatalf("interactive StartTurn over triggered waiting question = %v, want ErrTurnActive", err)
	}

	// Triggered StartTurn also must not supersede an interactive waiting question.
	h2 := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h2.script.add(call("ask-2", tools.AskUserName, `{"question":"Which env?"}`), say("ok"))
	s2 := h2.session(h2.a, alice)
	h2.wait(h2.start(h2.a, s2, "check env", "req-a"), assistant.TurnWaiting)
	if _, err := h2.a.StartTurn(h2.ctx(), h2.scope, alice, s2.ID, TurnRequest{Content: "event", Trigger: "event", ClientRequestID: "req-b"}); !errors.Is(err, store.ErrTurnActive) {
		t.Fatalf("triggered StartTurn over interactive waiting question = %v, want ErrTurnActive", err)
	}
}

func TestSteerRejectedWhileWaitingOnQuestion(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("ask-1", tools.AskUserName, `{"question":"Which env?"}`), say("ok"))
	s := h.session(h.a, alice)
	h.wait(h.start(h.a, s, "deploy", "req-1"), assistant.TurnWaiting)

	if _, err := h.a.Steer(h.ctx(), h.scope, alice, s.ID, SteerRequest{Content: "staging"}); !errors.Is(err, ErrTurnWaitingInput) {
		t.Fatalf("Steer while waiting on question = %v, want ErrTurnWaitingInput", err)
	}
}

func TestStartTurnSupersedeIdempotentRetry(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("ask-1", tools.AskUserName, `{"question":"Which env?"}`), say("done"))
	s := h.session(h.a, alice)
	h.wait(h.start(h.a, s, "deploy", "req-1"), assistant.TurnWaiting)

	t2a, err := h.a.StartTurn(h.ctx(), h.scope, alice, s.ID, TurnRequest{Content: "staging", ClientRequestID: "req-2"})
	if err != nil {
		t.Fatalf("first StartTurn: %v", err)
	}
	t2b, err := h.a.StartTurn(h.ctx(), h.scope, alice, s.ID, TurnRequest{Content: "staging", ClientRequestID: "req-2"})
	if err != nil {
		t.Fatalf("retry StartTurn: %v", err)
	}
	if t2a.ID != t2b.ID {
		t.Fatalf("retry created different turn: %s vs %s", t2a.ID, t2b.ID)
	}
	h.wait(t2a, assistant.TurnCompleted)
}

func TestStartTurnAndRespondRaceOnWaitingQuestion(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	release := make(chan struct{})
	var closeRelease sync.Once
	unlock := func() { closeRelease.Do(func() { close(release) }) }
	defer unlock()
	h.script.add(call("ask-1", tools.AskUserName, `{"question":"Which env?"}`), block(release, say("done")))
	s := h.session(h.a, alice)
	t1 := h.wait(h.start(h.a, s, "deploy", "req-1"), assistant.TurnWaiting)
	pending, err := h.a.Requests(h.ctx(), h.scope, alice, s.ID, assistant.RequestPending)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v (err=%v)", pending, err)
	}

	var wg sync.WaitGroup
	var startErr, respondErr error
	var t2 assistant.Turn
	wg.Add(2)
	go func() {
		defer wg.Done()
		t2, startErr = h.a.StartTurn(h.ctx(), h.scope, alice, s.ID, TurnRequest{Content: "use prod", ClientRequestID: "req-2"})
	}()
	go func() {
		defer wg.Done()
		_, respondErr = h.a.Respond(h.ctx(), h.scope, alice, s.ID, pending[0].ID, Response{Answer: "staging"})
	}()
	wg.Wait()

	if startErr == nil && respondErr == nil {
		t.Fatal("expected either StartTurn or Respond to lose the race")
	}
	if startErr != nil && respondErr != nil {
		t.Fatalf("expected either StartTurn or Respond to win the race: startErr=%v respondErr=%v", startErr, respondErr)
	}
	if startErr != nil && !errors.Is(startErr, store.ErrTurnActive) {
		t.Fatalf("unexpected StartTurn error: %v", startErr)
	}
	if respondErr != nil && !errors.Is(respondErr, store.ErrAlreadyResolved) {
		t.Fatalf("unexpected Respond error: %v", respondErr)
	}
	unlock()
	if startErr == nil {
		h.wait(t2, assistant.TurnCompleted)
	} else {
		h.wait(t1, assistant.TurnCompleted)
	}
}

func TestStartTurnSupersedeSettlesOpenSubagents(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("ask-1", tools.AskUserName, `{"question":"Which env?"}`), say("done"))
	s := h.session(h.a, alice)
	t1 := h.wait(h.start(h.a, s, "deploy", "req-1"), assistant.TurnWaiting)

	subID := "sub-" + t1.ID + "-1"
	subData := mustJSON(runtime.Subagent{
		ID:     subID,
		Role:   "Explorer",
		Status: "running",
		Steps: []runtime.SubagentStep{
			{ID: "step-1", Kind: "tool", Name: "read_file", Status: "in_progress"},
		},
	})
	if _, err := h.store.AppendItem(h.ctx(), assistant.Item{
		Cluster:   h.scope.Cluster,
		SessionID: s.ID,
		ID:        subID,
		TurnID:    t1.ID,
		Type:      assistant.ItemSubagent,
		Status:    assistant.ItemInProgress,
		Data:      subData,
	}); err != nil {
		t.Fatal(err)
	}

	t2 := h.start(h.a, s, "use prod", "req-2")
	h.wait(t2, assistant.TurnCompleted)

	subItem, err := h.store.GetItem(h.ctx(), h.scope.Cluster, s.ID, subID)
	if err != nil {
		t.Fatal(err)
	}
	if subItem.Status != assistant.ItemCompleted {
		t.Fatalf("subagent item status = %s, want completed", subItem.Status)
	}
	var sub runtime.Subagent
	if err := json.Unmarshal(subItem.Data, &sub); err != nil {
		t.Fatal(err)
	}
	if sub.Status != "completed" || !sub.Inferred {
		t.Fatalf("subagent = %+v, want status=completed inferred=true", sub)
	}
	if len(sub.Steps) != 1 || sub.Steps[0].Status != "completed" {
		t.Fatalf("subagent steps = %+v, want step completed", sub.Steps)
	}

	events, err := h.store.ListEvents(h.ctx(), h.scope.Cluster, s.ID, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	subCompletedIdx, turnCompletedIdx := -1, -1
	for i, ev := range events {
		if ev.Type == assistant.EventItemCompleted && ev.ItemID == subID {
			subCompletedIdx = i
		}
		if ev.Type == assistant.EventTurnCompleted && ev.TurnID == t1.ID {
			turnCompletedIdx = i
		}
	}
	if subCompletedIdx == -1 || turnCompletedIdx == -1 || subCompletedIdx > turnCompletedIdx {
		t.Fatalf("expected subagent EventItemCompleted (%d) before t1 EventTurnCompleted (%d)", subCompletedIdx, turnCompletedIdx)
	}
}

func TestRespondFallsThroughOnStaleNonSupersedeLease(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("ask-1", tools.AskUserName, `{"question":"Which env?"}`), say("done"))
	s := h.session(h.a, alice)
	t1 := h.wait(h.start(h.a, s, "deploy", "req-1"), assistant.TurnWaiting)
	pending, err := h.a.Requests(h.ctx(), h.scope, alice, s.ID, assistant.RequestPending)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %+v (err=%v)", pending, err)
	}

	// Wait for the parking worker to release its lease before simulating a
	// crashed worker holding a stale non-supersede lease.
	waitFor(t, func() bool {
		got, gerr := h.store.GetTurn(h.ctx(), h.scope.Cluster, t1.ID)
		return gerr == nil && got.Status == assistant.TurnWaiting && got.LeaseOwner == ""
	})
	if _, err := h.store.AcquireLease(h.ctx(), h.scope.Cluster, t1.ID, "dead-worker", 30*time.Second); err != nil {
		t.Fatalf("AcquireLease: %v", err)
	}
	h.a.respondStaleLeaseWait = 50 * time.Millisecond

	ctx, cancel := context.WithTimeout(h.ctx(), 2*time.Second)
	defer cancel()
	start := time.Now()
	resolved, err := h.a.Respond(ctx, h.scope, alice, s.ID, pending[0].ID, Response{Answer: "staging"})
	if err != nil {
		t.Fatalf("Respond failed on stale non-supersede lease: %v", err)
	}
	if resolved.State != assistant.RequestResolved {
		t.Fatalf("resolved state = %s, want resolved", resolved.State)
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Fatalf("Respond waited too long on stale non-supersede lease: %v", elapsed)
	}
}

func TestStartTurnSupersedeWaitsForParkingLease(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("ask-1", tools.AskUserName, `{"question":"Which env?"}`), say("done"))
	s := h.session(h.a, alice)
	t1 := h.wait(h.start(h.a, s, "deploy", "req-1"), assistant.TurnWaiting)

	// Wait for the original worker to release its parking lease first.
	waitFor(t, func() bool {
		got, gerr := h.store.GetTurn(h.ctx(), h.scope.Cluster, t1.ID)
		return gerr == nil && got.Status == assistant.TurnWaiting && got.LeaseOwner == ""
	})

	// While a :respond: lease is held, StartTurn fails fast instead of waiting.
	if _, err := h.store.AcquireLease(h.ctx(), h.scope.Cluster, t1.ID, "b:respond:12345678", 30*time.Second); err != nil {
		t.Fatalf("AcquireLease respond: %v", err)
	}
	h.a.respondStaleLeaseWait = 500 * time.Millisecond
	start := time.Now()
	if _, err := h.a.StartTurn(h.ctx(), h.scope, alice, s.ID, TurnRequest{Content: "prod", ClientRequestID: "req-fast-fail"}); !errors.Is(err, store.ErrTurnActive) {
		t.Fatalf("StartTurn while respond holds lease = %v, want ErrTurnActive", err)
	}
	if elapsed := time.Since(start); elapsed >= 250*time.Millisecond {
		t.Fatalf("StartTurn waited behind respond lease: %v", elapsed)
	}
	if _, err := h.store.ReleaseLease(h.ctx(), h.scope.Cluster, t1.ID, "b:respond:12345678"); err != nil {
		t.Fatalf("ReleaseLease respond: %v", err)
	}

	// Re-acquire a parking worker lease and release it shortly after StartTurn begins.
	if _, err := h.store.AcquireLease(h.ctx(), h.scope.Cluster, t1.ID, "parking-worker", 30*time.Second); err != nil {
		t.Fatalf("AcquireLease parking: %v", err)
	}
	go func() {
		time.Sleep(30 * time.Millisecond)
		_, _ = h.store.ReleaseLease(context.Background(), h.scope.Cluster, t1.ID, "parking-worker")
	}()
	t2, err := h.a.StartTurn(h.ctx(), h.scope, alice, s.ID, TurnRequest{Content: "prod", ClientRequestID: "req-2"})
	if err != nil {
		t.Fatalf("StartTurn after parking lease release: %v", err)
	}
	h.wait(t2, assistant.TurnCompleted)
}
