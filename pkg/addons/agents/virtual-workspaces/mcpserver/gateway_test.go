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

package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// workspace is a turn's workspace tools: one read and one write of an
// add-on, under an Agent's posture.
type workspace struct {
	autonomy string
	hold     []string
	opens    atomic.Int32
	closes   atomic.Int32
	mu       sync.Mutex
	ran      []string
}

func (w *workspace) HarnessWorkspaceTools(_ context.Context, scope assistant.Scope, turn assistant.Turn) (tools.Set, tools.Approver, error) {
	w.opens.Add(1)
	run := func(name string) func(context.Context, json.RawMessage) (string, error) {
		return func(ctx context.Context, args json.RawMessage) (string, error) {
			if call, ok := tools.CallFrom(ctx); !ok || call.Name != name || call.ID == "" {
				return "", errors.New("the call was not named to the tool")
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			w.ran = append(w.ran, name+" "+string(args))
			return name + " ran for " + scope.Owner + " in " + turn.ID, nil
		}
	}
	return tools.Set{
		Tools: []tools.Tool{
			{Name: "shop__list_orders", Description: "List orders.", Effect: assistant.ToolRead, Approval: tools.ApprovalOnRequest, Exec: run("shop__list_orders")},
			{Name: "shop__create_order", Description: "Create an order.", Effect: assistant.ToolWrite, Approval: tools.ApprovalOnRequest,
				Schema: json.RawMessage(`{"type":"object","properties":{"item":{"type":"string"}}}`), Exec: run("shop__create_order")},
		},
		Instructions: []string{"Orders are the shop add-on's."},
		Close:        func() error { w.closes.Add(1); return nil },
	}, engine.Approver(w.autonomy, w.hold), nil
}

func (w *workspace) calls() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.ran...)
}

var testGatewaySigningKey = []byte("test-gateway-signing-key-0123456")

// gatewayServer serves the mcp resource to caller, as the add-on's server
// would after kcp let it through.
func gatewayServer(t *testing.T, c client.Client, turns assistantstore.Store, ws WorkspaceTools, caller string) string {
	t.Helper()
	h := NewHandlerWithSelfConfig(nil, SelfConfigOptions{Clusters: fakes.Manager{C: c}, Review: allow{}, Turns: turns, Workspace: ws, SigningKey: testGatewaySigningKey}, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version, Resource: ResourceName})
		ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: caller})
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

const coderIdentity = "system:serviceaccount:default:agent-coder-x"

