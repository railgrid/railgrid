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

package run

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
)

// fakeEngine starts turns in an assistant store, the way the engine would,
// and runs nothing.
type fakeEngine struct {
	turns    *assistantmemory.Store
	requests []engine.StartRequest
	key      []byte
}

func (e *fakeEngine) SigningKey() []byte { return e.key }

func (e *fakeEngine) Start(ctx context.Context, req engine.StartRequest) (assistant.Turn, error) {
	e.requests = append(e.requests, req)
	session, err := e.turns.GetSession(ctx, req.Scope, assistant.Viewer{System: true}, req.SessionID)
	if req.SessionID == "" || err != nil {
		session, err = e.turns.CreateSession(ctx, assistant.Session{
			Scope: req.Scope, ID: req.SessionID, Title: req.Title, Settings: req.Settings, CreatedBy: req.Actor, Visibility: assistant.VisibilityShared,
		})
	}
	if err != nil {
		return assistant.Turn{}, err
	}
	turn, created, err := e.turns.CreateTurn(ctx, assistant.Turn{Cluster: req.Scope.Cluster, SessionID: session.ID, Actor: req.Actor,
		Trigger: req.Trigger, ClientRequestID: req.ClientRequestID, Status: assistant.TurnQueued})
	if err != nil || !created {
		return turn, err
	}
	_, err = e.turns.AppendItem(ctx, assistant.Item{Cluster: req.Scope.Cluster, SessionID: session.ID, ID: "u-" + turn.ID, TurnID: turn.ID,
		Type: assistant.ItemUserMessage, Role: "user", Status: assistant.ItemCompleted, Content: req.Input})
	return turn, err
}

func (e *fakeEngine) Interrupt(ctx context.Context, scope assistant.Scope, _, turnID string) (assistant.Turn, error) {
	return e.turns.RequestCancel(ctx, scope.Cluster, turnID)
}

func (e *fakeEngine) Verbs() http.Handler { return nil }

func setup(t *testing.T, eng engine.Engine) (*Reconciler, client.Client, *agentsv1alpha1.Run) {
	t.Helper()
	agent := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"}}
	c := fakes.Client(agent)
	s := memory.New()
	run, _, err := runs.Create(context.Background(), c, s, fakes.Cluster, runs.Request{
		Agent: agent, Name: "helper-1", Trigger: agentsv1alpha1.RunTriggerSchedule, Input: "do the thing",
		Delivery: &agentsv1alpha1.RunDelivery{Kind: agentsv1alpha1.DeliverySchedule, SourceName: "daily"},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: s, Engine: eng, Key: []byte("test-key")}
	if fe, ok := eng.(*fakeEngine); ok {
		r.Turns = fe.turns
	}
	return r, c, run
}

func reconcileRun(t *testing.T, r *Reconciler, c client.Client, name string) *agentsv1alpha1.Run {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), mcreconcile.Request{ClusterName: fakes.Cluster,
		Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}}); err != nil {
		t.Fatal(err)
	}
	run := &agentsv1alpha1.Run{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: name}, run); err != nil {
		t.Fatal(err)
	}
	return run
}

func TestARunStartsItsTurnOnceAndProjectsIt(t *testing.T) {
	eng := &fakeEngine{turns: assistantmemory.New()}
	r, c, _ := setup(t, eng)
	run := reconcileRun(t, r, c, "helper-1")
	if run.Status.Turn == nil || run.Status.Phase != agentsv1alpha1.RunPhasePending || len(eng.requests) != 1 {
		t.Fatalf("status = %+v, %d starts", run.Status, len(eng.requests))
	}
	req := eng.requests[0]
	if req.Input != "do the thing" || req.ClientRequestID != engine.RunRequestID("helper-1") || req.Scope.OwnerUID != "agent-uid" ||
		req.Trigger != agentsv1alpha1.RunTriggerSchedule || !engine.Background(req.Trigger) {
		t.Errorf("start request = %+v", req)
	}
	if _, ok, _ := r.Store.GetRunInput(context.Background(), fakes.Cluster, "helper-1"); !ok {
		t.Error("the input is gone before the run ended: a retry needs it")
	}

	// The engine ends the turn; the store's turn feed wakes the reconciler,
	// which projects it, and then announces the end.
	turn, err := eng.turns.GetTurn(context.Background(), fakes.Cluster, run.Status.Turn.TurnID)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Unix(1_800_000_000, 0)
	turn.Status, turn.StartedAt, turn.FinishedAt = assistant.TurnCompleted, started, started.Add(3*time.Second)
	turn.Result, _ = json.Marshal("all done")
	turn.Usage = assistant.Usage{InputTokens: 10, OutputTokens: 5, USDMicros: 42}
	if _, err := eng.turns.UpdateTurn(context.Background(), turn); err != nil {
		t.Fatal(err)
	}
	run = reconcileRun(t, r, c, "helper-1")
	if run.Status.Phase != agentsv1alpha1.RunPhaseSucceeded || run.Status.Output != "all done" || run.Status.Usage == nil ||
		run.Status.Usage.DurationMS != 3000 || run.Status.Delivered {
		t.Errorf("projected status = %+v; want it ended, not announced yet", run.Status)
	}
	run = reconcileRun(t, r, c, "helper-1")
	if !run.Status.Delivered || !apimeta.IsStatusConditionTrue(run.Status.Conditions, agentsv1alpha1.ConditionDelivered) {
		t.Errorf("announced status = %+v", run.Status)
	}

	// A reconcile after the end starts nothing.
	reconcileRun(t, r, c, "helper-1")
	if len(eng.requests) != 1 {
		t.Errorf("%d starts", len(eng.requests))
	}
}

