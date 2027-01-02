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
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	storememory "github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	harnessruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/skills"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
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
				Harness: &agentsv1alpha1.AgentHarnessRuntime{Harness: agentsv1alpha1.HarnessClaude},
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
	for _, want := range []string{"shop__list_orders", "shop__create_order", skills.SearchToolName, skills.ReadToolName, tools.RenderUIName, tools.ReadUIName} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("tools = %v, want %s among them", toolNames(set.Tools), want)
		}
	}
	for _, auto := range []string{tools.RenderUIName, tools.ReadUIName} {
		if v, _ := approver.Approve(ctx, tools.Call{}, byName[auto]); v != tools.Allow {
			t.Errorf("%s under ask: %s, want Allow", auto, v)
		}
	}
	if v, _ := Approver(agentsv1alpha1.AutonomySuggest, []string{"*"}).Approve(ctx, tools.Call{}, byName[tools.RenderUIName]); v != tools.Allow {
		t.Errorf("render_ui under suggest: %s, want Allow", v)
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

func TestHarnessPlanInjectsSelectedAndPinnedSkills(t *testing.T) {
	ctx := context.Background()
	const cluster = "ws1"
	var called []string
	kcp := workspaceWithOneAddon(t, cluster, &called)

	pinned := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "house-style"},
		Spec:       aiv1alpha1.SkillSpec{Document: "---\nname: house-style\ndescription: Team writing style.\n---\nPinned style guidance.\n"},
	}
	selected := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "deploy"},
		Spec: aiv1alpha1.SkillSpec{
			Document:  "---\nname: deploy\ndescription: Ship safely.\n---\nAlways run smoke tests before deploy.\n",
			Resources: []aiv1alpha1.SkillResource{{Name: "checklist.md", Content: "check-1"}},
		},
	}
	tagged := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "runbook"},
		Spec:       aiv1alpha1.SkillSpec{Document: "---\nname: runbook\ndescription: Ops runbook.\ntags: [ops]\n---\nRunbook body.\n"},
	}
	agentTagged := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "design-guide"},
		Spec:       aiv1alpha1.SkillSpec{Document: "---\nname: design-guide\ndescription: Design guide.\ntags: [design]\n---\nDesign guide body.\n"},
	}
	agent := harnessAgent("coder")
	agent.Spec.Skills = []agentsv1alpha1.LocalObjectReference{{Name: "house-style"}}
	c := fakes.Client(agent, pinned, selected, tagged, agentTagged)
	adapter, err := New(Options{
		Hooks:          &Hooks{Clusters: fakes.Manager{C: c}, Identities: allowAllIdentities{}, Store: storememory.New()},
		Store:          assistantmemory.New(),
		KCP:            &rest.Config{Host: kcp.URL + "/clusters/root"},
		HubExternalURL: "https://hub.example.test",
		SigningKey:     []byte("test-signing-key"),
		Runtimes:       map[string]runtime.Runtime{harnessruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)

	scope := assistant.Scope{Cluster: cluster, OwnerKind: OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	tcBase := assistantengine.TurnContext{
		Session: assistant.Session{Scope: scope, ID: "s1"},
		Turn:    assistant.Turn{ID: "t0", Cluster: cluster, SessionID: "s1", Trigger: "chat", Actor: "alice"},
	}
	tc := assistantengine.TurnContext{
		Session: assistant.Session{Scope: scope, ID: "s1"},
		Turn:    assistant.Turn{ID: "t1", Cluster: cluster, SessionID: "s1", Trigger: "chat", Actor: "alice"},
		Input:   assistant.Item{Data: json.RawMessage(`{"skills":["workspace:deploy"],"skillTags":["ops"]}`)},
	}
	tp := &TurnPlan{
		Agent:     agent,
		Runtime:   agentsv1alpha1.RuntimeHarness,
		Harness:   agent.Spec.Runtime.Harness,
		Model:     "claude-sonnet",
		Skills:    []string{"house-style"},
		SkillTags: []string{"design"},
		Workspace: c,
		Token:     func(context.Context) (string, time.Time, error) { return "token", time.Now().Add(time.Hour), nil },
	}

	// 1. With Workspace MCP: pinned + agent SkillTags + tool hints go into session-invariant plan.System;
	// /slash-selected skills + turn-only skillTags go into TurnInstructions so plan.System stays identical across turns.
	planBase, err := adapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tcBase)
	if err != nil {
		t.Fatalf("harnessPlan (base): %v", err)
	}
	plan, err := adapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tc)
	if err != nil {
		t.Fatalf("harnessPlan (with MCP): %v", err)
	}
	joinedSystem := strings.Join(plan.System, "\n\n")
	if joinedSystem != strings.Join(planBase.System, "\n\n") {
		t.Fatalf("plan.System mutated when turn added selected skill and turn skillTags:\nbase:\n%s\nwith turn:\n%s", strings.Join(planBase.System, "\n\n"), joinedSystem)
	}
	for _, want := range []string{
		`<pinned_skill id="workspace:house-style" name="house-style" scope="workspace">`,
		"Pinned style guidance.",
		skills.SearchToolName,
		skills.ReadToolName,
		"workspace:design-guide",
	} {
		if !strings.Contains(joinedSystem, want) {
			t.Errorf("with MCP, plan.System missing %q:\n%s", want, joinedSystem)
		}
	}
	for _, forbid := range []string{`<selected_skill`, "Always run smoke tests before deploy.", "workspace:runbook"} {
		if strings.Contains(joinedSystem, forbid) {
			t.Errorf("with MCP, plan.System should stay session-invariant and omit %q:\n%s", forbid, joinedSystem)
		}
	}
	cfgWithMCP := plan.RuntimeConfig.(harnessruntime.Config)
	joinedTurn := strings.Join(cfgWithMCP.TurnInstructions, "\n\n")
	for _, want := range []string{
		`<selected_skill id="workspace:deploy" name="deploy" scope="workspace">`,
		"Always run smoke tests before deploy.",
		"workspace:runbook",
	} {
		if !strings.Contains(joinedTurn, want) {
			t.Errorf("with MCP, TurnInstructions missing %q:\n%s", want, joinedTurn)
		}
	}

	// 2. With WorkspaceAccessNone (no Workspace MCP): pinned stays in plan.System, selected goes to TurnInstructions; no tool hints or shortlist.
	agentNoWS := agent.DeepCopy()
	agentNoWS.Spec.WorkspacePermissions = agentsv1alpha1.WorkspaceAccessNone
	tpNoWS := *tp
	tpNoWS.Agent = agentNoWS
	planNoWS, err := adapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, &tpNoWS, tc)
	if err != nil {
		t.Fatalf("harnessPlan (no MCP): %v", err)
	}
	joinedNoWS := strings.Join(planNoWS.System, "\n\n")
	joinedNoWSTurn := strings.Join(planNoWS.RuntimeConfig.(harnessruntime.Config).TurnInstructions, "\n\n")
	for _, want := range []string{
		`<pinned_skill id="workspace:house-style" name="house-style" scope="workspace">`,
		"Pinned style guidance.",
	} {
		if !strings.Contains(joinedNoWS, want) {
			t.Errorf("no MCP, plan.System missing %q:\n%s", want, joinedNoWS)
		}
	}
	for _, want := range []string{
		`<selected_skill id="workspace:deploy" name="deploy" scope="workspace">`,
		"Always run smoke tests before deploy.",
	} {
		if !strings.Contains(joinedNoWSTurn, want) {
			t.Errorf("no MCP, TurnInstructions missing %q:\n%s", want, joinedNoWSTurn)
		}
	}
	for _, forbid := range []string{skills.SearchToolName, skills.ReadToolName, "workspace:runbook", "workspace:design-guide"} {
		if strings.Contains(joinedNoWS+"\n"+joinedNoWSTurn, forbid) {
			t.Errorf("no MCP should not contain %q:\nsystem=%s\nturn=%s", forbid, joinedNoWS, joinedNoWSTurn)
		}
	}

	// 3. With WorkspaceAccessNone and no pinned/selected skills: no bare skills preamble injected.
	tpNoSkills := tpNoWS
	tpNoSkills.Skills = nil
	tcNoSkills := tc
	tcNoSkills.Input = assistant.Item{Data: json.RawMessage(`{"skillTags":["ops"]}`)}
	planNoSkills, err := adapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, &tpNoSkills, tcNoSkills)
	if err != nil {
		t.Fatalf("harnessPlan (no MCP, no skills): %v", err)
	}
	joinedNoSkills := strings.Join(planNoSkills.System, "\n\n") + "\n" + strings.Join(planNoSkills.RuntimeConfig.(harnessruntime.Config).TurnInstructions, "\n\n")
	if strings.Contains(joinedNoSkills, "Skills are guidance") || strings.Contains(joinedNoSkills, skills.SearchToolName) {
		t.Errorf("no MCP & no pinned/selected skills should not inject skills preamble:\n%s", joinedNoSkills)
	}
}

