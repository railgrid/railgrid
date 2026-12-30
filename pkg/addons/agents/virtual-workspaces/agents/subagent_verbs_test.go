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

package agents

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

type fakeSubagents struct {
	inspectFn  func(context.Context, engine.InspectTurnRequest) (engine.ResolvedTurn, error)
	resolveFn  func(context.Context, engine.ResolveTurnRequest) (engine.ResolvedParent, error)
	wakeFn     func(context.Context, engine.WakeSessionRequest) (engine.WakeSessionResult, error)
	steerFn    func(context.Context, engine.SteerSubagentRequest) (bool, assistant.Item, error)
	updateFn   func(context.Context, engine.UpdateSubagentGroupRequest) (engine.UpdateSubagentGroupResult, error)
	childrenFn func(context.Context, engine.ListSubagentChildrenRequest) ([]engine.SubagentChildEntry, error)
}

func (f *fakeSubagents) InspectTurn(ctx context.Context, req engine.InspectTurnRequest) (engine.ResolvedTurn, error) {
	return f.inspectFn(ctx, req)
}
func (f *fakeSubagents) ResolveTurn(ctx context.Context, req engine.ResolveTurnRequest) (engine.ResolvedParent, error) {
	return f.resolveFn(ctx, req)
}
func (f *fakeSubagents) WakeSession(ctx context.Context, req engine.WakeSessionRequest) (engine.WakeSessionResult, error) {
	return f.wakeFn(ctx, req)
}
func (f *fakeSubagents) SteerSubagent(ctx context.Context, req engine.SteerSubagentRequest) (bool, assistant.Item, error) {
	return f.steerFn(ctx, req)
}
func (f *fakeSubagents) UpdateSubagentGroup(ctx context.Context, req engine.UpdateSubagentGroupRequest) (engine.UpdateSubagentGroupResult, error) {
	return f.updateFn(ctx, req)
}
func (f *fakeSubagents) ListSubagentChildren(ctx context.Context, req engine.ListSubagentChildrenRequest) ([]engine.SubagentChildEntry, error) {
	return f.childrenFn(ctx, req)
}

type fakeSigningEngine struct{ key []byte }

func (e fakeSigningEngine) Start(context.Context, engine.StartRequest) (assistant.Turn, error) {
	return assistant.Turn{}, nil
}
func (e fakeSigningEngine) Interrupt(context.Context, assistant.Scope, string, string) (assistant.Turn, error) {
	return assistant.Turn{}, nil
}
func (e fakeSigningEngine) Verbs() http.Handler { return nil }
func (e fakeSigningEngine) SigningKey() []byte  { return e.key }

func newSubagentFixture(sub Subagents) (fixture, *memory.Store) {
	c := fakes.Client(agent())
	own := memory.New()
	turns := assistantmemory.New()
	srv := New(Options{
		Clusters:  fakes.Manager{C: c},
		Store:     own,
		Turns:     turns,
		Engine:    fakeSigningEngine{key: []byte("test-signing-key-32-bytes-long!!")},
		Subagents: sub,
	})
	return fixture{server: srv, client: c, turns: turns}, own
}