func TestARunOfAGoneAgentFails(t *testing.T) {
	r, c, _ := setup(t, nil)
	_ = c.Delete(context.Background(), &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper"}})
	run := reconcileRun(t, r, c, "helper-1")
	if run.Status.Phase != agentsv1alpha1.RunPhaseFailed {
		t.Errorf("phase = %s", run.Status.Phase)
	}
}

func TestRunSessionMapsEdgeWorkspaceToEngine(t *testing.T) {
	agent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"},
		Spec:       agentsv1alpha1.AgentSpec{Runtime: agentsv1alpha1.AgentRuntime{Harness: &agentsv1alpha1.AgentHarnessRuntime{}}},
	}
	c := fakes.Client(agent)
	s := memory.New()
	eng := &fakeEngine{turns: assistantmemory.New()}
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: s, Engine: eng, Turns: eng.turns, Key: []byte("test-key")}

	if _, _, err := runs.Create(context.Background(), c, s, fakes.Cluster, runs.Request{
		Agent:   agent,
		Name:    "helper-ew",
		Trigger: agentsv1alpha1.RunTriggerAPI,
		Input:   "fix upgrade cta",
		Session: &agentsv1alpha1.RunSessionSettings{
			Title:  "Add upgrade CTA",
			Folder: "Factory / railgrid",
			EdgeWorkspace: &agentsv1alpha1.RunEdgeWorkspaceSettings{
				PrimaryFolderID: "railgrid",
				BaseRef:         "main",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, r, c, "helper-ew")

	if len(eng.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(eng.requests))
	}
	req := eng.requests[0]
	var settings map[string]any
	if err := json.Unmarshal(req.Settings, &settings); err != nil {
		t.Fatalf("unmarshal settings: %v (%s)", err, req.Settings)
	}
	if settings["folder"] != "Factory / railgrid" {
		t.Errorf("folder = %v", settings["folder"])
	}
	ew, ok := engine.EdgeWorkspaceFromSettings(req.Settings)
	if !ok {
		t.Fatalf("EdgeWorkspaceFromSettings returned false for %s", req.Settings)
	}
	if ew.PrimaryFolderID != "railgrid" || ew.Mode != "worktree" || ew.BaseRef != "main" {
		t.Errorf("edgeWorkspace = %+v", ew)
	}
}

func TestRunEdgeWorkspaceValidation(t *testing.T) {
	t.Run("non-harness agent rejected", func(t *testing.T) {
		agent := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"}}
		c := fakes.Client(agent)
		s := memory.New()
		eng := &fakeEngine{turns: assistantmemory.New()}
		r := &Reconciler{Manager: fakes.Manager{C: c}, Store: s, Engine: eng, Turns: eng.turns, Key: []byte("test-key")}

		if _, _, err := runs.Create(context.Background(), c, s, fakes.Cluster, runs.Request{
			Agent:   agent,
			Name:    "helper-non-harness-ew",
			Trigger: agentsv1alpha1.RunTriggerAPI,
			Input:   "fix bug",
			Session: &agentsv1alpha1.RunSessionSettings{
				EdgeWorkspace: &agentsv1alpha1.RunEdgeWorkspaceSettings{PrimaryFolderID: "railgrid"},
			},
		}); err != nil {
			t.Fatal(err)
		}
		reconcileRun(t, r, c, "helper-non-harness-ew")

		if len(eng.requests) != 0 {
			t.Fatalf("expected Engine.Start not called, got %d requests", len(eng.requests))
		}
		var got agentsv1alpha1.Run
		if err := c.Get(context.Background(), types.NamespacedName{Name: "helper-non-harness-ew"}, &got); err != nil {
			t.Fatal(err)
		}
		cond := apimeta.FindStatusCondition(got.Status.Conditions, agentsv1alpha1.ConditionTurnStarted)
		if got.Status.Phase != agentsv1alpha1.RunPhaseFailed || cond == nil || cond.Reason != agentsv1alpha1.ReasonInvalidSpec {
			t.Fatalf("run status = phase:%s cond:%+v msg:%s, want Failed/InvalidSpec", got.Status.Phase, cond, got.Status.Message)
		}
	})

	t.Run("repository and edgeWorkspace rejected", func(t *testing.T) {
		agent := &agentsv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"},
			Spec:       agentsv1alpha1.AgentSpec{Runtime: agentsv1alpha1.AgentRuntime{Harness: &agentsv1alpha1.AgentHarnessRuntime{}}},
		}
		c := fakes.Client(agent)
		s := memory.New()
		eng := &fakeEngine{turns: assistantmemory.New()}
		r := &Reconciler{Manager: fakes.Manager{C: c}, Store: s, Engine: eng, Turns: eng.turns, Key: []byte("test-key")}

		if _, _, err := runs.Create(context.Background(), c, s, fakes.Cluster, runs.Request{
			Agent:      agent,
			Name:       "helper-repo-ew",
			Trigger:    agentsv1alpha1.RunTriggerAPI,
			Input:      "fix bug",
			Repository: &agentsv1alpha1.RunRepository{RepositoryRef: "railgrid"},
			Session: &agentsv1alpha1.RunSessionSettings{
				EdgeWorkspace: &agentsv1alpha1.RunEdgeWorkspaceSettings{PrimaryFolderID: "railgrid"},
			},
		}); err != nil {
			t.Fatal(err)
		}
		reconcileRun(t, r, c, "helper-repo-ew")

		if len(eng.requests) != 0 {
			t.Fatalf("expected Engine.Start not called, got %d requests", len(eng.requests))
		}
		var got agentsv1alpha1.Run
		if err := c.Get(context.Background(), types.NamespacedName{Name: "helper-repo-ew"}, &got); err != nil {
			t.Fatal(err)
		}
		cond := apimeta.FindStatusCondition(got.Status.Conditions, agentsv1alpha1.ConditionTurnStarted)
		if got.Status.Phase != agentsv1alpha1.RunPhaseFailed || cond == nil || cond.Reason != agentsv1alpha1.ReasonInvalidSpec {
			t.Fatalf("run status = phase:%s cond:%+v msg:%s, want Failed/InvalidSpec", got.Status.Phase, cond, got.Status.Message)
		}
	})
}

