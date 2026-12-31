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
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	storememory "github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

func TestEffectiveMaxToolTurns(t *testing.T) {
	cases := []struct {
		name string
		tp   *TurnPlan
		want int
	}{
		{name: "interactive defaults to 100", tp: &TurnPlan{}, want: 100},
		{name: "background turn falls back to runtime default", tp: &TurnPlan{Background: true}, want: 0},
		{name: "explicit interactive max tool turns respected", tp: &TurnPlan{MaxToolTurns: 150}, want: 150},
		{name: "explicit background max tool turns respected", tp: &TurnPlan{MaxToolTurns: 15, Background: true}, want: 15},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := effectiveMaxToolTurns(tc.tp); got != tc.want {
				t.Fatalf("effectiveMaxToolTurns(%+v) = %d, want %d", tc.tp, got, tc.want)
			}
		})
	}
}

func testPlanLimitsAdapter(t *testing.T, maxToolTurns int32) *Adapter {
	t.Helper()
	agentObj := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"},
		Spec: agentsv1alpha1.AgentSpec{
			DisplayName: "Helper",
			Runtime: agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeModel,
				Model: &agentsv1alpha1.AgentModelRuntime{
					ModelRef: agentsv1alpha1.LocalObjectReference{Name: "gpt-primary"},
				},
			},
			Limits: agentsv1alpha1.AgentLimits{
				MaxToolTurns: maxToolTurns,
			},
		},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "api-key", Namespace: "default"},
		Data:       map[string][]byte{"apiKey": []byte("sk-test")},
	}
	provider := &aiv1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "openai"},
		Spec: aiv1alpha1.ModelProviderSpec{
			Type:      aiv1alpha1.ModelProviderOpenAI,
			SecretRef: &aiv1alpha1.SecretKeyRef{Name: "api-key"},
		},
	}
	model := &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "gpt-primary"},
		Spec: aiv1alpha1.ModelSpec{
			ProviderRef: aiv1alpha1.LocalObjectReference{Name: "openai"},
			Model:       "gpt-5.2",
		},
	}
	c := fakes.Client(agentObj, secret, provider, model)
	hooks := &Hooks{Clusters: fakes.Manager{C: c}, Identities: &recordingModelIdentities{}, Store: storememory.New()}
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

func TestAdapterPrepareMaxToolTurns(t *testing.T) {
	ctx := context.Background()
	scope := assistant.Scope{Cluster: "root:ws", Owner: "helper", OwnerUID: "agent-uid"}

	cases := []struct {
		name         string
		maxToolTurns int32
		trigger      string
		want         int
	}{
		{name: "unset empty chat trigger gets 100", maxToolTurns: 0, trigger: "", want: 100},
		{name: "unset chat trigger gets 100", maxToolTurns: 0, trigger: "chat", want: 100},
		{name: "unset channel trigger gets 100", maxToolTurns: 0, trigger: agentsv1alpha1.RunTriggerChannel, want: 100},
		{name: "unset schedule trigger falls back to runtime default", maxToolTurns: 0, trigger: agentsv1alpha1.RunTriggerSchedule, want: 0},
		{name: "unset event trigger falls back to runtime default", maxToolTurns: 0, trigger: agentsv1alpha1.RunTriggerEvent, want: 0},
		{name: "explicit 150 applies to chat", maxToolTurns: 150, trigger: "", want: 150},
		{name: "explicit 150 applies to schedule", maxToolTurns: 150, trigger: agentsv1alpha1.RunTriggerSchedule, want: 150},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adapter := testPlanLimitsAdapter(t, tc.maxToolTurns)
			plan, err := adapter.prepare(ctx, assistantengine.TurnContext{
				Session: assistant.Session{ID: "s1", Scope: scope},
				Turn:    assistant.Turn{ID: "t1", Trigger: tc.trigger},
			})
			if err != nil {
				t.Fatalf("prepare: %v", err)
			}
			if plan.Limits.MaxToolRounds != tc.want {
				t.Fatalf("plan.Limits.MaxToolRounds = %d, want %d", plan.Limits.MaxToolRounds, tc.want)
			}
		})
	}
}

