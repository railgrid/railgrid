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

package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	assistanttitle "github.com/railgrid/railgrid/pkg/addons/ai/assistant/title"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

type recordedTitleCall struct {
	settings resolve.Settings
	input    []*schema.Message
}

type scriptTitleModel struct {
	mu       sync.Mutex
	replies  []string
	errs     []error
	calls    []recordedTitleCall
	started  chan struct{}
	release  chan struct{}
	done     chan struct{}
	canceled chan error
	blocking bool
}

func (m *scriptTitleModel) withSettings(s resolve.Settings) einomodel.BaseChatModel {
	return &boundTitleModel{parent: m, settings: s}
}

type boundTitleModel struct {
	parent   *scriptTitleModel
	settings resolve.Settings
}

func (m *boundTitleModel) Generate(ctx context.Context, input []*schema.Message, _ ...einomodel.Option) (*schema.Message, error) {
	p := m.parent
	defer func() {
		if p.done != nil {
			select {
			case p.done <- struct{}{}:
			default:
			}
		}
	}()
	if p.blocking {
		select {
		case <-p.started:
		default:
			close(p.started)
		}
		select {
		case <-p.release:
		case <-ctx.Done():
			if p.canceled != nil {
				select {
				case p.canceled <- ctx.Err():
				default:
				}
			}
			return nil, ctx.Err()
		}
	}
	p.mu.Lock()
	p.calls = append(p.calls, recordedTitleCall{settings: m.settings, input: input})
	var reply string
	var err error
	if len(p.errs) > 0 {
		err = p.errs[0]
		p.errs = p.errs[1:]
	}
	if err == nil && len(p.replies) > 0 {
		reply = p.replies[0]
		p.replies = p.replies[1:]
	}
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return schema.AssistantMessage(reply, nil), nil
}

func (m *boundTitleModel) Stream(context.Context, []*schema.Message, ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	return nil, errors.New("not implemented")
}

func (m *boundTitleModel) WithTools([]*schema.ToolInfo) (einomodel.BaseChatModel, error) {
	return m, nil
}

func (m *scriptTitleModel) recorded() []recordedTitleCall {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]recordedTitleCall(nil), m.calls...)
}

