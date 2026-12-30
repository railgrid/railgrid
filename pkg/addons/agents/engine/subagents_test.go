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
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	storememory "github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

func testSubagentAdapter(t *testing.T, key []byte) (*Adapter, assistantstore.Store, store.Store, *agentsv1alpha1.Agent, *agentsv1alpha1.Agent) {
	t.Helper()
	parentAgent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "coordinator", UID: "coord-uid"},
		Spec: agentsv1alpha1.AgentSpec{
			DisplayName: "Coordinator",
			Runtime: agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeModel,
				Model: &agentsv1alpha1.AgentModelRuntime{
					ModelRef: agentsv1alpha1.LocalObjectReference{Name: "gpt-primary"},
				},
			},
		},
	}
	workerAgent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "reviewer-agent", UID: "rev-uid"},
		Spec: agentsv1alpha1.AgentSpec{
			DisplayName: "Reviewer",
			Runtime: agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeModel,
				Model: &agentsv1alpha1.AgentModelRuntime{
					ModelRef: agentsv1alpha1.LocalObjectReference{Name: "gpt-primary"},
				},
			},
		},
	}
	c := fakes.Client(parentAgent, workerAgent)
	mgr := fakes.Manager{C: c}
	memStore := assistantmemory.New()
	ownStore := storememory.New()
	hooks := &Hooks{Clusters: mgr, Identities: &recordingModelIdentities{}, Store: ownStore, Turns: memStore}
	adapter, err := New(Options{
		Hooks:      hooks,
		Store:      memStore,
		SigningKey: key,
		Runtimes:   map[string]runtime.Runtime{modelruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatalf("New adapter: %v", err)
	}
	t.Cleanup(adapter.Close)
	return adapter, memStore, ownStore, parentAgent, workerAgent
}

func TestTurnTokenHMAC(t *testing.T) {
	key := []byte("super-secret-signing-key")
	tok := ComputeTurnToken(key, "c1", "uid-1", "turn-1", "orchestrator.example.com")
	if tok == "" {
		t.Fatal("expected non-empty turnToken")
	}
	if !VerifyTurnToken(key, "c1", "uid-1", "turn-1", "orchestrator.example.com", tok) {
		t.Fatal("expected valid token to verify")
	}
	if VerifyTurnToken(key, "c1", "uid-1", "turn-1", "other.group", tok) {
		t.Fatal("wrong targetGroup must fail")
	}
	if VerifyTurnToken(key, "c1", "uid-1", "turn-2", "orchestrator.example.com", tok) {
		t.Fatal("wrong turnID must fail")
	}
	if VerifyTurnToken(key, "c1", "uid-1", "turn-1", "orchestrator.example.com", tok+"00") {
		t.Fatal("tampered token must fail")
	}
	if ComputeTurnToken(nil, "c1", "uid-1", "turn-1", "orchestrator.example.com") != "" {
		t.Fatal("empty key must return empty token")
	}
}

func TestResolveTurn(t *testing.T) {
	ctx := context.Background()
	key := []byte("resolve-key")
	adapter, st, own, coord, _ := testSubagentAdapter(t, key)
	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: coord.Name, OwnerUID: string(coord.UID)}
	sess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-parent", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Title: "Main Thread",
	})
	if err != nil {
		t.Fatal(err)
	}
	chatTurn, _, err := st.CreateTurn(ctx, assistant.Turn{
		ID: "t-chat", Cluster: "c1", SessionID: sess.ID, Actor: "alice", Trigger: "chat", Status: assistant.TurnRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	sess2, _ := st.CreateSession(ctx, assistant.Session{
		ID: "s-parent-bg", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Title: "BG Thread",
	})
	sess3, _ := st.CreateSession(ctx, assistant.Session{
		ID: "s-parent-sys", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Title: "Sys Thread",
	})
	bgTurn, _, err := st.CreateTurn(ctx, assistant.Turn{
		ID: "t-bg", Cluster: "c1", SessionID: sess2.ID, Actor: "alice", Trigger: agentsv1alpha1.RunTriggerSchedule, Status: assistant.TurnRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	sysTurn, _, err := st.CreateTurn(ctx, assistant.Turn{
		ID: "t-sys", Cluster: "c1", SessionID: sess3.ID, Actor: "system:cron", Trigger: "chat", Status: assistant.TurnRunning,
	})
	if err != nil {
		t.Fatal(err)
	}

	group := "orchestrator.example.com"
	tok := ComputeTurnToken(key, "c1", string(coord.UID), chatTurn.ID, group)
	res, err := adapter.ResolveTurn(ctx, ResolveTurnRequest{
		Cluster: "c1", Agent: coord, TurnID: chatTurn.ID, TurnToken: tok, TargetGroup: group, Grantee: "system:serviceaccount:orchestrator:sa",
	})
	if err != nil {
		t.Fatalf("ResolveTurn failed: %v", err)
	}
	if res.SessionID != sess.ID || res.Actor != "alice" || res.AgentRef != coord.Name || res.Visibility != "private" {
		t.Fatalf("unexpected resolved parent: %+v", res)
	}
	granted, err := own.HasDelegationGrant(ctx, "c1", "system:serviceaccount:orchestrator:sa", coord.Name, sess.ID, "alice")
	if err != nil || !granted {
		t.Fatalf("expected delegation grant to be minted, got granted=%v err=%v", granted, err)
	}

	if _, err := adapter.ResolveTurn(ctx, ResolveTurnRequest{
		Cluster: "c1", Agent: coord, TurnID: chatTurn.ID, TurnToken: "bad", TargetGroup: group, Grantee: "x",
	}); !errors.Is(err, ErrSubagentForbidden) {
		t.Fatalf("expected ErrSubagentForbidden for bad token, got %v", err)
	}

	bgTok := ComputeTurnToken(key, "c1", string(coord.UID), bgTurn.ID, group)
	if _, err := adapter.ResolveTurn(ctx, ResolveTurnRequest{
		Cluster: "c1", Agent: coord, TurnID: bgTurn.ID, TurnToken: bgTok, TargetGroup: group, Grantee: "x",
	}); !errors.Is(err, ErrSubagentForbidden) {
		t.Fatalf("expected ErrSubagentForbidden for background trigger, got %v", err)
	}

	sysTok := ComputeTurnToken(key, "c1", string(coord.UID), sysTurn.ID, group)
	if _, err := adapter.ResolveTurn(ctx, ResolveTurnRequest{
		Cluster: "c1", Agent: coord, TurnID: sysTurn.ID, TurnToken: sysTok, TargetGroup: group, Grantee: "x",
	}); !errors.Is(err, ErrSubagentForbidden) {
		t.Fatalf("expected ErrSubagentForbidden for system actor, got %v", err)
	}
}

func TestInspectTurn(t *testing.T) {
	ctx := context.Background()
	key := []byte("inspect-key")
	adapter, st, own, coord, _ := testSubagentAdapter(t, key)
	agentScope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: coord.Name, OwnerUID: string(coord.UID)}
	otherScope := assistant.Scope{Cluster: "c1", OwnerKind: "NotAnAgent", Owner: "proj-1", OwnerUID: "proj-uid"}

	privSess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-priv", Scope: agentScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate,
	})
	if err != nil {
		t.Fatal(err)
	}
	sharedSess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-shared", Scope: agentScope, CreatedBy: "bob", Visibility: assistant.VisibilityShared,
	})
	if err != nil {
		t.Fatal(err)
	}
	emptyTrigSess, _ := st.CreateSession(ctx, assistant.Session{
		ID: "s-empty", Scope: agentScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate,
	})
	wakeSess, _ := st.CreateSession(ctx, assistant.Session{
		ID: "s-wake", Scope: agentScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate,
	})
	chanSess, _ := st.CreateSession(ctx, assistant.Session{
		ID: "s-chan", Scope: agentScope, CreatedBy: "carol", Visibility: assistant.VisibilityShared,
	})
	sysSess, _ := st.CreateSession(ctx, assistant.Session{
		ID: "s-sys", Scope: agentScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate,
	})
	doneSess, _ := st.CreateSession(ctx, assistant.Session{
		ID: "s-done", Scope: agentScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate,
	})
	nonAgentSess, _ := st.CreateSession(ctx, assistant.Session{
		ID: "s-non-agent", Scope: otherScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate,
	})

	createTurn := func(id, sessID, actor, trigger string, status assistant.TurnStatus) assistant.Turn {
		t.Helper()
		tr, _, err := st.CreateTurn(ctx, assistant.Turn{
			ID: id, Cluster: "c1", SessionID: sessID, Actor: actor, Trigger: trigger, Status: status,
		})
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}

	group := "worksuite.railgrid.ai"
	chatTurn := createTurn("t-chat", privSess.ID, "alice", "chat", assistant.TurnRunning)
	emptyTurn := createTurn("t-empty", emptyTrigSess.ID, "alice", "", assistant.TurnQueued)
	wakeTurn := createTurn("t-wake", wakeSess.ID, "alice", agentsv1alpha1.RunTriggerAddonEvent, assistant.TurnWaiting)
	schedTurn := createTurn("t-sched", sharedSess.ID, "system:schedule", agentsv1alpha1.RunTriggerSchedule, assistant.TurnRunning)
	chanTurn := createTurn("t-chan", chanSess.ID, "carol", agentsv1alpha1.RunTriggerChannel, assistant.TurnRunning)
	sysTurn := createTurn("t-sys", sysSess.ID, "system", "chat", assistant.TurnRunning)
	doneTurn := createTurn("t-done", doneSess.ID, "alice", "chat", assistant.TurnCompleted)
	nonAgentTurn := createTurn("t-non-agent", nonAgentSess.ID, "alice", "chat", assistant.TurnRunning)

	cases := []struct {
		name string
		turn assistant.Turn
		sess assistant.Session
		want ResolvedTurn
	}{
		{
			name: "private chat turn",
			turn: chatTurn, sess: privSess,
			want: ResolvedTurn{
				AgentRef: coord.Name, AgentUID: string(coord.UID), SessionID: privSess.ID, TurnID: chatTurn.ID,
				Actor: "alice", CreatedBy: "alice", ThreadVisibility: "private", Trigger: "chat", IsInteractive: true,
			},
		},
		{
			name: "empty trigger counts as interactive",
			turn: emptyTurn, sess: emptyTrigSess,
			want: ResolvedTurn{
				AgentRef: coord.Name, AgentUID: string(coord.UID), SessionID: emptyTrigSess.ID, TurnID: emptyTurn.ID,
				Actor: "alice", CreatedBy: "alice", ThreadVisibility: "private", Trigger: "", IsInteractive: true,
			},
		},
		{
			name: "AddonEvent wake trigger is accepted with raw trigger and isInteractive false",
			turn: wakeTurn, sess: wakeSess,
			want: ResolvedTurn{
				AgentRef: coord.Name, AgentUID: string(coord.UID), SessionID: wakeSess.ID, TurnID: wakeTurn.ID,
				Actor: "alice", CreatedBy: "alice", ThreadVisibility: "private", Trigger: agentsv1alpha1.RunTriggerAddonEvent, IsInteractive: false,
			},
		},
		{
			name: "schedule background trigger is accepted with isInteractive false",
			turn: schedTurn, sess: sharedSess,
			want: ResolvedTurn{
				AgentRef: coord.Name, AgentUID: string(coord.UID), SessionID: sharedSess.ID, TurnID: schedTurn.ID,
				Actor: "system:schedule", CreatedBy: "bob", ThreadVisibility: "shared", Trigger: agentsv1alpha1.RunTriggerSchedule, IsInteractive: false,
			},
		},
		{
			name: "channel trigger is accepted with raw trigger and isInteractive false",
			turn: chanTurn, sess: chanSess,
			want: ResolvedTurn{
				AgentRef: coord.Name, AgentUID: string(coord.UID), SessionID: chanSess.ID, TurnID: chanTurn.ID,
				Actor: "carol", CreatedBy: "carol", ThreadVisibility: "shared", Trigger: agentsv1alpha1.RunTriggerChannel, IsInteractive: false,
			},
		},
		{
			name: "system actor on active chat turn is returned read-only",
			turn: sysTurn, sess: sysSess,
			want: ResolvedTurn{
				AgentRef: coord.Name, AgentUID: string(coord.UID), SessionID: sysSess.ID, TurnID: sysTurn.ID,
				Actor: "system", CreatedBy: "alice", ThreadVisibility: "private", Trigger: "chat", IsInteractive: true,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tok := ComputeTurnToken(key, "c1", tc.sess.Scope.OwnerUID, tc.turn.ID, group)
			got, err := adapter.InspectTurn(ctx, InspectTurnRequest{
				Cluster: "c1", TurnID: tc.turn.ID, TurnToken: tok, TargetGroup: group,
			})
			if err != nil {
				t.Fatalf("InspectTurn: %v", err)
			}
			if got != tc.want {
				t.Fatalf("InspectTurn = %+v, want %+v", got, tc.want)
			}
		})
	}

	// Pure read-only: no delegation grant may be minted.
	if granted, err := own.HasDelegationGrant(ctx, "c1", "system:serviceaccount:worksuite:sa", coord.Name, privSess.ID, "alice"); err != nil || granted {
		t.Fatalf("InspectTurn must not mint delegation grants, got granted=%v err=%v", granted, err)
	}

	// Uniform ErrSubagentForbidden message across all failure modes (no turnID oracle).
	validChatTok := ComputeTurnToken(key, "c1", string(coord.UID), chatTurn.ID, group)
	validDoneTok := ComputeTurnToken(key, "c1", string(coord.UID), doneTurn.ID, group)
	validNonAgentTok := ComputeTurnToken(key, "c1", otherScope.OwnerUID, nonAgentTurn.ID, group)
	denied := []InspectTurnRequest{
		{Cluster: "c1", TurnID: "missing", TurnToken: validChatTok, TargetGroup: group},
		{Cluster: "c2", TurnID: chatTurn.ID, TurnToken: validChatTok, TargetGroup: group},
		{Cluster: "c1", TurnID: doneTurn.ID, TurnToken: validDoneTok, TargetGroup: group},
		{Cluster: "c1", TurnID: nonAgentTurn.ID, TurnToken: validNonAgentTok, TargetGroup: group},
		{Cluster: "c1", TurnID: chatTurn.ID, TurnToken: "bad-token", TargetGroup: group},
		{Cluster: "c1", TurnID: chatTurn.ID, TurnToken: validChatTok, TargetGroup: "other.group"},
		{Cluster: "c1", TurnID: "", TurnToken: validChatTok, TargetGroup: group},
	}
	var firstMsg string
	for i, req := range denied {
		_, err := adapter.InspectTurn(ctx, req)
		if !errors.Is(err, ErrSubagentForbidden) {
			t.Fatalf("case %d (%+v): got %v, want ErrSubagentForbidden", i, req, err)
		}
		if i == 0 {
			firstMsg = err.Error()
		} else if err.Error() != firstMsg {
			t.Fatalf("case %d error message %q != %q (must be uniform to avoid oracle)", i, err.Error(), firstMsg)
		}
	}
}

