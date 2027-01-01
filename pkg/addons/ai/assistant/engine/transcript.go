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
	"encoding/json"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

// messageData is the Data of an agent message item.
type messageData struct {
	ToolCalls  []runtime.ToolCall `json:"toolCalls,omitempty"`
	Model      string             `json:"model,omitempty"`
	StopReason string             `json:"stopReason,omitempty"`
}

// toolData is the Data of a tool call item.
type toolData struct {
	CallID         string                 `json:"callID"`
	Name           string                 `json:"name"`
	Arguments      string                 `json:"arguments,omitempty"`
	Title          string                 `json:"title,omitempty"`
	Kind           string                 `json:"kind,omitempty"`
	Locations      []runtime.ToolLocation `json:"locations,omitempty"`
	Diffs          []runtime.ToolDiff     `json:"diffs,omitempty"`
	Error          bool                   `json:"error,omitempty"`
	ExitCode       *int64                 `json:"exitCode,omitempty"`
	OutcomeUnknown bool                   `json:"outcomeUnknown,omitempty"`
	DurationMS     int64                  `json:"durationMS,omitempty"`
	// Receipt is what the call recorded besides its result (tools.Record):
	// the objects it read. A failed call keeps none.
	tools.Receipt
}

// compactionData is the Data of a compaction item.
type compactionData struct {
	Retained []string `json:"retained,omitempty"`
}

// steerData marks a user message sent into a running turn.
type steerData struct {
	Steer bool   `json:"steer"`
	Actor string `json:"actor,omitempty"`
}

// unfinished is the result of a call whose turn ended before it settled.
const unfinished = "[the call did not finish]"

// project turns the transcript into the conversation a runtime is given.
// Every call an assistant message made is answered right after it, from the
// call's item, or as unfinished when the turn ended first, so what the model
// is sent always pairs; items that are not conversation are left out.
func project(items []assistant.Item) []runtime.Message {
	results := map[string]assistant.Item{}
	for _, it := range items {
		if it.Type == assistant.ItemToolCall {
			var d toolData
			if json.Unmarshal(it.Data, &d) == nil && d.CallID != "" {
				// Keyed by turn too: a model may number every turn's calls
				// from zero.
				results[it.TurnID+"/"+d.CallID] = it
			}
		}
	}
	var out []runtime.Message
	for _, it := range items {
		switch it.Type {
		case assistant.ItemCompaction:
			var d compactionData
			_ = json.Unmarshal(it.Data, &d)
			out = append(out, runtime.Compacted(d.Retained, it.Content)...)
		case assistant.ItemUserMessage:
			out = append(out, runtime.Message{Role: runtime.RoleUser, Content: it.Content, Attachments: AttachmentsOf(it.Data)})
		case assistant.ItemAgentMessage:
			var d messageData
			_ = json.Unmarshal(it.Data, &d)
			if it.Status != assistant.ItemCompleted && len(d.ToolCalls) == 0 {
				continue
			}
			if it.Content == "" && len(d.ToolCalls) == 0 {
				continue
			}
			toolCalls := d.ToolCalls
			for i, call := range toolCalls {
				if isToolNamed(call.Name, tools.RenderUIName) {
					if toolCalls == nil || len(d.ToolCalls) > 0 && &toolCalls[0] == &d.ToolCalls[0] {
						toolCalls = append([]runtime.ToolCall(nil), d.ToolCalls...)
					}
					toolCalls[i].Arguments = tools.RedactRenderUIArguments(call.Arguments)
				}
			}
			out = append(out, runtime.Message{Role: runtime.RoleAssistant, Content: it.Content, ToolCalls: toolCalls})
			for _, call := range d.ToolCalls {
				content := unfinished
				if isToolNamed(call.Name, tools.AskUserName) {
					content = supersededQuestionToolResult
				}
				if result, ok := results[it.TurnID+"/"+call.ID]; ok && result.Status != assistant.ItemInProgress {
					content = result.Content
					if isToolNamed(call.Name, tools.ReadUIName) {
						content = tools.RedactReadUIResult(content)
					}
				}
				out = append(out, runtime.Message{Role: runtime.RoleTool, ToolCallID: call.ID, Name: call.Name, Content: content})
			}
		}
	}
	return out
}