func startAdapterForTitleTest(t *testing.T, f *fixture, tm *scriptTitleModel) (*engine.Adapter, assistantstore.Store) {
	t.Helper()
	turns := assistantmemory.New()
	adapter, err := engine.New(engine.Options{
		Hooks: &engine.Hooks{Clusters: fakes.Manager{C: f.client, Runs: f.runEvents}, Identities: f.ids, Store: f.own},
		Store: turns,
		Runtimes: map[string]runtime.Runtime{
			modelruntime.Name: modelruntime.New(modelruntime.Options{}),
		},
		TitleModel: func(_ context.Context, s resolve.Settings) (einomodel.BaseChatModel, error) {
			return tm.withSettings(s), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)
	return adapter, turns
}

func scopeOf(a *agentsv1alpha1.Agent) assistant.Scope {
	return assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: a.Name, OwnerUID: string(a.UID)}
}

func waitTurnSettled(t *testing.T, ctx context.Context, turns assistantstore.Store, turnID string) {
	t.Helper()
	for {
		cur, err := turns.GetTurn(ctx, fakes.Cluster, turnID)
		if err == nil && !cur.Status.Active() {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("turn %s did not settle: %v", turnID, err)
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func waitSessionTitle(t *testing.T, ctx context.Context, adapter *engine.Adapter, scope assistant.Scope, viewer assistant.Viewer, sessionID, want string) assistant.Session {
	t.Helper()
	var updated assistant.Session
	var err error
	for {
		updated, err = adapter.Engine().Session(ctx, scope, viewer, sessionID)
		if err == nil && updated.Title == want {
			return updated
		}
		select {
		case <-ctx.Done():
			t.Fatalf("session %s title = %q (err=%v), want %q", sessionID, updated.Title, err, want)
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func TestSessionTitleUsesBackgroundModelAndEmitsSessionUpdated(t *testing.T) {
	a := agent(nil)
	f := newFixture(t, a)
	f.model.script(text("Here is the status."))
	tm := &scriptTitleModel{replies: []string{`"Edge Node Health Check."`}}
	adapter, turns := startAdapterForTitleTest(t, f, tm)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	scope := scopeOf(a)
	viewer := assistant.Viewer{User: "alice"}

	sess, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if sess.Title != "" {
		t.Fatalf("new untitled session had title %q", sess.Title)
	}

	turn, err := adapter.Engine().StartTurn(ctx, scope, viewer, sess.ID, assistantengine.TurnRequest{
		Content:         "Check the health of all edge nodes." + assistanttitle.PageContextMarker + `{"path":"/"}`,
		ClientRequestID: "t-title-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitTurnSettled(t, ctx, turns, turn.ID)
	waitSessionTitle(t, ctx, adapter, scope, viewer, sess.ID, "Edge Node Health Check")

	events, err := turns.ListEvents(ctx, fakes.Cluster, sess.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var sawUpdated bool
	for _, ev := range events {
		if ev.Type == assistant.EventSessionUpdated {
			var payload struct {
				Session assistant.Session `json:"session"`
			}
			if err := json.Unmarshal(ev.Data, &payload); err == nil && payload.Session.Title == "Edge Node Health Check" {
				sawUpdated = true
			}
		}
	}
	if !sawUpdated {
		t.Fatalf("expected %s event carrying generated title; events=%+v", assistant.EventSessionUpdated, events)
	}

	calls := tm.recorded()
	if len(calls) != 1 {
		t.Fatalf("title calls = %d, want 1", len(calls))
	}
	if calls[0].settings.ModelID != "gpt-5-mini" {
		t.Errorf("title model = %q, want background model gpt-5-mini", calls[0].settings.ModelID)
	}
	if calls[0].input[1].Content != "Check the health of all edge nodes." {
		t.Errorf("title prompt = %q, expected page context stripped", calls[0].input[1].Content)
	}
}

func TestSessionTitleFallsBackToSessionOverrideAndPrimaryModel(t *testing.T) {
	a := agent(func(s *agentsv1alpha1.AgentSpec) {
		s.Runtime.Model.Background = nil
		s.Runtime.Model.Fallbacks = []agentsv1alpha1.LocalObjectReference{{Name: "mini"}}
	})
	f := newFixture(t, a)
	f.model.script(text("Running diagnostics."))
	tm := &scriptTitleModel{replies: []string{"Cluster Network Audit Plan"}}
	adapter, turns := startAdapterForTitleTest(t, f, tm)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	scope := scopeOf(a)
	viewer := assistant.Viewer{User: "alice"}

	sess, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{Model: "mini"})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := adapter.Engine().StartTurn(ctx, scope, viewer, sess.ID, assistantengine.TurnRequest{
		Content: "Audit cluster network egress", ClientRequestID: "t-title-override",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitTurnSettled(t, ctx, turns, turn.ID)
	waitSessionTitle(t, ctx, adapter, scope, viewer, sess.ID, "Cluster Network Audit Plan")

	calls := tm.recorded()
	if len(calls) != 1 || calls[0].settings.ModelID != "gpt-5-mini" {
		t.Fatalf("expected title request to use session override model gpt-5-mini, got %+v", calls)
	}
}

func TestSessionTitleFallsBackToFirstLineOnInvalidModelReply(t *testing.T) {
	a := agent(nil)
	f := newFixture(t, a)
	f.model.script(text("Done."))
	tm := &scriptTitleModel{replies: []string{"Hi", "Okay"}}
	adapter, turns := startAdapterForTitleTest(t, f, tm)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	scope := scopeOf(a)
	viewer := assistant.Viewer{User: "alice"}

	sess, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := adapter.Engine().StartTurn(ctx, scope, viewer, sess.ID, assistantengine.TurnRequest{
		Content:         "First line summary\nSecond line details" + assistanttitle.PageContextMarker + `{"path":"/edges"}`,
		ClientRequestID: "t-title-fallback",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitTurnSettled(t, ctx, turns, turn.ID)
	waitSessionTitle(t, ctx, adapter, scope, viewer, sess.ID, "First line summary")

	if calls := tm.recorded(); len(calls) != 1 || calls[0].settings.ModelID != "gpt-5-mini" {
		t.Fatalf("expected 1 title attempt on background model gpt-5-mini, got %+v", calls)
	}
}

func TestSessionTitleGeneratesWhileFirstTurnIsStillActive(t *testing.T) {
	a := agent(nil)
	f := newFixture(t, a)
	f.model.script(
		toolCall("c-ask", "ask_user", `{"question":"Proceed?"}`),
		text("Done."),
	)
	tm := &scriptTitleModel{replies: []string{"Active Turn Title Summary"}}
	adapter, turns := startAdapterForTitleTest(t, f, tm)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	scope := scopeOf(a)
	viewer := assistant.Viewer{User: "alice"}

	sess, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := adapter.Engine().StartTurn(ctx, scope, viewer, sess.ID, assistantengine.TurnRequest{
		Content:         "Audit active workload health",
		ClientRequestID: "t-title-active",
	})
	if err != nil {
		t.Fatal(err)
	}

	var req assistant.Request
	for {
		cur, gerr := turns.GetTurn(ctx, fakes.Cluster, turn.ID)
		if gerr == nil && cur.Status == assistant.TurnWaiting {
			snap, serr := adapter.Engine().Snapshot(ctx, scope, viewer, sess.ID, assistantstore.ListOptions{})
			if serr == nil && len(snap.Requests) > 0 {
				req = snap.Requests[0]
				break
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("timed out waiting for ask_user park")
		case <-time.After(15 * time.Millisecond):
		}
	}

	// Title must be summarized and emitted while Turn 1 is still active (waiting).
	waitSessionTitle(t, ctx, adapter, scope, viewer, sess.ID, "Active Turn Title Summary")

	events, err := turns.ListEvents(ctx, fakes.Cluster, sess.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var sawUpdated bool
	for _, ev := range events {
		if ev.Type == assistant.EventSessionUpdated {
			var payload struct {
				Session assistant.Session `json:"session"`
			}
			if err := json.Unmarshal(ev.Data, &payload); err == nil && payload.Session.Title == "Active Turn Title Summary" {
				sawUpdated = true
			}
		}
	}
	if !sawUpdated {
		t.Fatalf("expected %s event while turn active; events=%+v", assistant.EventSessionUpdated, events)
	}

	if _, err := adapter.Engine().Respond(ctx, scope, viewer, sess.ID, req.ID, assistantengine.Response{Answer: "Yes"}); err != nil {
		t.Fatal(err)
	}
	waitTurnSettled(t, ctx, turns, turn.ID)
	adapter.Close()

	if calls := tm.recorded(); len(calls) != 1 {
		t.Fatalf("title calls = %d, want 1 (onTurnEnd must not re-title)", len(calls))
	}
}

func TestSessionTitlePreservesManualAndConcurrentRenames(t *testing.T) {
	t.Run("explicit title on create skips TitleModel", func(t *testing.T) {
		a := agent(nil)
		f := newFixture(t, a)
		f.model.script(text("Hello there."))
		tm := &scriptTitleModel{replies: []string{"Model Suggested Title Here"}}
		adapter, turns := startAdapterForTitleTest(t, f, tm)

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		scope := scopeOf(a)
		viewer := assistant.Viewer{User: "alice"}

		titled, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{Title: "Manual Name"})
		if err != nil {
			t.Fatal(err)
		}
		t1, err := adapter.Engine().StartTurn(ctx, scope, viewer, titled.ID, assistantengine.TurnRequest{
			Content: "Hello helper", ClientRequestID: "t-title-keep",
		})
		if err != nil {
			t.Fatal(err)
		}
		waitTurnSettled(t, ctx, turns, t1.ID)
		adapter.Close()
		if calls := tm.recorded(); len(calls) != 0 {
			t.Fatalf("expected 0 title model calls when already titled, got %d", len(calls))
		}
	})

	t.Run("manual rename while parked preserves rename across in-flight titling and turn end", func(t *testing.T) {
		a := agent(nil)
		f := newFixture(t, a)
		f.model.script(
			toolCall("c-ask", "ask_user", `{"question":"Proceed?"}`),
			text("Completed after confirm."),
		)
		tm := &scriptTitleModel{
			blocking: true,
			started:  make(chan struct{}),
			release:  make(chan struct{}),
			done:     make(chan struct{}, 1),
			replies:  []string{"Model Suggested Title Here"},
		}
		adapter, turns := startAdapterForTitleTest(t, f, tm)

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		scope := scopeOf(a)
		viewer := assistant.Viewer{User: "alice"}

		midTurn, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{})
		if err != nil {
			t.Fatal(err)
		}
		tMid, err := adapter.Engine().StartTurn(ctx, scope, viewer, midTurn.ID, assistantengine.TurnRequest{
			Content: "Check live nodes", ClientRequestID: "t-title-mid",
		})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-tm.started:
		case <-ctx.Done():
			t.Fatal("timed out waiting for TitleModel.Generate to start")
		}
		var req assistant.Request
		for {
			cur, gerr := turns.GetTurn(ctx, fakes.Cluster, tMid.ID)
			if gerr == nil && cur.Status == assistant.TurnWaiting {
				snap, serr := adapter.Engine().Snapshot(ctx, scope, viewer, midTurn.ID, assistantstore.ListOptions{})
				if serr == nil && len(snap.Requests) > 0 {
					req = snap.Requests[0]
					break
				}
			}
			select {
			case <-ctx.Done():
				t.Fatal("timed out waiting for ask_user park")
			case <-time.After(15 * time.Millisecond):
			}
		}
		midTitle := "Renamed Mid Turn"
		if _, err := adapter.Engine().EditSession(ctx, scope, viewer, midTurn.ID, assistantstore.SessionUpdate{Title: &midTitle}); err != nil {
			t.Fatal(err)
		}
		close(tm.release)
		select {
		case <-tm.done:
		case <-ctx.Done():
			t.Fatal("timed out waiting for TitleModel.Generate to return")
		}
		if _, err := adapter.Engine().Respond(ctx, scope, viewer, midTurn.ID, req.ID, assistantengine.Response{Answer: "Yes"}); err != nil {
			t.Fatal(err)
		}
		waitTurnSettled(t, ctx, turns, tMid.ID)
		adapter.Close()

		gotSess, err := turns.GetSession(ctx, scope, viewer, midTurn.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotSess.Title != midTitle {
			t.Fatalf("session title = %q, want mid-turn rename %q", gotSess.Title, midTitle)
		}
		if calls := tm.recorded(); len(calls) != 1 {
			t.Fatalf("expected 1 title model call total, got %d", len(calls))
		}
	})

	t.Run("concurrent rename while generating wins cleanly", func(t *testing.T) {
		a := agent(nil)
		f := newFixture(t, a)
		f.model.script(text("Running check."))
		tm := &scriptTitleModel{
			blocking: true,
			started:  make(chan struct{}),
			release:  make(chan struct{}),
			done:     make(chan struct{}, 1),
			replies:  []string{"Model Suggested Title Here"},
		}
		adapter, turns := startAdapterForTitleTest(t, f, tm)

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		scope := scopeOf(a)
		viewer := assistant.Viewer{User: "alice"}

		untitled, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{})
		if err != nil {
			t.Fatal(err)
		}
		t2, err := adapter.Engine().StartTurn(ctx, scope, viewer, untitled.ID, assistantengine.TurnRequest{
			Content: "Check worker restarts", ClientRequestID: "concurrent-1",
		})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-tm.started:
		case <-ctx.Done():
			t.Fatal("timed out waiting for TitleModel.Generate to start")
		}
		manual := "User Renamed This"
		if _, err := adapter.Engine().EditSession(ctx, scope, viewer, untitled.ID, assistantstore.SessionUpdate{Title: &manual}); err != nil {
			t.Fatal(err)
		}
		close(tm.release)
		waitTurnSettled(t, ctx, turns, t2.ID)
		select {
		case <-tm.done:
		case <-ctx.Done():
			t.Fatal("timed out waiting for TitleModel.Generate to return")
		}
		adapter.Close()

		// Verify against store directly after Close so in-flight titling has finished.
		gotSess, err := turns.GetSession(ctx, scope, viewer, untitled.ID)
		if err != nil {
			t.Fatal(err)
		}
		if gotSess.Title != manual {
			t.Fatalf("session title = %q, want concurrent user rename %q", gotSess.Title, manual)
		}
	})
}

func TestSessionTitleFallsBackToPrimaryModelOnTransientError(t *testing.T) {
	a := agent(nil)
	f := newFixture(t, a)
	f.model.script(text("Ready."))
	tm := &scriptTitleModel{
		errs:    []error{errors.New("background provider 503")},
		replies: []string{"Primary Model Fallback Title"},
	}
	adapter, turns := startAdapterForTitleTest(t, f, tm)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	scope := scopeOf(a)
	viewer := assistant.Viewer{User: "alice"}

	sess, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := adapter.Engine().StartTurn(ctx, scope, viewer, sess.ID, assistantengine.TurnRequest{
		Content: "Summarize production rollout health", ClientRequestID: "t-title-transient",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitTurnSettled(t, ctx, turns, turn.ID)
	waitSessionTitle(t, ctx, adapter, scope, viewer, sess.ID, "Primary Model Fallback Title")

	calls := tm.recorded()
	if len(calls) != 2 {
		t.Fatalf("expected 2 title calls (background + primary fallback), got %d", len(calls))
	}
	if calls[0].settings.ModelID != "gpt-5-mini" || calls[1].settings.ModelID != "gpt-5" {
		t.Fatalf("unexpected fallback call sequence: %+v", calls)
	}
}

func TestAdapterCloseCancelsInFlightTitleModel(t *testing.T) {
	a := agent(nil)
	f := newFixture(t, a)
	f.model.script(text("Done."))
	tm := &scriptTitleModel{
		blocking: true,
		started:  make(chan struct{}),
		release:  make(chan struct{}),
		done:     make(chan struct{}, 1),
		canceled: make(chan error, 1),
	}
	adapter, turns := startAdapterForTitleTest(t, f, tm)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	scope := scopeOf(a)
	viewer := assistant.Viewer{User: "alice"}

	sess, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := adapter.Engine().StartTurn(ctx, scope, viewer, sess.ID, assistantengine.TurnRequest{
		Content: "Check shutdown cancellation", ClientRequestID: "t-title-close",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitTurnSettled(t, ctx, turns, turn.ID)
	select {
	case <-tm.started:
	case <-ctx.Done():
		t.Fatal("timed out waiting for TitleModel.Generate to start")
	}

	closedAt := time.Now()
	adapter.Close()
	if elapsed := time.Since(closedAt); elapsed > 2*time.Second {
		t.Fatalf("adapter.Close took %v, expected prompt cancellation well below %v", elapsed, assistanttitle.Timeout)
	}
	select {
	case cerr := <-tm.canceled:
		if !errors.Is(cerr, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", cerr)
		}
	default:
		t.Fatal("expected blocked TitleModel.Generate to observe context cancellation")
	}
}

func TestSessionTitleSkipsBackgroundRunsAndHarnessUsesFirstLine(t *testing.T) {
	// Harness-backed agent skips LLM generation and falls back cleanly to first line.
	harnessAgent := agent(func(s *agentsv1alpha1.AgentSpec) {
		s.Runtime = agentsv1alpha1.AgentRuntime{
			Type: agentsv1alpha1.RuntimeHarness,
			Harness: &agentsv1alpha1.AgentHarnessRuntime{
				EdgeRef:     agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
				Harness:     agentsv1alpha1.HarnessClaude,
				ProviderRef: &agentsv1alpha1.LocalObjectReference{Name: "claude"},
			},
		}
	})
	f := newFixture(t, harnessAgent)

	var session assistant.Session
	f.invoke("create-session", map[string]any{}, &session)
	var started struct{ Turn assistant.Turn }
	f.invoke("turn", map[string]any{"sessionID": session.ID, "content": "Inspect harness workspace files\nmore", "clientRequestID": "t-harness-1"}, &started)
	f.events(session.ID, assistant.EventSessionUpdated)

	var snap assistant.SessionSnapshot
	f.invoke("items", map[string]any{"sessionID": session.ID}, &snap)
	if snap.Session.Title != "Inspect harness workspace files" {
		t.Fatalf("harness fallback title = %q, want %q", snap.Session.Title, "Inspect harness workspace files")
	}

	if !engine.Background(agentsv1alpha1.RunTriggerSchedule) || engine.Background("") {
		t.Fatal("engine.Background check failed")
	}
}

func TestSessionTitleDeduplicatesConcurrentTurnsOnSameSession(t *testing.T) {
	a := agent(nil)
	f := newFixture(t, a)
	f.model.script(text("First reply."), text("Second reply."))

	tm := &scriptTitleModel{
		blocking: true,
		started:  make(chan struct{}),
		release:  make(chan struct{}),
		done:     make(chan struct{}, 2),
		replies:  []string{"Deduplicated Single Title"},
	}
	adapter, turns := startAdapterForTitleTest(t, f, tm)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	scope := scopeOf(a)
	viewer := assistant.Viewer{User: "alice"}

	sess, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}
	t1, err := adapter.Engine().StartTurn(ctx, scope, viewer, sess.ID, assistantengine.TurnRequest{
		Content: "Check worker restarts", ClientRequestID: "dedupe-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitTurnSettled(t, ctx, turns, t1.ID)
	select {
	case <-tm.started:
	case <-ctx.Done():
		t.Fatal("timed out waiting for Turn 1 TitleModel.Generate to start")
	}

	// Start and settle Turn 2 while Turn 1's titler is still blocked in flight.
	t2, err := adapter.Engine().StartTurn(ctx, scope, viewer, sess.ID, assistantengine.TurnRequest{
		Content: "And check node logs", ClientRequestID: "dedupe-2",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitTurnSettled(t, ctx, turns, t2.ID)

	close(tm.release)
	select {
	case <-tm.done:
	case <-ctx.Done():
		t.Fatal("timed out waiting for TitleModel.Generate to finish")
	}
	waitSessionTitle(t, ctx, adapter, scope, viewer, sess.ID, "Deduplicated Single Title")
	adapter.Close()

	if calls := tm.recorded(); len(calls) != 1 {
		t.Fatalf("expected 1 deduplicated title model call across concurrent turns, got %d", len(calls))
	}
}

func TestHarnessSessionTitleLifecycleCoalescingAndProtection(t *testing.T) {
	newHarnessFixture := func(t *testing.T) (*fixture, assistant.Scope, assistant.Viewer) {
		t.Helper()
		ha := agent(func(s *agentsv1alpha1.AgentSpec) {
			s.Runtime = agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeHarness,
				Harness: &agentsv1alpha1.AgentHarnessRuntime{
					EdgeRef:     agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
					Harness:     agentsv1alpha1.HarnessClaude,
					ProviderRef: &agentsv1alpha1.LocalObjectReference{Name: "claude"},
				},
			}
		})
		f := newFixture(t, ha)
		return f, scopeOf(ha), assistant.Viewer{User: "alice"}
	}

	nextHarnessConfig := func(t *testing.T, f *fixture) harness.Config {
		t.Helper()
		select {
		case cfg := <-f.harnessConfigs:
			return cfg
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for harness.Config")
			return harness.Config{}
		}
	}

	waitTitle := func(t *testing.T, f *fixture, sessionID, want string) assistant.SessionSnapshot {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		var snap assistant.SessionSnapshot
		for time.Now().Before(deadline) {
			f.invoke("items", map[string]any{"sessionID": sessionID}, &snap)
			if snap.Session.Title == want {
				return snap
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("session %s title = %q, want %q", sessionID, snap.Session.Title, want)
		return snap
	}

	t.Run("upgrades FirstLine, survives stale Settings edit, coalesces burst, respects manual rename", func(t *testing.T) {
		f, _, _ := newHarnessFixture(t)
		var session assistant.Session
		f.invoke("create-session", map[string]any{
			"settings": map[string]any{"mode": "plan", "project": "my-app"},
		}, &session)
		var started struct{ Turn assistant.Turn }
		prompt := "Inspect the entire ACP event pipeline and wire up session_info_update cleanly\nmore details"
		f.invoke("turn", map[string]any{
			"sessionID":       session.ID,
			"content":         prompt,
			"clientRequestID": "t-acp-title-1",
		}, &started)
		cfg := nextHarnessConfig(t, f)
		if cfg.OnSessionTitle == nil {
			t.Fatal("expected interactive harness turn to wire OnSessionTitle")
		}
		f.events(session.ID, assistant.EventSessionUpdated)
		firstLine := assistanttitle.FirstLine(prompt)
		waitTitle(t, f, session.ID, firstLine)

		// Rapid burst coalesces to the final concise title asynchronously.
		cfg.OnSessionTitle(context.Background(), "Intermediate One")
		cfg.OnSessionTitle(context.Background(), "Intermediate Two")
		cfg.OnSessionTitle(context.Background(), "Wire Up ACP\u202e Session Titles")
		snap := waitTitle(t, f, session.ID, "Wire Up ACP Session Titles")

		var settings map[string]any
		if err := json.Unmarshal(snap.Session.Settings, &settings); err != nil {
			t.Fatalf("unmarshal settings: %v", err)
		}
		if settings["mode"] != "plan" || settings["project"] != "my-app" || settings["autoTitle"] != "Wire Up ACP Session Titles" {
			t.Fatalf("settings lost keys or autoTitle: %v", settings)
		}

		// Non-system settings edit omitting autoTitle preserves it so later ACP refinement succeeds.
		f.invoke("edit-session", map[string]any{
			"sessionID": session.ID,
			"settings":  map[string]any{"mode": "plan", "project": "my-app", "folder": "eng"},
		}, &session)
		cfg.OnSessionTitle(context.Background(), "ACP Title Sync")
		snap = waitTitle(t, f, session.ID, "ACP Title Sync")
		settings = nil
		_ = json.Unmarshal(snap.Session.Settings, &settings)
		if settings["folder"] != "eng" || settings["autoTitle"] != "ACP Title Sync" {
			t.Fatalf("expected folder and updated autoTitle, got %v", settings)
		}

		// Manual rename to the EXACT same text strips autoTitle and locks out future ACP updates.
		f.invoke("edit-session", map[string]any{"sessionID": session.ID, "title": "ACP Title Sync"}, &session)
		cfg.OnSessionTitle(context.Background(), "Should Not Overwrite")
		f.adapter.Close()
		var afterClose assistant.SessionSnapshot
		f.invoke("items", map[string]any{"sessionID": session.ID}, &afterClose)
		if afterClose.Session.Title != "ACP Title Sync" {
			t.Fatalf("manual same-text rename overwritten: got %q", afterClose.Session.Title)
		}
	})

	t.Run("explicit title matching FirstLine is never overwritten", func(t *testing.T) {
		f, scope, viewer := newHarnessFixture(t)
		ctx := context.Background()
		prompt := "Refactor legacy session titling fallback"
		explicit, err := f.adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{
			Title: assistanttitle.FirstLine(prompt),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.adapter.Engine().StartTurn(ctx, scope, viewer, explicit.ID, assistantengine.TurnRequest{
			Content: prompt, ClientRequestID: "t-acp-explicit-firstline",
		}); err != nil {
			t.Fatal(err)
		}
		cfg := nextHarnessConfig(t, f)
		cfg.OnSessionTitle(ctx, "Agent Proposed Title")
		f.adapter.Close()
		got, err := f.adapter.Engine().Session(ctx, scope, viewer, explicit.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Title != assistanttitle.FirstLine(prompt) {
			t.Fatalf("explicit title matching FirstLine overwritten: got %q", got.Title)
		}
	})

	t.Run("handles null and malformed Settings cleanly", func(t *testing.T) {
		f, scope, viewer := newHarnessFixture(t)
		ctx := context.Background()
		nullSess, err := f.adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{
			Settings: json.RawMessage(`null`),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.adapter.Engine().StartTurn(ctx, scope, viewer, nullSess.ID, assistantengine.TurnRequest{
			Content: "Handle null settings", ClientRequestID: "t-acp-null",
		}); err != nil {
			t.Fatal(err)
		}
		cfg := nextHarnessConfig(t, f)
		cfg.OnSessionTitle(ctx, "Null Settings Title")
		waitTitle(t, f, nullSess.ID, "Null Settings Title")
	})

	t.Run("background harness run does not wire OnSessionTitle", func(t *testing.T) {
		f, _, _ := newHarnessFixture(t)
		run := createRun(t, f, "harness-bg-title", agentsv1alpha1.RunTriggerAPI, "background task", nil)
		f.reconcileRun(run.Name)
		cfg := nextHarnessConfig(t, f)
		if cfg.OnSessionTitle != nil {
			t.Fatal("background harness turn must not wire OnSessionTitle")
		}
	})

	t.Run("concurrent Settings update is preserved by SettingsPatch", func(t *testing.T) {
		f, scope, viewer := newHarnessFixture(t)
		ctx := context.Background()
		sess, err := f.adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{
			Settings: json.RawMessage(`{"project":"alpha"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.adapter.Engine().StartTurn(ctx, scope, viewer, sess.ID, assistantengine.TurnRequest{
			Content: "Check concurrent patch", ClientRequestID: "t-acp-patch",
		}); err != nil {
			t.Fatal(err)
		}
		cfg := nextHarnessConfig(t, f)
		// Interleave a non-system Settings update concurrently with ACP titling.
		_, err = f.adapter.Engine().EditSession(ctx, scope, viewer, sess.ID, assistantstore.SessionUpdate{
			Settings: json.RawMessage(`{"project":"alpha","mode":"plan"}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		cfg.OnSessionTitle(ctx, "Concurrent Patch Title")
		snap := waitTitle(t, f, sess.ID, "Concurrent Patch Title")
		var got map[string]any
		if err := json.Unmarshal(snap.Session.Settings, &got); err != nil {
			t.Fatal(err)
		}
		if got["mode"] != "plan" || got["project"] != "alpha" || got["autoTitle"] != "Concurrent Patch Title" {
			t.Fatalf("expected mode, project, and autoTitle preserved, got %v", got)
		}
	})
}
