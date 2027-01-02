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
	"strings"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	storememory "github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

type allowAll struct{ deny bool }

func (a allowAll) Allowed(context.Context, string, client.Object, authorizationv1.ResourceAttributes) (bool, error) {
	return !a.deny, nil
}

func readyAgent(name string, delegates ...string) *agentsv1alpha1.Agent {
	a := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name)}}
	for _, d := range delegates {
		a.Spec.Delegates = append(a.Spec.Delegates, agentsv1alpha1.LocalObjectReference{Name: d})
	}
	a.Status.Conditions = []metav1.Condition{{Type: agentsv1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: "Ready", LastTransitionTime: metav1.Now()}}
	return a
}

func newDelegation(t *testing.T, chain []string, objects ...client.Object) (*delegation, client.Client) {
	t.Helper()
	parent := readyAgent("a", "b", "c")
	c := fakes.Client(append([]client.Object{parent, readyAgent("b"), readyAgent("c")}, objects...)...)
	if chain == nil {
		chain = []string{"a"}
	}
	return &delegation{
		c: c, own: storememory.New(), review: allowAll{}, cluster: fakes.Cluster, agent: parent,
		parent: agentsv1alpha1.RunParentRef{AgentRef: "a", SessionID: "s1", TurnID: "t1"},
		chain:  chain, maxPerRun: 3, maxConcurrent: 2,
	}, c
}

// A parent turn resumed after its worker died runs the unsettled call
// again: the same call finds the Run it started, and there is one.
func TestARecoveredParentDoesNotSpawnTwice(t *testing.T) {
	d, c := newDelegation(t, nil)
	first, err := d.start(context.Background(), "call-1", "b", "look it up", "")
	if err != nil {
		t.Fatal(err)
	}
	again, err := d.start(context.Background(), "call-1", "b", "look it up", "")
	if err != nil {
		t.Fatal(err)
	}
	var list agentsv1alpha1.RunList
	_ = c.List(context.Background(), &list)
	if first.Name != again.Name || len(list.Items) != 1 || first.Name != runs.Name("b", childKey("t1", "call-1")) {
		t.Errorf("runs %v, first %s again %s", list.Items, first.Name, again.Name)
	}
	if first.Labels[agentsv1alpha1.RunParentTurnLabel] != runs.ParentTurnLabel("t1") {
		t.Errorf("labels = %v", first.Labels)
	}
	// The ledger may run the call again only if the tools say they are
	// retry-safe.
	set, _ := d.Open(context.Background(), tools.TurnInfo{})
	for _, tool := range set.Tools {
		if tool.Effect != assistant.ToolRead {
			t.Errorf("%s is %s: a resumed parent would not run it again", tool.Name, tool.Effect)
		}
	}
}

// A delegate already up the chain closes a cycle and is refused, and a turn
// at the bottom of a chain is offered nothing.
func TestCyclesAndDepthAreRefused(t *testing.T) {
	d, _ := newDelegation(t, []string{"a", "b"})
	if _, err := d.start(context.Background(), "call-1", "b", "x", ""); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Errorf("a cycle: %v", err)
	}
	if _, err := d.start(context.Background(), "call-1", "a", "x", ""); err == nil || !strings.Contains(err.Error(), "yourself") {
		t.Errorf("itself: %v", err)
	}
	if got := d.candidates(); len(got) != 1 || got[0] != "c" {
		t.Errorf("candidates = %v", got)
	}
	deep, _ := newDelegation(t, []string{"a", "x", "y"})
	if got := deep.candidates(); len(got) != 0 {
		t.Errorf("a turn %d deep is offered %v", len(deep.chain)-1, got)
	}
	if _, err := deep.start(context.Background(), "call-1", "c", "x", ""); err == nil {
		t.Error("a turn at the bottom of a chain handed a task over")
	}
}

