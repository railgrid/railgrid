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

package harness

// SubagentEventType identifies a normalized harness subagent progress or
// lifecycle payload emitted inside Event.Data (with Event.Type == "subagent_progress").
const SubagentEventType = "railgrid.subagent"

// Subagent event actions emitted by coding-harness adapters.
const (
	SubagentActionStarted   = "started"
	SubagentActionUpdated   = "updated"
	SubagentActionMessage   = "message"
	SubagentActionTool      = "tool"
	SubagentActionCompleted = "completed"
	SubagentActionFailed    = "failed"
	SubagentActionCancelled = "cancelled"
)

// SubagentEvent is the normalized, bounded, secret-redacted wire shape emitted
// by harness adapters when a coding harness spawns or drives a subagent.
type SubagentEvent struct {
	Type             string             `json:"type"`
	Action           string             `json:"action"`
	SubagentID       string             `json:"subagentID"`
	ParentSubagentID string             `json:"parentSubagentID,omitempty"`
	CallID           string             `json:"callID,omitempty"`
	ConversationID   string             `json:"conversationID,omitempty"`
	Role             string             `json:"role,omitempty"`
	AgentType        string             `json:"agentType,omitempty"`
	Model            string             `json:"model,omitempty"`
	Prompt           string             `json:"prompt,omitempty"`
	Text             string             `json:"text,omitempty"`
	Phase            string             `json:"phase,omitempty"`
	MessageID        string             `json:"messageID,omitempty"`
	Tool             *SubagentToolEvent `json:"tool,omitempty"`
	DurationMS       int64              `json:"durationMs,omitempty"`
	Inferred         bool               `json:"inferred,omitempty"`
	// Optional Codex passthrough metadata preserved for adapter diagnostics/tests.
	ThreadID string `json:"threadId,omitempty"`
	Method   string `json:"method,omitempty"`
}

// SubagentToolEvent describes one tool call inside a subagent.
type SubagentToolEvent struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Args       string `json:"args,omitempty"`
	Status     string `json:"status,omitempty"`
	Result     string `json:"result,omitempty"`
	Failed     bool   `json:"failed,omitempty"`
	ExitCode   *int64 `json:"exitCode,omitempty"`
	DurationMS int64  `json:"durationMs,omitempty"`
}
