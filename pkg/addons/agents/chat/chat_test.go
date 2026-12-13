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

package chat

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
)

// fakeEngine resolves requests in the store, the part of Respond a command
// relies on, and records interrupts.
type fakeEngine struct {
	turns       *assistantmemory.Store
	by          []string
	interrupted []string
}

func (f *fakeEngine) Respond(ctx context.Context, scope assistant.Scope, _, requestID string, resp assistantengine.Response, by string) (assistant.Request, error) {
	f.by = append(f.by, by)
	state := assistant.RequestResolved
	data := []byte(`{"approved":false}`)
	if resp.Approved {
		data = []byte(`{"approved":true}`)
	}
	if resp.Answer != "" {
		data = []byte(`{"answer":"` + resp.Answer + `"}`)
	}
	return f.turns.ResolveRequest(ctx, scope, requestID, assistantstore.Resolution{State: state, Response: data, ResolvedBy: by})
}

func (f *fakeEngine) Interrupt(_ context.Context, _ assistant.Scope, _, turnID string) (assistant.Turn, error) {
	f.interrupted = append(f.interrupted, turnID)
	return assistant.Turn{ID: turnID}, nil
}

type fixture struct {
	r     *Receiver
	c     client.Client
	ch    *agentsv1alpha1.Channel
	agent *agentsv1alpha1.Agent
	turns *assistantmemory.Store
	eng   *fakeEngine
	scope assistant.Scope
	store *memory.Store
}

func setup(t *testing.T, objects ...client.Object) *fixture {
	t.Helper()
	ch := &agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "tg", UID: "ch-uid"},
		Spec: agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42"}}
	agent := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "a-uid"},
		Spec: agentsv1alpha1.AgentSpec{Channels: []agentsv1alpha1.AgentChannel{{Name: "primary", ChannelRef: agentsv1alpha1.LocalObjectReference{Name: "tg"}}}}}
	c := fakes.Client(append([]client.Object{ch, agent}, objects...)...)
	turns := assistantmemory.New()
	eng := &fakeEngine{turns: turns}
	s := memory.New()
	return &fixture{
		r: &Receiver{Store: s, Turns: turns, Engine: eng}, c: c, ch: ch, agent: agent, turns: turns, eng: eng, store: s,
		scope: assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "a-uid"},
	}
}

