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
	"slices"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

const (
	sessionKindSideQuestion        = "side-question"
	maxSideQuestionParentItems     = 200
	maxSideQuestionParentChars     = 24000
	maxSideQuestionToolResultChars = 500
)

type sideQuestionSettings struct {
	Kind            string `json:"kind"`
	ParentSessionID string `json:"parentSessionId"`
	ParentItemSeq   int64  `json:"parentItemSeq"`
}

const sideQuestionPolicyPrompt = `This is a Side Question opened alongside a main conversation. Answer the user's question concisely and directly without interrupting or polluting the main conversation.
By default, treat this as a read-only Q&A session: you may inspect files, resources, or tools to answer accurately, but do NOT edit files, mutate workspace state, create or deploy resources, or start background work unless the user explicitly asks you to make changes inside this Side Question.`

func parseSideQuestionSettings(raw json.RawMessage) (sideQuestionSettings, bool) {
	if len(raw) == 0 {
		return sideQuestionSettings{}, false
	}
	var parsed sideQuestionSettings
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return sideQuestionSettings{}, false
	}
	if strings.TrimSpace(parsed.Kind) != sessionKindSideQuestion {
		return sideQuestionSettings{}, false
	}
	return parsed, true
}

func (a *Adapter) sideQuestionSystemPrompts(ctx context.Context, tc assistantengine.TurnContext) []string {
	if !chat(tc.Turn.Trigger) {
		return nil
	}
	settings, ok := parseSideQuestionSettings(tc.Session.Settings)
	if !ok {
		return nil
	}
	prompts := []string{sideQuestionPolicyPrompt}

	parentID := strings.TrimSpace(settings.ParentSessionID)
	if parentID == "" || parentID == tc.Session.ID || a.engine == nil {
		return prompts
	}

	actor := strings.TrimSpace(tc.Turn.Actor)
	if actor == "" {
		actor = strings.TrimSpace(tc.Session.CreatedBy)
	}
	// Never escalate to System: private parent sessions stay visible only to viewers who may see them.
	viewer := assistant.Viewer{User: actor}
	parent, err := a.engine.Session(ctx, tc.Session.Scope, viewer, parentID)
	if err != nil || (tc.Session.Visibility == assistant.VisibilityShared && parent.Visibility == assistant.VisibilityPrivate) {
		prompts = append(prompts, "Parent conversation context could not be loaded; answer using available information or ask the user to clarify.")
		return prompts
	}

	cutoff := settings.ParentItemSeq
	if cutoff <= 0 || (parent.ItemSeq > 0 && cutoff > parent.ItemSeq) {
		cutoff = parent.ItemSeq
	}
	if cutoff <= 0 {
		return prompts
	}
	before := int64(math.MaxInt64)
	if cutoff < math.MaxInt64 {
		before = cutoff + 1
	}

	items, err := a.engine.Items(ctx, tc.Session.Scope, viewer, parentID, assistantstore.ListOptions{
		Before: before,
		Limit:  maxSideQuestionParentItems,
	})
	if err != nil {
		prompts = append(prompts, "Parent conversation context could not be loaded; answer using available information or ask the user to clarify.")
		return prompts
	}

	formatted := formatSideQuestionParentItems(items, cutoff)
	if len(formatted) == 0 {
		return prompts
	}

	var b strings.Builder
	b.WriteString("Read-only snapshot of the parent conversation up to the moment this Side Question was opened (do not repeat or continue the parent task unless asked):\n")
	fmt.Fprintf(&b, "<parent_conversation_context session_id=%q title=%q>\n", parent.ID, parent.Title)
	for i, line := range formatted {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(line)
	}
	b.WriteString("\n</parent_conversation_context>")
	prompts = append(prompts, b.String())
	return prompts
}

func formatSideQuestionParentItems(items []assistant.Item, cutoff int64) []string {
	var lines []string
	for _, item := range items {
		if cutoff > 0 && item.Seq > cutoff {
			continue
		}
		if item.Status == assistant.ItemInProgress {
			continue
		}
		switch item.Type {
		case assistant.ItemUserMessage:
			if content := strings.TrimSpace(item.Content); content != "" {
				lines = append(lines, "User: "+content)
			}
		case assistant.ItemAgentMessage:
			if content := strings.TrimSpace(item.Content); content != "" {
				lines = append(lines, "Assistant: "+content)
			}
		case assistant.ItemToolCall:
			var td struct {
				Name  string `json:"name"`
				Error bool   `json:"error"`
			}
			if len(item.Data) > 0 {
				_ = json.Unmarshal(item.Data, &td)
			}
			name := strings.TrimSpace(td.Name)
			if name == "" {
				continue
			}
			summary := strings.Join(strings.Fields(strings.TrimSpace(item.Content)), " ")
			switch {
			case summary != "" && td.Error:
				lines = append(lines, fmt.Sprintf("[Tool %s (failed)]: %s", name, clip(summary, maxSideQuestionToolResultChars)))
			case summary != "":
				lines = append(lines, fmt.Sprintf("[Tool %s]: %s", name, clip(summary, maxSideQuestionToolResultChars)))
			case td.Error:
				lines = append(lines, fmt.Sprintf("[Tool %s (failed)]", name))
			}
		case assistant.ItemCompaction:
			if content := strings.TrimSpace(item.Content); content != "" {
				lines = append(lines, "[Earlier summary]: "+content)
			}
		}
	}
	if len(lines) == 0 {
		return nil
	}

	// Keep the most recent entries up to maxSideQuestionParentChars for deterministic prompt caching.
	keptRev := make([]string, 0, len(lines))
	used := 0
	truncated := false
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		cost := len(line)
		if len(keptRev) > 0 {
			cost++ // newline
		}
		if used+cost > maxSideQuestionParentChars {
			if len(keptRev) == 0 {
				keptRev = append(keptRev, clip(line, maxSideQuestionParentChars))
			}
			truncated = true
			break
		}
		keptRev = append(keptRev, line)
		used += cost
	}
	slices.Reverse(keptRev)
	if truncated {
		keptRev = append([]string{"[Earlier messages in the parent conversation were omitted for brevity.]"}, keptRev...)
	}
	return keptRev
}