func TestRunSessionMapsTitleFolderAndProjectToEngine(t *testing.T) {
	agent := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"}}
	c := fakes.Client(agent)
	s := memory.New()
	eng := &fakeEngine{turns: assistantmemory.New()}
	r := &Reconciler{Manager: fakes.Manager{C: c}, Store: s, Engine: eng, Turns: eng.turns, Key: []byte("test-key")}

	if _, _, err := runs.Create(context.Background(), c, s, fakes.Cluster, runs.Request{
		Agent:   agent,
		Name:    "helper-folder",
		Trigger: agentsv1alpha1.RunTriggerAPI,
		Input:   "long boilerplate prompt line\nmore lines",
		Session: &agentsv1alpha1.RunSessionSettings{Title: "Implement: Dark mode", Folder: "Factory / Web"},
	}); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, r, c, "helper-folder")

	longFirstLine := strings.Repeat("x", 150) + "\nsecond line"
	if _, _, err := runs.Create(context.Background(), c, s, fakes.Cluster, runs.Request{
		Agent:   agent,
		Name:    "helper-project",
		Trigger: agentsv1alpha1.RunTriggerAPI,
		Input:   longFirstLine,
		Session: &agentsv1alpha1.RunSessionSettings{Project: "todo-app"},
	}); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, r, c, "helper-project")

	if len(eng.requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(eng.requests))
	}
	folderReq := eng.requests[0]
	if folderReq.Title != "Implement: Dark mode" {
		t.Errorf("folder title = %q", folderReq.Title)
	}
	var folderSettings map[string]any
	if err := json.Unmarshal(folderReq.Settings, &folderSettings); err != nil || folderSettings["folder"] != "Factory / Web" {
		t.Errorf("folder settings = %s, err=%v", folderReq.Settings, err)
	}

	projReq := eng.requests[1]
	if projReq.Title != strings.Repeat("x", 120) {
		t.Errorf("fallback title len = %d (%q), want 120", len(projReq.Title), projReq.Title)
	}
	var projSettings map[string]any
	if err := json.Unmarshal(projReq.Settings, &projSettings); err != nil || projSettings["project"] != "todo-app" {
		t.Errorf("project settings = %s, err=%v", projReq.Settings, err)
	}
	projectsSlice, _ := projSettings["projects"].([]any)
	if len(projectsSlice) != 1 || projectsSlice[0] != "todo-app" {
		t.Errorf("project settings projects = %+v", projSettings["projects"])
	}

	cjk200 := strings.Repeat("漢", engine.MaxSessionTitleRunes)
	if _, _, err := runs.Create(context.Background(), c, s, fakes.Cluster, runs.Request{
		Agent:   agent,
		Name:    "helper-cjk-explicit",
		Trigger: agentsv1alpha1.RunTriggerAPI,
		Input:   "ignored prompt",
		Session: &agentsv1alpha1.RunSessionSettings{Title: cjk200},
	}); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, r, c, "helper-cjk-explicit")

	cjkFallback := strings.Repeat("漢", 150) + "\nsecond line"
	if _, _, err := runs.Create(context.Background(), c, s, fakes.Cluster, runs.Request{
		Agent:   agent,
		Name:    "helper-cjk-fallback",
		Trigger: agentsv1alpha1.RunTriggerAPI,
		Input:   cjkFallback,
	}); err != nil {
		t.Fatal(err)
	}
	reconcileRun(t, r, c, "helper-cjk-fallback")

	if len(eng.requests) != 4 {
		t.Fatalf("requests = %d, want 4", len(eng.requests))
	}
	if got := eng.requests[2].Title; got != cjk200 {
		t.Errorf("explicit CJK title bytes = %d, want %d (200 runes)", len(got), len(cjk200))
	}
	wantFallback := strings.Repeat("漢", 120)
	if got := eng.requests[3].Title; got != wantFallback {
		t.Errorf("fallback CJK title bytes = %d, want %d (120 runes)", len(got), len(wantFallback))
	}
}