// harnessFixture is a harness agent "coder" with its identity, and one
// running turn of it that alice started.
func harnessFixture(t *testing.T) (client.Client, assistantstore.Store, assistant.Scope, assistant.Turn) {
	t.Helper()
	ctx := context.Background()
	agent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "coder", UID: "coder-uid"},
		Spec: agentsv1alpha1.AgentSpec{Runtime: agentsv1alpha1.AgentRuntime{
			Type: agentsv1alpha1.RuntimeHarness, Harness: &agentsv1alpha1.AgentHarnessRuntime{}}},
	}
	account := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "agent-coder-x", OwnerReferences: []metav1.OwnerReference{{
		APIVersion: agentsv1alpha1.SchemeGroupVersion.String(), Kind: "Agent", Name: "coder", UID: "coder-uid"}}}}
	c := fakes.Client(agent, account)
	turns := assistantmemory.New()
	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: engine.OwnerKind, Owner: "coder", OwnerUID: "coder-uid"}
	session, err := turns.CreateSession(ctx, assistant.Session{Scope: scope, ID: "s1", CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := turns.CreateTurn(ctx, assistant.Turn{Cluster: fakes.Cluster, SessionID: session.ID, Status: assistant.TurnRunning, Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	return c, turns, scope, turn
}

func workspaceURL(base, turnID string) string {
	proof := engine.ComputeGatewayTurnProof(testGatewaySigningKey, fakes.Cluster, "coder-uid", turnID)
	return engine.HarnessWorkspaceMCPURLWithProof(base, fakes.Cluster, turnID, proof)
}

func rawWorkspaceURL(base, turnID, proof string) string {
	u := base + "?" + engine.HarnessToolsParam + "=" + engine.HarnessToolsWorkspace + "&" + engine.HarnessTurnParam + "=" + turnID
	if proof != "" {
		u += "&" + engine.HarnessTurnProofParam + "=" + proof
	}
	return u
}

// refused reports that endpoint turns an MCP client away.
func refused(t *testing.T, endpoint string) (int, string) {
	t.Helper()
	resp, err := http.Post(endpoint, "application/json", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var b strings.Builder
	buf := make([]byte, 2048)
	n, _ := resp.Body.Read(buf)
	b.Write(buf[:n])
	return resp.StatusCode, b.String()
}

// A harness asking for its workspace's tools is served those of its running
// turn and nothing else of the resource, and calls them as the Agent under
// the Agent's posture: every harness has them, whether or not it can ask a
// person before an MCP tool call.
func TestAHarnessReachesItsWorkspaceOverMCP(t *testing.T) {
	ctx := context.Background()
	c, turns, _, turn := harnessFixture(t)
	ws := &workspace{autonomy: agentsv1alpha1.AutonomyAuto}
	cs := connect(t, workspaceURL(gatewayServer(t, c, turns, ws, coderIdentity), turn.ID))

	if got := cs.InitializeResult().Instructions; !strings.Contains(got, "Orders are the shop add-on's.") {
		t.Errorf("instructions = %q", got)
	}
	list, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !hasTool(list, "shop__list_orders") || !hasTool(list, "shop__create_order") || len(list.Tools) != 2 {
		t.Fatalf("tools = %v, want the workspace's two and none of the resource's own", names(list))
	}
	for _, tool := range list.Tools {
		readOnly := tool.Annotations != nil && tool.Annotations.ReadOnlyHint
		if readOnly != (tool.Name == "shop__list_orders") {
			t.Errorf("%s read-only = %v", tool.Name, readOnly)
		}
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "shop__list_orders"})
	if err != nil || res.IsError || resultText(res) != "shop__list_orders ran for coder in "+turn.ID {
		t.Fatalf("a read: %v %s", err, resultText(res))
	}
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "shop__create_order", Arguments: map[string]any{"item": "tea"}})
	if err != nil || res.IsError {
		t.Fatalf("a write under autonomy auto: %v %s", err, resultText(res))
	}
	if got := ws.calls(); len(got) != 2 || got[1] != `shop__create_order {"item":"tea"}` {
		t.Errorf("ran %v", got)
	}
	// A handshake, a listing and two calls are one opening of the turn's tools.
	if n := ws.opens.Load(); n != 1 {
		t.Errorf("the turn's tools were opened %d times", n)
	}
}

// A call the Agent's posture holds for a person is refused, saying so, and
// runs once a person approved exactly that call in the turn.
func TestTheGatewayHoldsACallForAPerson(t *testing.T) {
	ctx := context.Background()
	c, turns, scope, turn := harnessFixture(t)
	ws := &workspace{autonomy: agentsv1alpha1.AutonomyAsk, hold: []string{"shop:create_order"}}
	cs := connect(t, workspaceURL(gatewayServer(t, c, turns, ws, coderIdentity), turn.ID))

	if res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "shop__list_orders"}); err != nil || res.IsError {
		t.Fatalf("a call nothing holds: %v %s", err, resultText(res))
	}
	args := map[string]any{"item": "tea"}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "shop__create_order", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(resultText(res), "was not run") || !strings.Contains(resultText(res), "nobody approved this call") {
		t.Fatalf("a held call: %+v %s", res, resultText(res))
	}
	if got := ws.calls(); len(got) != 1 {
		t.Fatalf("a held call ran: %v", got)
	}

	input, _ := json.Marshal(args)
	payload, _ := json.Marshal(map[string]string{"tool": "mcp__platform__shop__create_order", "input": string(input)})
	request, err := turns.CreateRequest(ctx, assistant.Request{Scope: scope, ID: "r1", SessionID: turn.SessionID, TurnID: turn.ID,
		Kind: assistant.RequestApproval, CallID: "p1", Payload: payload, State: assistant.RequestPending, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turns.ResolveRequest(ctx, scope, request.ID, assistantstore.Resolution{State: assistant.RequestResolved, Response: json.RawMessage(`{"approved":true}`), ResolvedBy: "alice"}); err != nil {
		t.Fatal(err)
	}
	if res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "shop__create_order", Arguments: args}); err != nil || res.IsError {
		t.Fatalf("an approved call: %v %s", err, resultText(res))
	}
	if res, _ := cs.CallTool(ctx, &mcp.CallToolParams{Name: "shop__create_order", Arguments: map[string]any{"item": "gold"}}); !res.IsError {
		t.Errorf("an approval stretched to another call: %s", resultText(res))
	}

	// Under suggest every call waits, a read too.
	suggest := &workspace{autonomy: agentsv1alpha1.AutonomySuggest}
	cs = connect(t, workspaceURL(gatewayServer(t, c, turns, suggest, coderIdentity), turn.ID))
	if res, _ := cs.CallTool(ctx, &mcp.CallToolParams{Name: "shop__list_orders"}); !res.IsError || len(suggest.calls()) != 0 {
		t.Errorf("a read under suggest ran: %s", resultText(res))
	}
}

