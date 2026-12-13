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

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

func TestAskUserStructuredOptionsAndQuestions(t *testing.T) {
	set, err := AskUser().Open(context.Background(), TurnInfo{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if len(set.Tools) != 1 || set.Tools[0].Name != AskUserName {
		t.Fatalf("unexpected tools: %+v", set.Tools)
	}
	ask := set.Tools[0]

	t.Run("plain free-text question omits payload", func(t *testing.T) {
		_, err := ask.Exec(context.Background(), json.RawMessage(`{"question":" which branch? "}`))
		park := AsPark(err)
		if park == nil || park.Kind != assistant.RequestInput || park.Prompt != "which branch?" || len(park.Payload) != 0 {
			t.Fatalf("unexpected park: %+v, err=%v", park, err)
		}
	})

	t.Run("single question with options produces structured payload", func(t *testing.T) {
		rawOpts := `[
			{"label":" Fahrenheit ","description":"Standard US units"},
			{"label":"Fahrenheit","description":"duplicate should be ignored"},
			{"label":"Celsius","description":"Celsius"},
			{"label":"  "}
		]`
		_, err := ask.Exec(context.Background(), json.RawMessage(`{"question":"Which temperature unit?","options":`+rawOpts+`}`))
		park := AsPark(err)
		if park == nil || park.Prompt != "Which temperature unit?" {
			t.Fatalf("unexpected park: %+v, err=%v", park, err)
		}
		var payload struct {
			Question  string            `json:"question"`
			Questions []askUserQuestion `json:"questions"`
		}
		if err := json.Unmarshal(park.Payload, &payload); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		if payload.Question != "Which temperature unit?" || len(payload.Questions) != 1 {
			t.Fatalf("unexpected payload: %+v", payload)
		}
		q := payload.Questions[0]
		if q.ID != "q1" || q.Prompt != "Which temperature unit?" || q.Question != "Which temperature unit?" {
			t.Fatalf("unexpected question entry: %+v", q)
		}
		if len(q.Options) != 2 || q.Options[0] != (askUserOption{Label: "Fahrenheit", Description: "Standard US units"}) || q.Options[1] != (askUserOption{Label: "Celsius"}) {
			t.Fatalf("unexpected normalized options: %+v", q.Options)
		}
	})

	t.Run("multi-question group deduplicates IDs and bounds counts", func(t *testing.T) {
		manyOpts := make([]askUserOption, 0, 10)
		for i := range 10 {
			manyOpts = append(manyOpts, askUserOption{Label: fmt.Sprintf("opt-%d", i)})
		}
		input := map[string]any{
			"questions": []map[string]any{
				{"id": "unit", "header": "Units", "question": "Which unit?", "options": manyOpts},
				{"id": "unit", "prompt": "Duplicate id fallback?"},
				{"question": ""},
				{"id": "q3", "question": "Q3"},
				{"id": "q4", "question": "Q4"},
				{"id": "q5", "question": "Q5"},
				{"id": "q6", "question": "Q6"},
				{"id": "q7", "question": "Q7 exceeds cap"},
			},
		}
		raw, _ := json.Marshal(input)
		_, err := ask.Exec(context.Background(), raw)
		park := AsPark(err)
		if park == nil {
			t.Fatalf("expected park, got %v", err)
		}
		var payload struct {
			Question  string            `json:"question"`
			Questions []askUserQuestion `json:"questions"`
		}
		if err := json.Unmarshal(park.Payload, &payload); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		if len(payload.Questions) != maxAskUserQuestions {
			t.Fatalf("expected %d questions (cap), got %d", maxAskUserQuestions, len(payload.Questions))
		}
		if len(payload.Questions[0].Options) != maxAskUserOptions {
			t.Fatalf("expected %d options (cap), got %d", maxAskUserOptions, len(payload.Questions[0].Options))
		}
		if payload.Questions[0].ID != "unit" || payload.Questions[0].Header != "Units" || payload.Questions[1].ID != "q2" {
			t.Fatalf("unexpected normalized questions: %+v", payload.Questions[:2])
		}
	})

	t.Run("schema instructs model to omit catch-all Other options", func(t *testing.T) {
		if !strings.Contains(ask.Description, "Other") || !strings.Contains(ask.Description, "Something else") {
			t.Fatalf("expected ask_user description to tell model not to include Other / Something else options: %q", ask.Description)
		}
		schema := string(ask.Schema)
		if !strings.Contains(schema, "Omit catch-all 'Other' / 'Something else' options") {
			t.Fatalf("expected ask_user schema options descriptions to omit catch-all Other options")
		}
	})

	t.Run("empty input returns error", func(t *testing.T) {
		if _, err := ask.Exec(context.Background(), json.RawMessage(`{}`)); err == nil || AsPark(err) != nil {
			t.Fatalf("expected non-park error, got %v", err)
		}
	})
}