func TestRunSessionHiddenDefaultsAndOverrides(t *testing.T) {
	ctx := context.Background()
	boolPtr := func(v bool) *bool { return &v }
	cases := []struct {
		name       string
		trigger    string
		session    *agentsv1alpha1.RunSessionSettings
		wantHidden bool
	}{
		{
			name:       "unplaced api run defaults hidden",
			trigger:    agentsv1alpha1.RunTriggerAPI,
			wantHidden: true,
		},
		{
			name:       "unplaced delegation run defaults hidden",
			trigger:    agentsv1alpha1.RunTriggerDelegation,
			wantHidden: true,
		},
		{
			name:       "api run with folder defaults visible",
			trigger:    agentsv1alpha1.RunTriggerAPI,
			session:    &agentsv1alpha1.RunSessionSettings{Folder: "factory"},
			wantHidden: false,
		},
		{
			name:       "api run with project defaults visible",
			trigger:    agentsv1alpha1.RunTriggerAPI,
			session:    &agentsv1alpha1.RunSessionSettings{Project: "todo-app"},
			wantHidden: false,
		},
		{
			name:       "api run with edgeWorkspace defaults visible",
			trigger:    agentsv1alpha1.RunTriggerAPI,
			session:    &agentsv1alpha1.RunSessionSettings{EdgeWorkspace: &agentsv1alpha1.RunEdgeWorkspaceSettings{PrimaryFolderID: "railgrid"}},
			wantHidden: false,
		},
		{
			name:       "unplaced schedule run defaults visible",
			trigger:    agentsv1alpha1.RunTriggerSchedule,
			wantHidden: false,
		},
		{
			name:       "unplaced event run defaults visible",
			trigger:    agentsv1alpha1.RunTriggerEvent,
			wantHidden: false,
		},
		{
			name:       "explicit hidden=false overrides unplaced api default",
			trigger:    agentsv1alpha1.RunTriggerAPI,
			session:    &agentsv1alpha1.RunSessionSettings{Hidden: boolPtr(false)},
			wantHidden: false,
		},
		{
			name:       "explicit hidden=true overrides schedule default",
			trigger:    agentsv1alpha1.RunTriggerSchedule,
			session:    &agentsv1alpha1.RunSessionSettings{Hidden: boolPtr(true)},
			wantHidden: true,
		},
		{
			name:       "explicit hidden=true overrides folder default",
			trigger:    agentsv1alpha1.RunTriggerAPI,
			session:    &agentsv1alpha1.RunSessionSettings{Folder: "factory", Hidden: boolPtr(true)},
			wantHidden: true,
		},
		{
			name:       "explicit hidden=true overrides edgeWorkspace default",
			trigger:    agentsv1alpha1.RunTriggerAPI,
			session:    &agentsv1alpha1.RunSessionSettings{EdgeWorkspace: &agentsv1alpha1.RunEdgeWorkspaceSettings{PrimaryFolderID: "railgrid"}, Hidden: boolPtr(true)},
			wantHidden: true,
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runtime := agentsv1alpha1.AgentRuntime{}
			if tc.session != nil && tc.session.EdgeWorkspace != nil {
				runtime.Harness = &agentsv1alpha1.AgentHarnessRuntime{}
			}
			agent := &agentsv1alpha1.Agent{
				ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"},
				Spec:       agentsv1alpha1.AgentSpec{Runtime: runtime},
			}
			c := fakes.Client(agent)
			s := memory.New()
			eng := &fakeEngine{turns: assistantmemory.New()}
			r := &Reconciler{Manager: fakes.Manager{C: c}, Store: s, Engine: eng, Turns: eng.turns, Key: []byte("test-key")}
			runName := "helper-hidden-" + string(rune('a'+i))
			if _, _, err := runs.Create(ctx, c, s, fakes.Cluster, runs.Request{
				Agent:   agent,
				Name:    runName,
				Trigger: tc.trigger,
				Input:   "do something",
				Session: tc.session,
			}); err != nil {
				t.Fatal(err)
			}
			reconcileRun(t, r, c, runName)
			if len(eng.requests) != 1 {
				t.Fatalf("requests = %d, want 1", len(eng.requests))
			}
			var settings map[string]any
			if len(eng.requests[0].Settings) > 0 {
				if err := json.Unmarshal(eng.requests[0].Settings, &settings); err != nil {
					t.Fatalf("unmarshal settings %s: %v", eng.requests[0].Settings, err)
				}
			}
			gotHidden, _ := settings["hidden"].(bool)
			if gotHidden != tc.wantHidden {
				t.Errorf("hidden = %v (settings=%s), want %v", gotHidden, eng.requests[0].Settings, tc.wantHidden)
			}
			if !tc.wantHidden {
				if _, exists := settings["hidden"]; exists {
					t.Errorf("expected hidden key omitted when false, got settings=%s", eng.requests[0].Settings)
				}
			}
		})
	}
}