// waiting files a request of kind in a turn of the run named run.
func (f *fixture) waiting(t *testing.T, run string, kind assistant.RequestKind, prompt string) assistant.Request {
	t.Helper()
	ctx := context.Background()
	session, err := f.turns.CreateSession(ctx, assistant.Session{Scope: f.scope, CreatedBy: "system", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := f.turns.CreateTurn(ctx, assistant.Turn{Cluster: fakes.Cluster, SessionID: session.ID, Actor: "system", Status: assistant.TurnWaiting, ClientRequestID: engine.RunRequestID(run)})
	if err != nil {
		t.Fatal(err)
	}
	req, err := f.turns.CreateRequest(ctx, assistant.Request{Scope: f.scope, SessionID: session.ID, TurnID: turn.ID, Kind: kind, CallID: prompt, Prompt: prompt})
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func (f *fixture) say(t *testing.T, text string) string {
	t.Helper()
	reply, err := f.r.Receive(context.Background(), f.c, fakes.Cluster, f.ch, channels.Inbound{Text: text, Chat: "42", Sender: "ann"})
	if err != nil {
		t.Fatalf("%s: %v", text, err)
	}
	return reply
}

func TestInboxCommands(t *testing.T) {
	f := setup(t)
	if got := f.say(t, "/inbox"); !strings.Contains(got, "Nothing needs your attention") {
		t.Errorf("/inbox with nothing pending = %q", got)
	}
	older := f.waiting(t, "r1", assistant.RequestApproval, "merge the PR?")
	newer := f.waiting(t, "r2", assistant.RequestInput, "which branch?")

	got := f.say(t, "/inbox")
	if !strings.Contains(got, "1. [helper/question] which branch?") || !strings.Contains(got, "2. [helper/approval] merge the PR?") {
		t.Errorf("/inbox lists newest first: %q", got)
	}
	if got := f.say(t, "/approve"); !strings.Contains(got, "2 items pending") {
		t.Errorf("/approve with two pending = %q", got)
	}
	if got := f.say(t, "/approve 1"); !strings.Contains(got, "is a question") {
		t.Errorf("/approve on a question = %q", got)
	}
	if got := f.say(t, "/approve 2"); !strings.HasPrefix(got, "✅ Approved: merge the PR?") || !strings.Contains(got, "Resuming the run") {
		t.Errorf("/approve 2 = %q", got)
	}
	if r, _ := f.turns.GetRequest(context.Background(), f.scope, older.ID); r.State != assistant.RequestResolved {
		t.Errorf("the approval is %s", r.State)
	}
	if got := f.say(t, "/answer main please"); !strings.HasPrefix(got, "💬 Answered: which branch?") {
		t.Errorf("/answer = %q", got)
	}
	if r, _ := f.turns.GetRequest(context.Background(), f.scope, newer.ID); r.State != assistant.RequestResolved || !strings.Contains(string(r.Response), "main please") {
		t.Errorf("the question is %s %s", r.State, r.Response)
	}
	if len(f.eng.by) != 2 || f.eng.by[0] != "channel/tg:ann" {
		t.Errorf("answered by %v", f.eng.by)
	}
	var list agentsv1alpha1.RunList
	_ = f.c.List(context.Background(), &list)
	if len(list.Items) != 0 {
		t.Errorf("a command made %d runs", len(list.Items))
	}

	// Requests from private sessions are ignored by /inbox and /approve.
	privSess, err := f.turns.CreateSession(context.Background(), assistant.Session{Scope: f.scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	privTurn, _, err := f.turns.CreateTurn(context.Background(), assistant.Turn{Cluster: fakes.Cluster, SessionID: privSess.ID, Actor: "alice", Status: assistant.TurnWaiting})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.turns.CreateRequest(context.Background(), assistant.Request{Scope: f.scope, SessionID: privSess.ID, TurnID: privTurn.ID, Kind: assistant.RequestApproval, CallID: "secret", Prompt: "PRIVATE_APPROVAL"}); err != nil {
		t.Fatal(err)
	}
	if got := f.say(t, "/inbox"); !strings.Contains(got, "Nothing needs your attention") || strings.Contains(got, "PRIVATE_APPROVAL") {
		t.Errorf("channel /inbox leaked private request: %q", got)
	}
	if got := f.say(t, "/approve"); !strings.Contains(got, "Nothing is pending") {
		t.Errorf("channel /approve acted on private request: %q", got)
	}
}

func TestNewStartsAFreshSession(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if err := f.store.SetChannelSession(ctx, fakes.Cluster, "tg", "42", "old"); err != nil {
		t.Fatal(err)
	}
	if got := f.say(t, "/new"); !strings.Contains(got, "fresh session") {
		t.Errorf("/new = %q", got)
	}
	session, _, _ := f.store.ChannelSession(ctx, fakes.Cluster, "tg", "42")
	if session == "old" || session == "" {
		t.Fatalf("session after /new = %q", session)
	}
	if got := f.say(t, "hello"); got != "" {
		t.Errorf("a message is answered at once: %q", got)
	}
	var list agentsv1alpha1.RunList
	_ = f.c.List(ctx, &list)
	if len(list.Items) != 1 || list.Items[0].Spec.SessionID != session {
		t.Errorf("runs = %+v, want one continuing %s", list.Items, session)
	}
}

func TestCancel(t *testing.T) {
	label := map[string]string{agentsv1alpha1.RunAgentLabel: runs.Label("helper")}
	waiting := &agentsv1alpha1.Run{ObjectMeta: metav1.ObjectMeta{Name: "started", Labels: label, CreationTimestamp: metav1.Unix(200, 0)},
		Spec:   agentsv1alpha1.RunSpec{AgentRef: "helper", Trigger: agentsv1alpha1.RunTriggerAPI},
		Status: agentsv1alpha1.RunStatus{Phase: agentsv1alpha1.RunPhaseRunning, Turn: &agentsv1alpha1.RunTurnRef{SessionID: "s", TurnID: "t1"}}}
	queued := &agentsv1alpha1.Run{ObjectMeta: metav1.ObjectMeta{Name: "queued", Labels: label, CreationTimestamp: metav1.Unix(100, 0)},
		Spec: agentsv1alpha1.RunSpec{AgentRef: "helper", Trigger: agentsv1alpha1.RunTriggerAPI, InputPreview: "do it"}}
	f := setup(t, waiting, queued)
	if got := f.say(t, "/cancel"); !strings.Contains(got, "2 active runs") {
		t.Fatalf("/cancel with two = %q", got)
	}
	// The chat writes only the intent; the Run reconciler stops the runs.
	if got := f.say(t, "/cancel 1"); !strings.Contains(got, "Cancelling the run") || len(f.eng.interrupted) != 0 {
		t.Errorf("/cancel 1 = %q, interrupted %v", got, f.eng.interrupted)
	}
	if got := f.say(t, "/cancel 2"); !strings.Contains(got, "before it starts") {
		t.Errorf("/cancel 2 = %q", got)
	}
	for _, name := range []string{"started", "queued"} {
		var run agentsv1alpha1.Run
		_ = f.c.Get(context.Background(), types.NamespacedName{Name: name}, &run)
		if why := run.Annotations[agentsv1alpha1.RunCancelAnnotation]; !strings.Contains(why, "from the chat by channel/tg") || run.Status.Phase == agentsv1alpha1.RunPhaseAborted {
			t.Errorf("run %s: cancel %q, phase %q; want the intent, and the phase left to the reconciler", name, why, run.Status.Phase)
		}
	}
}

func TestNoAgent(t *testing.T) {
	f := setup(t)
	f.ch.Name = "other"
	if _, err := f.r.Receive(context.Background(), f.c, fakes.Cluster, f.ch, channels.Inbound{Text: "hi", Chat: "42"}); err != ErrNoAgent {
		t.Errorf("err = %v", err)
	}
}

// A chat service redelivering a command it already sent acts once: /approve
// 1 redelivered after it approved would approve the next request.
func TestARedeliveredCommandActsOnce(t *testing.T) {
	f := setup(t)
	first := f.waiting(t, "r1", assistant.RequestApproval, "merge the PR?")
	second := f.waiting(t, "r2", assistant.RequestApproval, "deploy it?")
	say := func() string {
		reply, err := f.r.Receive(context.Background(), f.c, fakes.Cluster, f.ch, channels.Inbound{Text: "/approve 1", Chat: "42", Sender: "ann", ID: "update-7"})
		if err != nil {
			t.Fatal(err)
		}
		return reply
	}
	if got := say(); !strings.Contains(got, "Approved: deploy it?") {
		t.Fatalf("/approve 1 = %q", got)
	}
	if got := say(); got != "" {
		t.Errorf("the redelivery answered %q", got)
	}
	if r, _ := f.turns.GetRequest(context.Background(), f.scope, first.ID); r.State != assistant.RequestPending {
		t.Errorf("the redelivery approved %q too", r.Prompt)
	}
	if r, _ := f.turns.GetRequest(context.Background(), f.scope, second.ID); r.State != assistant.RequestResolved {
		t.Errorf("the approval is %s", r.State)
	}
}