// The workspace's tools are an Agent's own running turn's: a person, another
// turn's id, and a turn that has ended are turned away before anything is
// opened.
func TestTheGatewayServesOnlyAnAgentsRunningTurn(t *testing.T) {
	ctx := context.Background()
	c, turns, _, turn := harnessFixture(t)
	ws := &workspace{autonomy: agentsv1alpha1.AutonomyAuto}

	if code, body := refused(t, workspaceURL(gatewayServer(t, c, turns, ws, "alice"), turn.ID)); code != http.StatusForbidden {
		t.Errorf("a person: %d %s", code, body)
	}
	agentURL := gatewayServer(t, c, turns, ws, coderIdentity)
	if code, body := refused(t, workspaceURL(agentURL, "")); code != http.StatusForbidden {
		t.Errorf("no turn: %d %s", code, body)
	}
	if code, body := refused(t, workspaceURL(agentURL, "no-such-turn")); code != http.StatusForbidden {
		t.Errorf("an unknown turn: %d %s", code, body)
	}

	// Another agent's identity cannot name coder's turn.
	other := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "other", UID: "other-uid"}}
	otherAccount := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "agent-other-x", OwnerReferences: []metav1.OwnerReference{{
		APIVersion: agentsv1alpha1.SchemeGroupVersion.String(), Kind: "Agent", Name: "other", UID: "other-uid"}}}}
	if err := c.Create(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, otherAccount); err != nil {
		t.Fatal(err)
	}
	if code, body := refused(t, workspaceURL(gatewayServer(t, c, turns, ws, "system:serviceaccount:default:agent-other-x"), turn.ID)); code != http.StatusForbidden {
		t.Errorf("another agent's identity: %d %s", code, body)
	}

	ended := turn
	ended.Status = assistant.TurnCompleted
	if _, err := turns.UpdateTurn(ctx, ended); err != nil {
		t.Fatal(err)
	}
	if code, body := refused(t, workspaceURL(agentURL, turn.ID)); code != http.StatusForbidden || !strings.Contains(body, "ended") {
		t.Errorf("an ended turn: %d %s", code, body)
	}
	if n := ws.opens.Load(); n != 0 {
		t.Errorf("tools were opened %d times for callers that were turned away", n)
	}

	// Without the parameter the resource is what it was: no workspace tools.
	cs := connect(t, agentURL)
	if list, err := cs.ListTools(ctx, nil); err != nil || hasTool(list, "shop__list_orders") || !hasTool(list, "list_agents") {
		t.Errorf("the resource itself: %v %v", names(list), err)
	}
}

