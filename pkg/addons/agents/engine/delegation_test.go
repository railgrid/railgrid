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

// Delegation and self-configuration end to end, on the adapter fixture:
// one agent hands a task to another through the delegate tool, the child
// runs as a Run of its own, and an agent changes its own configuration
// through its tools, gated as spec.selfConfiguration says.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	authorizationv1 "k8s.io/api/authorization/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

// reviewed is every access review the add-on asked about an Agent's
// identity, as "<verb> <resource>/<subresource> <name>".
var reviewed sync.Map

// Allowed answers the add-on's access reviews: yes, but for what denied
// names as "review:<verb> <resource>/<subresource> <name>".
func (i *identities) Allowed(_ context.Context, _ string, _ client.Object, a authorizationv1.ResourceAttributes) (bool, error) {
	key := fmt.Sprintf("%s %s/%s %s", a.Verb, a.Resource, a.Subresource, a.Name)
	reviewed.Store(key, true)
	i.mu.Lock()
	defer i.mu.Unlock()
	return !i.denied["review:"+key], nil
}

// addDelegate puts a Ready Agent "researcher" next to helper, on the same
// Models.
func addDelegate(t *testing.T, f *fixture, mutate func(*agentsv1alpha1.AgentSpec)) *agentsv1alpha1.Agent {
	t.Helper()
	b := agent(func(s *agentsv1alpha1.AgentSpec) {
		s.DisplayName, s.SystemPrompt, s.Channels = "Researcher", "You look things up.", nil
		if mutate != nil {
			mutate(s)
		}
	})
	b.Name, b.UID = "researcher", "researcher-uid"
	if err := f.client.Create(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	return b
}

// childOf waits for the one Run the turn handed over.
func childOf(t *testing.T, f *fixture, turnID string) *agentsv1alpha1.Run {
	t.Helper()
	var child *agentsv1alpha1.Run
	waitFor(t, func() bool {
		children, err := engine.ChildrenOf(context.Background(), f.client, turnID)
		if err != nil || len(children) == 0 {
			return false
		}
		child = &children[0]
		return true
	})
	return child
}

// chat starts a chat turn of helper.
func (f *fixture) chat(content string) (assistant.Session, assistant.Turn) {
	f.t.Helper()
	var session assistant.Session
	f.invoke("create-session", map[string]any{"title": "chat"}, &session)
	var started struct{ Turn assistant.Turn }
	f.invoke("turn", map[string]any{"sessionID": session.ID, "content": content}, &started)
	return session, started.Turn
}

// verbOn posts a verb on any agent and decodes its result.
func (f *fixture) verbOn(agentName, verb string, input, out any) {
	f.t.Helper()
	body, _ := json.Marshal(map[string]any{"input": input})
	resp, err := http.Post(f.url("agents", agentName, verb), "application/json", bytes.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var env struct {
		Result json.RawMessage `json:"result"`
		Error  *struct{ Code, Message string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil || env.Error != nil {
		f.t.Fatalf("%s on %s: %d %v %+v", verb, agentName, resp.StatusCode, err, env.Error)
	}
	if out != nil {
		_ = json.Unmarshal(env.Result, out)
	}
}

// A parent hands a task to its delegate and answers from the result: the
// child is a Run of the delegate, linked to the parent's turn and call, run
// as the delegate on its background Model, told who asked; the parent's
// identity was asked for create on agents/run of the delegate.
func TestAParentDelegatesAndUsesTheAnswer(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.Delegates = []agentsv1alpha1.LocalObjectReference{{Name: "researcher"}}
	}))
	addDelegate(t, f, nil)
	f.model.script(
		toolCall("c1", engine.DelegateToolName, `{"agent":"researcher","task":"What is 2+2?"}`),
		text("4"),
		text("The researcher says 4."),
	)
	_, turn := f.chat("ask the researcher what 2+2 is")
	child := childOf(t, f, turn.ID)
	f.reconcileRun(child.Name)
	parent := f.waitTurn(turn.ID, assistant.TurnCompleted)
	if engine.Text(parent.Result) != "The researcher says 4." {
		t.Errorf("the parent answered %q", engine.Text(parent.Result))
	}

	child = f.waitRun(child.Name, agentsv1alpha1.RunPhaseSucceeded)
	p := child.Spec.ParentRunRef
	if child.Spec.AgentRef != "researcher" || child.Spec.Trigger != agentsv1alpha1.RunTriggerDelegation || p == nil ||
		p.AgentRef != "helper" || p.TurnID != turn.ID || p.CallID != "c1" || p.Name != "" {
		t.Errorf("child spec = %+v", child.Spec)
	}
	if child.Labels[agentsv1alpha1.RunCollectedLabel] != "true" || child.OwnerReferences[0].Name != "researcher" {
		t.Errorf("child metadata = %+v", child.ObjectMeta)
	}
	if _, ok := reviewed.Load("create agents/run researcher"); !ok {
		t.Error("the parent's identity was not asked whether it may run the delegate")
	}

	requests := f.model.seen()
	if len(requests) != 3 {
		t.Fatalf("%d model requests", len(requests))
	}
	for _, want := range []string{engine.DelegateToolName, engine.SpawnToolName, engine.JoinToolName} {
		if !contains(toolNames(requests[0]), want) {
			t.Errorf("the parent is not offered %s: %v", want, toolNames(requests[0]))
		}
	}
	if requests[1]["model"] != "gpt-5-mini" || !strings.Contains(systemText(requests[1]), `Agent "helper" handed you ONE task`) ||
		!strings.Contains(systemText(requests[1]), "You look things up.") {
		t.Errorf("the child ran on %v with:\n%s", requests[1]["model"], systemText(requests[1]))
	}
	// The child is the bottom of a chain whose top it cannot hand back to.
	if contains(toolNames(requests[1]), engine.DelegateToolName) {
		t.Error("the delegate was offered delegation without delegates of its own")
	}
	if got := fmt.Sprint(requests[2]["messages"]); !strings.Contains(got, "run "+child.Name+" (agent researcher): Succeeded") || !strings.Contains(got, "4") {
		t.Errorf("the child's answer did not reach the parent: %s", got)
	}
}

// A child that needs a person's approval parks; the parent waits, the
// approval is the delegate's (its inbox), and once given the child finishes
// and the parent answers from it.
func TestAChildApprovalSurfacesAndResolves(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.Delegates = []agentsv1alpha1.LocalObjectReference{{Name: "researcher"}}
	}))
	addDelegate(t, f, func(s *agentsv1alpha1.AgentSpec) { s.Autonomy = agentsv1alpha1.AutonomySuggest })
	f.model.script(
		toolCall("c1", engine.DelegateToolName, `{"agent":"researcher","task":"restart edge-1"}`),
		toolCall("r1", "edges__restart_edge", `{"edge":"edge-1"}`),
		text("Restarted."),
		text("The researcher restarted edge-1."),
	)
	_, turn := f.chat("have the researcher restart edge-1")
	child := childOf(t, f, turn.ID)
	f.reconcileRun(child.Name)
	f.waitRun(child.Name, agentsv1alpha1.RunPhasePendingApproval)
	if now, _ := f.turns.GetTurn(context.Background(), fakes.Cluster, turn.ID); now.Status != assistant.TurnRunning {
		t.Fatalf("the parent is %s while its child waits", now.Status)
	}

	resp, err := http.Get(f.url("agents", "researcher", "inbox-item-list"))
	if err != nil {
		t.Fatal(err)
	}
	var inbox struct {
		Items []struct{ ID, Kind, RunID, SessionID string }
	}
	_ = json.NewDecoder(resp.Body).Decode(&inbox)
	_ = resp.Body.Close()
	if len(inbox.Items) != 1 || inbox.Items[0].Kind != "approval" || inbox.Items[0].RunID != child.Name {
		t.Fatalf("the delegate's inbox = %+v", inbox.Items)
	}
	f.verbOn("researcher", "respond", map[string]any{"sessionID": inbox.Items[0].SessionID, "requestID": inbox.Items[0].ID, "approved": true}, nil)
	parent := f.waitTurn(turn.ID, assistant.TurnCompleted)
	if engine.Text(parent.Result) != "The researcher restarted edge-1." || f.kcp.restarts.Load() != 1 {
		t.Errorf("parent %q after %d restarts", engine.Text(parent.Result), f.kcp.restarts.Load())
	}
}