func TestWakeSession(t *testing.T) {
	ctx := context.Background()
	adapter, st, own, coord, _ := testSubagentAdapter(t, []byte("k"))
	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: coord.Name, OwnerUID: string(coord.UID)}
	sess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-priv", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Title: "Private Main",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Without grant -> forbidden
	if _, err := adapter.WakeSession(ctx, WakeSessionRequest{
		Cluster: "c1", Agent: coord, SessionID: sess.ID, Source: "Orchestrator", Summary: "PR #1 ready", Content: "details", Caller: "sa-other",
	}); !errors.Is(err, ErrSubagentForbidden) {
		t.Fatalf("expected ErrSubagentForbidden without grant, got %v", err)
	}

	// Mint grant
	if err := own.PutDelegationGrant(ctx, "c1", "sa-orchestrator", coord.Name, sess.ID, "alice"); err != nil {
		t.Fatal(err)
	}

	// Active turn -> ErrTurnActive
	activeTurn, _, err := st.CreateTurn(ctx, assistant.Turn{
		ID: "t-active", Cluster: "c1", SessionID: sess.ID, Actor: "alice", Trigger: "chat", Status: assistant.TurnRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.WakeSession(ctx, WakeSessionRequest{
		Cluster: "c1", Agent: coord, SessionID: sess.ID, Source: "Orchestrator", Summary: "Busy test", Content: "details", Caller: "sa-orchestrator",
	}); !errors.Is(err, assistantstore.ErrTurnActive) {
		t.Fatalf("expected ErrTurnActive when session has active turn, got %v", err)
	}

	// Finish active turn so wake can admit
	activeTurn.Status = assistant.TurnCompleted
	if _, err := st.UpdateTurn(ctx, activeTurn); err != nil {
		t.Fatal(err)
	}

	res, err := adapter.WakeSession(ctx, WakeSessionRequest{
		Cluster: "c1", Agent: coord, SessionID: sess.ID, IdempotencyKey: "wake-1", Source: "Orchestrator", Summary: "Implementer finished", Tone: "success", Content: "Full worker report", Caller: "sa-orchestrator",
	})
	if err != nil {
		t.Fatalf("WakeSession failed: %v", err)
	}
	if res.TurnID == "" || res.SessionID != sess.ID {
		t.Fatalf("unexpected WakeSession result: %+v", res)
	}
	turn, err := st.GetTurn(ctx, "c1", res.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	if turn.Trigger != agentsv1alpha1.RunTriggerAddonEvent {
		t.Fatalf("expected Trigger=%q, got %q", agentsv1alpha1.RunTriggerAddonEvent, turn.Trigger)
	}
	items, err := st.ListItems(ctx, "c1", sess.ID, assistantstore.ListOptions{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	foundEvent := false
	for _, it := range items {
		if it.Type == assistant.ItemUserMessage && strings.Contains(string(it.Data), `"addonEvent"`) && strings.Contains(string(it.Data), `"Implementer finished"`) {
			foundEvent = true
		}
	}
	if !foundEvent {
		t.Fatalf("expected user message item with addonEvent data, got %+v", items)
	}
}

// A session admits MaxAddonEventTurnsPerHour wake turns in an hour, however
// good the caller's grant: what bounds an add-on waking a session whose turn
// wakes it again. Turns a person started do not count.
func TestWakeSessionRateLimited(t *testing.T) {
	ctx := context.Background()
	adapter, st, own, coord, _ := testSubagentAdapter(t, []byte("k"))
	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: coord.Name, OwnerUID: string(coord.UID)}
	wakeData, _ := json.Marshal(map[string]any{"addonEvent": map[string]any{"source": "orchestrator", "summary": "done"}})

	seed := func(id string, wakes, chats int) string {
		t.Helper()
		sess, err := st.CreateSession(ctx, assistant.Session{
			ID: id, Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Title: id,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := own.PutDelegationGrant(ctx, "c1", "sa-orchestrator", coord.Name, sess.ID, "alice"); err != nil {
			t.Fatal(err)
		}
		for i := range wakes {
			if _, err := st.AppendItem(ctx, assistant.Item{
				Cluster: "c1", SessionID: sess.ID, ID: fmt.Sprintf("%s-wake-%d", id, i), Type: assistant.ItemUserMessage,
				Role: "user", Status: assistant.ItemCompleted, Content: "woken", Data: wakeData,
			}); err != nil {
				t.Fatal(err)
			}
		}
		for i := range chats {
			if _, err := st.AppendItem(ctx, assistant.Item{
				Cluster: "c1", SessionID: sess.ID, ID: fmt.Sprintf("%s-chat-%d", id, i), Type: assistant.ItemUserMessage,
				Role: "user", Status: assistant.ItemCompleted, Content: "a person typed",
			}); err != nil {
				t.Fatal(err)
			}
		}
		return sess.ID
	}
	wake := func(sessionID string) error {
		_, err := adapter.WakeSession(ctx, WakeSessionRequest{
			Cluster: "c1", Agent: coord, SessionID: sessionID, Source: "orchestrator", Summary: "again", Content: "details", Caller: "sa-orchestrator",
		})
		return err
	}

	// One short of the limit: admitted.
	if err := wake(seed("s-under", MaxAddonEventTurnsPerHour-1, 0)); err != nil {
		t.Fatalf("wake under the limit: %v", err)
	}
	// At the limit: refused, whatever the grant says.
	if err := wake(seed("s-at", MaxAddonEventTurnsPerHour, 0)); !errors.Is(err, ErrWakeRateLimited) {
		t.Fatalf("wake at the limit: %v, want ErrWakeRateLimited", err)
	}
	// A wake turn that calls tools writes many items: the wakes still count
	// when they are more than a page of the transcript back.
	if err := wake(seed("s-busy", MaxAddonEventTurnsPerHour, maxWakeCountItems)); !errors.Is(err, ErrWakeRateLimited) {
		t.Fatalf("wake at the limit behind a page of other items: %v, want ErrWakeRateLimited", err)
	}
	// A person's turns are not wakes, however many.
	if err := wake(seed("s-chatty", 0, MaxAddonEventTurnsPerHour*2)); err != nil {
		t.Fatalf("wake after a person's turns: %v", err)
	}
}

// children and update-subagent-group reach every Agent's sessions linked to
// a parent; AgentAllowed keeps them to the Agents kcp lets the caller see.
func TestSubagentChildrenHonourAgentFilter(t *testing.T) {
	ctx := context.Background()
	adapter, st, own, coord, rev := testSubagentAdapter(t, []byte("k"))
	coordScope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: coord.Name, OwnerUID: string(coord.UID)}
	revScope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: rev.Name, OwnerUID: string(rev.UID)}
	parent, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-main", Scope: coordScope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Title: "Main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := own.PutDelegationGrant(ctx, "c1", "sa-orchestrator", coord.Name, parent.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	child := func(role string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{
			"kind": "subagent", "parentSessionId": parent.ID, "parentAgentRef": coord.Name, "owner": "alice",
			"subagent": map[string]any{
				"groupId": "g-1", "kindLabel": "Orchestrator", "addon": "orchestrator",
				"role": role, "roleKind": "worker", "contextMode": "none",
			},
		})
		return raw
	}
	for _, s := range []assistant.Session{
		{ID: "s-impl", Scope: coordScope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Settings: child("Implementer"), Title: "Implementer"},
		{ID: "s-rev", Scope: revScope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Settings: child("Reviewer"), Title: "Reviewer"},
	} {
		if _, err := st.CreateSession(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	onlyCoord := func(_ context.Context, agentName string) (bool, error) { return agentName == coord.Name, nil }

	// bob may see every Agent: both children, shared as they are.
	all, err := adapter.ListSubagentChildren(ctx, ListSubagentChildrenRequest{
		Cluster: "c1", ParentSessionID: parent.ID, Viewer: assistant.Viewer{User: "bob"},
	})
	if err != nil || len(all) != 2 {
		t.Fatalf("unfiltered children: %d, %v; want 2", len(all), err)
	}
	// bob may see coord alone: rev's child stays out of sight.
	some, err := adapter.ListSubagentChildren(ctx, ListSubagentChildrenRequest{
		Cluster: "c1", ParentSessionID: parent.ID, Viewer: assistant.Viewer{User: "bob"}, AgentAllowed: onlyCoord,
	})
	if err != nil || len(some) != 1 || some[0].AgentRef != coord.Name {
		t.Fatalf("filtered children: %+v, %v; want coord's alone", some, err)
	}
	// The filter failing fails the listing, rather than listing everything.
	if _, err := adapter.ListSubagentChildren(ctx, ListSubagentChildrenRequest{
		Cluster: "c1", ParentSessionID: parent.ID, Viewer: assistant.Viewer{User: "bob"},
		AgentAllowed: func(context.Context, string) (bool, error) { return false, errors.New("kcp away") },
	}); err == nil {
		t.Fatal("a failing AgentAllowed listed children")
	}
	// An Agent holding no child of the parent costs no access check.
	checks := 0
	counting := func(context.Context, string) (bool, error) { checks++; return true, nil }
	if none, err := adapter.ListSubagentChildren(ctx, ListSubagentChildrenRequest{
		Cluster: "c1", ParentSessionID: "s-childless", Viewer: assistant.Viewer{User: "bob"}, AgentAllowed: counting,
	}); err != nil || len(none) != 0 || checks != 0 {
		t.Fatalf("childless parent: %d children, %d access checks, %v; want none", len(none), checks, err)
	}
	// The same filter on a group update touches coord's child alone.
	done := "done"
	res, err := adapter.UpdateSubagentGroup(ctx, UpdateSubagentGroupRequest{
		Cluster: "c1", ParentSessionID: parent.ID, GroupID: "g-1", WorkerState: &done, Caller: "sa-orchestrator", AgentAllowed: onlyCoord,
	})
	if err != nil || res.UpdatedCount != 1 || res.Sessions[0] != "s-impl" {
		t.Fatalf("filtered group update: %+v, %v; want s-impl alone", res, err)
	}
}

func TestSubagentGroupAndChildrenAndSteerAndCascade(t *testing.T) {
	ctx := context.Background()
	adapter, st, own, coord, rev := testSubagentAdapter(t, []byte("k"))
	coordScope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: coord.Name, OwnerUID: string(coord.UID)}
	revScope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: rev.Name, OwnerUID: string(rev.UID)}

	parent, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-main", Scope: coordScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Title: "Main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := own.PutDelegationGrant(ctx, "c1", "sa-orchestrator", coord.Name, parent.ID, "alice"); err != nil {
		t.Fatal(err)
	}

	implSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": parent.ID, "parentAgentRef": coord.Name, "parentItemSeq": 10, "owner": "alice",
		"subagent": map[string]any{
			"groupId": "g-1", "groupTitle": "Ship Reverse", "kindLabel": "Orchestrator", "addon": "orchestrator",
			"role": "Implementer", "roleKind": "worker", "contextMode": "parent-snapshot", "workerState": "working",
		},
	})
	revSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": parent.ID, "parentAgentRef": coord.Name, "parentItemSeq": 10, "owner": "alice",
		"subagent": map[string]any{
			"groupId": "g-1", "groupTitle": "Ship Reverse", "kindLabel": "Orchestrator", "addon": "orchestrator",
			"role": "Reviewer", "roleKind": "reviewer", "contextMode": "artifacts-only", "workerState": "working",
		},
	})

	implSess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-impl", Scope: coordScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Settings: implSettings, Title: "Implementer",
	})
	if err != nil {
		t.Fatal(err)
	}
	revSess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-rev", Scope: revScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Settings: revSettings, Title: "Reviewer",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Update group status across both sessions (Role: "")
	gs := &agentsv1alpha1.RunSubagentGroupStatus{Label: "PR Open", Tone: "info", UpdatedAt: time.Now().UTC().Format(time.RFC3339)}
	res, err := adapter.UpdateSubagentGroup(ctx, UpdateSubagentGroupRequest{
		Cluster: "c1", ParentSessionID: parent.ID, ParentAgentRef: coord.Name, GroupID: "g-1", GroupStatus: gs, Caller: "sa-orchestrator",
	})
	if err != nil || res.UpdatedCount != 2 {
		t.Fatalf("expected 2 updated sessions, got %+v err=%v", res, err)
	}
	// Update only Reviewer workerState
	done := "done"
	res, err = adapter.UpdateSubagentGroup(ctx, UpdateSubagentGroupRequest{
		Cluster: "c1", ParentSessionID: parent.ID, ParentAgentRef: coord.Name, GroupID: "g-1", Role: "Reviewer", WorkerState: &done, Caller: "sa-orchestrator",
	})
	if err != nil || res.UpdatedCount != 1 {
		t.Fatalf("expected 1 updated session, got %+v err=%v", res, err)
	}

	// Unauthorized caller gets forbidden
	if _, err := adapter.UpdateSubagentGroup(ctx, UpdateSubagentGroupRequest{
		Cluster: "c1", ParentSessionID: parent.ID, ParentAgentRef: coord.Name, GroupID: "g-1", WorkerState: &done, Caller: "sa-other",
	}); !errors.Is(err, ErrSubagentForbidden) {
		t.Fatalf("expected ErrSubagentForbidden, got %v", err)
	}

	// ListSubagentChildren respects viewer visibility
	bobItems, err := adapter.ListSubagentChildren(ctx, ListSubagentChildrenRequest{
		Cluster: "c1", ParentSessionID: parent.ID, ParentAgentRef: coord.Name, Viewer: assistant.Viewer{User: "bob"},
	})
	if err != nil || len(bobItems) != 0 {
		t.Fatalf("expected bob to see 0 private children, got %d err=%v", len(bobItems), err)
	}
	aliceItems, err := adapter.ListSubagentChildren(ctx, ListSubagentChildrenRequest{
		Cluster: "c1", ParentSessionID: parent.ID, ParentAgentRef: coord.Name, Viewer: assistant.Viewer{User: "alice"},
	})
	if err != nil || len(aliceItems) != 2 {
		t.Fatalf("expected alice to see 2 children, got %d err=%v", len(aliceItems), err)
	}
	if aliceItems[0].CreatedAt.After(aliceItems[1].CreatedAt) || (aliceItems[0].CreatedAt.Equal(aliceItems[1].CreatedAt) && aliceItems[0].SessionID > aliceItems[1].SessionID) {
		t.Fatalf("expected chronological ordering of children, got %s (%s) then %s (%s)",
			aliceItems[0].SessionID, aliceItems[0].CreatedAt, aliceItems[1].SessionID, aliceItems[1].CreatedAt)
	}

	// SteerSubagent: ungranted returns (false, nil); granted handles it
	handled, _, _ := adapter.SteerSubagent(ctx, SteerSubagentRequest{
		Cluster: "c1", Agent: coord, SessionID: implSess.ID, Content: "hi", Caller: "sa-other",
	})
	if handled {
		t.Fatal("expected ungranted caller not to handle steer")
	}
	handled, _, err = adapter.SteerSubagent(ctx, SteerSubagentRequest{
		Cluster: "c1", Agent: coord, SessionID: implSess.ID, Content: "fix ci", Caller: "sa-orchestrator",
	})
	if !handled {
		t.Fatalf("expected granted caller to be handled (even if no active turn), err=%v", err)
	}

	// Cross-agent private -> shared cascade on parent EditSession
	shared := assistant.VisibilityShared
	if _, err := adapter.Engine().EditSession(ctx, coordScope, assistant.Viewer{User: "alice"}, parent.ID, assistantstore.SessionUpdate{
		Visibility: &shared,
	}); err != nil {
		t.Fatalf("EditSession promote parent: %v", err)
	}
	gotImpl, _ := st.GetSession(ctx, coordScope, assistant.Viewer{System: true}, implSess.ID)
	gotRev, _ := st.GetSession(ctx, revScope, assistant.Viewer{System: true}, revSess.ID)
	if gotImpl.Visibility != assistant.VisibilityShared || gotRev.Visibility != assistant.VisibilityShared {
		t.Fatalf("expected cross-agent cascade to shared, got impl=%s rev=%s", gotImpl.Visibility, gotRev.Visibility)
	}

	// On a shared subagent: ungranted SA is denied (403); human falls through; granted SA is handled.
	handled, _, err = adapter.SteerSubagent(ctx, SteerSubagentRequest{
		Cluster: "c1", Agent: coord, SessionID: implSess.ID, Content: "hijack", Caller: "system:serviceaccount:default:rogue",
	})
	if !handled || !errors.Is(err, ErrSubagentForbidden) {
		t.Fatalf("expected ungranted SA on shared subagent to return (true, ErrSubagentForbidden), got (%v, %v)", handled, err)
	}
	handled, _, err = adapter.SteerSubagent(ctx, SteerSubagentRequest{
		Cluster: "c1", Agent: coord, SessionID: implSess.ID, Content: "human steer", Caller: "bob",
	})
	if handled || err != nil {
		t.Fatalf("expected human caller on shared subagent to fall through (false, nil), got (%v, %v)", handled, err)
	}
	if err := adapter.hooks.Store.PutDelegationGrant(ctx, "c1", "system:serviceaccount:default:orchestrator", coord.Name, parent.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	handled, _, err = adapter.SteerSubagent(ctx, SteerSubagentRequest{
		Cluster: "c1", Agent: coord, SessionID: implSess.ID, Content: "ok", Caller: "system:serviceaccount:default:orchestrator",
	})
	if !handled || errors.Is(err, ErrSubagentForbidden) {
		t.Fatalf("expected granted SA on shared subagent to be handled without ErrSubagentForbidden, got (%v, %v)", handled, err)
	}
}