func TestRunSessionModelEffortConfigAndReuseWorkspaceKey(t *testing.T) {
	run := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{Name: "r-sub"},
		Spec: agentsv1alpha1.RunSpec{
			AgentRef: "dev-agy",
			Session: &agentsv1alpha1.RunSessionSettings{
				Kind:            "subagent",
				ParentSessionID: "s-parent",
				Visibility:      "private",
				Owner:           "alice",
				Model:           "claude-sonnet-4-6",
				ReasoningEffort: "high",
				ConfigOptions:   map[string]string{"mode": "review"},
				EdgeWorkspace: &agentsv1alpha1.RunEdgeWorkspaceSettings{
					PrimaryFolderID:   "providers",
					Mode:              "worktree",
					ReuseWorkspaceKey: "ws-impl-1",
				},
				Subagent: &agentsv1alpha1.RunSubagentSettings{
					GroupID:     "g-1",
					KindLabel:   "Delegated",
					Addon:       "sample",
					Role:        "Reviewer",
					RoleKind:    "reviewer",
					ContextMode: "artifacts-only",
					Summary:     "Check diff",
				},
			},
		},
	}
	_, raw, vis, owner, model := runSession(run)
	if model != "claude-sonnet-4-6" || vis != assistant.VisibilityPrivate || owner != "alice" {
		t.Fatalf("unexpected runSession return: model=%q vis=%q owner=%q", model, vis, owner)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal settings: %v", err)
	}
	if got["reasoningEffort"] != "high" {
		t.Fatalf("reasoningEffort = %v, want high", got["reasoningEffort"])
	}
	byModel, _ := got["reasoningEffortByModel"].(map[string]any)
	if byModel["claude-sonnet-4-6"] != "high" {
		t.Fatalf("reasoningEffortByModel = %v", byModel)
	}
	cfgOpts, _ := got["configOptions"].(map[string]any)
	if cfgOpts["mode"] != "review" {
		t.Fatalf("configOptions = %v", cfgOpts)
	}
	ew, _ := got[engine.EdgeWorkspaceSettingKey].(map[string]any)
	if ew["reuseWorkspaceKey"] != "ws-impl-1" {
		t.Fatalf("edgeWorkspace = %v", ew)
	}
	sub, _ := got["subagent"].(map[string]any)
	if sub["model"] != "claude-sonnet-4-6" || sub["summary"] != "Check diff" {
		t.Fatalf("subagent = %v", sub)
	}
}