// Concurrency and the per-turn limit: a spawn past either is refused.
func TestSpawnLimits(t *testing.T) {
	d, c := newDelegation(t, nil)
	ctx := context.Background()
	for _, call := range []string{"c1", "c2"} {
		if _, err := d.start(ctx, call, "b", "x", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.start(ctx, "c3", "c", "x", ""); err == nil || !strings.Contains(err.Error(), "maxConcurrentSpawns") {
		t.Fatalf("a third at once: %v", err)
	}
	// One finishes: a slot frees.
	run, _ := d.start(ctx, "c1", "b", "x", "")
	run.Status.Phase = agentsv1alpha1.RunPhaseSucceeded
	if err := c.Status().Update(ctx, run); err != nil {
		t.Fatal(err)
	}
	if _, err := d.start(ctx, "c3", "c", "x", ""); err != nil {
		t.Fatalf("after one finished: %v", err)
	}
	if _, err := d.start(ctx, "c4", "c", "x", ""); err == nil || !strings.Contains(err.Error(), "maxSpawnsPerRun") {
		t.Fatalf("a fourth in the turn: %v", err)
	}
}

// Without create on the delegate's agents/run the parent cannot hand it a
// task, and a delegate that is not Ready refuses one.
func TestADelegateNeedsTheGrantAndReadiness(t *testing.T) {
	d, c := newDelegation(t, nil)
	d.review = allowAll{deny: true}
	if _, err := d.start(context.Background(), "c1", "b", "x", ""); err == nil || !strings.Contains(err.Error(), "agents/run") {
		t.Errorf("denied: %v", err)
	}
	d.review = allowAll{}
	b := readyAgent("b")
	_ = c.Get(context.Background(), client.ObjectKeyFromObject(b), b)
	b.Status.Conditions = nil
	if err := c.Status().Update(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if _, err := d.start(context.Background(), "c1", "b", "x", ""); err == nil || !strings.Contains(err.Error(), "cannot take a task") {
		t.Errorf("not ready: %v", err)
	}
}

// A harness turn of a self-configuring agent gets the add-on's mcp resource,
// through kcp's public address, naming the turn and its HMAC turn proof, with
// the agent's token.
func TestAHarnessTurnGetsTheSelfConfigServer(t *testing.T) {
	signingKey := []byte("test-signing-key")
	a := &Adapter{hubURL: "https://kcp.example", signingKey: signingKey}
	agent := readyAgent("h")
	tp := &TurnPlan{Agent: agent}
	if got := a.harnessSelfMCP(tp, "c1", assistant.Turn{ID: "t 1"}, "tok"); len(got) != 0 {
		t.Errorf("without self-configuration: %v", got)
	}
	agent.Spec.SelfConfiguration = &agentsv1alpha1.AgentSelfConfiguration{Enabled: true}
	if got := (&Adapter{hubURL: "https://kcp.example"}).harnessSelfMCP(tp, "c1", assistant.Turn{ID: "t 1"}, "tok"); len(got) != 0 {
		t.Errorf("without signing key: %v", got)
	}
	wantProof := ComputeGatewayTurnProof(signingKey, "c1", string(agent.UID), "t 1")
	wantURL := HarnessSelfMCPURLWithProof("https://kcp.example", "c1", "t 1", wantProof)
	got := a.harnessSelfMCP(tp, "c1", assistant.Turn{ID: "t 1"}, "tok")
	if len(got) != 1 || got[0].Name != HarnessSelfMCPName || got[0].Token != "tok" || got[0].URL != wantURL {
		t.Errorf("servers = %+v, want url %s", got, wantURL)
	}
	if got := (&Adapter{signingKey: signingKey}).harnessSelfMCP(tp, "c1", assistant.Turn{ID: "t"}, "tok"); len(got) != 0 {
		t.Errorf("without kcp's public address: %v", got)
	}
}

// A harness turn of an agent that reaches into its workspace gets the
// add-on's mcp resource asking for the workspace's tools, through kcp's
// public address, naming the turn and its HMAC turn proof, with the agent's
// token. The add-on gates its calls, so the server names no pre-approved tools
// and every harness may be given it.
func TestAHarnessTurnGetsTheWorkspaceServer(t *testing.T) {
	signingKey := []byte("test-signing-key")
	a := &Adapter{hubURL: "https://kcp.example", addons: &addonEndpoints{}, signingKey: signingKey}
	agent := readyAgent("h")
	tp := &TurnPlan{Agent: agent}
	turn := assistant.Turn{ID: "t 1"}
	if got := (&Adapter{hubURL: "https://kcp.example", addons: &addonEndpoints{}}).harnessWorkspaceMCP(tp, "c1", turn, "tok"); len(got) != 0 {
		t.Errorf("without signing key: %v", got)
	}
	wantProof := ComputeGatewayTurnProof(signingKey, "c1", string(agent.UID), turn.ID)
	wantURL := HarnessWorkspaceMCPURLWithProof("https://kcp.example", "c1", turn.ID, wantProof)
	got := a.harnessWorkspaceMCP(tp, "c1", turn, "tok")
	if len(got) != 1 || got[0].Name != HarnessWorkspaceMCPName || got[0].Token != "tok" || got[0].URL != wantURL {
		t.Errorf("servers = %+v, want url %s", got, wantURL)
	}
	if len(got[0].AllowedTools) != 0 {
		t.Errorf("pre-approved tools = %v, want none named: the add-on gates the calls", got[0].AllowedTools)
	}
	agent.Spec.WorkspacePermissions = agentsv1alpha1.WorkspaceAccessNone
	if got := a.harnessWorkspaceMCP(tp, "c1", turn, "tok"); len(got) != 0 {
		t.Errorf("without workspace access: %v", got)
	}
	agent.Spec.WorkspacePermissions = ""
	if got := (&Adapter{addons: &addonEndpoints{}, signingKey: signingKey}).harnessWorkspaceMCP(tp, "c1", turn, "tok"); len(got) != 0 {
		t.Errorf("without kcp's public address: %v", got)
	}
	if got := (&Adapter{hubURL: "https://kcp.example", signingKey: signingKey}).harnessWorkspaceMCP(tp, "c1", turn, "tok"); len(got) != 0 {
		t.Errorf("without a way to the add-ons: %v", got)
	}
}

// A Run just created that the cache has not seen yet is still coming, not
// deleted; an empty argument is no argument.
func TestAWaitOutlastsTheCache(t *testing.T) {
	d, _ := newDelegation(t, nil)
	got, err := d.wait(context.Background(), []string{"not-yet"}, 20*time.Millisecond)
	if err != nil || len(got) != 1 || got[0].Status.Phase != agentsv1alpha1.RunPhasePending {
		t.Errorf("wait = %+v %v", got, err)
	}
	if has(map[string]any{"systemPrompt": "", "x": nil}, "systemPrompt") || has(map[string]any{"x": nil}, "x") || !has(map[string]any{"y": false}, "y") {
		t.Error("has reads empty arguments as passed")
	}
}

// A wait reads its Runs again when the watch says one changed, not on a
// clock: a child that finishes ends the wait at once, long before its
// timeout.
func TestAWaitWakesOnAChange(t *testing.T) {
	d, c := newDelegation(t, nil)
	child := &agentsv1alpha1.Run{ObjectMeta: metav1.ObjectMeta{Name: "child"}, Spec: agentsv1alpha1.RunSpec{AgentRef: "b"}}
	if err := c.Create(context.Background(), child); err != nil {
		t.Fatal(err)
	}
	wake := make(chan struct{}, 1)
	subscribed := make(chan struct{})
	d.changes = func(context.Context) (<-chan struct{}, func(), error) {
		close(subscribed)
		return wake, func() {}, nil
	}
	go func() {
		<-subscribed
		child.Status.Phase = agentsv1alpha1.RunPhaseSucceeded
		if err := c.Status().Update(context.Background(), child); err != nil {
			t.Error(err)
		}
		wake <- struct{}{}
	}()
	start := time.Now()
	got, err := d.wait(context.Background(), []string{"child"}, time.Minute)
	if err != nil || len(got) != 1 || got[0].Status.Phase != agentsv1alpha1.RunPhaseSucceeded {
		t.Fatalf("wait = %+v %v", got, err)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("the wait took %s: it was not woken by the change", time.Since(start))
	}
}