// Interrupting the parent cancels the child it is waiting on.
func TestCancellingTheParentCancelsTheChild(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.Delegates = []agentsv1alpha1.LocalObjectReference{{Name: "researcher"}}
	}))
	addDelegate(t, f, func(s *agentsv1alpha1.AgentSpec) { s.Autonomy = agentsv1alpha1.AutonomySuggest })
	f.model.script(
		toolCall("c1", engine.DelegateToolName, `{"agent":"researcher","task":"restart edge-1"}`),
		toolCall("r1", "edges__restart_edge", `{"edge":"edge-1"}`),
	)
	session, turn := f.chat("have the researcher restart edge-1")
	child := childOf(t, f, turn.ID)
	f.reconcileRun(child.Name)
	f.waitRun(child.Name, agentsv1alpha1.RunPhasePendingApproval)

	f.invoke("interrupt", map[string]any{"sessionID": session.ID, "turnID": turn.ID}, nil)
	f.waitTurn(turn.ID, assistant.TurnInterrupted)
	aborted := f.waitRun(child.Name, agentsv1alpha1.RunPhaseAborted)
	if f.kcp.restarts.Load() != 0 {
		t.Errorf("the child ran its call after its parent was cancelled: %+v", aborted.Status)
	}
}

// A delegated Run whose parent turn failed while nobody heard is cancelled
// by the Run reconciler, before it starts.
func TestTheRunReconcilerCancelsAnOrphan(t *testing.T) {
	f := newFixture(t, agent(nil))
	addDelegate(t, f, nil)
	// The model answers nothing: the parent turn fails.
	_, turn := f.chat("hello")
	f.waitTurn(turn.ID, assistant.TurnFailed)

	if err := f.own.PutRunInput(context.Background(), fakes.Cluster, "orphan", "look it up"); err != nil {
		t.Fatal(err)
	}
	run := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{Name: "orphan", OwnerReferences: []metav1.OwnerReference{{
			APIVersion: agentsv1alpha1.SchemeGroupVersion.String(), Kind: "Agent", Name: "researcher", UID: "researcher-uid"}}},
		Spec: agentsv1alpha1.RunSpec{AgentRef: "researcher", Trigger: agentsv1alpha1.RunTriggerDelegation, InputPreview: "look it up",
			ParentRunRef: &agentsv1alpha1.RunParentRef{AgentRef: "helper", SessionID: turn.SessionID, TurnID: turn.ID, CallID: "c1"}},
	}
	if err := f.client.Create(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	got := f.waitRun("orphan", agentsv1alpha1.RunPhaseAborted)
	c := apimeta.FindStatusCondition(got.Status.Conditions, agentsv1alpha1.ConditionTurnStarted)
	if got.Status.Turn != nil || c == nil || c.Reason != agentsv1alpha1.ReasonCancelled || !strings.Contains(got.Status.Message, "that handed it over ended failed") {
		t.Errorf("status = %+v", got.Status)
	}
}