// A wake turn's trigger (AddonEvent) is agents/{name}/wake's to start on a
// session, never a Run's: a Run claiming it would run unattended with a chat
// turn's tools and without a background turn's gates.
func TestRunControllerRejectsAddonEventTrigger(t *testing.T) {
	ctx := context.Background()
	eng := &fakeEngine{turns: assistantmemory.New(), key: []byte("run-controller-test-key-32-byte!")}
	r, c, _ := setup(t, eng)

	run := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "r-addon-event",
			Annotations: map[string]string{agentsv1alpha1.RunInputAnnotation: agentsv1alpha1.RunInputStored},
		},
		Spec: agentsv1alpha1.RunSpec{AgentRef: "helper", Trigger: agentsv1alpha1.RunTriggerAddonEvent},
	}
	if err := c.Create(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := r.Store.PutRunInput(ctx, fakes.Cluster, run.Name, "wake yourself"); err != nil {
		t.Fatal(err)
	}
	_ = reconcileRun(t, r, c, run.Name) // first reconcile attaches finalizer + ownerRef
	got := reconcileRun(t, r, c, run.Name)
	cond := apimeta.FindStatusCondition(got.Status.Conditions, agentsv1alpha1.ConditionTurnStarted)
	if got.Status.Phase != agentsv1alpha1.RunPhaseFailed || cond == nil || cond.Reason != agentsv1alpha1.ReasonInvalidSpec {
		t.Fatalf("expected AddonEvent run Failed/InvalidSpec, got phase %s cond %+v msg %q", got.Status.Phase, cond, got.Status.Message)
	}
	if len(eng.requests) != 0 {
		t.Fatalf("expected engine.Start NOT to be called, got %d requests", len(eng.requests))
	}
}

func TestRunControllerRejectsUnauthorizedSubagentAndMixedSession(t *testing.T) {
	ctx := context.Background()
	eng := &fakeEngine{turns: assistantmemory.New(), key: []byte("run-controller-test-key-32-byte!")}
	r, c, _ := setup(t, eng)

	// Hand-created subagent Run without HMAC signature annotation fails closed.
	unauthRun := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "r-unauth-sub",
			Annotations: map[string]string{agentsv1alpha1.RunInputAnnotation: agentsv1alpha1.RunInputStored},
		},
		Spec: agentsv1alpha1.RunSpec{
			AgentRef: "helper",
			Trigger:  agentsv1alpha1.RunTriggerAPI,
			Session: &agentsv1alpha1.RunSessionSettings{
				Kind:            "subagent",
				ParentSessionID: "s-alice",
				Visibility:      "private",
				Owner:           "alice",
				Subagent: &agentsv1alpha1.RunSubagentSettings{
					GroupID: "g-1", KindLabel: "Delegated", Addon: "sample", Role: "Worker", RoleKind: "worker", ContextMode: "parent-snapshot",
				},
			},
		},
	}
	if err := c.Create(ctx, unauthRun); err != nil {
		t.Fatal(err)
	}
	if err := r.Store.PutRunInput(ctx, fakes.Cluster, unauthRun.Name, "steal"); err != nil {
		t.Fatal(err)
	}
	_ = reconcileRun(t, r, c, unauthRun.Name) // first reconcile attaches finalizer + ownerRef
	got := reconcileRun(t, r, c, unauthRun.Name)
	if got.Status.Phase != agentsv1alpha1.RunPhaseFailed {
		t.Fatalf("expected unauthorized subagent run Failed, got %s", got.Status.Phase)
	}
	if len(eng.requests) != 0 {
		t.Fatalf("expected engine.Start NOT to be called, got %d requests", len(eng.requests))
	}

	// Mixing sessionId and session settings fails closed.
	mixedRun := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "r-mixed",
			Annotations: map[string]string{agentsv1alpha1.RunInputAnnotation: agentsv1alpha1.RunInputStored},
		},
		Spec: agentsv1alpha1.RunSpec{
			AgentRef:  "helper",
			Trigger:   agentsv1alpha1.RunTriggerAPI,
			SessionID: "s-existing",
			Session:   &agentsv1alpha1.RunSessionSettings{Owner: "alice"},
		},
	}
	if err := c.Create(ctx, mixedRun); err != nil {
		t.Fatal(err)
	}
	if err := r.Store.PutRunInput(ctx, fakes.Cluster, mixedRun.Name, "hi"); err != nil {
		t.Fatal(err)
	}
	_ = reconcileRun(t, r, c, mixedRun.Name) // first reconcile attaches finalizer + ownerRef
	got = reconcileRun(t, r, c, mixedRun.Name)
	if got.Status.Phase != agentsv1alpha1.RunPhaseFailed {
		t.Fatalf("expected mixed sessionId+session run Failed, got %s", got.Status.Phase)
	}
}

