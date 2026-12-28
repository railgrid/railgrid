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
	"slices"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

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
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

type recordingModelIdentities struct {
	mu         sync.Mutex
	usedModels []string
}

func (r *recordingModelIdentities) Mint(context.Context, string, client.Object) (string, time.Time, error) {
	return "token", time.Now().Add(time.Hour), nil
}

func (r *recordingModelIdentities) CanUse(_ context.Context, _ string, _ client.Object, gr schema.GroupResource, name string) (bool, error) {
	if gr.Group == aiv1alpha1.SchemeGroupVersion.Group && gr.Resource == "models" {
		r.mu.Lock()
		r.usedModels = append(r.usedModels, name)
		r.mu.Unlock()
	}
	return true, nil
}

func testModelSessionAdapter(t *testing.T, identities *recordingModelIdentities) *Adapter {
	t.Helper()
	agentObj := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"},
		Spec: agentsv1alpha1.AgentSpec{
			DisplayName: "Helper",
			Runtime: agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeModel,
				Model: &agentsv1alpha1.AgentModelRuntime{
					ModelRef:   agentsv1alpha1.LocalObjectReference{Name: "gpt-primary"},
					Background: &agentsv1alpha1.LocalObjectReference{Name: "gpt-mini"},
					Fallbacks:  []agentsv1alpha1.LocalObjectReference{{Name: "claude-sonnet"}},
				},
			},
		},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "api-key", Namespace: "default"},
		Data:       map[string][]byte{"apiKey": []byte("sk-test")},
	}
	openaiProvider := &aiv1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "openai"},
		Spec: aiv1alpha1.ModelProviderSpec{
			Type:      aiv1alpha1.ModelProviderOpenAI,
			SecretRef: &aiv1alpha1.SecretKeyRef{Name: "api-key"},
		},
	}
	anthropicProvider := &aiv1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "anthropic"},
		Spec: aiv1alpha1.ModelProviderSpec{
			Type:      aiv1alpha1.ModelProviderAnthropic,
			SecretRef: &aiv1alpha1.SecretKeyRef{Name: "api-key"},
		},
	}
	primary := &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "gpt-primary"},
		Spec: aiv1alpha1.ModelSpec{
			ProviderRef:     aiv1alpha1.LocalObjectReference{Name: "openai"},
			Model:           "gpt-5.2",
			ReasoningEffort: "medium",
		},
	}
	mini := &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "gpt-mini"},
		Spec: aiv1alpha1.ModelSpec{
			ProviderRef: aiv1alpha1.LocalObjectReference{Name: "openai"},
			Model:       "gpt-5-mini",
		},
	}
	sonnet := &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "claude-sonnet"},
		Spec: aiv1alpha1.ModelSpec{
			ProviderRef:     aiv1alpha1.LocalObjectReference{Name: "anthropic"},
			Model:           "claude-sonnet-4-6",
			ReasoningEffort: "low",
		},
	}
	ungranted := &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "other-model"},
		Spec: aiv1alpha1.ModelSpec{
			ProviderRef: aiv1alpha1.LocalObjectReference{Name: "openai"},
			Model:       "gpt-5",
		},
	}

	c := fakes.Client(agentObj, secret, openaiProvider, anthropicProvider, primary, mini, sonnet, ungranted)
	mgr := fakes.Manager{C: c}
	hooks := &Hooks{Clusters: mgr, Identities: identities, Store: storememory.New()}
	adapter, err := New(Options{
		Hooks:    hooks,
		Store:    assistantmemory.New(),
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatalf("New adapter: %v", err)
	}
	return adapter
}