func TestAdapterPreparePrefixStabilityAcrossTurns(t *testing.T) {
	ctx := context.Background()
	agentObj := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"},
		Spec: agentsv1alpha1.AgentSpec{
			DisplayName: "Helper",
			Description: "Prefix stability test agent.",
			Skills:      []agentsv1alpha1.LocalObjectReference{{Name: "pinned-skill"}},
			Runtime: agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeModel,
				Model: &agentsv1alpha1.AgentModelRuntime{
					ModelRef: agentsv1alpha1.LocalObjectReference{Name: "gpt-primary"},
				},
			},
		},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "api-key", Namespace: "default"},
		Data:       map[string][]byte{"apiKey": []byte("sk-test")},
	}
	provider := &aiv1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "openai"},
		Spec: aiv1alpha1.ModelProviderSpec{
			Type:      aiv1alpha1.ModelProviderOpenAI,
			SecretRef: &aiv1alpha1.SecretKeyRef{Name: "api-key"},
		},
	}
	model := &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "gpt-primary"},
		Spec: aiv1alpha1.ModelSpec{
			ProviderRef: aiv1alpha1.LocalObjectReference{Name: "openai"},
			Model:       "gpt-5.2",
		},
	}
	pinnedSkill := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "pinned-skill"},
		Spec: aiv1alpha1.SkillSpec{
			Document: "---\nname: pinned-skill\ndescription: Always pinned.\n---\nPINNED_BODY_MARKER\n",
		},
	}
	selectedSkill := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "slash-skill"},
		Spec: aiv1alpha1.SkillSpec{
			Document: "---\nname: slash-skill\ndescription: Picked per turn.\n---\nSELECTED_BODY_MARKER\n",
		},
	}
	taggedSkill := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "tagged-skill"},
		Spec: aiv1alpha1.SkillSpec{
			Document: "---\nname: tagged-skill\ndescription: Shortlisted by turn tag.\ntags: [billing]\n---\nTAGGED_BODY_MARKER\n",
		},
	}
	c := fakes.Client(agentObj, secret, provider, model, pinnedSkill, selectedSkill, taggedSkill)
	hooks := &Hooks{Clusters: fakes.Manager{C: c}, Identities: &recordingModelIdentities{}, Store: storememory.New()}
	adapter, err := New(Options{
		Hooks:    hooks,
		Store:    assistantmemory.New(),
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatalf("New adapter: %v", err)
	}
	scope := assistant.Scope{Cluster: "root:ws", Owner: "helper", OwnerUID: "agent-uid"}

	collect := func(p assistantengine.Plan) (staticSys, turnSys []string) {
		t.Helper()
		staticSys = append(staticSys, p.System...)
		turnSys = append(turnSys, p.TurnSystem...)
		for _, src := range p.Sources {
			set, err := src.Open(ctx, tools.TurnInfo{Scope: scope, SessionID: "s1", TurnID: "t"})
			if err != nil {
				continue
			}
			staticSys = append(staticSys, set.Instructions...)
			turnSys = append(turnSys, set.TurnInstructions...)
		}
		return staticSys, turnSys
	}

	plan1, err := adapter.prepare(ctx, assistantengine.TurnContext{
		Session: assistant.Session{ID: "s1", Scope: scope},
		Turn:    assistant.Turn{ID: "t1", Trigger: "chat"},
	})
	if err != nil {
		t.Fatalf("prepare turn 1: %v", err)
	}
	// Cross a wall-clock second boundary so a leaked timestamp would mutate System.
	time.Sleep(1100 * time.Millisecond)

	turn2Data, err := json.Marshal(map[string]any{
		"attachments": []string{"att-crop"},
		"annotations": []PreviewAnnotation{sampleAnnotation("ann-prefix")},
		"skills":      []string{"slash-skill"},
		"skillTags":   []string{"billing"},
	})
	if err != nil {
		t.Fatal(err)
	}
	plan2, err := adapter.prepare(ctx, assistantengine.TurnContext{
		Session: assistant.Session{ID: "s1", Scope: scope},
		Turn:    assistant.Turn{ID: "t2", Trigger: "chat"},
		Input:   assistant.Item{Data: turn2Data},
	})
	if err != nil {
		t.Fatalf("prepare turn 2: %v", err)
	}

	static1, turn1 := collect(plan1)
	static2, turn2 := collect(plan2)

	joinedStatic1 := strings.Join(static1, "\n\n")
	joinedStatic2 := strings.Join(static2, "\n\n")
	if joinedStatic1 != joinedStatic2 {
		t.Fatalf("static system prefix diverged across turns:\nturn 1:\n%s\n---\nturn 2:\n%s", joinedStatic1, joinedStatic2)
	}
	if !strings.Contains(joinedStatic1, "PINNED_BODY_MARKER") {
		t.Fatalf("expected pinned skill in static system instructions, got:\n%s", joinedStatic1)
	}
	for _, forbid := range []string{"The current time is ", "The time is ", "ann-prefix", "SELECTED_BODY_MARKER", "tagged-skill"} {
		if strings.Contains(joinedStatic2, forbid) {
			t.Errorf("static system prefix leaked volatile token %q:\n%s", forbid, joinedStatic2)
		}
	}

	joinedTurn1 := strings.Join(turn1, "\n\n")
	joinedTurn2 := strings.Join(turn2, "\n\n")
	if !strings.Contains(joinedTurn1, "The current time is ") {
		t.Errorf("turn 1 TurnSystem missing timestamp:\n%s", joinedTurn1)
	}
	for _, want := range []string{"The current time is ", `<user_annotation_instruction id="ann-prefix">`, "SELECTED_BODY_MARKER", "tagged-skill"} {
		if !strings.Contains(joinedTurn2, want) {
			t.Errorf("turn 2 TurnSystem/TurnInstructions missing %q:\n%s", want, joinedTurn2)
		}
	}
}
