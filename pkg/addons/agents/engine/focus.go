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
	"strings"
	"sync"

	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	harnessruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

const (
	// UpdateFocusToolName updates the calm single-line focus status shown under
	// a running turn's progress header.
	UpdateFocusToolName = "update_focus"
	maxFocusChars       = 200
)

func truncateFocusRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

func (a *Adapter) focusTools(tc assistantengine.TurnContext) tools.Source {
	var (
		mu        sync.Mutex
		lastFocus string
	)
	return tools.SourceFunc(func(context.Context, tools.TurnInfo) (tools.Set, error) {
		return tools.Set{
			Instructions: []string{
				"Live Status Updates (`update_focus`): Tool calls are collapsed by default in the chat UI. On any multi-step task (2+ tool calls or any inspection, debugging, or editing workflow), call `update_focus` in parallel with your first tool call using a concise 3-8 word present-participle phrase (for example \"Inspecting auth token refresh flow\"), and call it again whenever you transition to a distinct new phase. Skip it only for trivial replies that need no tool calls.",
			},
			Tools: []tools.Tool{
				{
					Name:        UpdateFocusToolName,
					Description: "Update the live single-line status summary shown beneath the turn timer while your turn is running. On any multi-step task (2+ tool calls or any inspection, debugging, or editing workflow), ALWAYS call this in parallel with your first tool call using a 3-8 word present-participle phrase (e.g. 'Inspecting auth token refresh flow' or 'Running unit tests to verify fix'), and again on each distinct phase transition. Skip only for trivial replies with no tool calls.",
					Schema: json.RawMessage(`{
						"type": "object",
						"required": ["focus"],
						"properties": {
							"focus": {
								"type": "string",
								"description": "Concise present-participle phrase (3-8 words) describing the high-level task you are currently working on."
							}
						}
					}`),
					Effect:   assistant.ToolRead,
					Approval: tools.ApprovalNever,
					Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
						var args struct {
							Focus      string `json:"focus"`
							FocusTitle string `json:"Focus"`
						}
						if err := json.Unmarshal(raw, &args); err != nil {
							return "", err
						}
						focus := args.Focus
						if strings.TrimSpace(focus) == "" {
							focus = args.FocusTitle
						}
						clean := truncateFocusRunes(strings.Join(strings.Fields(focus), " "), maxFocusChars)
						if clean == "" {
							return "", errors.New("update_focus requires a non-empty focus")
						}
						if a != nil && a.store != nil && tc.Turn.SessionID != "" && tc.Turn.ID != "" {
							mu.Lock()
							defer mu.Unlock()
							if clean == lastFocus {
								return "OK", nil
							}
							data, err := json.Marshal(struct {
								Focus string `json:"focus"`
							}{Focus: clean})
							if err != nil {
								return "", err
							}
							if _, err := a.store.AppendEvent(ctx, assistant.Event{
								Cluster:   tc.Turn.Cluster,
								SessionID: tc.Turn.SessionID,
								TurnID:    tc.Turn.ID,
								Type:      harnessruntime.FocusEvent,
								Data:      data,
							}); err != nil {
								klog.V(2).ErrorS(err, "appending x.agents.focus event", "turnID", tc.Turn.ID, "sessionID", tc.Turn.SessionID)
							} else {
								lastFocus = clean
							}
						}
						return "OK", nil
					},
				},
			},
		}, nil
	})
}