func TestAdapterPrepareSessionModelAndReasoningOverrides(t *testing.T) {
	ctx := context.Background()
	scope := assistant.Scope{Cluster: "root:ws", Owner: "helper", OwnerUID: "agent-uid"}

	t.Run("interactive turn honors allowed session model and per-model effort override", func(t *testing.T) {
		id := &recordingModelIdentities{}
		adapter := testModelSessionAdapter(t, id)
		settingsRaw, _ := json.Marshal(map[string]any{
			"reasoningEffortByModel": map[string]string{
				"claude-sonnet": "max",
				"gpt-primary":   "xhigh",
			},
		})
		plan, err := adapter.prepare(ctx, assistantengine.TurnContext{
			Session: assistant.Session{ID: "s1", Scope: scope, Model: "claude-sonnet", Settings: settingsRaw},
			Turn:    assistant.Turn{ID: "t1", Trigger: ""},
		})
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
		if plan.Model != "claude-sonnet" {
			t.Fatalf("plan.Model = %q, want claude-sonnet", plan.Model)
		}
		if slices.Contains(plan.Fallbacks, "claude-sonnet") {
			t.Fatalf("fallbacks %v should not duplicate overridden active model", plan.Fallbacks)
		}
		if !slices.Contains(id.usedModels, "claude-sonnet") {
			t.Fatalf("expected live CanUse check for overridden model claude-sonnet, got %v", id.usedModels)
		}
		resolved, err := plan.Resolve(ctx, plan.Model)
		if err != nil {
			t.Fatalf("resolve: %v", err)
		}
		if resolved.ReasoningEffort != "max" {
			t.Fatalf("ReasoningEffort = %q, want max", resolved.ReasoningEffort)
		}
	})

	t.Run("interactive turn selects background model when listed on agent spec and rejects unconfigured models", func(t *testing.T) {
		id := &recordingModelIdentities{}
		adapter := testModelSessionAdapter(t, id)
		plan, err := adapter.prepare(ctx, assistantengine.TurnContext{
			Session: assistant.Session{ID: "s2", Scope: scope, Model: "gpt-mini"},
			Turn:    assistant.Turn{ID: "t2", Trigger: ""},
		})
		if err != nil {
			t.Fatalf("prepare background override: %v", err)
		}
		if plan.Model != "gpt-mini" {
			t.Fatalf("plan.Model = %q, want gpt-mini", plan.Model)
		}

		planUnconfigured, err := adapter.prepare(ctx, assistantengine.TurnContext{
			Session: assistant.Session{ID: "s3", Scope: scope, Model: "other-model"},
			Turn:    assistant.Turn{ID: "t3", Trigger: ""},
		})
		if err != nil {
			t.Fatalf("prepare unconfigured override: %v", err)
		}
		if planUnconfigured.Model != "gpt-primary" {
			t.Fatalf("unconfigured override plan.Model = %q, want gpt-primary", planUnconfigured.Model)
		}
	})

	t.Run("interactive turn falls back to Model CR reasoningEffort when unset or invalid and ignores session overrides on unattended turns", func(t *testing.T) {
		id := &recordingModelIdentities{}
		adapter := testModelSessionAdapter(t, id)
		invalidRaw, _ := json.Marshal(map[string]any{
			"reasoningEffortByModel": map[string]string{
				"gpt-primary": "INVALID!!",
				"gpt-mini":    "high",
			},
		})
		planChat, err := adapter.prepare(ctx, assistantengine.TurnContext{
			Session: assistant.Session{ID: "s4", Scope: scope, Settings: invalidRaw},
			Turn:    assistant.Turn{ID: "t4", Trigger: ""},
		})
		if err != nil {
			t.Fatalf("prepare chat: %v", err)
		}
		resolvedChat, err := planChat.Resolve(ctx, planChat.Model)
		if err != nil {
			t.Fatalf("resolve chat: %v", err)
		}
		if resolvedChat.ReasoningEffort != "medium" {
			t.Fatalf("invalid override should fall back to Model default medium, got %q", resolvedChat.ReasoningEffort)
		}

		validRaw, _ := json.Marshal(map[string]any{
			"reasoningEffortByModel": map[string]string{
				"gpt-mini": "high",
			},
		})
		planSchedule, err := adapter.prepare(ctx, assistantengine.TurnContext{
			Session: assistant.Session{ID: "s5", Scope: scope, Model: "claude-sonnet", Settings: validRaw},
			Turn:    assistant.Turn{ID: "t5", Trigger: "schedule"},
		})
		if err != nil {
			t.Fatalf("prepare schedule: %v", err)
		}
		if planSchedule.Model != "gpt-mini" {
			t.Fatalf("schedule plan.Model = %q, want gpt-mini", planSchedule.Model)
		}
		resolvedSchedule, err := planSchedule.Resolve(ctx, planSchedule.Model)
		if err != nil {
			t.Fatalf("resolve schedule: %v", err)
		}
		if resolvedSchedule.ReasoningEffort != "" {
			t.Fatalf("schedule turn should ignore session effort override, got %q", resolvedSchedule.ReasoningEffort)
		}
	})
}

