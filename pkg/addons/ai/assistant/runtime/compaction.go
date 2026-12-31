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
	"fmt"
	"strings"
)

// The compaction prompt and summary preamble are adapted from OpenAI Codex
// commit 003ec63bba93cf994246799f795a6a4f6d67743a,
// codex-rs/prompts/templates/compact/{prompt,summary_prefix}.md. Copyright
// OpenAI; used under the Apache License, Version 2.0.
const (
	// CompactionPrompt asks a model to summarize the conversation before it.
	CompactionPrompt = `You are performing a CONTEXT CHECKPOINT COMPACTION. Create a handoff summary for another LLM that will resume the task.

Include:
- Current progress and key decisions made
- Files already read and key facts learned from them (list exact paths; do NOT re-read these files unless they have been modified)
- Files created, modified, or deleted so far (list exact paths and what changed)
- The immediate next write, edit, or mutating action to take upon resuming (concrete file path or tool call, not another broad read pass)
- Important context, constraints, or user preferences
- What remains to be done (clear next steps)
- Any critical data, examples, or references needed to continue

Be concise, structured, and focused on helping the next LLM seamlessly continue the work without re-reading already-inspected files.`

	// SummaryPrefix introduces a summary to the model that reads it.
	SummaryPrefix = "Another language model started to solve this problem and produced a summary of its thinking process. You also have access to the state of the tools that were used by that language model. Use this to build on the work that has already been done and avoid duplicating work. Here is the summary produced by the other language model, use the information in this summary to assist with your own analysis:"
)

// Compacted is the conversation a compaction leaves: the user messages it
// kept verbatim, then the summary. Every runtime and the engine's transcript
// projection build it the same way, so a turn resumed from the transcript
// and one resumed from a checkpoint read alike.
func Compacted(retained []string, summary string) []Message {
	out := make([]Message, 0, len(retained)+1)
	for _, text := range retained {
		out = append(out, Message{Role: RoleUser, Content: text})
	}
	return append(out, Message{Role: RoleUser, Content: SummaryPrefix + "\n" + strings.TrimSpace(summary)})
}

// CompactedWithTail is Compacted followed by a token-bounded tail of recent
// complete assistant tool-call rounds preserved verbatim across compaction.
func CompactedWithTail(retained []string, summary string, tail []Message) []Message {
	out := Compacted(retained, summary)
	if len(tail) == 0 {
		return out
	}
	return append(out, tail...)
}

// IsSummary reports a message Compacted made from a summary.
func IsSummary(m Message) bool {
	return m.Role == RoleUser && strings.HasPrefix(m.Content, SummaryPrefix)
}

// ValidatePairing rejects a conversation a model API would refuse: an
// assistant's calls must each be answered by a tool message, contiguously,
// before anything else, and a tool message must answer a call.
func ValidatePairing(messages []Message) error {
	pending := map[string]bool{}
	for i, m := range messages {
		if len(pending) > 0 && m.Role != RoleTool {
			return fmt.Errorf("message %d: a tool-call group is interrupted before all results arrive", i)
		}
		switch m.Role {
		case RoleAssistant:
			for _, call := range m.ToolCalls {
				if call.ID == "" {
					return fmt.Errorf("message %d: a tool call has no id", i)
				}
				if pending[call.ID] {
					return fmt.Errorf("message %d: tool call id %s is repeated", i, call.ID)
				}
				pending[call.ID] = true
			}
		case RoleTool:
			if !pending[m.ToolCallID] {
				return fmt.Errorf("message %d: tool result %q answers no open call", i, m.ToolCallID)
			}
			delete(pending, m.ToolCallID)
		}
	}
	if len(pending) > 0 {
		return fmt.Errorf("a tool call has no result")
	}
	return nil
}
