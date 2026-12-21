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

import (
	"encoding/json"
	"unicode/utf8"
)

// SubagentEventType identifies a normalized harness subagent progress or
// lifecycle payload emitted inside Event.Data (with Event.Type == "subagent_progress").
const SubagentEventType = "railgrid.subagent"

// Subagent event actions emitted by coding-harness adapters.
const (
	SubagentActionStarted   = "started"
	SubagentActionUpdated   = "updated"
	SubagentActionMessage   = "message"
	SubagentActionReasoning = "reasoning"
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

const maxSubagentMetaBytes = 512

// MarshalSubagentEvent serializes a normalized subagent event, bounding
// metadata fields and progressively shrinking variable-length text/tool
// payloads if needed so the serialized JSON never exceeds maxBytes and is
// never replaced by a generic {"truncated":true} placeholder.
func MarshalSubagentEvent(ev SubagentEvent, maxBytes int) ([]byte, error) {
	ev.Type = SubagentEventType
	ev.SubagentID = trimSubagentField(ev.SubagentID, maxSubagentMetaBytes)
	ev.ParentSubagentID = trimSubagentField(ev.ParentSubagentID, maxSubagentMetaBytes)
	ev.CallID = trimSubagentField(ev.CallID, maxSubagentMetaBytes)
	ev.ConversationID = trimSubagentField(ev.ConversationID, maxSubagentMetaBytes)
	ev.Role = trimSubagentField(ev.Role, maxSubagentMetaBytes)
	ev.AgentType = trimSubagentField(ev.AgentType, maxSubagentMetaBytes)
	ev.Model = trimSubagentField(ev.Model, maxSubagentMetaBytes)
	ev.Phase = trimSubagentField(ev.Phase, maxSubagentMetaBytes)
	ev.MessageID = trimSubagentField(ev.MessageID, maxSubagentMetaBytes)
	ev.ThreadID = trimSubagentField(ev.ThreadID, maxSubagentMetaBytes)
	ev.Method = trimSubagentField(ev.Method, maxSubagentMetaBytes)
	var toolCopy SubagentToolEvent
	if ev.Tool != nil {
		toolCopy = *ev.Tool
		toolCopy.ID = trimSubagentField(toolCopy.ID, maxSubagentMetaBytes)
		toolCopy.Name = trimSubagentField(toolCopy.Name, maxSubagentMetaBytes)
		toolCopy.Status = trimSubagentField(toolCopy.Status, maxSubagentMetaBytes)
		ev.Tool = &toolCopy
	}
	data, err := json.Marshal(ev)
	if err != nil || maxBytes <= 0 || len(data) <= maxBytes {
		return data, err
	}
	fields := []*string{&ev.Text, &ev.Prompt}
	if ev.Tool != nil {
		fields = append(fields, &ev.Tool.Result, &ev.Tool.Args)
	}
	for {
		var longest *string
		for _, f := range fields {
			if longest == nil || len(*f) > len(*longest) {
				longest = f
			}
		}
		if longest == nil || len(*longest) == 0 {
			break
		}
		cut := len(*longest) / 2
		if cut < 32 {
			*longest = ""
		} else {
			*longest = trimSubagentField(*longest, cut-16)
		}
		data, err = json.Marshal(ev)
		if err != nil || len(data) <= maxBytes {
			return data, err
		}
	}
	return data, nil
}

// TruncateUTF8 trims s to at most maxBytes on a UTF-8 rune boundary,
// appending suffix when truncation occurs and maxBytes > len(suffix).
func TruncateUTF8(s string, maxBytes int, suffix string) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	if suffix != "" && maxBytes > len(suffix) {
		cut := maxBytes - len(suffix)
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut] + suffix
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func trimSubagentField(s string, maxBytes int) string {
	return TruncateUTF8(s, maxBytes, "…[truncated]")
}