func TestScheduleRunAndRetryAllowSessionSettings(t *testing.T) {
	ctx := context.Background()
	eng := &fakeEngine{turns: assistantmemory.New(), key: []byte("run-controller-test-key-32-byte!")}
	r, c, _ := setup(t, eng)

	// 1. Schedule Run with both SessionID and Spec.Session (including Model) succeeds on attempt 1.
	schedRun := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "r-sched-sess",
			Annotations: map[string]string{agentsv1alpha1.RunInputAnnotation: agentsv1alpha1.RunInputStored},
		},
		Spec: agentsv1alpha1.RunSpec{
			AgentRef:  "helper",
			Trigger:   agentsv1alpha1.RunTriggerSchedule,
			SessionID: "schedule-uid-1",
			Delivery:  &agentsv1alpha1.RunDelivery{Kind: agentsv1alpha1.DeliverySchedule, SourceName: "daily"},
			Session:   &agentsv1alpha1.RunSessionSettings{Title: "Daily", Model: "claude-sonnet-4-6"},
		},
	}
	if err := c.Create(ctx, schedRun); err != nil {
		t.Fatal(err)
	}
	if err := r.Store.PutRunInput(ctx, fakes.Cluster, schedRun.Name, "report"); err != nil {
		t.Fatal(err)
	}
	// Note: helper agent in setup() is Model runtime; update to Harness so Session.Model validates.
	var ag agentsv1alpha1.Agent
	if err := c.Get(ctx, client.ObjectKey{Name: "helper"}, &ag); err != nil {
		t.Fatal(err)
	}
	ag.Spec.Runtime = agentsv1alpha1.AgentRuntime{
		Type: agentsv1alpha1.RuntimeHarness,
		Harness: &agentsv1alpha1.AgentHarnessRuntime{
			EdgeRef: agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "dev"},
			Harness: agentsv1alpha1.HarnessClaude,
		},
	}
	if err := c.Update(ctx, &ag); err != nil {
		t.Fatal(err)
	}
	_ = reconcileRun(t, r, c, schedRun.Name)
	got := reconcileRun(t, r, c, schedRun.Name)
	if got.Status.Phase == agentsv1alpha1.RunPhaseFailed {
		t.Fatalf("expected schedule run with sessionId+session to succeed, got Failed: %s", got.Status.Message)
	}
	if len(eng.requests) == 0 || eng.requests[0].Model != "claude-sonnet-4-6" {
		t.Fatalf("expected schedule run to preserve session.model, got %+v", eng.requests)
	}

	// 2. Retry (attempt 2) on a Run with Spec.Session != nil and empty Spec.SessionID succeeds.
	retryRun := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "r-retry-sess",
			Annotations: map[string]string{agentsv1alpha1.RunInputAnnotation: agentsv1alpha1.RunInputStored},
		},
		Spec: agentsv1alpha1.RunSpec{
			AgentRef: "helper",
			Trigger:  agentsv1alpha1.RunTriggerAPI,
			Session:  &agentsv1alpha1.RunSessionSettings{Title: "Retry Test", Model: "claude-sonnet-4-6"},
		},
	}
	if err := c.Create(ctx, retryRun); err != nil {
		t.Fatal(err)
	}
	if err := r.Store.PutRunInput(ctx, fakes.Cluster, retryRun.Name, "hello"); err != nil {
		t.Fatal(err)
	}
	_ = reconcileRun(t, r, c, retryRun.Name)
	prevReqs := len(eng.requests)
	var latest agentsv1alpha1.Run
	_ = c.Get(ctx, client.ObjectKey{Name: retryRun.Name}, &latest)
	if _, err := r.start(ctx, c, fakes.Cluster, &latest, &ag, 2, "s-from-attempt-1"); err != nil {
		t.Fatalf("expected retry attempt 2 with spec.session to succeed, got %v", err)
	}
	if len(eng.requests) != prevReqs+1 || eng.requests[len(eng.requests)-1].SessionID != "s-from-attempt-1" {
		t.Fatalf("expected retry start request on s-from-attempt-1, got %+v", eng.requests[prevReqs:])
	}
}

