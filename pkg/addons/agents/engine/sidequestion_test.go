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
	"fmt"
	"math"
	"strings"
	"testing"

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
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
)

func testSideQuestionAdapter(t *testing.T) (*Adapter, assistantstore.Store) {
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
	primary := &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: "gpt-primary"},
		Spec: aiv1alpha1.ModelSpec{
			ProviderRef: aiv1alpha1.LocalObjectReference{Name: "openai"},
			Model:       "gpt-5.2",
		},
	}

	c := fakes.Client(agentObj, secret, openaiProvider, primary)
	mgr := fakes.Manager{C: c}
	memStore := assistantmemory.New()
	hooks := &Hooks{Clusters: mgr, Identities: &recordingModelIdentities{}, Store: storememory.New()}
	adapter, err := New(Options{
		Hooks:    hooks,
		Store:    memStore,
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatalf("New adapter: %v", err)
	}
	return adapter, memStore
}

func TestSideQuestionSystemPrompts(t *testing.T) {
	ctx := context.Background()
	scope := assistant.Scope{Cluster: "root:ws", OwnerKind: OwnerKind, Owner: "helper", OwnerUID: "agent-uid"}

	t.Run("injects soft read-only policy and parent snapshot pinned at parentItemSeq", func(t *testing.T) {
		adapter, st := testSideQuestionAdapter(t)
		parent, err := st.CreateSession(ctx, assistant.Session{
			ID:         "parent-1",
			Scope:      scope,
			CreatedBy:  "alice",
			Visibility: assistant.VisibilityShared,
			Title:      "Simple Todo App",
		})
		if err != nil {
			t.Fatalf("CreateSession parent: %v", err)
		}
		_, err = st.AppendItem(ctx, assistant.Item{
			Cluster: scope.Cluster, SessionID: parent.ID, ID: "i1", Type: assistant.ItemUserMessage, Status: assistant.ItemCompleted,
			Content: "How many files are in simple-todo?",
		})
		if err != nil {
			t.Fatalf("AppendItem 1: %v", err)
		}
		_, err = st.AppendItem(ctx, assistant.Item{
			Cluster: scope.Cluster, SessionID: parent.ID, ID: "i2", Type: assistant.ItemToolCall, Status: assistant.ItemCompleted,
			Content: "9 files listed", Data: json.RawMessage(`{"name":"list_files"}`),
		})
		if err != nil {
			t.Fatalf("AppendItem 2: %v", err)
		}
		item3, err := st.AppendItem(ctx, assistant.Item{
			Cluster: scope.Cluster, SessionID: parent.ID, ID: "i3", Type: assistant.ItemAgentMessage, Status: assistant.ItemCompleted,
			Content: "There are 9 files in simple-todo.",
		})
		if err != nil {
			t.Fatalf("AppendItem 3: %v", err)
		}
		// Append a 4th item AFTER the cutoff seq.
		_, err = st.AppendItem(ctx, assistant.Item{
			Cluster: scope.Cluster, SessionID: parent.ID, ID: "i4", Type: assistant.ItemUserMessage, Status: assistant.ItemCompleted,
			Content: "SECRET_AFTER_SNAPSHOT_MESSAGE",
		})
		if err != nil {
			t.Fatalf("AppendItem 4: %v", err)
		}

		sqSettings, _ := json.Marshal(map[string]any{
			"kind":            sessionKindSideQuestion,
			"parentSessionId": parent.ID,
			"parentItemSeq":   item3.Seq,
		})
		sqSession := assistant.Session{
			ID: "sq-1", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Settings: sqSettings,
		}
		plan1, err := adapter.prepare(ctx, assistantengine.TurnContext{
			Session: sqSession,
			Turn:    assistant.Turn{ID: "t1", Actor: "alice", Trigger: ""},
		})
		if err != nil {
			t.Fatalf("prepare turn 1: %v", err)
		}
		joined := strings.Join(plan1.System, "\n---\n")
		if !strings.Contains(joined, "read-only Q&A session") {
			t.Fatalf("expected soft read-only instructions in system prompt, got:\n%s", joined)
		}
		if !strings.Contains(joined, "How many files are in simple-todo?") ||
			!strings.Contains(joined, "[Tool list_files]: 9 files listed") ||
			!strings.Contains(joined, "There are 9 files in simple-todo.") {
			t.Fatalf("expected parent transcript up to parentItemSeq in system prompt, got:\n%s", joined)
		}
		if strings.Contains(joined, "SECRET_AFTER_SNAPSHOT_MESSAGE") {
			t.Fatalf("items after parentItemSeq must be excluded, got:\n%s", joined)
		}

		// Appending yet another item to parent must keep the Side Question snapshot byte-identical for prompt caching.
		_, err = st.AppendItem(ctx, assistant.Item{
			Cluster: scope.Cluster, SessionID: parent.ID, ID: "i5", Type: assistant.ItemAgentMessage, Status: assistant.ItemCompleted,
			Content: "EVEN_LATER_MESSAGE",
		})
		if err != nil {
			t.Fatalf("AppendItem 5: %v", err)
		}
		plan2, err := adapter.prepare(ctx, assistantengine.TurnContext{
			Session: sqSession,
			Turn:    assistant.Turn{ID: "t2", Actor: "alice", Trigger: ""},
		})
		if err != nil {
			t.Fatalf("prepare turn 2: %v", err)
		}
		sqBlocks1 := adapter.sideQuestionSystemPrompts(ctx, assistantengine.TurnContext{Session: sqSession, Turn: assistant.Turn{ID: "t1", Actor: "alice"}})
		sqBlocks2 := adapter.sideQuestionSystemPrompts(ctx, assistantengine.TurnContext{Session: sqSession, Turn: assistant.Turn{ID: "t2", Actor: "alice"}})
		if strings.Join(sqBlocks1, "\n") != strings.Join(sqBlocks2, "\n") {
			t.Fatalf("expected byte-identical pinned side-question prompt across turns")
		}
		if len(plan2.System) != len(plan1.System) {
			t.Fatalf("unexpected system block count drift: %d vs %d", len(plan1.System), len(plan2.System))
		}
	})

	t.Run("bounds large parent transcripts keeping most recent entries", func(t *testing.T) {
		adapter, st := testSideQuestionAdapter(t)
		parent, err := st.CreateSession(ctx, assistant.Session{
			ID: "parent-big", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Title: "Big Thread",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		var lastSeq int64
		chunk := strings.Repeat("x", 6000)
		for i := 1; i <= 10; i++ {
			it, err := st.AppendItem(ctx, assistant.Item{
				Cluster: scope.Cluster, SessionID: parent.ID, ID: fmt.Sprintf("m-%d", i),
				Type: assistant.ItemUserMessage, Status: assistant.ItemCompleted,
				Content: fmt.Sprintf("MARKER_%02d_%s", i, chunk),
			})
			if err != nil {
				t.Fatalf("AppendItem %d: %v", i, err)
			}
			lastSeq = it.Seq
		}
		sqSettings, _ := json.Marshal(map[string]any{
			"kind":            sessionKindSideQuestion,
			"parentSessionId": parent.ID,
			"parentItemSeq":   lastSeq,
		})
		blocks := adapter.sideQuestionSystemPrompts(ctx, assistantengine.TurnContext{
			Session: assistant.Session{ID: "sq-big", Scope: scope, CreatedBy: "alice", Settings: sqSettings},
			Turn:    assistant.Turn{ID: "t1", Actor: "alice"},
		})
		if len(blocks) < 2 {
			t.Fatalf("expected policy + parent context blocks, got %d", len(blocks))
		}
		ctxBlock := blocks[1]
		if !strings.Contains(ctxBlock, "omitted for brevity") {
			t.Fatalf("expected truncation notice in bounded context block")
		}
		if !strings.Contains(ctxBlock, "MARKER_10_") {
			t.Fatalf("expected newest entry MARKER_10_ to be kept")
		}
		if strings.Contains(ctxBlock, "MARKER_01_") {
			t.Fatalf("expected oldest entry MARKER_01_ to be trimmed")
		}
	})

	t.Run("enforces RBAC on private parent sessions and degrades gracefully when missing", func(t *testing.T) {
		adapter, st := testSideQuestionAdapter(t)
		privateParent, err := st.CreateSession(ctx, assistant.Session{
			ID: "parent-priv", Scope: scope, CreatedBy: "bob", Visibility: assistant.VisibilityPrivate, Title: "Bob Private",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		it, err := st.AppendItem(ctx, assistant.Item{
			Cluster: scope.Cluster, SessionID: privateParent.ID, ID: "p1", Type: assistant.ItemUserMessage, Status: assistant.ItemCompleted,
			Content: "BOB_PRIVATE_SECRET",
		})
		if err != nil {
			t.Fatalf("AppendItem: %v", err)
		}

		sqSettings, _ := json.Marshal(map[string]any{
			"kind":            sessionKindSideQuestion,
			"parentSessionId": privateParent.ID,
			"parentItemSeq":   it.Seq,
		})
		plan, err := adapter.prepare(ctx, assistantengine.TurnContext{
			Session: assistant.Session{ID: "sq-rbac", Scope: scope, CreatedBy: "alice", Settings: sqSettings},
			Turn:    assistant.Turn{ID: "t1", Actor: "alice"},
		})
		if err != nil {
			t.Fatalf("prepare should degrade gracefully rather than fail: %v", err)
		}
		joined := strings.Join(plan.System, "\n")
		if strings.Contains(joined, "BOB_PRIVATE_SECRET") {
			t.Fatalf("private parent transcript leaked to another user!")
		}
		if !strings.Contains(joined, "Parent conversation context could not be loaded") {
			t.Fatalf("expected fallback note when parent is inaccessible, got:\n%s", joined)
		}

		missingSettings, _ := json.Marshal(map[string]any{
			"kind":            sessionKindSideQuestion,
			"parentSessionId": "does-not-exist",
			"parentItemSeq":   5,
		})
		planMissing, err := adapter.prepare(ctx, assistantengine.TurnContext{
			Session: assistant.Session{ID: "sq-missing", Scope: scope, CreatedBy: "alice", Settings: missingSettings},
			Turn:    assistant.Turn{ID: "t1", Actor: "alice"},
		})
		if err != nil {
			t.Fatalf("prepare missing parent: %v", err)
		}
		if !strings.Contains(strings.Join(planMissing.System, "\n"), "Parent conversation context could not be loaded") {
			t.Fatalf("expected fallback note for missing parent")
		}

		// Defense-in-depth: a shared side question must never inject a private parent's transcript even for the creator.
		planSharedSQ, err := adapter.prepare(ctx, assistantengine.TurnContext{
			Session: assistant.Session{ID: "sq-shared", Scope: scope, CreatedBy: "bob", Visibility: assistant.VisibilityShared, Settings: sqSettings},
			Turn:    assistant.Turn{ID: "t2", Actor: "bob"},
		})
		if err != nil {
			t.Fatalf("prepare shared sq: %v", err)
		}
		joinedSharedSQ := strings.Join(planSharedSQ.System, "\n")
		if strings.Contains(joinedSharedSQ, "BOB_PRIVATE_SECRET") {
			t.Fatalf("shared side question leaked private parent transcript!")
		}
		if !strings.Contains(joinedSharedSQ, "Parent conversation context could not be loaded") {
			t.Fatalf("expected fallback note for shared SQ over private parent, got:\n%s", joinedSharedSQ)
		}
	})

	t.Run("ignores non-side-question sessions, unattended triggers, and self-parenting", func(t *testing.T) {
		adapter, _ := testSideQuestionAdapter(t)
		planRegular, err := adapter.prepare(ctx, assistantengine.TurnContext{
			Session: assistant.Session{ID: "regular", Scope: scope, CreatedBy: "alice"},
			Turn:    assistant.Turn{ID: "t1", Actor: "alice"},
		})
		if err != nil {
			t.Fatalf("prepare regular: %v", err)
		}
		if strings.Contains(strings.Join(planRegular.System, "\n"), "Side Question") {
			t.Fatalf("regular session must not receive side-question prompt")
		}

		sqSettings, _ := json.Marshal(map[string]any{
			"kind":            sessionKindSideQuestion,
			"parentSessionId": "regular",
			"parentItemSeq":   1,
		})
		if blocks := adapter.sideQuestionSystemPrompts(ctx, assistantengine.TurnContext{
			Session: assistant.Session{ID: "sq-sched", Scope: scope, CreatedBy: "alice", Settings: sqSettings},
			Turn:    assistant.Turn{ID: "t2", Actor: "alice", Trigger: "schedule"},
		}); len(blocks) != 0 {
			t.Fatalf("unattended schedule trigger should not receive side-question prompt, got %v", blocks)
		}

		selfSettings, _ := json.Marshal(map[string]any{
			"kind":            sessionKindSideQuestion,
			"parentSessionId": "sq-self",
			"parentItemSeq":   1,
		})
		blocks := adapter.sideQuestionSystemPrompts(ctx, assistantengine.TurnContext{
			Session: assistant.Session{ID: "sq-self", Scope: scope, CreatedBy: "alice", Settings: selfSettings},
			Turn:    assistant.Turn{ID: "t3", Actor: "alice"},
		})
		if len(blocks) != 1 {
			t.Fatalf("self-parenting should only emit policy block without parent snapshot, got %d blocks", len(blocks))
		}
	})

	t.Run("clamps max int64 parentItemSeq cutoff without overflowing Before pagination", func(t *testing.T) {
		adapter, st := testSideQuestionAdapter(t)
		parent, err := st.CreateSession(ctx, assistant.Session{
			ID: "parent-maxseq", Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared, Title: "Overflow check",
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := st.AppendItem(ctx, assistant.Item{
			Cluster: scope.Cluster, SessionID: parent.ID, ID: "m1", Type: assistant.ItemUserMessage, Status: assistant.ItemCompleted,
			Content: "Clamped snapshot message",
		}); err != nil {
			t.Fatalf("AppendItem: %v", err)
		}

		sqSettings, _ := json.Marshal(map[string]any{
			"kind":            sessionKindSideQuestion,
			"parentSessionId": parent.ID,
			"parentItemSeq":   math.MaxInt64,
		})
		blocks := adapter.sideQuestionSystemPrompts(ctx, assistantengine.TurnContext{
			Session: assistant.Session{ID: "sq-maxseq", Scope: scope, CreatedBy: "alice", Settings: sqSettings},
			Turn:    assistant.Turn{ID: "t-max", Actor: "alice"},
		})
		if len(blocks) != 2 || !strings.Contains(blocks[1], "Clamped snapshot message") {
			t.Fatalf("expected parent snapshot after clamping MaxInt64 cutoff, got %v", blocks)
		}
	})
}