func TestAdapterPrepareHarnessSessionModelAndReasoningOverrides(t *testing.T) {
	ctx := context.Background()
	scope := assistant.Scope{Cluster: "root:ws", Owner: "coder", OwnerUID: "agent-uid"}

	agentObj := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "coder", UID: "agent-uid"},
		Spec: agentsv1alpha1.AgentSpec{
			DisplayName: "Coder",
			Runtime: agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeHarness,
				Harness: &agentsv1alpha1.AgentHarnessRuntime{
					EdgeRef:         agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
					Harness:         agentsv1alpha1.HarnessAntigravity,
					DefaultModel:    "gemini-4-hydrogen",
					BackgroundModel: "gemini-4-carbon",
				},
			},
		},
	}

	id := &recordingModelIdentities{}
	// Host-auth harness requires no Model or ModelProvider CRs at all.
	c := fakes.Client(agentObj)
	hooks := &Hooks{Clusters: fakes.Manager{C: c}, Identities: id, Store: storememory.New()}
	adapter, err := New(Options{
		Hooks:    hooks,
		Store:    assistantmemory.New(),
		KCP:      &rest.Config{Host: "https://kcp.example"},
		Runtimes: map[string]runtime.Runtime{harnessruntime.Name: harnessruntime.New(harnessruntime.Options{})},
	})
	if err != nil {
		t.Fatalf("New adapter: %v", err)
	}

	settingsRaw, _ := json.Marshal(map[string]any{
		"reasoningEffortByModel": map[string]string{
			"gemini-4-neon": "xhigh",
		},
	})
	plan, err := adapter.prepare(ctx, assistantengine.TurnContext{
		Session: assistant.Session{ID: "s1", Scope: scope, Model: "gemini-4-neon", Settings: settingsRaw},
		Turn:    assistant.Turn{ID: "t1", Trigger: ""},
	})
	if err != nil {
		t.Fatalf("prepare interactive harness: %v", err)
	}
	if plan.Model != "gemini-4-neon" {
		t.Fatalf("plan.Model = %q, want gemini-4-neon", plan.Model)
	}
	cfg, ok := plan.RuntimeConfig.(harnessruntime.Config)
	if !ok || cfg.ReasoningEffort != "xhigh" || cfg.Edge.Harness != "antigravity" {
		t.Fatalf("RuntimeConfig = %+v, want ReasoningEffort=xhigh Harness=antigravity", cfg)
	}
	if len(id.usedModels) != 0 {
		t.Fatalf("host-auth harness should not check Model CR CanUse, got %v", id.usedModels)
	}
	if res, err := plan.Resolve(ctx, "gemini-4-neon"); err != nil || res.Type != aiv1alpha1.ModelProviderAntigravity || res.AuthMode != aiv1alpha1.ModelProviderAuthHost || res.ModelID != "gemini-4-neon" {
		t.Fatalf("Resolve(gemini-4-neon) = %+v, err=%v", res, err)
	}

	// Background trigger uses BackgroundModel and ignores session override.
	planBg, err := adapter.prepare(ctx, assistantengine.TurnContext{
		Session: assistant.Session{ID: "s2", Scope: scope, Model: "gemini-4-neon", Settings: settingsRaw},
		Turn:    assistant.Turn{ID: "t2", Trigger: "schedule"},
	})
	if err != nil {
		t.Fatalf("prepare schedule harness: %v", err)
	}
	if planBg.Model != "gemini-4-carbon" {
		t.Fatalf("schedule plan.Model = %q, want gemini-4-carbon", planBg.Model)
	}
	if cfgBg, _ := planBg.RuntimeConfig.(harnessruntime.Config); cfgBg.ReasoningEffort != "" {
		t.Fatalf("schedule RuntimeConfig.ReasoningEffort = %q, want empty", cfgBg.ReasoningEffort)
	}
	if resBg, err := planBg.Resolve(ctx, "gemini-4-carbon"); err != nil || resBg.ModelID != "gemini-4-carbon" || resBg.AuthMode != aiv1alpha1.ModelProviderAuthHost {
		t.Fatalf("Resolve(gemini-4-carbon) = %+v, err=%v", resBg, err)
	}

	// Empty defaultModel falls back to harness name for plan.Model while passing empty ModelID to Resolve.
	emptyDefault := agentObj.DeepCopy()
	emptyDefault.Spec.Runtime.Harness.DefaultModel = ""
	emptyAdapter, _ := New(Options{
		Hooks:    &Hooks{Clusters: fakes.Manager{C: fakes.Client(emptyDefault)}, Identities: id, Store: storememory.New()},
		Store:    assistantmemory.New(),
		KCP:      &rest.Config{Host: "https://kcp.example"},
		Runtimes: map[string]runtime.Runtime{harnessruntime.Name: harnessruntime.New(harnessruntime.Options{})},
	})
	planEmpty, err := emptyAdapter.prepare(ctx, assistantengine.TurnContext{
		Session: assistant.Session{ID: "s3", Scope: scope},
		Turn:    assistant.Turn{ID: "t3", Trigger: ""},
	})
	if err != nil {
		t.Fatalf("prepare empty-default harness: %v", err)
	}
	if planEmpty.Model != "antigravity" {
		t.Fatalf("planEmpty.Model = %q, want antigravity", planEmpty.Model)
	}
	if resEmpty, err := planEmpty.Resolve(ctx, planEmpty.Model); err != nil || resEmpty.ModelID != "" || resEmpty.AuthMode != aiv1alpha1.ModelProviderAuthHost {
		t.Fatalf("Resolve(empty) = %+v, err=%v", resEmpty, err)
	}

	// Whitespace-only providerRef must fail rather than falling back to host auth.
	wsProvider := agentObj.DeepCopy()
	wsProvider.Spec.Runtime.Harness.ProviderRef = &agentsv1alpha1.LocalObjectReference{Name: "   "}
	wsAdapter, _ := New(Options{
		Hooks:    &Hooks{Clusters: fakes.Manager{C: fakes.Client(wsProvider)}, Identities: id, Store: storememory.New()},
		Store:    assistantmemory.New(),
		KCP:      &rest.Config{Host: "https://kcp.example"},
		Runtimes: map[string]runtime.Runtime{harnessruntime.Name: harnessruntime.New(harnessruntime.Options{})},
	})
	if _, err := wsAdapter.prepare(ctx, assistantengine.TurnContext{
		Session: assistant.Session{ID: "s4", Scope: scope},
		Turn:    assistant.Turn{ID: "t4", Trigger: ""},
	}); err == nil {
		t.Fatal("expected whitespace providerRef to fail instead of falling back to host auth")
	}

	// Control characters in defaultModel must fail before reaching the runner.
	badDefault := agentObj.DeepCopy()
	badDefault.Spec.Runtime.Harness.DefaultModel = "gemini\nbad"
	badAdapter, _ := New(Options{
		Hooks:    &Hooks{Clusters: fakes.Manager{C: fakes.Client(badDefault)}, Identities: id, Store: storememory.New()},
		Store:    assistantmemory.New(),
		KCP:      &rest.Config{Host: "https://kcp.example"},
		Runtimes: map[string]runtime.Runtime{harnessruntime.Name: harnessruntime.New(harnessruntime.Options{})},
	})
	if _, err := badAdapter.prepare(ctx, assistantengine.TurnContext{
		Session: assistant.Session{ID: "s5", Scope: scope},
		Turn:    assistant.Turn{ID: "t5", Trigger: ""},
	}); err == nil {
		t.Fatal("expected control character in defaultModel to fail")
	}
	var _ = resolve.Settings{}
}

