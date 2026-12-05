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

package adk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

// writeTodosTool is the deep agent's checklist tool, registered when
// TurnOptions.WriteTodos asks for it.
const writeTodosTool = "write_todos"

// PlanEvent is the journal event a plan update is reported as.
const PlanEvent assistant.EventType = "x.apps.plan"

const (
	maxPlanSteps     = 32
	maxPlanStepRunes = 200
	maxPlanBytes     = 64 << 10
)

// Plan is the model's checklist as a PlanEvent carries it.
type Plan struct {
	Steps []PlanStep `json:"steps"`
}

// PlanStep is one item of the checklist; Status is pending, in_progress or
// completed, and at most one step is in progress.
type PlanStep struct {
	Content    string `json:"content"`
	ActiveForm string `json:"activeForm"`
	Status     string `json:"status"`
}

type planStep = PlanStep

// plan reports an accepted write_todos as the turn's plan: each update
// replaces the last, the way Codex turns each update_plan into a plan
// event; the runtime never guesses which step a call advanced. A sink that
// journals no add-on events is not told.
func (t *turnState) plan(ctx context.Context, args string) error {
	plan, err := planFromWriteTodos(args)
	if err != nil {
		// The tool accepted it; a checklist the journal cannot show is not
		// a reason to fail the turn.
		return nil
	}
	t.mu.Lock()
	t.steps = plan.Steps
	t.mu.Unlock()
	if t.events == nil {
		return nil
	}
	data, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	return t.events.Event(ctx, PlanEvent, data)
}

func planFromWriteTodos(args string) (Plan, error) {
	if len(args) > maxPlanBytes {
		return Plan{}, errors.New("plan update is too large")
	}
	decoder := json.NewDecoder(bytes.NewBufferString(args))
	decoder.DisallowUnknownFields()
	var in struct {
		Todos []struct {
			Content    *string `json:"content"`
			ActiveForm *string `json:"activeForm"`
			Status     *string `json:"status"`
		} `json:"todos"`
	}
	if err := decoder.Decode(&in); err != nil {
		return Plan{}, fmt.Errorf("invalid plan update: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Plan{}, errors.New("invalid plan update: trailing JSON value")
	}
	if len(in.Todos) == 0 || len(in.Todos) > maxPlanSteps {
		return Plan{}, fmt.Errorf("plan update must contain between 1 and %d steps", maxPlanSteps)
	}
	plan := Plan{Steps: make([]PlanStep, 0, len(in.Todos))}
	inProgress := 0
	for _, todo := range in.Todos {
		if todo.Content == nil || todo.ActiveForm == nil || todo.Status == nil {
			return Plan{}, errors.New("plan steps require content, activeForm, and status")
		}
		step := PlanStep{Content: planLabel(*todo.Content), ActiveForm: planLabel(*todo.ActiveForm), Status: strings.TrimSpace(*todo.Status)}
		if step.Content == "" || step.ActiveForm == "" {
			return Plan{}, errors.New("plan steps require content and activeForm")
		}
		switch step.Status {
		case "pending", "completed":
		case "in_progress":
			inProgress++
		default:
			return Plan{}, fmt.Errorf("plan step status %q", step.Status)
		}
		plan.Steps = append(plan.Steps, step)
	}
	if inProgress > 1 {
		return Plan{}, errors.New("at most one plan step is in progress")
	}
	return plan, nil
}

// planLabel is a step's text on one line, bounded.
func planLabel(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= maxPlanStepRunes {
		return s
	}
	return string([]rune(s)[:maxPlanStepRunes-1]) + "…"
}
