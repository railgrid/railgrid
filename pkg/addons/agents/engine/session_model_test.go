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
	usedModels []string
}

func (r *recordingModelIdentities) Mint(context.Context, string, client.Object) (string, time.Time, error) {
	return "token", time.Now().Add(time.Hour), nil
}

func (r *recordingModelIdentities) CanUse(_ context.Context, _ string, _ client.Object, gr schema.GroupResource, name string) (bool, error) {
	if gr.Group == aiv1alpha1.SchemeGroupVersion.Group && gr.Resource == "models" {
		r.usedModels = append(r.usedModels, name)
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
					EdgeRef:    agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
					ModelRef:   agentsv1alpha1.LocalObjectReference{Name: "agy-hydrogen"},
					Background: &agentsv1alpha1.LocalObjectReference{Name: "agy-flash"},
					Models:     []agentsv1alpha1.LocalObjectReference{{Name: "agy-neon"}},
				},
			},
		},
	}
	agyProvider := &aiv1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "antigravity"},
		Spec:       aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderAntigravity, AuthMode: aiv1alpha1.ModelProviderAuthHost},
	}
	hydrogen := &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "agy-hydrogen"},
		Spec:       aiv1alpha1.ModelSpec{ProviderRef: aiv1alpha1.LocalObjectReference{Name: "antigravity"}, Model: "gemini-4-hydrogen"},
	}
	neon := &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "agy-neon"},
		Spec:       aiv1alpha1.ModelSpec{ProviderRef: aiv1alpha1.LocalObjectReference{Name: "antigravity"}, Model: "gemini-4-neon"},
	}
	flash := &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "agy-flash"},
		Spec:       aiv1alpha1.ModelSpec{ProviderRef: aiv1alpha1.LocalObjectReference{Name: "antigravity"}, Model: "gemini-4-carbon", ReasoningEffort: "low"},
	}
	ungranted := &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "agy-other"},
		Spec:       aiv1alpha1.ModelSpec{ProviderRef: aiv1alpha1.LocalObjectReference{Name: "antigravity"}, Model: "gemini-4-argon"},
	}

	id := &recordingModelIdentities{}
	c := fakes.Client(agentObj, agyProvider, hydrogen, neon, flash, ungranted)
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
			"agy-neon": "xhigh",
		},
	})
	plan, err := adapter.prepare(ctx, assistantengine.TurnContext{
		Session: assistant.Session{ID: "s1", Scope: scope, Model: "agy-neon", Settings: settingsRaw},
		Turn:    assistant.Turn{ID: "t1", Trigger: ""},
	})
	if err != nil {
		t.Fatalf("prepare interactive harness: %v", err)
	}
	if plan.Model != "agy-neon" {
		t.Fatalf("plan.Model = %q, want agy-neon", plan.Model)
	}
	cfg, ok := plan.RuntimeConfig.(harnessruntime.Config)
	if !ok || cfg.ReasoningEffort != "xhigh" {
		t.Fatalf("RuntimeConfig.ReasoningEffort = %q, want xhigh", cfg.ReasoningEffort)
	}
	if !slices.Contains(id.usedModels, "agy-neon") {
		t.Fatalf("expected CanUse check for agy-neon, got %v", id.usedModels)
	}

	// Unconfigured session model stays on default; background trigger uses Background model and ignores session override.
	planBg, err := adapter.prepare(ctx, assistantengine.TurnContext{
		Session: assistant.Session{ID: "s2", Scope: scope, Model: "agy-neon", Settings: settingsRaw},
		Turn:    assistant.Turn{ID: "t2", Trigger: "schedule"},
	})
	if err != nil {
		t.Fatalf("prepare schedule harness: %v", err)
	}
	if planBg.Model != "agy-flash" {
		t.Fatalf("schedule plan.Model = %q, want agy-flash", planBg.Model)
	}
	if cfgBg, _ := planBg.RuntimeConfig.(harnessruntime.Config); cfgBg.ReasoningEffort != "" {
		t.Fatalf("schedule RuntimeConfig.ReasoningEffort = %q, want empty (resolved from Model CR)", cfgBg.ReasoningEffort)
	}
	if resBg, err := planBg.Resolve(ctx, "agy-flash"); err != nil || resBg.ReasoningEffort != "low" {
		t.Fatalf("Resolve(agy-flash) = %+v, err=%v, want ReasoningEffort=low", resBg, err)
	}

	// Resolve preserves harness check.
	if res, err := plan.Resolve(ctx, "agy-neon"); err != nil || res.Type != aiv1alpha1.ModelProviderAntigravity || res.ModelID != "gemini-4-neon" {
		t.Fatalf("Resolve(agy-neon) = %+v, err=%v", res, err)
	}
	var _ = resolve.Settings{}
}