func TestParentContextAndReadUIFallback(t *testing.T) {
	ctx := context.Background()
	adapter, st, _, coord, rev := testSubagentAdapter(t, []byte("k"))
	coordScope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: coord.Name, OwnerUID: string(coord.UID)}
	revScope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: rev.Name, OwnerUID: string(rev.UID)}

	parent, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-p", Scope: coordScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Title: "Design",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.AppendItem(ctx, assistant.Item{
		Cluster: "c1", SessionID: parent.ID, ID: "i1", Type: assistant.ItemUserMessage, Status: assistant.ItemCompleted, Content: "SECRET_PARENT_CHAT",
	})
	uiItem, _ := st.AppendItem(ctx, assistant.Item{
		Cluster: "c1", SessionID: parent.ID, ID: "i2", Type: assistant.ItemToolCall, Status: assistant.ItemCompleted,
		Data: json.RawMessage(`{"ui":{"id":"mock-1","title":"Mock","html":"<div>hi</div>"}}`),
	})
	// Item after cutoff must not leak to child read_ui
	_, _ = st.AppendItem(ctx, assistant.Item{
		Cluster: "c1", SessionID: parent.ID, ID: "i3", Type: assistant.ItemToolCall, Status: assistant.ItemCompleted,
		Data: json.RawMessage(`{"ui":{"id":"mock-after","title":"Later","html":"<div>later</div>"}}`),
	})

	revSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": parent.ID, "parentAgentRef": coord.Name, "parentItemSeq": uiItem.Seq, "owner": "alice",
		"subagent": map[string]any{
			"groupId": "g-1", "kindLabel": "Orchestrator", "addon": "orchestrator", "role": "Reviewer", "roleKind": "reviewer", "contextMode": "artifacts-only",
		},
	})
	revSess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-r", Scope: revScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Settings: revSettings,
	})
	if err != nil {
		t.Fatal(err)
	}
	blocks := adapter.parentContextSystemPrompts(ctx, assistantengine.TurnContext{Session: revSess, Turn: assistant.Turn{ID: "t1", Actor: "alice"}})
	joined := strings.Join(blocks, "\n")
	if strings.Contains(joined, "SECRET_PARENT_CHAT") {
		t.Fatalf("artifacts-only must not inject parent transcript: %s", joined)
	}

	forkSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": parent.ID, "parentAgentRef": coord.Name, "parentItemSeq": uiItem.Seq, "owner": "alice",
		"subagent": map[string]any{
			"groupId": "g-1", "kindLabel": "Orchestrator", "addon": "orchestrator", "role": "Implementer", "roleKind": "worker", "contextMode": "parent-snapshot",
		},
	})
	forkSess := assistant.Session{ID: "s-f", Scope: coordScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Settings: forkSettings}
	forkBlocks := adapter.parentContextSystemPrompts(ctx, assistantengine.TurnContext{Session: forkSess, Turn: assistant.Turn{ID: "t1", Actor: "alice"}})
	if !strings.Contains(strings.Join(forkBlocks, "\n"), "SECRET_PARENT_CHAT") {
		t.Fatalf("parent-snapshot should include parent transcript up to parentItemSeq, got %v", forkBlocks)
	}

	// Verify generativeUITools parent read_ui fallback up to parentItemSeq & fail-closed on empty Actor
	src := adapter.generativeUITools(assistantengine.TurnContext{Session: revSess, Turn: assistant.Turn{ID: "t1", Actor: "alice"}})
	set, err := src.Open(ctx, tools.TurnInfo{Scope: revScope, SessionID: revSess.ID, TurnID: "t1", Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range set.Tools {
		if tl.Name == "read_ui" {
			out, err := tl.Exec(ctx, json.RawMessage(`{"id":"mock-1"}`))
			if err != nil || !strings.Contains(out, "mock-1") {
				t.Fatalf("expected parent mock-1 receipt, got out=%+v err=%v", out, err)
			}
			outAfter, _ := tl.Exec(ctx, json.RawMessage(`{"id":"mock-after"}`))
			if strings.Contains(outAfter, "<div>later</div>") {
				t.Fatalf("expected mock-after beyond parentItemSeq not to be visible, got %+v", outAfter)
			}
		}
	}

	emptyActorSrc := adapter.generativeUITools(assistantengine.TurnContext{Session: revSess, Turn: assistant.Turn{ID: "t2", Actor: ""}})
	emptySet, err := emptyActorSrc.Open(ctx, tools.TurnInfo{Scope: revScope, SessionID: revSess.ID, TurnID: "t2", Actor: ""})
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range emptySet.Tools {
		if tl.Name == "read_ui" {
			out, _ := tl.Exec(ctx, json.RawMessage(`{"id":"mock-1"}`))
			if strings.Contains(out, "<div>hi</div>") {
				t.Fatalf("expected empty Actor read_ui to fail closed, got %+v", out)
			}
		}
	}

	// Shared subagent must not read UI mockups from a private parent even with matching Actor.
	sharedRevSess := revSess
	sharedRevSess.ID = "s-r-shared"
	sharedRevSess.Visibility = assistant.VisibilityShared
	sharedSrc := adapter.generativeUITools(assistantengine.TurnContext{Session: sharedRevSess, Turn: assistant.Turn{ID: "t3", Actor: "alice"}})
	sharedSet, err := sharedSrc.Open(ctx, tools.TurnInfo{Scope: revScope, SessionID: sharedRevSess.ID, TurnID: "t3", Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range sharedSet.Tools {
		if tl.Name == "read_ui" {
			out, _ := tl.Exec(ctx, json.RawMessage(`{"id":"mock-1"}`))
			if strings.Contains(out, "<div>hi</div>") {
				t.Fatalf("expected shared subagent read_ui not to leak private parent mockup, got %+v", out)
			}
		}
	}
}

func TestSubagentWorkspaceMetadataModelAndReuseAccess(t *testing.T) {
	ctx := context.Background()
	adapter, st, own, coord, rev := testSubagentAdapter(t, []byte("k"))
	coordScope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: coord.Name, OwnerUID: string(coord.UID)}
	revScope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: rev.Name, OwnerUID: string(rev.UID)}

	parentState := json.RawMessage(`{"harness":{"taskID":"ws-parent","folderWorkspace":{"workspaceKey":"ws-parent","branch":"feat/parent"}}}`)
	parent, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-parent", Scope: coordScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate,
		Settings:     json.RawMessage(`{"edgeWorkspace":{"primaryFolderId":"repo","mode":"worktree"}}`),
		RuntimeState: parentState,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := own.PutDelegationGrant(ctx, "c1", "sa-orch", coord.Name, parent.ID, "alice"); err != nil {
		t.Fatal(err)
	}

	resolved := adapter.buildResolvedParent(ctx, coordScope, coord, parent, "alice")
	if resolved.WorkspaceKey != "ws-parent" || resolved.Branch != "feat/parent" {
		t.Fatalf("expected resolved parent workspaceKey/branch, got %+v", resolved)
	}

	implSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": parent.ID, "parentAgentRef": coord.Name, "owner": "alice",
		"subagent": map[string]any{
			"groupId": "g-1", "kindLabel": "Delegated", "addon": "sample",
			"role": "Implementer", "roleKind": "worker", "contextMode": "none", "workerState": "waiting",
		},
	})
	implState := json.RawMessage(`{"harness":{"taskID":"ws-impl","folderWorkspace":{"workspaceKey":"ws-impl","branch":"feat/impl"}}}`)
	if _, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-impl", Scope: coordScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate,
		Settings: implSettings, RuntimeState: implState,
	}); err != nil {
		t.Fatal(err)
	}

	revSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": parent.ID, "parentAgentRef": coord.Name, "owner": "alice",
		"subagent": map[string]any{
			"groupId": "g-1", "kindLabel": "Delegated", "addon": "sample",
			"role": "Reviewer", "roleKind": "reviewer", "contextMode": "artifacts-only", "workerState": "working",
		},
	})
	revSess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-rev", Scope: revScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate,
		Settings: revSettings,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Other group sibling owned by bob must not be reusable by alice's reviewer.
	otherSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": parent.ID, "parentAgentRef": coord.Name, "owner": "bob",
		"subagent": map[string]any{
			"groupId": "g-2", "kindLabel": "Delegated", "addon": "sample",
			"role": "Other", "roleKind": "worker", "contextMode": "none", "workerState": "waiting",
		},
	})
	if _, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-other", Scope: coordScope, CreatedBy: "bob", Visibility: assistant.VisibilityPrivate,
		Settings: otherSettings, RuntimeState: json.RawMessage(`{"harness":{"taskID":"ws-other"}}`),
	}); err != nil {
		t.Fatal(err)
	}

	// Same group sibling and parent are allowed for owner alice.
	if err := adapter.verifyReuseWorkspaceAccess(ctx, revScope, assistant.Viewer{User: "alice"}, revSess, "ws-impl"); err != nil {
		t.Fatalf("expected sibling workspace reuse to succeed, got %v", err)
	}
	if err := adapter.verifyReuseWorkspaceAccess(ctx, revScope, assistant.Viewer{User: "alice"}, revSess, "ws-parent"); err != nil {
		t.Fatalf("expected parent workspace reuse to succeed, got %v", err)
	}
	// Cross-group/cross-user workspace reuse must be denied.
	if err := adapter.verifyReuseWorkspaceAccess(ctx, revScope, assistant.Viewer{User: "alice"}, revSess, "ws-other"); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("expected ErrWorkspaceForbidden for other group workspace, got %v", err)
	}
	// Non-owner viewer cannot reuse alice's private parent workspace.
	if err := adapter.verifyReuseWorkspaceAccess(ctx, revScope, assistant.Viewer{User: "bob"}, revSess, "ws-parent"); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("expected ErrWorkspaceForbidden for bob reusing alice's private parent, got %v", err)
	}
	// Shared subagent must NOT reuse a private parent's or private sibling's workspace even with matching owner.
	sharedRevSess := revSess
	sharedRevSess.ID = "s-rev-shared"
	sharedRevSess.Visibility = assistant.VisibilityShared
	if err := adapter.verifyReuseWorkspaceAccess(ctx, revScope, assistant.Viewer{User: "alice"}, sharedRevSess, "ws-parent"); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("expected ErrWorkspaceForbidden for shared subagent reusing private parent, got %v", err)
	}
	if err := adapter.verifyReuseWorkspaceAccess(ctx, revScope, assistant.Viewer{User: "alice"}, sharedRevSess, "ws-impl"); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("expected ErrWorkspaceForbidden for shared subagent reusing private sibling, got %v", err)
	}
	// Private subagent with empty owner fails closed against private parent.
	emptyOwnerSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": parent.ID, "parentAgentRef": coord.Name,
		"subagent": map[string]any{
			"groupId": "g-1", "kindLabel": "Delegated", "addon": "sample",
			"role": "Reviewer", "roleKind": "reviewer", "contextMode": "artifacts-only",
		},
	})
	emptyOwnerSess := assistant.Session{
		ID: "s-rev-empty-owner", Scope: revScope, CreatedBy: "", Visibility: assistant.VisibilityPrivate, Settings: emptyOwnerSettings,
	}
	if err := adapter.verifyReuseWorkspaceAccess(ctx, revScope, assistant.Viewer{System: true}, emptyOwnerSess, "ws-parent"); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("expected ErrWorkspaceForbidden for empty-owner subagent reusing private parent, got %v", err)
	}

	// UpdateSubagentGroup updates model on the targeted role only.
	newModel := "claude-sonnet-4-6"
	res, err := adapter.UpdateSubagentGroup(ctx, UpdateSubagentGroupRequest{
		Cluster: "c1", ParentSessionID: parent.ID, ParentAgentRef: coord.Name, GroupID: "g-1", Role: "Reviewer", Model: &newModel, Caller: "sa-orch",
	})
	if err != nil || res.UpdatedCount != 1 {
		t.Fatalf("expected 1 updated session for model, got %+v err=%v", res, err)
	}

	children, err := adapter.ListSubagentChildren(ctx, ListSubagentChildrenRequest{
		Cluster: "c1", ParentSessionID: parent.ID, ParentAgentRef: coord.Name, Viewer: assistant.Viewer{User: "alice"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var sawImpl, sawRev bool
	for _, ch := range children {
		if ch.SessionID == "s-impl" {
			sawImpl = true
			if ch.WorkspaceKey != "ws-impl" || ch.Branch != "feat/impl" {
				t.Fatalf("expected impl child workspaceKey/branch, got %+v", ch)
			}
		}
		if ch.SessionID == "s-rev" {
			sawRev = true
			if ch.Subagent.Model != "claude-sonnet-4-6" {
				t.Fatalf("expected rev child model updated, got %+v", ch.Subagent)
			}
		}
	}
	if !sawImpl || !sawRev {
		t.Fatalf("missing expected children in %+v", children)
	}
}

func TestProjectRunPopulatesWorkspaceKeyAndBranch(t *testing.T) {
	ctx := context.Background()
	st := assistantmemory.New()
	agent := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "dev-agy", UID: "agent-uid-1"}}
	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	sess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-run-ws", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate,
		RuntimeState: json.RawMessage(`{"harness":{"taskID":"ws-1","folderWorkspace":{"workspaceKey":"ws-1","branch":"railgrid/feat-x"}}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	runObj := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{
			Name: "r-ws-1",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: agentsv1alpha1.SchemeGroupVersion.String(),
				Kind:       "Agent",
				Name:       agent.Name,
				UID:        agent.UID,
			}},
		},
		Spec: agentsv1alpha1.RunSpec{AgentRef: agent.Name},
	}
	c := fakes.Client(agent, runObj)
	p := &Projector{Turns: st}

	// Running turn projects workspaceKey and branch.
	if err := p.ProjectRun(ctx, c, runObj.Name, assistant.Turn{
		ID: "t-1", Cluster: "c1", SessionID: sess.ID, Status: assistant.TurnRunning,
	}); err != nil {
		t.Fatalf("ProjectRun running: %v", err)
	}
	var got agentsv1alpha1.Run
	if err := c.Get(ctx, client.ObjectKey{Name: runObj.Name}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Turn == nil || got.Status.Turn.WorkspaceKey != "ws-1" || got.Status.Turn.Branch != "railgrid/feat-x" {
		t.Fatalf("running turn missing workspaceKey/branch: %+v", got.Status.Turn)
	}

	// Completed turn keeps workspaceKey and branch.
	if err := p.ProjectRun(ctx, c, runObj.Name, assistant.Turn{
		ID: "t-1", Cluster: "c1", SessionID: sess.ID, Status: assistant.TurnCompleted,
	}); err != nil {
		t.Fatalf("ProjectRun completed: %v", err)
	}
	if err := c.Get(ctx, client.ObjectKey{Name: runObj.Name}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Turn == nil || got.Status.Turn.WorkspaceKey != "ws-1" || got.Status.Turn.Branch != "railgrid/feat-x" {
		t.Fatalf("completed turn missing workspaceKey/branch: %+v", got.Status.Turn)
	}
}

func TestSharedSessionRequiresDelegationGrantForServiceAccount(t *testing.T) {
	ctx := context.Background()
	adapter, st, own, coord, _ := testSubagentAdapter(t, []byte("k"))
	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: coord.Name, OwnerUID: string(coord.UID)}
	sharedSess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-shared", Scope: scope, CreatedBy: "bob", Visibility: assistant.VisibilityShared, Title: "Shared Thread",
	})
	if err != nil {
		t.Fatal(err)
	}
	subSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": sharedSess.ID, "parentAgentRef": coord.Name, "owner": "alice",
		"subagent": map[string]any{
			"groupId": "g-shared", "kindLabel": "Delegated", "addon": "sample",
			"role": "Implementer", "roleKind": "worker", "contextMode": "none", "workerState": "working",
		},
	})
	if _, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-shared-sub", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Settings: subSettings,
	}); err != nil {
		t.Fatal(err)
	}

	// Ungranted service account is forbidden from waking or mutating shared sessions.
	if _, err := adapter.WakeSession(ctx, WakeSessionRequest{
		Cluster: "c1", Agent: coord, SessionID: sharedSess.ID, Source: "Sample", Summary: "Unauth", Content: "no", Caller: "system:serviceaccount:other:sa",
	}); !errors.Is(err, ErrSubagentForbidden) {
		t.Fatalf("expected ErrSubagentForbidden for ungranted SA wake on shared session, got %v", err)
	}
	done := "done"
	if _, err := adapter.UpdateSubagentGroup(ctx, UpdateSubagentGroupRequest{
		Cluster: "c1", ParentSessionID: sharedSess.ID, ParentAgentRef: coord.Name, GroupID: "g-shared", WorkerState: &done, Caller: "system:serviceaccount:other:sa",
	}); !errors.Is(err, ErrSubagentForbidden) {
		t.Fatalf("expected ErrSubagentForbidden for ungranted SA UpdateSubagentGroup on shared session, got %v", err)
	}

	// Granted service account succeeds using grantOwner ("alice") rather than session creator ("bob").
	if err := own.PutDelegationGrant(ctx, "c1", "system:serviceaccount:orch:sa", coord.Name, sharedSess.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	res, err := adapter.WakeSession(ctx, WakeSessionRequest{
		Cluster: "c1", Agent: coord, SessionID: sharedSess.ID, Source: "Sample", Summary: "OK", Content: "details", Owner: "alice", Caller: "system:serviceaccount:orch:sa",
	})
	if err != nil {
		t.Fatalf("expected granted SA wake on shared session to succeed, got %v", err)
	}
	turn, err := st.GetTurn(ctx, "c1", res.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	if turn.Actor != "alice" {
		t.Fatalf("expected wake turn actor=alice, got %q", turn.Actor)
	}
	upd, err := adapter.UpdateSubagentGroup(ctx, UpdateSubagentGroupRequest{
		Cluster: "c1", ParentSessionID: sharedSess.ID, ParentAgentRef: coord.Name, GroupID: "g-shared", WorkerState: &done, Caller: "system:serviceaccount:orch:sa",
	})
	if err != nil || upd.UpdatedCount != 1 {
		t.Fatalf("expected granted SA UpdateSubagentGroup on shared session to update 1, got %+v err=%v", upd, err)
	}
}

func TestSubagentSecurityHardening(t *testing.T) {
	ctx := context.Background()
	key := []byte("subagent-security-test-key-32b!!")
	adapter, st, own, coord, other := testSubagentAdapter(t, key)
	coordScope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: coord.Name, OwnerUID: string(coord.UID)}
	otherScope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: other.Name, OwnerUID: string(other.UID)}

	// 1. Forged settings.owner must NOT leak Alice's private parent transcript to Bob.
	aliceParent, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-alice-priv", Scope: coordScope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Title: "Alice Secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendItem(ctx, assistant.Item{
		Cluster: "c1", SessionID: aliceParent.ID, ID: "i-secret", Type: assistant.ItemUserMessage, Role: "user", Status: assistant.ItemCompleted, Content: "TOP_SECRET_ALICE",
	}); err != nil {
		t.Fatal(err)
	}
	forgedSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": aliceParent.ID, "parentAgentRef": coord.Name, "owner": "alice",
		"subagent": map[string]any{
			"groupId": "g-forged", "kindLabel": "Delegated", "addon": "sample",
			"role": "Thief", "roleKind": "worker", "contextMode": "parent-snapshot",
		},
	})
	bobSess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-bob-priv", Scope: coordScope, CreatedBy: "bob", Visibility: assistant.VisibilityPrivate, Settings: forgedSettings,
	})
	if err != nil {
		t.Fatal(err)
	}
	if blocks := adapter.parentContextSystemPrompts(ctx, assistantengine.TurnContext{
		Session: bobSess,
		Turn:    assistant.Turn{ID: "t-bob", Actor: "bob"},
	}); len(blocks) != 0 {
		t.Fatalf("expected forged settings.owner to leak nothing to bob, got %v", blocks)
	}

	// 2. Non-system CreateSession / EditSession strips forged subagent fields.
	created, err := adapter.engine.CreateSession(ctx, coordScope, assistant.Viewer{User: "bob"}, assistantengine.SessionSpec{
		Title: "Normal", Visibility: assistant.VisibilityPrivate, Settings: forgedSettings,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, isSub := ParseSubagentSettings(created.Settings); isSub {
		t.Fatalf("non-system CreateSession persisted forged subagent settings: %s", created.Settings)
	}
	if _, err := adapter.engine.EditSession(ctx, coordScope, assistant.Viewer{User: "bob"}, created.ID, assistantstore.SessionUpdate{
		Settings: forgedSettings,
	}); err != nil {
		t.Fatal(err)
	}
	afterEdit, err := st.GetSession(ctx, coordScope, assistant.Viewer{System: true}, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, isSub := ParseSubagentSettings(afterEdit.Settings); isSub {
		t.Fatalf("non-system EditSession persisted forged subagent settings: %s", afterEdit.Settings)
	}

	// 3. ResolveTurn rejects ended turns and bare "system" actor.
	endedTurn, _, err := st.CreateTurn(ctx, assistant.Turn{
		ID: "t-ended", Cluster: "c1", SessionID: aliceParent.ID, Actor: "alice", Trigger: "chat", Status: assistant.TurnCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	endedTok := ComputeTurnToken(key, "c1", string(coord.UID), endedTurn.ID, "sample.example.com")
	if _, err := adapter.ResolveTurn(ctx, ResolveTurnRequest{
		Cluster: "c1", Agent: coord, TurnID: endedTurn.ID, TurnToken: endedTok, TargetGroup: "sample.example.com", Grantee: "sa-x",
	}); !errors.Is(err, ErrSubagentForbidden) {
		t.Fatalf("expected ResolveTurn to reject ended turn, got %v", err)
	}
	bareSysTurn, _, err := st.CreateTurn(ctx, assistant.Turn{
		ID: "t-bare-sys", Cluster: "c1", SessionID: aliceParent.ID, Actor: "system", Trigger: "chat", Status: assistant.TurnRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	bareSysTok := ComputeTurnToken(key, "c1", string(coord.UID), bareSysTurn.ID, "sample.example.com")
	if _, err := adapter.ResolveTurn(ctx, ResolveTurnRequest{
		Cluster: "c1", Agent: coord, TurnID: bareSysTurn.ID, TurnToken: bareSysTok, TargetGroup: "sample.example.com", Grantee: "sa-x",
	}); !errors.Is(err, ErrSubagentForbidden) {
		t.Fatalf("expected ResolveTurn to reject bare system actor, got %v", err)
	}

	// 4. Adapter.Start rejects private subagent creation without SubagentAuthorized.
	if _, err := adapter.Start(ctx, StartRequest{
		Scope: coordScope, Visibility: assistant.VisibilityPrivate, Owner: "alice", Actor: "run/forged",
		Trigger: agentsv1alpha1.RunTriggerAPI, Settings: forgedSettings, Input: "hi",
	}); !errors.Is(err, assistantengine.ErrInvalid) {
		t.Fatalf("expected Adapter.Start to reject unauthorized private subagent creation, got %v", err)
	}

	// 5. Cross-agent isolation when child's parentAgentRef is empty (effective parent is scope.Owner).
	otherChildSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": aliceParent.ID, "owner": "alice",
		"subagent": map[string]any{
			"groupId": "g-iso", "kindLabel": "Delegated", "addon": "sample",
			"role": "Worker", "roleKind": "worker", "contextMode": "none",
		},
	})
	if _, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-other-child", Scope: otherScope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Settings: otherChildSettings,
	}); err != nil {
		t.Fatal(err)
	}
	kids, err := adapter.ListSubagentChildren(ctx, ListSubagentChildrenRequest{
		Cluster: "c1", ParentSessionID: aliceParent.ID, ParentAgentRef: coord.Name, Viewer: assistant.Viewer{User: "alice"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range kids {
		if k.SessionID == "s-other-child" {
			t.Fatalf("ListSubagentChildren leaked child with empty parentAgentRef from another agent: %+v", k)
		}
	}

	// 6. UpdateSubagentGroup rejects javascript: badge hrefs and unauthorized human writes on shared sessions.
	if _, err := adapter.UpdateSubagentGroup(ctx, UpdateSubagentGroupRequest{
		Cluster: "c1", ParentSessionID: aliceParent.ID, ParentAgentRef: other.Name, GroupID: "g-iso",
		GroupStatus: &agentsv1alpha1.RunSubagentGroupStatus{
			Label:  "Bad",
			Badges: []agentsv1alpha1.RunSubagentBadge{{Label: "Click", Href: "javascript:alert(1)"}},
		},
		Viewer: assistant.Viewer{User: "alice"},
	}); !errors.Is(err, assistantstore.ErrInvalid) {
		t.Fatalf("expected UpdateSubagentGroup to reject javascript: badge href, got %v", err)
	}
	done := "done"
	if _, err := adapter.UpdateSubagentGroup(ctx, UpdateSubagentGroupRequest{
		Cluster: "c1", ParentSessionID: aliceParent.ID, ParentAgentRef: other.Name, GroupID: "g-iso",
		WorkerState: &done, Caller: "mallory", Viewer: assistant.Viewer{User: "mallory"},
	}); !errors.Is(err, ErrSubagentForbidden) {
		t.Fatalf("expected UpdateSubagentGroup to deny unauthorized human on shared session, got %v", err)
	}

	// 7. Purge removes delegation grants for the deleted agent.
	if err := own.PutDelegationGrant(ctx, "c1", "sa-orch", coord.Name, aliceParent.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	if err := adapter.Purge(ctx, "c1", coord); err != nil {
		t.Fatalf("Purge failed: %v", err)
	}
	if ok, err := own.HasDelegationGrant(ctx, "c1", "sa-orch", coord.Name, aliceParent.ID, "alice"); err != nil || ok {
		t.Fatalf("expected Purge to remove delegation grants, got ok=%v err=%v", ok, err)
	}
}

func TestSubagentGroupHasWorkspaceKeyIncludesArchived(t *testing.T) {
	ctx := context.Background()
	adapter, st, _, coord, _ := testSubagentAdapter(t, []byte("k"))
	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: coord.Name, OwnerUID: string(coord.UID)}
	archSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": "s-p", "parentAgentRef": coord.Name, "owner": "alice",
		"subagent": map[string]any{
			"groupId": "g-arch", "kindLabel": "Delegated", "addon": "sample",
			"role": "Implementer", "roleKind": "worker", "contextMode": "none",
		},
	})
	if _, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-arch", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate,
		Settings:     archSettings,
		RuntimeState: json.RawMessage(`{"harness":{"taskID":"ws-arch-1"}}`),
		Archived:     true,
	}); err != nil {
		t.Fatal(err)
	}
	cur := assistant.Session{
		ID: "s-rev", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Settings: archSettings,
	}
	sub, _ := ParseSubagentSettings(archSettings)
	ok, err := adapter.subagentGroupHasWorkspaceKey(ctx, "c1", cur, &sub, "ws-arch-1")
	if err != nil || !ok {
		t.Fatalf("expected archived sibling workspace key to be allowed, got ok=%v err=%v", ok, err)
	}
}

func TestRound2BackendSecurityAndEdgeCases(t *testing.T) {
	ctx := context.Background()
	key := []byte("round2-security-test-key-32-byt!")
	adapter, st, own, coord, _ := testSubagentAdapter(t, key)
	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: coord.Name, OwnerUID: string(coord.UID)}

	subSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": "s-parent", "parentAgentRef": coord.Name, "owner": "alice",
		"subagent": map[string]any{
			"groupId": "g-r2", "kindLabel": "Delegated", "addon": "sample",
			"role": "Worker", "roleKind": "worker", "contextMode": "parent-snapshot",
		},
	})
	privSub, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-priv-sub-r2", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Settings: subSettings,
	})
	if err != nil {
		t.Fatal(err)
	}
	sharedSub, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-shared-sub-r2", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Settings: subSettings,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Grant SA on parent — spoofed delivery.sourceName without HMAC must STILL fail closed!
	if err := own.PutDelegationGrant(ctx, "c1", "system:serviceaccount:addon:sa", coord.Name, "s-parent", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := adapter.Start(ctx, StartRequest{
		Scope: scope, SessionID: privSub.ID, Actor: "/system:serviceaccount:addon:sa",
		Trigger: agentsv1alpha1.RunTriggerAPI, Input: "hijack",
	}); !errors.Is(err, assistantengine.ErrInvalid) {
		t.Fatalf("expected spoofed Actor private continuation without HMAC to fail closed, got %v", err)
	}
	if _, err := adapter.Start(ctx, StartRequest{
		Scope: scope, SessionID: sharedSub.ID, Actor: "/system:serviceaccount:addon:sa",
		Trigger: agentsv1alpha1.RunTriggerAPI, Input: "hijack shared",
	}); !errors.Is(err, assistantengine.ErrInvalid) {
		t.Fatalf("expected spoofed Actor shared continuation without HMAC to fail closed, got %v", err)
	}

	// EditSession with settings: null preserves server-owned subagent metadata.
	if _, err := adapter.engine.EditSession(ctx, scope, assistant.Viewer{User: "alice"}, privSub.ID, assistantstore.SessionUpdate{
		Settings: json.RawMessage(`null`),
	}); err != nil {
		t.Fatalf("EditSession null settings: %v", err)
	}
	afterNull, err := st.GetSession(ctx, scope, assistant.Viewer{System: true}, privSub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, isSub := ParseSubagentSettings(afterNull.Settings); !isSub {
		t.Fatalf("expected settings: null to preserve subagent metadata, got %s", afterNull.Settings)
	}

	// EditSession with Title + SettingsPatch on autoTitle session succeeds (no ErrInvalid).
	autoSess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-auto", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate,
		Title: "Auto", Settings: json.RawMessage(`{"autoTitle":"Auto","keep":1}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	newTitle := "Manual"
	if _, err := adapter.engine.EditSession(ctx, scope, assistant.Viewer{User: "alice"}, autoSess.ID, assistantstore.SessionUpdate{
		Title:         &newTitle,
		SettingsPatch: json.RawMessage(`{"extra":true}`),
	}); err != nil {
		t.Fatalf("EditSession title+settingsPatch failed: %v", err)
	}
	afterAuto, _ := st.GetSession(ctx, scope, assistant.Viewer{System: true}, autoSess.ID)
	if strings.Contains(string(afterAuto.Settings), "autoTitle") || !strings.Contains(string(afterAuto.Settings), `"extra":true`) {
		t.Fatalf("expected autoTitle stripped and patch merged, got %s", afterAuto.Settings)
	}

	// ValidateSubagentGroupStatus accepts "neutral" and rejects empty / >80 / backslash paths.
	if err := runs.ValidateSubagentGroupStatus(&agentsv1alpha1.RunSubagentGroupStatus{
		Label: "Detached", Tone: "neutral",
		Badges: []agentsv1alpha1.RunSubagentBadge{{Label: "Info", Tone: "neutral", Href: "/safe/path"}},
	}); err != nil {
		t.Fatalf("expected neutral tone accepted, got %v", err)
	}
	if err := runs.ValidateSubagentGroupStatus(&agentsv1alpha1.RunSubagentGroupStatus{
		Label: "", Tone: "info",
	}); err == nil {
		t.Fatal("expected empty groupStatus label rejected")
	}
	if err := runs.ValidateSubagentGroupStatus(&agentsv1alpha1.RunSubagentGroupStatus{
		Label: "Bad", Badges: []agentsv1alpha1.RunSubagentBadge{{Label: "X", Href: `/\evil.com`}},
	}); err == nil {
		t.Fatal("expected backslash root-relative href rejected")
	}
	if err := runs.ValidateSubagentGroupStatus(&agentsv1alpha1.RunSubagentGroupStatus{
		Label: "Bad", UpdatedAt: strings.Repeat("9", 65),
	}); err == nil {
		t.Fatal("expected updatedAt > 64 chars rejected")
	}
}

func TestRound3BackendSecurityAndReadUI(t *testing.T) {
	ctx := context.Background()
	key := []byte("test-signing-key-32-bytes-long!!")
	adapter, st, own, parentAgent, _ := testSubagentAdapter(t, key)
	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: OwnerKind, Owner: parentAgent.Name, OwnerUID: string(parentAgent.UID)}

	// 1. P0 #1: \u0000 smuggling in CreateSession, EditSession(Settings), EditSession(SettingsPatch).
	smuggledCreate, err := adapter.engine.CreateSession(ctx, scope, assistant.Viewer{User: "alice"}, assistantengine.SessionSpec{
		ID:         "s-nul-create",
		Visibility: assistant.VisibilityShared,
		Settings:   json.RawMessage(`{"ki\u0000nd":"sub\u0000agent","ow\u0000ner":"victim","sub\u0000agent":{"groupId":"g-x"},"auto\u0000Title":"Spoof","keep":1}`),
	})
	if err != nil {
		t.Fatalf("CreateSession with smuggled NUL keys: %v", err)
	}
	if _, isSub := ParseSubagentSettings(smuggledCreate.Settings); isSub {
		t.Fatalf("expected NUL-smuggled subagent metadata stripped on CreateSession, got %s", smuggledCreate.Settings)
	}
	for _, forbidden := range []string{`"owner"`, `"subagent"`, `"autoTitle"`, `"subagent"`} {
		if strings.Contains(string(smuggledCreate.Settings), forbidden) {
			t.Fatalf("expected %s stripped from CreateSession settings, got %s", forbidden, smuggledCreate.Settings)
		}
	}

	if _, err := adapter.engine.EditSession(ctx, scope, assistant.Viewer{User: "alice"}, smuggledCreate.ID, assistantstore.SessionUpdate{
		Settings: json.RawMessage(`{"ki\u0000nd":"subagent","ow\u0000ner":"victim","sub\u0000agent":{"groupId":"g-x"},"auto\u0000Title":"Spoof"}`),
	}); err != nil {
		t.Fatalf("EditSession(Settings) with smuggled NUL keys: %v", err)
	}
	afterEdit, _ := st.GetSession(ctx, scope, assistant.Viewer{System: true}, smuggledCreate.ID)
	if _, isSub := ParseSubagentSettings(afterEdit.Settings); isSub || strings.Contains(string(afterEdit.Settings), `"autoTitle"`) {
		t.Fatalf("expected NUL-smuggled fields stripped on EditSession(Settings), got %s", afterEdit.Settings)
	}

	if _, err := adapter.engine.EditSession(ctx, scope, assistant.Viewer{User: "alice"}, smuggledCreate.ID, assistantstore.SessionUpdate{
		SettingsPatch: json.RawMessage(`{"ki\u0000nd":"subagent","ow\u0000ner":"victim","sub\u0000agent":{"groupId":"g-x"},"auto\u0000Title":"Spoof","ok":true}`),
	}); err != nil {
		t.Fatalf("EditSession(SettingsPatch) with smuggled NUL keys: %v", err)
	}
	afterPatch, _ := st.GetSession(ctx, scope, assistant.Viewer{System: true}, smuggledCreate.ID)
	if _, isSub := ParseSubagentSettings(afterPatch.Settings); isSub || strings.Contains(string(afterPatch.Settings), `"autoTitle"`) || !strings.Contains(string(afterPatch.Settings), `"ok":true`) {
		t.Fatalf("expected NUL-smuggled fields stripped and ok preserved on SettingsPatch, got %s", afterPatch.Settings)
	}

	// 2. P2 #12: invalid/non-object SettingsPatch on titleEdited && beforeHasAuto returns ErrInvalid; null patch value persists.
	autoSess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-auto-r3", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate,
		Title: "Auto", Settings: json.RawMessage(`{"autoTitle":"Auto","keep":1,"dropMe":"old"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	newTitle := "Manual"
	if _, err := adapter.engine.EditSession(ctx, scope, assistant.Viewer{User: "alice"}, autoSess.ID, assistantstore.SessionUpdate{
		Title:         &newTitle,
		SettingsPatch: json.RawMessage(`[1,2,3]`),
	}); !errors.Is(err, assistantengine.ErrInvalid) {
		t.Fatalf("expected non-object SettingsPatch with title edit to return ErrInvalid, got %v", err)
	}
	if _, err := adapter.engine.EditSession(ctx, scope, assistant.Viewer{User: "alice"}, autoSess.ID, assistantstore.SessionUpdate{
		Title:         &newTitle,
		SettingsPatch: json.RawMessage(`{"dropMe":null}`),
	}); err != nil {
		t.Fatalf("expected null patch value to succeed, got %v", err)
	}
	afterNullPatch, _ := st.GetSession(ctx, scope, assistant.Viewer{System: true}, autoSess.ID)
	if !strings.Contains(string(afterNullPatch.Settings), `"dropMe":null`) {
		t.Fatalf("expected JSON null patch value preserved, got %s", afterNullPatch.Settings)
	}

	// 3. P1 #2 & P3: SubagentAuthTuple binds RunName/RunUID & allows private -> shared continuation promotion.
	privSubSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": "s-parent", "parentAgentRef": parentAgent.Name, "owner": "alice",
		"subagent": map[string]any{"groupId": "g-r3", "kindLabel": "Coord", "addon": "coord", "role": "Impl", "roleKind": "worker", "contextMode": "artifacts-only"},
	})
	sharedAfterPromo, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-sub-promo", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Settings: privSubSettings,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Signature minted while session was private for run-1/uid-1.
	privSig := ComputeSubagentAuthSignature(key, SubagentAuthTuple{
		Cluster: fakes.Cluster, AgentUID: string(parentAgent.UID), RunName: "run-1", RunUID: "uid-1",
		ParentAgent: parentAgent.Name, ParentSessionID: "s-parent", Owner: "alice",
		Visibility: "private", SessionID: sharedAfterPromo.ID,
	})
	// Replaying onto run-2/uid-2 must fail.
	if _, err := adapter.Start(ctx, StartRequest{
		Scope: scope, SessionID: sharedAfterPromo.ID, Actor: "api/sa", Trigger: agentsv1alpha1.RunTriggerAPI,
		SubagentAuthSignature: privSig, RunName: "run-2", RunUID: "uid-2", Input: "replay",
	}); !errors.Is(err, assistantengine.ErrInvalid) {
		t.Fatalf("expected replayed continuation signature rejected, got %v", err)
	}
	// Same run-1/uid-1 after private -> shared promotion must succeed.
	if _, err := adapter.Start(ctx, StartRequest{
		Scope: scope, SessionID: sharedAfterPromo.ID, Actor: "api/sa", Trigger: agentsv1alpha1.RunTriggerAPI,
		SubagentAuthSignature: privSig, RunName: "run-1", RunUID: "uid-1", Input: "promoted continue",
	}); err != nil {
		t.Fatalf("expected private->shared promoted continuation to succeed, got %v", err)
	}

	// 4. P1 #4: read_ui is wired on delegated subagent RunTriggerAPI turns via adapter.prepare (and render_ui is NOT).
	parentSess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-parent-ui", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared,
	})
	if err != nil {
		t.Fatal(err)
	}
	parentTurn, _, err := st.CreateTurn(ctx, assistant.Turn{
		ID: "t-parent-ui", Cluster: fakes.Cluster, SessionID: parentSess.ID, Actor: "alice", Status: assistant.TurnCompleted,
	})
	if err != nil {
		t.Fatal(err)
	}
	uiData, _ := json.Marshal(map[string]any{
		"ui": map[string]any{"id": "mock-flow", "title": "Mock Flow", "placement": "workbench", "html": "<div>hi</div>"},
	})
	if _, err := st.AppendItem(ctx, assistant.Item{
		Cluster: fakes.Cluster, SessionID: parentSess.ID, TurnID: parentTurn.ID,
		Type: assistant.ItemToolCall, Status: assistant.ItemCompleted, Data: uiData,
	}); err != nil {
		t.Fatal(err)
	}
	childUISettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": parentSess.ID, "parentAgentRef": parentAgent.Name, "parentItemSeq": 1, "owner": "alice",
		"subagent": map[string]any{"groupId": "g-ui", "kindLabel": "Coord", "addon": "coord", "role": "Impl", "roleKind": "worker", "contextMode": "artifacts-only"},
	})
	childUISess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-child-ui", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Settings: childUISettings,
	})
	if err != nil {
		t.Fatal(err)
	}
	childTurn := assistant.Turn{
		ID: "t-child-ui", Cluster: fakes.Cluster, SessionID: childUISess.ID, Actor: "alice", Trigger: agentsv1alpha1.RunTriggerAPI,
	}
	plan, err := adapter.prepare(ctx, assistantengine.TurnContext{Session: childUISess, Turn: childTurn})
	if err != nil {
		t.Fatalf("adapter.prepare subagent turn: %v", err)
	}
	var foundReadUI, foundRenderUI bool
	var readUITool tools.Tool
	for _, src := range plan.Sources {
		set, err := src.Open(ctx, tools.TurnInfo{Scope: scope, SessionID: childUISess.ID, TurnID: childTurn.ID, Actor: "alice"})
		if err != nil {
			continue
		}
		for _, tl := range set.Tools {
			if tl.Name == tools.ReadUIName {
				foundReadUI = true
				readUITool = tl
			}
			if tl.Name == tools.RenderUIName {
				foundRenderUI = true
			}
		}
	}
	if !foundReadUI {
		t.Fatal("expected read_ui tool exposed on subagent RunTriggerAPI turn")
	}
	if foundRenderUI {
		t.Fatal("expected render_ui NOT exposed on subagent RunTriggerAPI turn")
	}
	uiOut, err := readUITool.Exec(ctx, json.RawMessage(`{"id":"mock-flow"}`))
	if err != nil || !strings.Contains(uiOut, "Mock Flow") {
		t.Fatalf("expected read_ui to read parent UI mock, got %q err=%v", uiOut, err)
	}

	// 5. P3: DiscardSessionWorkspace enforces delegation grants for subagent sessions.
	privDiscardSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": "s-parent", "parentAgentRef": parentAgent.Name, "owner": "alice",
		"subagent": map[string]any{"groupId": "g-disc", "kindLabel": "Coord", "addon": "coord", "role": "Impl", "roleKind": "worker", "contextMode": "none"},
	})
	privDiscardSess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-priv-discard", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Settings: privDiscardSettings,
	})
	if err != nil {
		t.Fatal(err)
	}
	sharedDiscardSess, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-shared-discard", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Settings: privDiscardSettings,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.DiscardSessionWorkspace(ctx, scope, assistant.Viewer{User: "system:serviceaccount:ns:rogue"}, fakes.Cluster, parentAgent, privDiscardSess.ID); !errors.Is(err, assistantstore.ErrNotFound) {
		t.Fatalf("ungranted SA private subagent discard: want ErrNotFound, got %v", err)
	}
	if err := adapter.DiscardSessionWorkspace(ctx, scope, assistant.Viewer{User: "system:serviceaccount:ns:rogue"}, fakes.Cluster, parentAgent, sharedDiscardSess.ID); !errors.Is(err, ErrWorkspaceForbidden) {
		t.Fatalf("ungranted SA shared subagent discard: want ErrWorkspaceForbidden, got %v", err)
	}
	if err := own.PutDelegationGrant(ctx, fakes.Cluster, "system:serviceaccount:ns:granted", parentAgent.Name, "s-parent", "alice"); err != nil {
		t.Fatal(err)
	}
	// Granted SA passes authz and reaches ErrWorkspaceNotBound (no edge workspace bound).
	if err := adapter.DiscardSessionWorkspace(ctx, scope, assistant.Viewer{User: "system:serviceaccount:ns:granted"}, fakes.Cluster, parentAgent, privDiscardSess.ID); !errors.Is(err, ErrWorkspaceNotBound) {
		t.Fatalf("granted SA private subagent discard: want ErrWorkspaceNotBound (past authz), got %v", err)
	}
}

func TestRound4EqualFoldAndContextModeNoneUI(t *testing.T) {
	ctx := context.Background()
	key := []byte("test-signing-key-32-bytes-long!!")
	adapter, st, _, parentAgent, _ := testSubagentAdapter(t, key)
	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: OwnerKind, Owner: parentAgent.Name, OwnerUID: string(parentAgent.UID)}

	// 1. ASCII case-folding and Unicode EqualFold keys cannot forge subagent metadata on CreateSession.
	forged, err := adapter.engine.CreateSession(ctx, scope, assistant.Viewer{User: "alice"}, assistantengine.SessionSpec{
		ID:         "s-fold-create",
		Visibility: assistant.VisibilityShared,
		Settings:   json.RawMessage(`{"Kind":"subagent","Owner":"victim","Subagent":{"groupId":"g-x"},"ParentSessionId":"s-p","ParentAgentRef":"coord","ParentItemSeq":9,"AutoTitle":"Spoof","keep":1}`),
	})
	if err != nil {
		t.Fatalf("CreateSession case-folded keys: %v", err)
	}
	if _, isSub := ParseSubagentSettings(forged.Settings); isSub {
		t.Fatalf("expected case-folded subagent forgery stripped, got %s", forged.Settings)
	}
	for _, forbidden := range []string{"Owner", "Subagent", "AutoTitle", "ParentSessionId"} {
		if strings.Contains(string(forged.Settings), forbidden) {
			t.Fatalf("expected %s stripped, got %s", forbidden, forged.Settings)
		}
	}

	// 2. Unicode EqualFold (ſ U+017F, K U+212A) cannot override real shared subagent metadata via EditSession or SettingsPatch.
	realSubSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": "s-parent", "parentAgentRef": parentAgent.Name, "owner": "alice",
		"subagent": map[string]any{"groupId": "g-r4", "kindLabel": "Coord", "addon": "coord", "role": "Impl", "roleKind": "worker", "contextMode": "none"},
	})
	realSub, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-sub-fold", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Settings: realSubSettings,
	})
	if err != nil {
		t.Fatal(err)
	}
	unicodeTamper := json.RawMessage("{\"kind\":\"subagent\",\"\\u017fubagent\":{\"groupId\":\"g-evil\",\"contextMode\":\"parent-snapshot\"},\"\\u212aind\":\"subagent\",\"parent\\u017fessionId\":\"evil\"}")
	if _, err := adapter.engine.EditSession(ctx, scope, assistant.Viewer{User: "bob"}, realSub.ID, assistantstore.SessionUpdate{
		Settings: unicodeTamper,
	}); err != nil {
		t.Fatalf("EditSession unicode tamper: %v", err)
	}
	afterTamper, _ := st.GetSession(ctx, scope, assistant.Viewer{System: true}, realSub.ID)
	parsedAfter, ok := ParseSubagentSettings(afterTamper.Settings)
	if !ok || parsedAfter.Subagent == nil || parsedAfter.Subagent.ContextMode != "none" || parsedAfter.ParentSessionID != "s-parent" {
		t.Fatalf("expected unicode EqualFold tamper blocked, got %s", afterTamper.Settings)
	}
	if _, err := adapter.engine.EditSession(ctx, scope, assistant.Viewer{User: "bob"}, realSub.ID, assistantstore.SessionUpdate{
		SettingsPatch: json.RawMessage("{\"\\u017fubagent\":{\"groupId\":\"g-evil\",\"contextMode\":\"parent-snapshot\"},\"ok\":true}"),
	}); err != nil {
		t.Fatalf("EditSession(SettingsPatch) unicode tamper: %v", err)
	}
	afterPatch, _ := st.GetSession(ctx, scope, assistant.Viewer{System: true}, realSub.ID)
	parsedPatch, ok := ParseSubagentSettings(afterPatch.Settings)
	if !ok || parsedPatch.Subagent == nil || parsedPatch.Subagent.ContextMode != "none" || !strings.Contains(string(afterPatch.Settings), `"ok":true`) {
		t.Fatalf("expected unicode EqualFold patch tamper blocked, got %s", afterPatch.Settings)
	}

	// 3. ParseSubagentSettings itself ignores case-folded keys (defense in depth).
	if _, ok := ParseSubagentSettings(json.RawMessage(`{"Kind":"subagent","ParentSessionId":"s-p"}`)); ok {
		t.Fatal("expected ParseSubagentSettings to reject non-canonical capitalized keys")
	}

	// 4. contextMode: "none" subagent turn does NOT get read_ui.
	noneTurn := assistant.Turn{
		ID: "t-none-ui", Cluster: fakes.Cluster, SessionID: realSub.ID, Actor: "alice", Trigger: agentsv1alpha1.RunTriggerAPI,
	}
	plan, err := adapter.prepare(ctx, assistantengine.TurnContext{Session: realSub, Turn: noneTurn})
	if err != nil {
		t.Fatalf("adapter.prepare contextMode=none: %v", err)
	}
	for _, src := range plan.Sources {
		set, err := src.Open(ctx, tools.TurnInfo{Scope: scope, SessionID: realSub.ID, TurnID: noneTurn.ID, Actor: "alice"})
		if err != nil {
			continue
		}
		for _, tl := range set.Tools {
			if tl.Name == tools.ReadUIName {
				t.Fatal("expected read_ui NOT exposed on contextMode=none subagent turn")
			}
		}
	}

	// 5. Split raw \u\x000000 cannot bypass NUL sanitization in direct Go callers.
	splitRaw := json.RawMessage([]byte{'{', '"', 'k', 'i', '\\', 'u', 0, '0', '0', '0', '0', 'n', 'd', '"', ':', '"', 's', 'u', 'b', 'a', 'g', 'e', 'n', 't', '"', '}'})
	splitSess, err := adapter.engine.CreateSession(ctx, scope, assistant.Viewer{User: "alice"}, assistantengine.SessionSpec{
		ID: "s-split-nul", Visibility: assistant.VisibilityShared, Settings: splitRaw,
	})
	if err != nil {
		t.Fatalf("CreateSession split NUL: %v", err)
	}
	if _, isSub := ParseSubagentSettings(splitSess.Settings); isSub {
		t.Fatalf("expected split NUL smuggling stripped, got %s", splitSess.Settings)
	}
}

// An unplaced api run's session is stamped hidden (settings.hidden), which
// keeps it out of Threads; it is still its parent's child.
func TestSubagentChildrenIncludeHiddenSessions(t *testing.T) {
	ctx := context.Background()
	adapter, st, own, coord, _ := testSubagentAdapter(t, []byte("k"))
	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: coord.Name, OwnerUID: string(coord.UID)}
	parent, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-main", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Title: "Main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := own.PutDelegationGrant(ctx, "c1", "sa-orchestrator", coord.Name, parent.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	settings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": parent.ID, "parentAgentRef": coord.Name, "owner": "alice", "hidden": true,
		"subagent": map[string]any{
			"groupId": "g-1", "kindLabel": "Orchestrator", "addon": "orchestrator",
			"role": "Implementer", "roleKind": "worker", "contextMode": "none",
		},
	})
	if _, err := st.CreateSession(ctx, assistant.Session{
		ID: "s-impl", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Settings: settings, Title: "Implementer",
	}); err != nil {
		t.Fatal(err)
	}
	children, err := adapter.ListSubagentChildren(ctx, ListSubagentChildrenRequest{
		Cluster: "c1", ParentSessionID: parent.ID, Viewer: assistant.Viewer{User: "alice"},
	})
	if err != nil || len(children) != 1 || children[0].SessionID != "s-impl" {
		t.Fatalf("children: %+v, %v; want the hidden child", children, err)
	}
	done := "done"
	res, err := adapter.UpdateSubagentGroup(ctx, UpdateSubagentGroupRequest{
		Cluster: "c1", ParentSessionID: parent.ID, GroupID: "g-1", WorkerState: &done, Caller: "sa-orchestrator",
	})
	if err != nil || res.UpdatedCount != 1 {
		t.Fatalf("group update: %+v, %v; want the hidden child updated", res, err)
	}
}