func TestGatewayTurnProofBlocksCrossTurnHijacking(t *testing.T) {
	ctx := context.Background()
	c, turns, scope, aliceTurn := harnessFixture(t)
	bobSession, err := turns.CreateSession(ctx, assistant.Session{Scope: scope, ID: "s-bob", CreatedBy: "bob", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	bobTurn, _, err := turns.CreateTurn(ctx, assistant.Turn{Cluster: fakes.Cluster, SessionID: bobSession.ID, Status: assistant.TurnRunning, Actor: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	ws := &workspace{autonomy: agentsv1alpha1.AutonomyAuto}
	agentURL := gatewayServer(t, c, turns, ws, coderIdentity)

	// Missing proof -> 403.
	if code, body := refused(t, rawWorkspaceURL(agentURL, aliceTurn.ID, "")); code != http.StatusForbidden {
		t.Fatalf("missing proof: got %d %s, want 403", code, body)
	}
	// Bob's valid proof replayed against Alice's active turn -> 403.
	bobProof := engine.ComputeGatewayTurnProof(testGatewaySigningKey, fakes.Cluster, "coder-uid", bobTurn.ID)
	if code, body := refused(t, rawWorkspaceURL(agentURL, aliceTurn.ID, bobProof)); code != http.StatusForbidden {
		t.Fatalf("cross-turn proof replay: got %d %s, want 403", code, body)
	}
	// Proof signed with a different key -> 403.
	wrongKeyProof := engine.ComputeGatewayTurnProof([]byte("wrong-key"), fakes.Cluster, "coder-uid", aliceTurn.ID)
	if code, body := refused(t, rawWorkspaceURL(agentURL, aliceTurn.ID, wrongKeyProof)); code != http.StatusForbidden {
		t.Fatalf("wrong key proof: got %d %s, want 403", code, body)
	}
	// No opens happened for any rejected request.
	if n := ws.opens.Load(); n != 0 {
		t.Fatalf("tools opened %d times for rejected proof requests, want 0", n)
	}
	// Alice's valid proof via query param succeeds.
	cs := connect(t, workspaceURL(agentURL, aliceTurn.ID))
	if res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "shop__list_orders"}); err != nil || res.IsError {
		t.Fatalf("valid query proof failed: %v %s", err, resultText(res))
	}
	// Alice's valid proof via X-Railgrid-Turn-Proof header succeeds.
	aliceProof := engine.ComputeGatewayTurnProof(testGatewaySigningKey, fakes.Cluster, "coder-uid", aliceTurn.ID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawWorkspaceURL(agentURL, aliceTurn.ID, ""), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set(engine.HarnessTurnProofHeader, aliceProof)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("valid header proof: got %d, want 200", resp.StatusCode)
	}
	// Session promotion from private -> shared retires cached gateway entry.
	privSession, err := turns.CreateSession(ctx, assistant.Session{Scope: scope, ID: "s-priv", CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	privTurn, _, err := turns.CreateTurn(ctx, assistant.Turn{Cluster: fakes.Cluster, SessionID: privSession.ID, Status: assistant.TurnRunning, Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	cache := NewGatewayCache()
	h := NewHandlerWithSelfConfig(nil, SelfConfigOptions{Clusters: fakes.Manager{C: c}, Review: allow{}, Turns: turns, Workspace: ws, SigningKey: testGatewaySigningKey, Gateways: cache}, nil)
	promoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version, Resource: ResourceName})
		rctx = genericapirequest.WithUser(rctx, &user.DefaultInfo{Name: coderIdentity})
		h.ServeHTTP(w, r.WithContext(rctx))
	}))
	t.Cleanup(promoSrv.Close)
	beforeOpens := ws.opens.Load()
	csPriv := connect(t, workspaceURL(promoSrv.URL, privTurn.ID))
	if _, err := csPriv.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if ws.opens.Load() != beforeOpens+1 {
		t.Fatalf("expected initial open, got %d", ws.opens.Load())
	}
	shared := assistant.VisibilityShared
	if _, err := turns.UpdateSession(ctx, scope, privSession.ID, assistantstore.SessionUpdate{Visibility: &shared}); err != nil {
		t.Fatal(err)
	}
	// Even without calling cache.InvalidateSession (cross-replica case), retireIfPromoted re-opens!
	csAfter := connect(t, workspaceURL(promoSrv.URL, privTurn.ID))
	if _, err := csAfter.ListTools(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if ws.opens.Load() != beforeOpens+2 {
		t.Fatalf("expected gateway re-open after private->shared promotion, opens=%d want %d", ws.opens.Load(), beforeOpens+2)
	}
	// Explicit InvalidateSession retires the cached entry and closes it once
	// the in-flight HTTP handler finishes releasing its ref.
	beforeCloses := ws.closes.Load()
	cache.InvalidateSession(fakes.Cluster, privSession.ID)
	deadline := time.Now().Add(2 * time.Second)
	for ws.closes.Load() <= beforeCloses && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if ws.closes.Load() <= beforeCloses {
		t.Fatalf("expected InvalidateSession to close cached tool set")
	}
}

// What a turn reaches is opened once, served to every request of the turn
// until it is old, and closed when the last request served from it is done.
func TestGatewaysOpenOnceAndCloseWhenOld(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0)
	g := newGateways()
	g.now = func() time.Time { return now }
	var timers []func()
	g.after = func(d time.Duration, f func()) {
		if d != gatewayTTL {
			t.Errorf("a sweep was set for %s, want the ttl", d)
		}
		timers = append(timers, f)
	}
	var opens, closes int
	open := func(context.Context) (tools.Set, tools.Approver, error) {
		opens++
		return tools.Set{Close: func() error { closes++; return nil }}, nil, nil
	}

	first, releaseFirst, err := g.acquire(ctx, "t1", "s1", assistant.VisibilityShared, open)
	if err != nil {
		t.Fatal(err)
	}
	second, releaseSecond, err := g.acquire(ctx, "t1", "s1", assistant.VisibilityShared, open)
	if err != nil || second != first || opens != 1 {
		t.Fatalf("a second request of the turn: opens %d, same %v, %v", opens, second == first, err)
	}
	releaseSecond()

	// Old: the next request opens anew, and the one still being served
	// keeps what it has until it is done.
	now = now.Add(gatewayTTL)
	third, releaseThird, err := g.acquire(ctx, "t1", "s1", assistant.VisibilityShared, open)
	if err != nil || third == first || opens != 2 {
		t.Fatalf("after the ttl: opens %d, %v", opens, err)
	}
	if closes != 0 {
		t.Fatalf("closed under a request still served: %d", closes)
	}
	releaseFirst()
	if closes != 1 {
		t.Fatalf("closes = %d once the last request of the old one was served", closes)
	}
	releaseThird()

	// Another turn's request sweeps what nobody is served from.
	now = now.Add(gatewayTTL)
	if _, release, err := g.acquire(ctx, "t2", "s2", assistant.VisibilityShared, open); err != nil {
		t.Fatal(err)
	} else {
		release()
	}
	if closes != 2 || len(g.entries) != 1 {
		t.Errorf("closes = %d, entries = %d", closes, len(g.entries))
	}

	// What a quiet turn reached is closed by its own timer, with no other
	// request to notice it is old.
	if len(timers) != 3 {
		t.Fatalf("%d sweeps were set for 3 openings", len(timers))
	}
	now = now.Add(gatewayTTL)
	timers[2]()
	if closes != 3 || len(g.entries) != 0 {
		t.Errorf("after a quiet turn's timer: closes = %d, entries = %d", closes, len(g.entries))
	}
	// A timer that fires while a request is still served leaves it to the
	// request's end.
	_, releaseBusy, err := g.acquire(ctx, "t4", "s4", assistant.VisibilityShared, open)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(gatewayTTL)
	timers[3]()
	if closes != 3 {
		t.Fatalf("closed under a request still served: %d", closes)
	}
	releaseBusy()
	if closes != 4 {
		t.Errorf("closes = %d once the busy request was served", closes)
	}

	// A failure is told to its request and not kept.
	boom := errors.New("boom")
	if _, _, err := g.acquire(ctx, "t3", "s3", assistant.VisibilityShared, func(context.Context) (tools.Set, tools.Approver, error) { return tools.Set{}, nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("a failed opening: %v", err)
	}
	if _, kept := g.entries["t3"]; kept {
		t.Error("a failed opening was kept")
	}
}

type uiWorkspace struct{}

func (uiWorkspace) HarnessWorkspaceTools(context.Context, assistant.Scope, assistant.Turn) (tools.Set, tools.Approver, error) {
	src := tools.GenerativeUI(nil)
	set, err := src.Open(context.Background(), tools.TurnInfo{})
	if err != nil {
		return tools.Set{}, nil, err
	}
	return set, engine.Approver(agentsv1alpha1.AutonomySuggest, []string{"*"}), nil
}

func TestGatewayPersistsRenderUIReceipt(t *testing.T) {
	ctx := context.Background()
	c, turns, _, turn := harnessFixture(t)
	cs := connect(t, workspaceURL(gatewayServer(t, c, turns, uiWorkspace{}, coderIdentity), turn.ID))

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: tools.RenderUIName,
		Arguments: map[string]any{
			"id":        "counter",
			"title":     "Counter Widget",
			"placement": "inline",
			"html":      "<div>42</div>",
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("render_ui call: err=%v isError=%v text=%s", err, res.IsError, resultText(res))
	}
	items, err := turns.ListItems(ctx, turn.Cluster, turn.SessionID, assistantstore.ListOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var found *assistant.Item
	for i := range items {
		if items[i].Type == assistant.ItemToolCall {
			found = &items[i]
		}
	}
	if found == nil || found.Status != assistant.ItemCompleted {
		t.Fatalf("expected completed ItemToolCall persisted, got %+v", items)
	}
	var data struct {
		Name      string           `json:"name"`
		Arguments string           `json:"arguments"`
		UI        *tools.UIReceipt `json:"ui"`
	}
	if err := json.Unmarshal(found.Data, &data); err != nil {
		t.Fatalf("unmarshal data: %v", err)
	}
	if data.Name != tools.RenderUIName || data.UI == nil || data.UI.ID != "counter" || data.UI.HTML != "<div>42</div>" {
		t.Fatalf("persisted ui data = %+v", data)
	}
	if strings.Contains(data.Arguments, "<div>42</div>") {
		t.Fatalf("expected HTML redacted from persisted arguments, got %q", data.Arguments)
	}
	events, err := turns.ListEvents(ctx, turn.Cluster, turn.SessionID, 0, 20)
	if err != nil {
		t.Fatal(err)
	}
	var sawCompleted bool
	for _, ev := range events {
		if ev.Type == assistant.EventItemCompleted && ev.ItemID == found.ID {
			sawCompleted = true
		}
	}
	if !sawCompleted {
		t.Fatalf("expected EventItemCompleted for %s, got %+v", found.ID, events)
	}
}

type failingAppendStore struct {
	assistantstore.Store
	err error
}

func (f failingAppendStore) AppendItem(context.Context, assistant.Item) (assistant.Item, error) {
	return assistant.Item{}, f.err
}

func TestGatewayReportsErrorWhenPersistUIReceiptFails(t *testing.T) {
	ctx := context.Background()
	c, turns, _, turn := harnessFixture(t)
	broken := failingAppendStore{Store: turns, err: errors.New("db write failed")}
	cs := connect(t, workspaceURL(gatewayServer(t, c, broken, uiWorkspace{}, coderIdentity), turn.ID))

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: tools.RenderUIName,
		Arguments: map[string]any{
			"id":    "counter",
			"title": "Counter Widget",
			"html":  "<div>42</div>",
		},
	})
	if err != nil {
		t.Fatalf("unexpected RPC error: %v", err)
	}
	if !res.IsError || !strings.Contains(resultText(res), "failed to persist UI artifact") {
		t.Fatalf("expected IsError with persistence failure message, got isError=%v text=%q", res.IsError, resultText(res))
	}
}

type failingEventStore struct {
	assistantstore.Store
	err error
}

func (f failingEventStore) AppendEvent(context.Context, assistant.Event) (assistant.Event, error) {
	return assistant.Event{}, f.err
}

func TestGatewaySucceedsWhenAppendEventFailsAfterAppendItem(t *testing.T) {
	ctx := context.Background()
	c, turns, _, turn := harnessFixture(t)
	brokenEvents := failingEventStore{Store: turns, err: errors.New("event stream failed")}
	cs := connect(t, workspaceURL(gatewayServer(t, c, brokenEvents, uiWorkspace{}, coderIdentity), turn.ID))

	// Instructions must omit render_ui/read_ui when those tools aren't registered.
	wsNoUI := &workspace{autonomy: agentsv1alpha1.AutonomyAuto}
	csNoUI := connect(t, workspaceURL(gatewayServer(t, c, turns, wsNoUI, coderIdentity), turn.ID))
	if strings.Contains(csNoUI.InitializeResult().Instructions, "render_ui") {
		t.Fatalf("expected instructions without UI tools to omit render_ui: %q", csNoUI.InitializeResult().Instructions)
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: tools.RenderUIName,
		Arguments: map[string]any{
			"id":    "counter",
			"title": "Counter Widget",
			"html":  "<div>42</div>",
		},
	})
	if err != nil {
		t.Fatalf("unexpected RPC error: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected success once AppendItem committed even when AppendEvent fails, got %q", resultText(res))
	}
}