func TestSubagentVerbsStatusCodes(t *testing.T) {
	f, own := newSubagentFixture(&fakeSubagents{
		resolveFn: func(_ context.Context, req engine.ResolveTurnRequest) (engine.ResolvedParent, error) {
			if req.TurnToken == "bad" {
				return engine.ResolvedParent{}, engine.ErrSubagentForbidden
			}
			return engine.ResolvedParent{AgentRef: req.Agent.Name, SessionID: "s-parent", Actor: "alice", Visibility: "private"}, nil
		},
		wakeFn: func(_ context.Context, req engine.WakeSessionRequest) (engine.WakeSessionResult, error) {
			switch req.SessionID {
			case "s-busy":
				return engine.WakeSessionResult{}, assistantstore.ErrTurnActive
			case "s-denied":
				return engine.WakeSessionResult{}, engine.ErrSubagentForbidden
			default:
				return engine.WakeSessionResult{SessionID: req.SessionID, TurnID: "t-wake", Status: "queued"}, nil
			}
		},
		steerFn: func(_ context.Context, req engine.SteerSubagentRequest) (bool, assistant.Item, error) {
			if req.SessionID == "s-sub" {
				return true, assistant.Item{ID: "i-steer", Content: req.Content}, nil
			}
			if req.SessionID == "s-no-active" {
				return true, assistant.Item{}, assistantengine.ErrNoActiveTurn
			}
			return false, assistant.Item{}, nil
		},
		updateFn: func(_ context.Context, req engine.UpdateSubagentGroupRequest) (engine.UpdateSubagentGroupResult, error) {
			return engine.UpdateSubagentGroupResult{UpdatedCount: 2}, nil
		},
		childrenFn: func(_ context.Context, req engine.ListSubagentChildrenRequest) ([]engine.SubagentChildEntry, error) {
			return []engine.SubagentChildEntry{{AgentRef: "helper", SessionID: "s-sub"}}, nil
		},
	})

	// resolve-turn: 200 and 403
	if w := f.callAs(t, "sa-orchestrator", http.MethodPost, "agents", "helper", "resolve-turn", "", `{"turnId":"t1","turnToken":"good","targetGroup":"orchestrator.example.com"}`); w.Code != http.StatusOK {
		t.Fatalf("resolve-turn ok: %d %s", w.Code, w.Body)
	}
	if w := f.callAs(t, "sa-orchestrator", http.MethodPost, "agents", "helper", "resolve-turn", "", `{"turnId":"t1","turnToken":"bad","targetGroup":"orchestrator.example.com"}`); w.Code != http.StatusForbidden {
		t.Fatalf("resolve-turn forbidden: %d %s", w.Code, w.Body)
	}

	// wake: 202, 409 on active turn, 403 on forbidden
	if w := f.callAs(t, "sa-orchestrator", http.MethodPost, "agents", "helper", "wake", "", `{"sessionId":"s-ok","summary":"done","content":"ok"}`); w.Code != http.StatusAccepted {
		t.Fatalf("wake ok: %d %s", w.Code, w.Body)
	}
	if w := f.callAs(t, "sa-orchestrator", http.MethodPost, "agents", "helper", "wake", "", `{"sessionId":"s-busy","summary":"done","content":"ok"}`); w.Code != http.StatusConflict {
		t.Fatalf("wake conflict: %d %s", w.Code, w.Body)
	}
	if w := f.callAs(t, "sa-other", http.MethodPost, "agents", "helper", "wake", "", `{"sessionId":"s-denied","summary":"done","content":"ok"}`); w.Code != http.StatusForbidden {
		t.Fatalf("wake forbidden: %d %s", w.Code, w.Body)
	}

	// update-subagent-group: 200 and cross-agent rejection 400
	if w := f.callAs(t, "sa-orchestrator", http.MethodPost, "agents", "helper", "update-subagent-group", "", `{"parentSessionId":"s-p","groupId":"g-1","groupStatus":{"label":"PR Open"}}`); w.Code != http.StatusOK {
		t.Fatalf("update-subagent-group: %d %s", w.Code, w.Body)
	}
	if w := f.callAs(t, "sa-orchestrator", http.MethodPost, "agents", "helper", "update-subagent-group", "", `{"parentSessionId":"s-p","parentAgentRef":"other-agent","groupId":"g-1","groupStatus":{"label":"PR Open"}}`); w.Code != http.StatusBadRequest {
		t.Fatalf("update-subagent-group cross-agent: want 400, got %d %s", w.Code, w.Body)
	}

	// children: 200, missing parentSessionId -> 400, cross-agent parentAgentRef -> 400
	r := httptest.NewRequest(http.MethodGet, "/?parentSessionId=s-p", nil)
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
		Resource: "agents", Name: "helper", Verb: "children",
	})
	ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "alice"})
	w := httptest.NewRecorder()
	f.server.ServeHTTP(w, r.WithContext(ctx))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "s-sub") {
		t.Fatalf("children: %d %s", w.Code, w.Body)
	}
	rMissing := httptest.NewRequest(http.MethodGet, "/", nil)
	wMissing := httptest.NewRecorder()
	f.server.ServeHTTP(wMissing, rMissing.WithContext(ctx))
	if wMissing.Code != http.StatusBadRequest {
		t.Fatalf("children missing parentSessionId: want 400, got %d %s", wMissing.Code, wMissing.Body)
	}
	rCross := httptest.NewRequest(http.MethodGet, "/?parentSessionId=s-p&parentAgentRef=other-agent", nil)
	wCross := httptest.NewRecorder()
	f.server.ServeHTTP(wCross, rCross.WithContext(ctx))
	if wCross.Code != http.StatusBadRequest {
		t.Fatalf("children cross-agent parentAgentRef: want 400, got %d %s", wCross.Code, wCross.Body)
	}

	// steer intercept: 200 v2 envelope for granted subagent, 409 for ErrNoActiveTurn
	if w := f.callAs(t, "sa-orchestrator", http.MethodPost, "agents", "helper", "steer", "", `{"sessionId":"s-sub","content":"fix CI"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"result"`) {
		t.Fatalf("steer intercept: %d %s", w.Code, w.Body)
	}
	if w := f.callAs(t, "sa-orchestrator", http.MethodPost, "agents", "helper", "steer", "", `{"sessionId":"s-no-active","content":"fix CI"}`); w.Code != http.StatusConflict {
		t.Fatalf("steer ErrNoActiveTurn: want 409, got %d %s", w.Code, w.Body)
	}
	// steer body between 192 KiB and 256 KiB must NOT be truncated before falling through to chat handler (503 since chat is nil).
	largeContent := strings.Repeat("a", 210<<10)
	if w := f.callAs(t, "alice", http.MethodPost, "agents", "helper", "steer", "", `{"sessionId":"s-other","content":"`+largeContent+`"}`); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("steer 210KiB fallthrough: want 503 (chat nil), got %d %s", w.Code, w.Body)
	}

	// run creation/continuation checks for private sessions
	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "agent-uid"}
	_, _ = f.turns.CreateSession(context.Background(), assistant.Session{
		ID: "s-priv-human", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate,
	})
	subSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": "s-parent", "parentAgentRef": "helper", "owner": "alice",
		"subagent": map[string]any{
			"groupId": "g-1", "kindLabel": "Orchestrator", "addon": "orchestrator", "role": "Implementer", "roleKind": "worker", "contextMode": "parent-snapshot",
		},
	})
	_, _ = f.turns.CreateSession(context.Background(), assistant.Session{
		ID: "s-priv-sub", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Settings: subSettings,
	})

	// Non-subagent private continuation -> 400
	if w := f.callAs(t, "sa-orchestrator", http.MethodPost, "agents", "helper", "run", "", `{"task":"hi","sessionId":"s-priv-human"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("non-subagent private continuation: want 400, got %d %s", w.Code, w.Body)
	}

	// Shared subagent continuation by ungranted SA -> 403
	_, _ = f.turns.CreateSession(context.Background(), assistant.Session{
		ID: "s-shared-sub", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Settings: subSettings,
	})
	if w := f.callAs(t, "system:serviceaccount:default:rogue", http.MethodPost, "agents", "helper", "run", "", `{"task":"hijack","sessionId":"s-shared-sub"}`); w.Code != http.StatusForbidden {
		t.Fatalf("shared subagent continuation without grant: want 403, got %d %s", w.Code, w.Body)
	}

	// Private subagent creation without grant -> 403
	createBody := `{"task":"do it","session":{"kind":"subagent","parentSessionId":"s-parent","parentAgentRef":"helper","owner":"alice","visibility":"private","subagent":{"groupId":"g-1","kindLabel":"Orchestrator","addon":"orchestrator","role":"Implementer","roleKind":"worker","contextMode":"parent-snapshot"}}}`
	if w := f.callAs(t, "sa-other", http.MethodPost, "agents", "helper", "run", "", createBody); w.Code != http.StatusForbidden {
		t.Fatalf("private subagent create without grant: want 403, got %d %s", w.Code, w.Body)
	}
	// Shared subagent creation without grant -> 403 (prevents owner/parentSessionId spoofing)
	sharedCreateBody := `{"task":"do it","session":{"kind":"subagent","parentSessionId":"s-parent","parentAgentRef":"helper","owner":"alice","visibility":"shared","subagent":{"groupId":"g-1","kindLabel":"Orchestrator","addon":"orchestrator","role":"Implementer","roleKind":"worker","contextMode":"parent-snapshot"}}}`
	if w := f.callAs(t, "sa-other", http.MethodPost, "agents", "helper", "run", "", sharedCreateBody); w.Code != http.StatusForbidden {
		t.Fatalf("shared subagent create without grant: want 403, got %d %s", w.Code, w.Body)
	}
	// Invalid top-level reasoningEffort -> 400 synchronously
	badEffortBody := `{"task":"hi","reasoningEffort":"INVALID!"}`
	if w := f.callAs(t, "sa-orchestrator", http.MethodPost, "agents", "helper", "run", "", badEffortBody); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid reasoningEffort: want 400, got %d %s", w.Code, w.Body)
	}

	// Mint grant and retry creation + continuation
	if err := own.PutDelegationGrant(context.Background(), fakes.Cluster, "sa-orchestrator", "helper", "s-parent", "alice"); err != nil {
		t.Fatal(err)
	}
	if w := f.callAs(t, "sa-orchestrator", http.MethodPost, "agents", "helper", "run", "", createBody); w.Code != http.StatusAccepted {
		t.Fatalf("private subagent create with grant: want 202, got %d %s", w.Code, w.Body)
	}
	contRes := f.callAs(t, "sa-orchestrator", http.MethodPost, "agents", "helper", "run", "", `{"task":"follow up","sessionId":"s-priv-sub"}`)
	if contRes.Code != http.StatusAccepted {
		t.Fatalf("private subagent continuation with grant: want 202, got %d %s", contRes.Code, contRes.Body)
	}
	var rr runResponse
	_ = json.Unmarshal(contRes.Body.Bytes(), &rr)
	var createdRun agentsv1alpha1.Run
	if err := f.client.Get(context.Background(), client.ObjectKey{Name: rr.RunID}, &createdRun); err != nil {
		t.Fatal(err)
	}
	if createdRun.Labels[agentsv1alpha1.RunSubagentGroupLabel] != "g-1" {
		t.Fatalf("expected continuation run labeled %s=g-1, got %v", agentsv1alpha1.RunSubagentGroupLabel, createdRun.Labels)
	}

	// Inbox honors delegation grants for private subagent sessions and hides them from ungranted callers.
	if _, err := f.turns.CreateRequest(context.Background(), assistant.Request{
		ID: "req-priv-1", Scope: scope, SessionID: "s-priv-sub", TurnID: "t-sub-1",
		Kind: assistant.RequestInput, Prompt: "Which branch?", State: assistant.RequestPending,
	}); err != nil {
		t.Fatal(err)
	}
	if w := f.callAs(t, "sa-orchestrator", http.MethodGet, "agents", "helper", "inbox", "", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "req-priv-1") {
		t.Fatalf("expected granted SA inbox to include private subagent question, got %d %s", w.Code, w.Body)
	}
	if w := f.callAs(t, "sa-other", http.MethodGet, "agents", "helper", "inbox", "", ""); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "req-priv-1") {
		t.Fatalf("expected ungranted SA inbox to hide private subagent question, got %d %s", w.Code, w.Body)
	}
}

func TestServiceAccountBlockedOnSharedSubagentChatVerbs(t *testing.T) {
	f, own := newSubagentFixture(&fakeSubagents{
		steerFn: func(context.Context, engine.SteerSubagentRequest) (bool, assistant.Item, error) {
			return false, assistant.Item{}, nil
		},
	})
	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "helper", OwnerUID: "agent-uid"}
	subSettings, _ := json.Marshal(map[string]any{
		"kind": "subagent", "parentSessionId": "s-parent", "parentAgentRef": "helper", "owner": "alice",
		"subagent": map[string]any{
			"groupId": "g-1", "kindLabel": "Orchestrator", "addon": "orchestrator", "role": "Implementer", "roleKind": "worker", "contextMode": "parent-snapshot",
		},
	})
	if _, err := f.turns.CreateSession(context.Background(), assistant.Session{
		ID: "s-shared-guard", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Settings: subSettings,
	}); err != nil {
		t.Fatal(err)
	}
	if err := own.PutDelegationGrant(context.Background(), fakes.Cluster, "system:serviceaccount:ns:granted", "helper", "s-parent", "alice"); err != nil {
		t.Fatal(err)
	}
	verbs := []struct {
		verb string
		body string
	}{
		{"turn", `{"input":{"sessionID":"s-shared-guard","content":"hi"}}`},
		{"interrupt", `{"input":{"sessionID":"s-shared-guard"}}`},
		{"respond", `{"input":{"sessionID":"s-shared-guard","requestID":"r1","approved":true}}`},
		{"edit-session", `{"input":{"sessionID":"s-shared-guard","title":"x"}}`},
		{"discard-session", `{"input":{"sessionID":"s-shared-guard"}}`},
	}
	for _, tc := range verbs {
		if w := f.callAs(t, "system:serviceaccount:ns:rogue", http.MethodPost, "agents", "helper", tc.verb, "", tc.body); w.Code != http.StatusForbidden {
			t.Fatalf("ungranted SA %s on shared subagent: want 403, got %d %s", tc.verb, w.Code, w.Body)
		}
		// Granted SA passes guard and hits nil s.chat -> 503.
		if w := f.callAs(t, "system:serviceaccount:ns:granted", http.MethodPost, "agents", "helper", tc.verb, "", tc.body); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("granted SA %s on shared subagent: want 503 (past guard), got %d %s", tc.verb, w.Code, w.Body)
		}
		// Non-SA user is unaffected by the SA guard.
		if w := f.callAs(t, "bob", http.MethodPost, "agents", "helper", tc.verb, "", tc.body); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("human user %s on shared subagent: want 503 (past guard), got %d %s", tc.verb, w.Code, w.Body)
		}
	}
	// Query-param smuggling must NOT bypass body parsing.
	qReq := httptest.NewRequest(http.MethodPost, "/?sessionID=nonexistent", strings.NewReader(`{"input":{"sessionID":"s-shared-guard","content":"hi"}}`))
	qCtx := virtualworkspace.WithRequest(qReq.Context(), virtualworkspace.Request{
		Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
		Resource: "agents", Name: "helper", Verb: "turn",
	})
	qCtx = genericapirequest.WithUser(qCtx, &user.DefaultInfo{Name: "system:serviceaccount:ns:rogue"})
	qw := httptest.NewRecorder()
	f.server.ServeHTTP(qw, qReq.WithContext(qCtx))
	if qw.Code != http.StatusForbidden {
		t.Fatalf("query-param bypass on turn: want 403, got %d %s", qw.Code, qw.Body)
	}
	// Duplicate "input" key must resolve to the last object (matching assistant/verbs/wire.go).
	dupBody := `{"input":"x","input":{"sessionID":"s-shared-guard","content":"hi"}}`
	if w := f.callAs(t, "system:serviceaccount:ns:rogue", http.MethodPost, "agents", "helper", "turn", "", dupBody); w.Code != http.StatusForbidden {
		t.Fatalf("duplicate input bypass on turn: want 403, got %d %s", w.Code, w.Body)
	}
	if w := f.callAs(t, "system:serviceaccount:ns:rogue", http.MethodPost, "agents", "helper", "steer", "", dupBody); w.Code != http.StatusForbidden {
		t.Fatalf("duplicate input bypass on steer: want 403, got %d %s", w.Code, w.Body)
	}
	// Malformed JSON from an SA fails closed with 400.
	if w := f.callAs(t, "system:serviceaccount:ns:rogue", http.MethodPost, "agents", "helper", "turn", "", `{bad`); w.Code != http.StatusBadRequest {
		t.Fatalf("malformed SA body: want 400, got %d %s", w.Code, w.Body)
	}
}

func TestWorkspaceResolveTurn(t *testing.T) {
	f, _ := newSubagentFixture(&fakeSubagents{
		inspectFn: func(_ context.Context, req engine.InspectTurnRequest) (engine.ResolvedTurn, error) {
			if req.TurnToken == "bad" {
				return engine.ResolvedTurn{}, engine.ErrSubagentForbidden
			}
			return engine.ResolvedTurn{
				AgentRef:         "helper",
				AgentUID:         "agent-uid",
				SessionID:        "s-1",
				TurnID:           req.TurnID,
				Actor:            "alice",
				CreatedBy:        "alice",
				ThreadVisibility: "private",
				Trigger:          "chat",
				IsInteractive:    true,
			}, nil
		},
	})

	// 200 OK with exact wire JSON shape.
	w := f.callAs(t, "system:serviceaccount:worksuite:sa", http.MethodPost, ResourceResolveTurn, "", "", "", `{"turnId":"t-1","turnToken":"good","targetGroup":"worksuite.railgrid.ai"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("resolve-turn ok: want 200, got %d %s", w.Code, w.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	want := map[string]any{
		"agentRef":         "helper",
		"agentUid":         "agent-uid",
		"sessionId":        "s-1",
		"turnId":           "t-1",
		"actor":            "alice",
		"createdBy":        "alice",
		"threadVisibility": "private",
		"trigger":          "chat",
		"isInteractive":    true,
	}
	if len(got) != len(want) {
		t.Fatalf("resolve-turn JSON keys = %v, want %v", got, want)
	}
	for k, wv := range want {
		if got[k] != wv {
			t.Fatalf("resolve-turn[%q] = %#v, want %#v", k, got[k], wv)
		}
	}

	// 403 Forbidden.
	if w := f.callAs(t, "system:serviceaccount:worksuite:sa", http.MethodPost, ResourceResolveTurn, "", "", "", `{"turnId":"t-1","turnToken":"bad","targetGroup":"worksuite.railgrid.ai"}`); w.Code != http.StatusForbidden {
		t.Fatalf("resolve-turn forbidden: want 403, got %d %s", w.Code, w.Body)
	}

	// 405 Method Not Allowed on non-POST.
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		w := f.callAs(t, "system:serviceaccount:worksuite:sa", method, ResourceResolveTurn, "", "", "", "")
		if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodPost {
			t.Fatalf("resolve-turn %s: want 405 Allow: POST, got %d Allow=%q %s", method, w.Code, w.Header().Get("Allow"), w.Body)
		}
	}

	// 400 Bad Request on empty body, missing required fields, malformed JSON, unknown fields.
	for _, body := range []string{
		"",
		`{}`,
		`{"turnId":"t-1","turnToken":"tok"}`,
		`{"turnId":"t-1","targetGroup":"g"}`,
		`{"turnToken":"tok","targetGroup":"g"}`,
		`{"turnId":" ","turnToken":"tok","targetGroup":"g"}`,
		`{bad json`,
		`{"turnId":"t-1","turnToken":"tok","targetGroup":"g","extra":1}`,
	} {
		if w := f.callAs(t, "system:serviceaccount:worksuite:sa", http.MethodPost, ResourceResolveTurn, "", "", "", body); w.Code != http.StatusBadRequest {
			t.Fatalf("resolve-turn body %q: want 400, got %d %s", body, w.Code, w.Body)
		}
	}

	// 501 Not Implemented when Subagents is nil.
	fNil, _ := newSubagentFixture(nil)
	if w := fNil.callAs(t, "system:serviceaccount:worksuite:sa", http.MethodPost, ResourceResolveTurn, "", "", "", `{"turnId":"t-1","turnToken":"tok","targetGroup":"g"}`); w.Code != http.StatusNotImplemented {
		t.Fatalf("resolve-turn nil Subagents: want 501, got %d %s", w.Code, w.Body)
	}
}
