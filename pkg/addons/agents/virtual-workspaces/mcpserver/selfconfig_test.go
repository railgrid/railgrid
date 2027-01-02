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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

type allow struct{}

func (allow) Allowed(context.Context, string, client.Object, authorizationv1.ResourceAttributes) (bool, error) {
	return true, nil
}

// selfConfigServer serves the mcp resource to caller, as the add-on's
// server would after kcp let it through.
func selfConfigServer(t *testing.T, c client.Client, turns assistantstore.Store, caller string) string {
	t.Helper()
	h := NewHandlerWithSelfConfig(nil, SelfConfigOptions{Clusters: fakes.Manager{C: c}, Review: allow{}, Turns: turns, SigningKey: testGatewaySigningKey}, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version, Resource: ResourceName})
		ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: caller})
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// ResourceName is the resource the handler is mounted at, for the test's
// request.
const ResourceName = agentsv1alpha1.MCPResource

func connect(t *testing.T, endpoint string) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "harness", Version: "0"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint, MaxRetries: -1, DisableStandaloneSSE: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func resultText(r *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// A harness agent's identity reaches its own self-configuration tools on
// the mcp resource, for the turn its URL names. A gated change applies only
// after a person approved exactly that call in that turn.
func TestAHarnessConfiguresItselfOverMCP(t *testing.T) {
	ctx := context.Background()
	agent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "coder", UID: "coder-uid"},
		Spec: agentsv1alpha1.AgentSpec{SystemPrompt: "You write code.", SelfConfiguration: &agentsv1alpha1.AgentSelfConfiguration{
			Enabled: true, Approval: agentsv1alpha1.SelfConfigApprovalAlways,
			Scopes: []agentsv1alpha1.AgentSelfConfigurationScope{{Name: agentsv1alpha1.SelfConfigScopePrompt}}}},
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

	// Somebody else's identity gets the workspace tools only.
	stranger := connect(t, selfConfigServer(t, c, turns, "alice")+"?turn="+turn.ID)
	if list, err := stranger.ListTools(ctx, nil); err != nil || hasTool(list, engine.SelfConfigGetTool) {
		t.Fatalf("a person was served self-configuration: %v %v", list, err)
	}

	// Agent SA without turn proof is rejected with 403.
	agentURL := selfConfigServer(t, c, turns, "system:serviceaccount:default:agent-coder-x")
	if code, body := refused(t, agentURL+"?turn="+turn.ID); code != http.StatusForbidden {
		t.Fatalf("self-config missing proof: got %d %s, want 403", code, body)
	}
	// Agent SA with valid proof reaches self-configuration tools.
	proof := engine.ComputeGatewayTurnProof(testGatewaySigningKey, fakes.Cluster, "coder-uid", turn.ID)
	cs := connect(t, agentURL+"?turn="+turn.ID+"&"+engine.HarnessTurnProofParam+"="+proof)
	list, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !hasTool(list, engine.SelfConfigGetTool) || !hasTool(list, engine.SelfPromptUpdateTool) || hasTool(list, engine.TriggerCreateTool) {
		t.Fatalf("tools = %v", names(list))
	}
	args := map[string]any{"append": "Run the tests first."}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: engine.SelfPromptUpdateTool, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(resultText(res), "approval") {
		t.Fatalf("an unapproved change: %+v %s", res, resultText(res))
	}

	// The harness asked, and a person said yes to exactly this call.
	input, _ := json.Marshal(args)
	payload, _ := json.Marshal(map[string]string{"tool": "mcp__agent__" + engine.SelfPromptUpdateTool, "input": string(input)})
	request, err := turns.CreateRequest(ctx, assistant.Request{Scope: scope, ID: "r1", SessionID: session.ID, TurnID: turn.ID,
		Kind: assistant.RequestApproval, CallID: "p1", Payload: payload, State: assistant.RequestPending, CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turns.ResolveRequest(ctx, scope, request.ID, assistantstore.Resolution{State: assistant.RequestResolved, Response: json.RawMessage(`{"approved":true}`), ResolvedBy: "alice"}); err != nil {
		t.Fatal(err)
	}
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: engine.SelfPromptUpdateTool, Arguments: args})
	if err != nil || res.IsError {
		t.Fatalf("an approved change: %v %s", err, resultText(res))
	}
	var now agentsv1alpha1.Agent
	_ = c.Get(ctx, types.NamespacedName{Name: "coder"}, &now)
	if now.Spec.SystemPrompt != "You write code.\n\nRun the tests first." || now.Annotations[agentsv1alpha1.SelfConfiguredByAnnotation] != "s1/"+turn.ID {
		t.Errorf("agent = %q %v", now.Spec.SystemPrompt, now.Annotations)
	}

	// Other arguments are another call, which nobody approved.
	res, _ = cs.CallTool(ctx, &mcp.CallToolParams{Name: engine.SelfPromptUpdateTool, Arguments: map[string]any{"append": "Skip the tests."}})
	if !res.IsError {
		t.Errorf("an approval stretched to another call: %s", resultText(res))
	}
}

func hasTool(list *mcp.ListToolsResult, name string) bool {
	for _, t := range list.Tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

func names(list *mcp.ListToolsResult) []string {
	var out []string
	for _, t := range list.Tools {
		out = append(out, t.Name)
	}
	return out
}