type recordingProjectWorkspace struct {
	recorded []recordedProjectCall
}

type recordedProjectCall struct {
	scope    assistant.Scope
	turnID   string
	toolName string
	args     string
	result   string
}

func (r *recordingProjectWorkspace) HarnessWorkspaceTools(context.Context, assistant.Scope, assistant.Turn) (tools.Set, tools.Approver, error) {
	return tools.Set{
		Tools: []tools.Tool{
			{
				Name:   "apps__create_project",
				Effect: assistant.ToolWrite,
				Exec: func(_ context.Context, args json.RawMessage) (string, error) {
					if strings.Contains(string(args), "fail-me") {
						return "", errors.New("create failed")
					}
					return `{"name":"unit-converter"}`, nil
				},
			},
			{
				Name:   "apps__write_file",
				Effect: assistant.ToolWrite,
				Exec: func(context.Context, json.RawMessage) (string, error) {
					return `{"project":"unit-converter","path":"index.html"}`, nil
				},
			},
		},
	}, engine.Approver(agentsv1alpha1.AutonomyAuto, nil), nil
}

func (r *recordingProjectWorkspace) RecordHarnessProjectToolCall(_ context.Context, scope assistant.Scope, turn assistant.Turn, toolName string, args json.RawMessage, result string) {
	r.recorded = append(r.recorded, recordedProjectCall{
		scope:    scope,
		turnID:   turn.ID,
		toolName: toolName,
		args:     string(args),
		result:   result,
	})
}