func TestHarnessWorkspaceNonChatOmitsUIAndSkillsInstructionsNotDuplicated(t *testing.T) {
	ctx := context.Background()
	const cluster = "ws1"
	var called []string
	kcp := workspaceWithOneAddon(t, cluster, &called)

	agent := harnessAgent("coder")
	agent.Spec.Skills = []agentsv1alpha1.LocalObjectReference{{Name: "house-style"}}
	skill := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "house-style"},
		Spec:       aiv1alpha1.SkillSpec{Document: "---\nname: house-style\ndescription: Style guide.\n---\nUNIQUE_PINNED_SKILL_SENTINEL\n"},
	}
	c := fakes.Client(agent, skill)
	turns := assistantmemory.New()
	adapter, err := New(Options{
		Hooks:          &Hooks{Clusters: fakes.Manager{C: c}, Identities: allowAllIdentities{}, Store: storememory.New()},
		Store:          turns,
		KCP:            &rest.Config{Host: kcp.URL + "/clusters/root"},
		HubExternalURL: "https://hub.example.test",
		Runtimes:       map[string]runtime.Runtime{harnessruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)
	scope := assistant.Scope{Cluster: cluster, OwnerKind: OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	session, err := turns.CreateSession(ctx, assistant.Session{Scope: scope, ID: "s-nonchat", CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}
	nonChatTurn := assistant.Turn{ID: "t-cron", Cluster: cluster, SessionID: session.ID, Trigger: "schedule", Status: assistant.TurnRunning, Actor: "alice"}

	set, _, err := adapter.HarnessWorkspaceTools(ctx, scope, nonChatTurn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = set.Close() })
	for _, tool := range set.Tools {
		if tool.Name == tools.RenderUIName || tool.Name == tools.ReadUIName {
			t.Fatalf("non-chat trigger should omit %s, got tools=%v", tool.Name, toolNames(set.Tools))
		}
	}
	if strings.Contains(strings.Join(set.Instructions, "\n"), "UNIQUE_PINNED_SKILL_SENTINEL") {
		t.Fatalf("MCP instructions should not duplicate agentSkillsSource instructions: %v", set.Instructions)
	}
	if strings.Contains(harnessWorkspacePrompt(false, false), "render_ui") {
		t.Fatalf("harnessWorkspacePrompt(false, false) should not mention render_ui")
	}
	if !strings.Contains(harnessWorkspacePrompt(true, false), "render_ui") {
		t.Fatalf("harnessWorkspacePrompt(true, false) should mention render_ui")
	}
	if strings.Contains(harnessWorkspacePrompt(true, false), "apps__") || strings.Contains(harnessWorkspacePrompt(true, false), "build-app") {
		t.Fatalf("harnessWorkspacePrompt(true, false) should not include apps platform steering")
	}
	for _, want := range []string{"apps__", "build-app"} {
		if !strings.Contains(harnessWorkspacePrompt(true, true), want) {
			t.Fatalf("harnessWorkspacePrompt(true, true) should mention %q", want)
		}
	}

	// AddonSkillsForAgent returns nil, nil for RuntimeHarness + WorkspaceAccessNone.
	agentNoWS := agent.DeepCopy()
	agentNoWS.Spec.WorkspacePermissions = agentsv1alpha1.WorkspaceAccessNone
	agentNoWS.Status.ServiceAccount = &agentsv1alpha1.ServiceAccountReference{Name: "agent-sa"}
	srcs, err := adapter.AddonSkillsForAgent(ctx, cluster, agentNoWS, nil)
	if err != nil || srcs != nil {
		t.Fatalf("AddonSkillsForAgent(harness, None) = (%v, %v), want (nil, nil)", srcs, err)
	}
}

func TestHarnessPlanForwardsAddonInstructionsAndAppsPlatformPrompt(t *testing.T) {
	ctx := context.Background()
	const cluster = "ws1"

	var appsInits, shopInits atomic.Int32
	appsSrv := mcpsdk.NewServer(
		&mcpsdk.Implementation{Name: "apps", Version: "v1"},
		&mcpsdk.ServerOptions{Instructions: "Use apps tools to build Railgrid projects."},
	)
	shopSrv := mcpsdk.NewServer(
		&mcpsdk.Implementation{Name: "shop", Version: "v1"},
		&mcpsdk.ServerOptions{Instructions: "Use shop tools to inspect orders."},
	)
	appsHandler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server {
		appsInits.Add(1)
		return appsSrv
	}, &mcpsdk.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true})
	shopHandler := mcpsdk.NewStreamableHTTPHandler(func(*http.Request) *mcpsdk.Server {
		shopInits.Add(1)
		return shopSrv
	}, &mcpsdk.StreamableHTTPOptions{Stateless: true, DisableLocalhostProtection: true})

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
		_, _ = w.Write([]byte(`{"items":[
			{"metadata":{"name":"agents"},"spec":{"reference":{"export":{"name":"` + agentsv1alpha1.APIExportName + `"}}},"status":{"phase":"Bound","boundResources":[{"group":"` + appsv1alpha1.GroupName + `","resource":"mcp"},{"group":"` + agentsv1alpha1.GroupName + `","resource":"mcp"}]}},
			{"metadata":{"name":"shop"},"spec":{"reference":{"export":{"name":"shop.example"}}},"status":{"phase":"Bound","boundResources":[{"group":"shop.example","resource":"mcp"}]}}
		]}`))
	}))
	mux.HandleFunc(base+"/apis/"+appsv1alpha1.GroupName, as(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"preferredVersion":{"version":"v1alpha1"}}`))
	}))
	mux.HandleFunc(base+"/apis/shop.example", as(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"preferredVersion":{"version":"v1"}}`))
	}))
	mux.HandleFunc(base+"/apis/"+appsv1alpha1.GroupName+"/v1alpha1/mcp", as(appsHandler.ServeHTTP))
	mux.HandleFunc(base+"/apis/shop.example/v1/mcp", as(shopHandler.ServeHTTP))
	kcp := httptest.NewServer(mux)
	t.Cleanup(kcp.Close)

	agent := harnessAgent("coder")
	agent.Spec.Runtime.Harness.EdgeRef = agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "dev-server"}
	edge := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "edges.railgrid.ai/v1alpha1",
			"kind":       "LinuxServer",
			"metadata":   map[string]any{"name": "dev-server"},
			"spec": map[string]any{
				"folders": []any{
					map[string]any{"id": "repo-1", "displayName": "Repo 1", "path": "/repos/repo-1", "allowDirect": true},
				},
			},
			"status": map[string]any{
				"folders": []any{
					map[string]any{"id": "repo-1", "path": "/repos/repo-1", "ready": true, "isGitRepo": true, "allowDirect": true, "defaultMode": "worktree"},
				},
			},
		},
	}
	c := fakes.Client(agent, edge)
	adapter, err := New(Options{
		Hooks:          &Hooks{Clusters: fakes.Manager{C: c}, Identities: allowAllIdentities{}, Store: storememory.New()},
		Store:          assistantmemory.New(),
		KCP:            &rest.Config{Host: kcp.URL + "/clusters/root"},
		HubExternalURL: "https://hub.example.test",
		SigningKey:     []byte("test-signing-key"),
		Runtimes:       map[string]runtime.Runtime{harnessruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)

	scope := assistant.Scope{Cluster: cluster, OwnerKind: OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	tc := assistantengine.TurnContext{
		Session: assistant.Session{Scope: scope, ID: "s1"},
		Turn:    assistant.Turn{ID: "t1", Cluster: cluster, SessionID: "s1", Trigger: "chat", Actor: "alice"},
	}
	tp := &TurnPlan{
		Agent:     agent,
		Runtime:   agentsv1alpha1.RuntimeHarness,
		Harness:   agent.Spec.Runtime.Harness,
		Model:     "claude-sonnet",
		Workspace: c,
		Token:     func(context.Context) (string, time.Time, error) { return "token", time.Now().Add(time.Hour), nil },
	}

	// 1. No local edge folder: apps platform steering + apps & shop MCP instructions are forwarded.
	plan1, err := adapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tc)
	if err != nil {
		t.Fatalf("harnessPlan (cloud): %v", err)
	}
	joined1 := strings.Join(plan1.System, "\n\n")
	for _, want := range []string{
		"apps__*",
		"build-app",
		"Instructions of the apps tools:\nUse apps tools to build Railgrid projects.",
		"Instructions of the shop tools:\nUse shop tools to inspect orders.",
	} {
		if !strings.Contains(joined1, want) {
			t.Errorf("cloud plan.System missing %q:\n%s", want, joined1)
		}
	}
	firstApps, firstShop := appsInits.Load(), shopInits.Load()
	if firstApps == 0 || firstShop == 0 {
		t.Fatalf("expected MCP initialize calls, got apps=%d shop=%d", firstApps, firstShop)
	}

	// 2. Second call hits instructionsCache (no extra MCP initialize handshakes).
	plan2, err := adapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tc)
	if err != nil {
		t.Fatalf("harnessPlan (cached): %v", err)
	}
	if !strings.Contains(strings.Join(plan2.System, "\n\n"), "Use apps tools to build Railgrid projects.") {
		t.Errorf("cached plan.System missing apps instructions")
	}
	if appsInits.Load() != firstApps || shopInits.Load() != firstShop {
		t.Errorf("instructionsCache miss: apps=%d (want %d), shop=%d (want %d)", appsInits.Load(), firstApps, shopInits.Load(), firstShop)
	}

	// 3. With local edge folder attached: omit apps platform steering and apps instructions, keep shop instructions.
	tcLocal := tc
	tcLocal.Session.Settings = json.RawMessage(`{"edgeWorkspace":{"primaryFolderId":"repo-1","mode":"worktree"}}`)
	planLocal, err := adapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tcLocal)
	if err != nil {
		t.Fatalf("harnessPlan (local folder): %v", err)
	}
	joinedLocal := strings.Join(planLocal.System, "\n\n")
	for _, forbid := range []string{"apps__*", "Use apps tools to build Railgrid projects."} {
		if strings.Contains(joinedLocal, forbid) {
			t.Errorf("local-folder plan.System should not contain %q:\n%s", forbid, joinedLocal)
		}
	}
	if !strings.Contains(joinedLocal, "Instructions of the shop tools:\nUse shop tools to inspect orders.") {
		t.Errorf("local-folder plan.System missing shop instructions:\n%s", joinedLocal)
	}

	// 4. With WorkspaceAccessNone: omit harnessWorkspacePrompt and all add-on MCP instructions.
	agentNoWS := agent.DeepCopy()
	agentNoWS.Spec.WorkspacePermissions = agentsv1alpha1.WorkspaceAccessNone
	tpNoWS := *tp
	tpNoWS.Agent = agentNoWS
	planNoWS, err := adapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, &tpNoWS, tc)
	if err != nil {
		t.Fatalf("harnessPlan (no WS): %v", err)
	}
	joinedNoWS := strings.Join(planNoWS.System, "\n\n")
	for _, forbid := range []string{"apps__*", "Use apps tools", "Use shop tools", "You are connected to the railgrid workspace"} {
		if strings.Contains(joinedNoWS, forbid) {
			t.Errorf("no-WS plan.System should not contain %q:\n%s", forbid, joinedNoWS)
		}
	}

	// 5. With WorkspaceAccessRead: omit apps__* creation steering while keeping MCP instructions.
	agentRead := agent.DeepCopy()
	agentRead.Spec.WorkspacePermissions = agentsv1alpha1.WorkspaceAccessRead
	tpRead := *tp
	tpRead.Agent = agentRead
	planRead, err := adapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, &tpRead, tc)
	if err != nil {
		t.Fatalf("harnessPlan (read-only): %v", err)
	}
	joinedRead := strings.Join(planRead.System, "\n\n")
	if strings.Contains(joinedRead, "Railgrid is the target platform") || strings.Contains(joinedRead, "apps__*") {
		t.Errorf("read-only plan.System should not steer project creation:\n%s", joinedRead)
	}
	if !strings.Contains(joinedRead, "Instructions of the apps tools:\nUse apps tools to build Railgrid projects.") {
		t.Errorf("read-only plan.System should still forward reachable MCP instructions:\n%s", joinedRead)
	}

	// 6. Unreachable apps/mcp: sets hasApps=false (no apps__* steering) and negative-caches the failure.
	var failCalls atomic.Int32
	failMux := http.NewServeMux()
	failMux.HandleFunc(base+"/apis/apis.kcp.io/v1alpha2/apibindings", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"agents"},"spec":{"reference":{"export":{"name":"` + agentsv1alpha1.APIExportName + `"}}},"status":{"phase":"Bound","boundResources":[{"group":"` + appsv1alpha1.GroupName + `","resource":"mcp"}]}}]}`))
	})
	failMux.HandleFunc(base+"/apis/"+appsv1alpha1.GroupName, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"preferredVersion":{"version":"v1alpha1"}}`))
	})
	failMux.HandleFunc(base+"/apis/"+appsv1alpha1.GroupName+"/v1alpha1/mcp", func(w http.ResponseWriter, _ *http.Request) {
		failCalls.Add(1)
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	failKCP := httptest.NewServer(failMux)
	t.Cleanup(failKCP.Close)
	failAdapter, err := New(Options{
		Hooks:          &Hooks{Clusters: fakes.Manager{C: c}, Identities: allowAllIdentities{}, Store: storememory.New()},
		Store:          assistantmemory.New(),
		KCP:            &rest.Config{Host: failKCP.URL + "/clusters/root"},
		HubExternalURL: "https://hub.example.test",
		SigningKey:     []byte("test-signing-key"),
		Runtimes:       map[string]runtime.Runtime{harnessruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(failAdapter.Close)

	failPlan1, err := failAdapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tc)
	if err != nil {
		t.Fatalf("harnessPlan (fail1): %v", err)
	}
	if strings.Contains(strings.Join(failPlan1.System, "\n\n"), "Railgrid is the target platform") {
		t.Errorf("unreachable apps/mcp should not include apps platform steering")
	}
	afterFirstFail := failCalls.Load()
	if afterFirstFail == 0 {
		t.Fatalf("expected failing apps/mcp endpoint to be called once")
	}
	if _, err := failAdapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tc); err != nil {
		t.Fatalf("harnessPlan (fail2): %v", err)
	}
	if failCalls.Load() != afterFirstFail {
		t.Errorf("expected negative fail cache hit: calls=%d, want %d", failCalls.Load(), afterFirstFail)
	}
}

func TestHarnessWorkspacePromptIncludesMonorepoGuidanceWhenAppsEnabled(t *testing.T) {
	withoutApps := harnessWorkspacePrompt(true, false)
	if strings.Contains(withoutApps, "SourceWorkspace") || strings.Contains(withoutApps, "OwnedBySiblingProject") {
		t.Fatalf("prompt without apps should not include monorepo guidance: %s", withoutApps)
	}

	withApps := harnessWorkspacePrompt(true, true)
	for _, phrase := range []string{
		"SourceWorkspace",
		`scope: "workspace"`,
		"includePaths",
		"workflowFile",
		"OwnedBySiblingProject",
		"ownerProject",
		"existingRepositoryRef",
	} {
		if !strings.Contains(withApps, phrase) {
			t.Errorf("harnessWorkspacePrompt(true, true) missing %q", phrase)
		}
	}
}

func toolNames(list []tools.Tool) []string {
	out := make([]string, 0, len(list))
	for _, t := range list {
		out = append(out, t.Name)
	}
	return out
}