// An agent changes its own prompt within its scope, in a chat, with
// approval Never: the Agent is written, the change is recorded on it, and
// a scope it does not have offers no tool.
func TestSelfConfigurationWithinScopeApplies(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.SelfConfiguration = &agentsv1alpha1.AgentSelfConfiguration{Enabled: true, Approval: agentsv1alpha1.SelfConfigApprovalNever,
			Scopes: []agentsv1alpha1.AgentSelfConfigurationScope{{Name: agentsv1alpha1.SelfConfigScopePrompt}}}
	}))
	f.model.script(toolCall("c1", engine.SelfPromptUpdateTool, `{"append":"Answer in one sentence."}`), text("Noted."))
	session, turn := f.chat("from now on, answer in one sentence")
	f.waitTurn(turn.ID, assistant.TurnCompleted)

	var a agentsv1alpha1.Agent
	if err := f.client.Get(context.Background(), types.NamespacedName{Name: "helper"}, &a); err != nil {
		t.Fatal(err)
	}
	if a.Spec.SystemPrompt != "You keep an eye on the edges.\n\nAnswer in one sentence." {
		t.Errorf("prompt = %q", a.Spec.SystemPrompt)
	}
	by := engine.SelfConfiguredBy(session.ID, turn.ID, "")
	if a.Annotations[agentsv1alpha1.SelfConfiguredByAnnotation] != by {
		t.Errorf("annotations = %v", a.Annotations)
	}
	// The record is on the Agent, written with the change; the Agent
	// reconciler says it on SelfConfigured.
	var record engine.SelfConfiguredRecord
	if err := json.Unmarshal([]byte(a.Annotations[agentsv1alpha1.SelfConfiguredAnnotation]), &record); err != nil ||
		!strings.Contains(record.Message, "systemPrompt") || !strings.Contains(record.Message, by) || record.At.IsZero() {
		t.Errorf("record = %+v %v", record, err)
	}
	if c := apimeta.FindStatusCondition(a.Status.Conditions, agentsv1alpha1.ConditionSelfConfigured); c != nil {
		t.Errorf("a turn wrote the Agent's status: %+v", c)
	}
	if _, ok := reviewed.Load("prompt agents/self-configuration helper"); !ok {
		t.Error("kcp was not asked whether the agent holds the prompt scope")
	}
	names := toolNames(f.model.seen()[0])
	if !contains(names, engine.SelfConfigGetTool) || contains(names, engine.SelfMemoryUpdateTool) || contains(names, engine.TriggerCreateTool) {
		t.Errorf("tools offered for the Prompt scope alone: %v", names)
	}
}