func TestGatewayRecordsProjectToolCallsOnlyOnSuccess(t *testing.T) {
	ctx := context.Background()
	c, turns, _, turn := harnessFixture(t)
	ws := &recordingProjectWorkspace{}
	cs := connect(t, workspaceURL(gatewayServer(t, c, turns, ws, coderIdentity), turn.ID))

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "apps__create_project",
		Arguments: map[string]any{"name": "unit-converter"},
	})
	if err != nil || res.IsError {
		t.Fatalf("apps__create_project failed: err=%v isError=%v text=%s", err, res.IsError, resultText(res))
	}
	resFail, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "apps__create_project",
		Arguments: map[string]any{"name": "fail-me"},
	})
	if err != nil {
		t.Fatalf("unexpected RPC error: %v", err)
	}
	if !resFail.IsError {
		t.Fatalf("expected tool error for fail-me")
	}
	if len(ws.recorded) != 1 {
		t.Fatalf("recorded = %d calls (%+v), want 1", len(ws.recorded), ws.recorded)
	}
	got := ws.recorded[0]
	if got.scope.Cluster != turn.Cluster || got.scope.Owner != "coder" || got.turnID != turn.ID {
		t.Fatalf("unexpected scope/turn: %+v", got)
	}
	if got.toolName != "apps__create_project" || !strings.Contains(got.result, "unit-converter") {
		t.Fatalf("unexpected tool record: %+v", got)
	}
}