func TestSubagentAuthReplayAndInputStored(t *testing.T) {
	ctx := context.Background()
	eng := &fakeEngine{turns: assistantmemory.New(), key: []byte("test-signing-key-32-bytes-long!!")}
	r, c, _ := setup(t, eng)
	var ag agentsv1alpha1.Agent
	if err := c.Get(ctx, client.ObjectKey{Name: "helper"}, &ag); err != nil {
		t.Fatal(err)
	}
	subSpec := &agentsv1alpha1.RunSessionSettings{
		Kind: "subagent", ParentSessionID: "s-parent", ParentAgentRef: "helper", Owner: "alice", Visibility: "private",
		Subagent: &agentsv1alpha1.RunSubagentSettings{
			GroupID: "g-1", KindLabel: "Coord", Addon: "coord", Role: "Impl", RoleKind: "worker", ContextMode: "artifacts-only",
		},
	}
	validRun := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{
			Name: "r-sub-orig", UID: types.UID("uid-orig"),
			Annotations: map[string]string{agentsv1alpha1.RunInputAnnotation: agentsv1alpha1.RunInputStored},
		},
		Spec: agentsv1alpha1.RunSpec{AgentRef: "helper", Trigger: agentsv1alpha1.RunTriggerAPI, Session: subSpec},
	}
	origSig := engine.ComputeSubagentAuthSignature(eng.key, engine.SubagentAuthTuple{
		Cluster: fakes.Cluster, AgentUID: string(ag.UID), RunName: validRun.Name, RunUID: string(validRun.UID),
		ParentAgent: "helper", ParentSessionID: "s-parent", Owner: "alice", Visibility: "private",
		GroupID: "g-1", ContextMode: "artifacts-only",
	})
	validRun.Annotations[engine.RunSubagentAuthAnnotation] = origSig
	if err := c.Create(ctx, validRun); err != nil {
		t.Fatal(err)
	}
	if err := r.Store.PutRunInput(ctx, fakes.Cluster, validRun.Name, "do work"); err != nil {
		t.Fatal(err)
	}
	_ = reconcileRun(t, r, c, validRun.Name)
	gotValid := reconcileRun(t, r, c, validRun.Name)
	if gotValid.Status.Phase == agentsv1alpha1.RunPhaseFailed {
		t.Fatalf("expected valid signed subagent Run to succeed, got Failed: %s", gotValid.Status.Message)
	}

	// 1. Replaying origSig onto a different Run name/UID fails.
	replayRun := validRun.DeepCopy()
	replayRun.ResourceVersion = ""
	replayRun.Name = "r-sub-replay"
	replayRun.UID = types.UID("uid-replay")
	if err := c.Create(ctx, replayRun); err != nil {
		t.Fatal(err)
	}
	if err := r.Store.PutRunInput(ctx, fakes.Cluster, replayRun.Name, "evil"); err != nil {
		t.Fatal(err)
	}
	_ = reconcileRun(t, r, c, replayRun.Name)
	gotReplay := reconcileRun(t, r, c, replayRun.Name)
	if gotReplay.Status.Phase != agentsv1alpha1.RunPhaseFailed {
		t.Fatalf("expected replayed subagent Run to fail, got %s (%s)", gotReplay.Status.Phase, gotReplay.Status.Message)
	}

	// 2. Direct subagent Run without RunInputStored fails even with a valid signature.
	noInputRun := validRun.DeepCopy()
	noInputRun.ResourceVersion = ""
	noInputRun.Name = "r-sub-preview"
	noInputRun.UID = types.UID("uid-preview")
	noInputRun.Annotations = map[string]string{
		engine.RunSubagentAuthAnnotation: engine.ComputeSubagentAuthSignature(eng.key, engine.SubagentAuthTuple{
			Cluster: fakes.Cluster, AgentUID: string(ag.UID), RunName: noInputRun.Name, RunUID: string(noInputRun.UID),
			ParentAgent: "helper", ParentSessionID: "s-parent", Owner: "alice", Visibility: "private",
			GroupID: "g-1", ContextMode: "artifacts-only",
		}),
	}
	noInputRun.Spec.InputPreview = "smuggled preview"
	if err := c.Create(ctx, noInputRun); err != nil {
		t.Fatal(err)
	}
	_ = reconcileRun(t, r, c, noInputRun.Name)
	gotPreview := reconcileRun(t, r, c, noInputRun.Name)
	if gotPreview.Status.Phase != agentsv1alpha1.RunPhaseFailed {
		t.Fatalf("expected direct-CR subagent Run without stored input to fail, got %s (%s)", gotPreview.Status.Phase, gotPreview.Status.Message)
	}

	// 3. Escalating contextMode from artifacts-only -> parent-snapshot invalidates origSig.
	escalatedRun := validRun.DeepCopy()
	escalatedRun.ResourceVersion = ""
	escalatedRun.Name = "r-sub-escalate"
	escalatedSpec := *subSpec
	escSub := *subSpec.Subagent
	escSub.ContextMode = "parent-snapshot"
	escalatedSpec.Subagent = &escSub
	escalatedRun.Spec.Session = &escalatedSpec
	escalatedRun.UID = types.UID("uid-orig")
	if err := c.Create(ctx, escalatedRun); err != nil {
		t.Fatal(err)
	}
	if err := r.Store.PutRunInput(ctx, fakes.Cluster, escalatedRun.Name, "exfil"); err != nil {
		t.Fatal(err)
	}
	_ = reconcileRun(t, r, c, escalatedRun.Name)
	gotEsc := reconcileRun(t, r, c, escalatedRun.Name)
	if gotEsc.Status.Phase != agentsv1alpha1.RunPhaseFailed {
		t.Fatalf("expected escalated contextMode subagent Run to fail, got %s (%s)", gotEsc.Status.Phase, gotEsc.Status.Message)
	}
}