// A scope the identity does not hold (yet) refuses the change, whatever the
// spec says: kcp decides.
func TestSelfConfigurationOutsideScopeIsRefused(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.SelfConfiguration = &agentsv1alpha1.AgentSelfConfiguration{Enabled: true, Approval: agentsv1alpha1.SelfConfigApprovalNever}
	}))
	f.ids.denied["review:memory agents/self-configuration helper"] = true
	f.model.script(toolCall("c1", engine.SelfMemoryUpdateTool, `{"enabled":false}`), text("I could not."))
	_, turn := f.chat("turn your memory off")
	f.waitTurn(turn.ID, assistant.TurnCompleted)
	var a agentsv1alpha1.Agent
	_ = f.client.Get(context.Background(), types.NamespacedName{Name: "helper"}, &a)
	if !a.Spec.MemoryEnabled() || apimeta.FindStatusCondition(a.Status.Conditions, agentsv1alpha1.ConditionSelfConfigured) != nil {
		t.Errorf("memory changed without the scope: %+v", a.Spec.Memory)
	}
	if got := fmt.Sprint(f.model.seen()[1]["messages"]); !strings.Contains(got, "not within your self-configuration") {
		t.Errorf("the model was not told why: %s", got)
	}
}

// Approval modes: Always gates a chat's change, Unattended an unattended
// run's, and autonomy suggest gates even with Never.
func TestSelfConfigurationApprovalModes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		approval  string
		autonomy  string
		unattened bool
		gated     bool
	}{
		{"always gates a chat", agentsv1alpha1.SelfConfigApprovalAlways, agentsv1alpha1.AutonomyAuto, false, true},
		{"unattended lets a chat through", agentsv1alpha1.SelfConfigApprovalUnattended, agentsv1alpha1.AutonomyAuto, false, false},
		{"unattended gates a run", agentsv1alpha1.SelfConfigApprovalUnattended, agentsv1alpha1.AutonomyAuto, true, true},
		{"never lets a run through", agentsv1alpha1.SelfConfigApprovalNever, agentsv1alpha1.AutonomyAuto, true, false},
		{"suggest gates even with never", agentsv1alpha1.SelfConfigApprovalNever, agentsv1alpha1.AutonomySuggest, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
				s.Autonomy = tc.autonomy
				s.SelfConfiguration = &agentsv1alpha1.AgentSelfConfiguration{Enabled: true, Approval: tc.approval}
			}))
			f.model.script(toolCall("c1", engine.SelfPromptUpdateTool, `{"description":"Watches the edges."}`), text("Done."))
			var turnID string
			if tc.unattened {
				run := createRun(t, f, "helper-api-sc", agentsv1alpha1.RunTriggerAPI, "describe yourself", nil)
				turnID = f.reconcileRun(run.Name).Status.Turn.TurnID
			} else {
				_, turn := f.chat("describe yourself")
				turnID = turn.ID
			}
			want := assistant.TurnCompleted
			if tc.gated {
				want = assistant.TurnWaiting
			}
			f.waitTurn(turnID, want)
			var a agentsv1alpha1.Agent
			_ = f.client.Get(context.Background(), types.NamespacedName{Name: "helper"}, &a)
			if applied := a.Spec.Description == "Watches the edges."; applied == tc.gated {
				t.Errorf("gated %v, but the description is %q", tc.gated, a.Spec.Description)
			}
		})
	}
}

// A Trigger the agent creates for itself is its own (owned, annotated), and
// it may not touch another agent's.
func TestSelfCreatedTriggersAreTheAgents(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.SelfConfiguration = &agentsv1alpha1.AgentSelfConfiguration{Enabled: true, Approval: agentsv1alpha1.SelfConfigApprovalNever}
	}))
	other := &agentsv1alpha1.Trigger{ObjectMeta: metav1.ObjectMeta{Name: "theirs"}, Spec: agentsv1alpha1.TriggerSpec{AgentRef: "someone", WebhookRef: "gh", Task: "x"}}
	if err := f.client.Create(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	f.model.script(
		toolCall("c1", engine.TriggerCreateTool, `{"name":"pr-review","webhookRef":"gh","task":"review it","filter":{"eventType":"pull_request"}}`),
		toolCall("c2", engine.TriggerDeleteTool, `{"name":"theirs"}`),
		text("Done."),
	)
	_, turn := f.chat("review pull requests")
	f.waitTurn(turn.ID, assistant.TurnCompleted)
	var mine agentsv1alpha1.Trigger
	if err := f.client.Get(context.Background(), types.NamespacedName{Name: "pr-review"}, &mine); err != nil {
		t.Fatal(err)
	}
	if mine.Spec.AgentRef != "helper" || mine.Annotations[agentsv1alpha1.CreatedByAgentAnnotation] != "helper" ||
		len(mine.OwnerReferences) != 1 || mine.OwnerReferences[0].UID != "agent-uid" || mine.Spec.Filter["eventType"] != "pull_request" {
		t.Errorf("trigger = %+v", mine)
	}
	if err := f.client.Get(context.Background(), types.NamespacedName{Name: "theirs"}, &agentsv1alpha1.Trigger{}); err != nil {
		t.Errorf("another agent's trigger is gone: %v", err)
	}
}