func TestSessionReasoningEffortFallbackAndSubagentRunOverride(t *testing.T) {
	ctx := context.Background()
	id := &recordingModelIdentities{}
	agentObj := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "dev-agy", UID: "agent-uid"},
		Spec: agentsv1alpha1.AgentSpec{
			DisplayName: "Dev Agy",
			Runtime: agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeHarness,
				Harness: &agentsv1alpha1.AgentHarnessRuntime{
					Harness:         agentsv1alpha1.HarnessAntigravity,
					DefaultModel:    "gemini-4-helium",
					BackgroundModel: "gemini-4-carbon",
				},
			},
		},
	}
	memStore := assistantmemory.New()
	adapter, err := New(Options{
		Hooks:    &Hooks{Clusters: fakes.Manager{C: fakes.Client(agentObj)}, Identities: id, Store: storememory.New()},
		Store:    memStore,
		KCP:      &rest.Config{Host: "https://kcp.example"},
		Runtimes: map[string]runtime.Runtime{harnessruntime.Name: harnessruntime.New(harnessruntime.Options{})},
	})
	if err != nil {
		t.Fatalf("New adapter: %v", err)
	}

	// sessionReasoningEffort prefers reasoningEffortByModel[model], falls back to reasoningEffort.
	raw, _ := json.Marshal(map[string]any{
		"reasoningEffort": "medium",
		"reasoningEffortByModel": map[string]string{
			"gemini-4-neon": "xhigh",
		},
	})
	if got := sessionReasoningEffort(raw, "gemini-4-neon"); got != "xhigh" {
		t.Fatalf("by-model effort = %q, want xhigh", got)
	}
	if got := sessionReasoningEffort(raw, "gemini-4-helium"); got != "medium" {
		t.Fatalf("fallback effort = %q, want medium", got)
	}

	// Subagent session on trigger="run" (Background==true) still honors session model & effort.
	scope := assistant.Scope{Cluster: "root:ws", OwnerKind: OwnerKind, Owner: "dev-agy", OwnerUID: "agent-uid"}
	subSettings, _ := json.Marshal(map[string]any{
		"kind":            "subagent",
		"parentSessionId": "s-parent",
		"owner":           "alice",
		"reasoningEffort": "high",
		"configOptions":   map[string]string{"mode": "plan"},
		"subagent": map[string]any{
			"groupId": "g-1", "kindLabel": "Delegated", "addon": "sample", "role": "Implementer", "roleKind": "worker", "contextMode": "none",
		},
	})
	sess, err := memStore.CreateSession(ctx, assistant.Session{
		ID: "s-sub", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate, Model: "gemini-4-neon", Settings: subSettings,
	})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := adapter.prepare(ctx, assistantengine.TurnContext{
		Session: sess,
		Turn:    assistant.Turn{ID: "t1", Trigger: agentsv1alpha1.RunTriggerAPI},
	})
	if err != nil {
		t.Fatalf("prepare subagent run turn: %v", err)
	}
	if plan.Model != "gemini-4-neon" {
		t.Fatalf("subagent run plan.Model = %q, want gemini-4-neon", plan.Model)
	}
	if cfg, _ := plan.RuntimeConfig.(harnessruntime.Config); cfg.ReasoningEffort != "high" {
		t.Fatalf("subagent run ReasoningEffort = %q, want high", cfg.ReasoningEffort)
	} else if cfg.DesiredConfigOptions["mode"] != "plan" {
		t.Fatalf("subagent run DesiredConfigOptions = %+v, want mode=plan", cfg.DesiredConfigOptions)
	}

	// persistSubagentModelEffort updates model, subagent.model, reasoningEffort, and reasoningEffortByModel.
	if err := adapter.persistSubagentModelEffort(ctx, scope, assistant.Viewer{System: true}, sess, "claude-opus-4-6", "max"); err != nil {
		t.Fatalf("persistSubagentModelEffort: %v", err)
	}
	updated, err := memStore.GetSession(ctx, scope, assistant.Viewer{System: true}, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Model != "claude-opus-4-6" {
		t.Fatalf("updated.Model = %q, want claude-opus-4-6", updated.Model)
	}
	sub, ok := ParseSubagentSettings(updated.Settings)
	if !ok || sub.Subagent == nil || sub.Subagent.Model != "claude-opus-4-6" {
		t.Fatalf("expected updated subagent.model, got %+v", sub)
	}
	if got := sessionReasoningEffort(updated.Settings, "claude-opus-4-6"); got != "max" {
		t.Fatalf("updated effort for switched model = %q, want max", got)
	}

	// Switching models without an explicit effort clears top-level reasoningEffort so the
	// previous model's effort does not leak onto the new model.
	if err := adapter.persistSubagentModelEffort(ctx, scope, assistant.Viewer{System: true}, updated, "claude-sonnet-5-5", ""); err != nil {
		t.Fatalf("persistSubagentModelEffort switch without effort: %v", err)
	}
	switched, err := memStore.GetSession(ctx, scope, assistant.Viewer{System: true}, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if switched.Model != "claude-sonnet-5-5" {
		t.Fatalf("switched.Model = %q, want claude-sonnet-5-5", switched.Model)
	}
	if got := sessionReasoningEffort(switched.Settings, "claude-sonnet-5-5"); got != "" {
		t.Fatalf("switched model leaked previous reasoningEffort: got %q, want empty", got)
	}
	// Previous model retains its per-model effort entry.
	if got := sessionReasoningEffort(switched.Settings, "claude-opus-4-6"); got != "max" {
		t.Fatalf("previous model lost per-model effort: got %q, want max", got)
	}
}
