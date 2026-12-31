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

package runtime

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestMessageWire pins the JSON of a message: it is what checkpoints of
// every runtime are made of, so a renamed field strands parked turns.
func TestMessageWire(t *testing.T) {
	m := Message{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c1", Name: "look", Arguments: "{}"}}}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"role":"assistant","toolCalls":[{"id":"c1","name":"look","arguments":"{}"}]}`; string(data) != want {
		t.Fatalf("got %s, want %s", data, want)
	}
	var back Message
	if err := json.Unmarshal(data, &back); err != nil || back.ToolCalls[0] != m.ToolCalls[0] {
		t.Fatalf("round trip %+v: %v", back, err)
	}
}

func TestCompactionPromptPreservesFileAndActionGuidance(t *testing.T) {
	lower := strings.ToLower(CompactionPrompt)
	for _, want := range []string{
		"files already read",
		"re-read",
		"files created, modified",
		"immediate next write, edit",
	} {
		if !strings.Contains(lower, want) {
			t.Errorf("CompactionPrompt missing %q", want)
		}
	}
}

func TestCompactedWithTail(t *testing.T) {
	tail := []Message{
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "c1", Name: "read", Arguments: `{"path":"a.go"}`}}},
		{Role: RoleTool, ToolCallID: "c1", Name: "read", Content: "package a"},
	}
	got := CompactedWithTail([]string{"build it"}, "summary text", tail)
	if len(got) != 4 {
		t.Fatalf("len=%d, want 4: %+v", len(got), got)
	}
	if got[0].Role != RoleUser || got[0].Content != "build it" {
		t.Fatalf("unexpected retained user message: %+v", got[0])
	}
	if !IsSummary(got[1]) || !strings.Contains(got[1].Content, "summary text") {
		t.Fatalf("unexpected summary message: %+v", got[1])
	}
	if err := ValidatePairing(got); err != nil {
		t.Fatalf("CompactedWithTail broke pairing: %v", err)
	}

	noTail := CompactedWithTail([]string{"build it"}, "summary text", nil)
	if len(noTail) != 2 || !IsSummary(noTail[1]) {
		t.Fatalf("unexpected empty-tail result: %+v", noTail)
	}
}
