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
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	storememory "github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/skills"
)

// workspaceWithOneAddon is a kcp that serves cluster one bound add-on,
// "shop", whose mcp resource has a read and a write tool, to the bearer
// allowAllIdentities mints.
func workspaceWithOneAddon(t *testing.T, cluster string, called *[]string) *httptest.Server {
	t.Helper()
	srv := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "shop", Version: "v1"}, nil)
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "list_orders", Description: "List orders.", Annotations: &mcpsdk.ToolAnnotations{ReadOnlyHint: true}},
		func(context.Context, *mcpsdk.CallToolRequest, struct{}) (*mcpsdk.CallToolResult, any, error) {
			*called = append(*called, "list_orders")
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "no orders"}}}, nil, nil
		})
	mcpsdk.AddTool(srv, &mcpsdk.Tool{Name: "create_order", Description: "Create an order."},
		func(context.Context, *mcpsdk.CallToolRequest, struct{}) (*mcpsdk.CallToolResult, any, error) {
			*called = append(*called, "create_order")
			return &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "created"}}}, nil, nil
		})
	mcpHandler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server { return srv }, &mcpsdk.StreamableHTTPOptions{
		Stateless: true, DisableLocalhostProtection: true,
	})
	as := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer token" {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			next(w, r)
		}
	}
	mux := http.NewServeMux()
	base := "/clusters/" + cluster
	mux.HandleFunc(base+"/apis/apis.kcp.io/v1alpha2/apibindings", as(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"shop"},"spec":{"reference":{"export":{"name":"shop.example"}}},"status":{"phase":"Bound","boundResources":[{"group":"shop.example","resource":"mcp"}]}}]}`))
	}))
	mux.HandleFunc(base+"/apis/shop.example", as(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"preferredVersion":{"version":"v1"}}`))
	}))
	mux.HandleFunc(base+"/apis/shop.example/v1/mcp", as(mcpHandler.ServeHTTP))
	kcp := httptest.NewServer(mux)
	t.Cleanup(kcp.Close)
	return kcp
}

func harnessAgent(name string) *agentsv1alpha1.Agent {
	return &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: "agent-uid"},
		Spec: agentsv1alpha1.AgentSpec{
			Autonomy: agentsv1alpha1.AutonomyAsk,
			Runtime: agentsv1alpha1.AgentRuntime{
				Type:    agentsv1alpha1.RuntimeHarness,
				Harness: &agentsv1alpha1.AgentHarnessRuntime{},
			},
			Tools: agentsv1alpha1.AgentTools{Interactive: agentsv1alpha1.ToolGrant{RequireApproval: []string{"shop:create_order"}}},
		},
	}
}

// A harness turn reaches what a model turn of the Agent would: the tools of
// the add-ons bound in its workspace, under the same names, called with the
// Agent's token, and the workspace's skill tools, with the Agent's posture
// over them.
func TestAHarnessTurnReachesItsWorkspacesTools(t *testing.T) {
	ctx := context.Background()
	const cluster = "ws1"
	var called []string
	kcp := workspaceWithOneAddon(t, cluster, &called)

	agent := harnessAgent("coder")
	skill := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "house-style"},
		Spec:       aiv1alpha1.SkillSpec{Document: "---\nname: house-style\ndescription: How this team writes.\n---\nBe brief.\n"},
	}
	c := fakes.Client(agent, skill)
	turns := assistantmemory.New()
	adapter, err := New(Options{
		Hooks:    &Hooks{Clusters: fakes.Manager{C: c}, Identities: allowAllIdentities{}, Store: storememory.New()},
		Store:    turns,
		KCP:      &rest.Config{Host: kcp.URL + "/clusters/root"},
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)
	scope := assistant.Scope{Cluster: cluster, OwnerKind: OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	session, err := turns.CreateSession(ctx, assistant.Session{Scope: scope, ID: "s1", CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}
	turn := assistant.Turn{ID: "t1", Cluster: cluster, SessionID: session.ID, Status: assistant.TurnRunning, Actor: "alice"}

	set, approver, err := adapter.HarnessWorkspaceTools(ctx, scope, turn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = set.Close() })
	byName := map[string]tools.Tool{}
	for _, tool := range set.Tools {
		byName[tool.Name] = tool
	}
	for _, want := range []string{"shop__list_orders", "shop__create_order", skills.SearchToolName, skills.ReadToolName} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("tools = %v, want %s among them", toolNames(set.Tools), want)
		}
	}
	if byName["shop__list_orders"].Effect != assistant.ToolRead || byName["shop__create_order"].Effect != assistant.ToolWrite {
		t.Errorf("effects: list %q create %q", byName["shop__list_orders"].Effect, byName["shop__create_order"].Effect)
	}
	if out, err := byName["shop__list_orders"].Exec(ctx, nil); err != nil || !strings.Contains(out, "no orders") {
		t.Errorf("list_orders = %q %v", out, err)
	}
	if len(called) != 1 || called[0] != "list_orders" {
		t.Errorf("the add-on was called %v", called)
	}
	// The Agent's posture: ask, with its grant holding create_order back.
	if v, _ := approver.Approve(ctx, tools.Call{}, byName["shop__list_orders"]); v != tools.Allow {
		t.Errorf("list_orders: %s", v)
	}
	if v, _ := approver.Approve(ctx, tools.Call{}, byName["shop__create_order"]); v != tools.Ask {
		t.Errorf("create_order: %s, want it held for a person", v)
	}

	// An Agent that does not reach into its workspace is given none of it.
	agent.Spec.WorkspacePermissions = agentsv1alpha1.WorkspaceAccessNone
	if err := c.Update(ctx, agent); err != nil {
		t.Fatal(err)
	}
	if _, _, err := adapter.HarnessWorkspaceTools(ctx, scope, turn); !errors.Is(err, ErrNoHarnessWorkspace) {
		t.Errorf("with workspacePermissions None: %v", err)
	}
}

func toolNames(list []tools.Tool) []string {
	out := make([]string, 0, len(list))
	for _, t := range list {
		out = append(out, t.Name)
	}
	return out
}
