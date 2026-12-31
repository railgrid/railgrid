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

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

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

type allowAllIdentities struct{}

func (allowAllIdentities) Mint(context.Context, string, client.Object) (string, time.Time, error) {
	return "token", time.Now().Add(time.Hour), nil
}

func (allowAllIdentities) CanUse(context.Context, string, client.Object, schema.GroupResource, string) (bool, error) {
	return true, nil
}

func TestAdapterPreparePinsSelectsAndShortlistsSkills(t *testing.T) {
	ctx := context.Background()
	agentObj := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"},
		Spec: agentsv1alpha1.AgentSpec{
			DisplayName:  "Helper",
			SystemPrompt: "You help users.",
			Runtime: agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeModel,
				Model: &agentsv1alpha1.AgentModelRuntime{
					ModelRef: agentsv1alpha1.LocalObjectReference{Name: "gpt"},
				},
			},
			Skills:    []agentsv1alpha1.LocalObjectReference{{Name: "deploy"}},
			SkillTags: []string{"code"},
		},
	}
	deploySkill := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "deploy"},
		Spec: aiv1alpha1.SkillSpec{
			Document: "---\nname: deploy\ndescription: Deploy carefully.\n---\nPinned deploy body.\n",
		},
	}
	reviewSkill := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "review"},
		Spec: aiv1alpha1.SkillSpec{
			Document: "---\nname: review\ndescription: Review diffs.\ntags: [code]\n---\nLazy review body.\n",
		},
	}
	slidesSkill := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "decks"},
		Spec: aiv1alpha1.SkillSpec{
			Document: "---\nname: decks\ndescription: Design decks.\ntags: [slides]\n---\nLazy decks body.\n",
		},
	}
	selectedSkill := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "tone"},
		Spec: aiv1alpha1.SkillSpec{
			Document: "---\nname: tone\ndescription: House tone.\n---\nSelected tone body.\n",
		},
	}
	otherSkill := &aiv1alpha1.Skill{
		ObjectMeta: metav1.ObjectMeta{Name: "other"},
		Spec: aiv1alpha1.SkillSpec{
			Document: "---\nname: other\ndescription: Unrelated.\ntags: [data]\n---\nOther body.\n",
		},
	}

	c := fakes.Client(agentObj, deploySkill, reviewSkill, slidesSkill, selectedSkill, otherSkill)
	mgr := fakes.Manager{C: c}
	hooks := &Hooks{Clusters: mgr, Identities: allowAllIdentities{}, Store: storememory.New()}
	adapter, err := New(Options{
		Hooks:    hooks,
		Store:    assistantmemory.New(),
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatalf("New adapter: %v", err)
	}

	rawData, err := json.Marshal(map[string]any{"skills": []string{"workspace:tone"}, "skillTags": []string{"slides"}})
	if err != nil {
		t.Fatalf("marshal data: %v", err)
	}

	plan, err := adapter.prepare(ctx, assistantengine.TurnContext{
		Session: assistant.Session{
			ID: "sess-1",
			Scope: assistant.Scope{
				Cluster:  "root:ws",
				Owner:    "helper",
				OwnerUID: "agent-uid",
			},
		},
		Turn: assistant.Turn{ID: "turn-1", Trigger: ""},
		Input: assistant.Item{
			ID:   "msg-1",
			Type: assistant.ItemUserMessage,
			Data: rawData,
		},
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	var opened []tools.Set
	for _, src := range plan.Sources {
		set, err := src.Open(ctx, tools.TurnInfo{})
		if err != nil {
			t.Fatalf("open source: %v", err)
		}
		opened = append(opened, set)
	}

	joined := make([]string, 0, len(opened))
	joinedTurn := make([]string, 0, len(opened))
	for _, set := range opened {
		joined = append(joined, set.Instructions...)
		joinedTurn = append(joinedTurn, set.TurnInstructions...)
	}
	allInstr := strings.Join(joined, "\n")
	allTurnInstr := strings.Join(joinedTurn, "\n")

	// The Agent's spec.skills and agent-level skillTags stay in session-invariant
	// Instructions; what the person picked and turn-only page tags go into TurnInstructions.
	for _, want := range []string{
		`<pinned_skill id="workspace:deploy"`, "Pinned deploy body.",
		"- workspace:review (review): Review diffs. [tags: code]",
	} {
		if !strings.Contains(allInstr, want) {
			t.Errorf("Instructions lack %q:\n%s", want, allInstr)
		}
	}
	for _, want := range []string{
		`<selected_skill id="workspace:tone"`, "Selected tone body.",
		"- workspace:decks (decks): Design decks. [tags: slides]",
	} {
		if strings.Contains(allInstr, want) {
			t.Errorf("Instructions unexpectedly carry turn-scoped %q:\n%s", want, allInstr)
		}
		if !strings.Contains(allTurnInstr, want) {
			t.Errorf("TurnInstructions lack %q:\n%s", want, allTurnInstr)
		}
	}
	for _, not := range []string{"Lazy review body.", "Lazy decks body.", "workspace:other", "Other body."} {
		if strings.Contains(allInstr, not) {
			t.Errorf("Instructions carry %q:\n%s", not, allInstr)
		}
		if strings.Contains(allTurnInstr, not) {
			t.Errorf("TurnInstructions carry %q:\n%s", not, allTurnInstr)
		}
	}
}
