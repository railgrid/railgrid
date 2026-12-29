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

package model

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	llm "github.com/railgrid/railgrid/pkg/addons/ai/assistant/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
)

// reservePercent of the context window is left for the answer and for the
// estimate being an estimate.
const reservePercent = 25

// compactionAttempts bounds how often a compaction request that itself
// overflows is retried with its oldest message group dropped.
const compactionAttempts = 3

const (
	// compactionSteerThreshold is the number of consecutive compactions
	// without forward progress (a succeeding write or novel read tool call)
	// after which the runtime injects a steering reminder.
	compactionSteerThreshold = 2

	// compactionStopThreshold is the number of consecutive compactions without
	// forward progress after which the runtime exits cleanly to break a
	// compaction thrash loop.
	compactionStopThreshold = 4
)

// compactionSteeringNotice is injected as a synthetic user message after
// compactionSteerThreshold consecutive no-progress compactions when the turn
// has write tools available.
const compactionSteeringNotice = "System reminder: Context has been compacted multiple times without any mutating tool calls or file edits. Stop re-reading files you already inspected—use the summary above to write or edit changes now, or split the remaining work into a smaller phase and report progress."

// compactionReadOnlySteeringNotice is injected instead of
// compactionSteeringNotice when the turn has no write tools available.
const compactionReadOnlySteeringNotice = "System reminder: Context has been compacted multiple times while repeating previously executed read calls. Stop re-reading the same inputs—synthesize what you already gathered from the summary above and answer now."

// compactionLoopNotice is the answer of a turn stopped after reaching
// compactionStopThreshold consecutive no-progress compactions.
var compactionLoopNotice = fmt.Sprintf("Stopped after %d consecutive context compactions without new progress. Split the remaining work into a smaller phase and send a message to continue.", compactionStopThreshold)

// errCompactionLoop signals loop.run that a compaction inside loop.ask hit
// compactionStopThreshold and the turn should exit cleanly.
var errCompactionLoop = errors.New("model runtime: compaction loop limit reached")

// tokens is the four-characters-a-token estimate every part of the loop
// uses; it only has to be right enough to compact before the provider
// refuses.
func tokens(s string) int { return (utf8.RuneCountInString(s) + 3) / 4 }

func (l *loop) window() int64 {
	if w := l.client.ContextWindow(); w > 0 {
		return w
	}
	return l.r.opts.ContextWindow
}

// budget is what the system prompt, the tools and the conversation may take.
func (l *loop) budget() int {
	return int(l.window() * (100 - reservePercent) / 100)
}

func (l *loop) estimate() int {
	n := 0
	for _, part := range l.in.System {
		n += tokens(part)
	}
	for _, spec := range l.specs {
		n += tokens(spec.Name) + tokens(spec.Description) + tokens(string(spec.Schema))
	}
	return n + messagesTokens(l.st.Messages)
}

func messagesTokens(messages []runtime.Message) int {
	n := 0
	for _, m := range messages {
		n += tokens(m.Content) + tokens(string(m.Continuation)) + 8
		for _, c := range m.ToolCalls {
			n += tokens(c.Name) + tokens(c.Arguments) + tokens(c.ThoughtSignature) + 8
		}
	}
	return n
}

// compact replaces the conversation with the user messages that fit and a
// summary the model writes of the whole of it. The summary request carries
// no tools, so nothing it says can be a call.
func (l *loop) compact(ctx context.Context) error {
	if len(l.st.Pending) > 0 {
		return errors.New("model runtime: compaction with calls unanswered")
	}
	history := l.st.Messages
	if err := runtime.ValidatePairing(history); err != nil {
		return fmt.Errorf("model runtime: the conversation to compact: %w", err)
	}
	var summary string
	for attempt := 0; ; attempt++ {
		input := append(append([]runtime.Message(nil), history...), runtime.Message{Role: runtime.RoleUser, Content: runtime.CompactionPrompt})
		resp, err := l.client.Stream(ctx, l.request(input, nil), nil)
		if err == nil {
			l.st.Usage = addUsage(l.st.Usage, resp.Usage)
			summary = strings.TrimSpace(resp.Content)
			break
		}
		if !llm.IsContextOverflow(err) || attempt == compactionAttempts-1 {
			return fmt.Errorf("model runtime: compacting the conversation: %w", err)
		}
		trimmed, ok := dropOldestGroup(history)
		if !ok {
			return fmt.Errorf("model runtime: compacting the conversation: %w", err)
		}
		history = trimmed
	}

	nextNoProgress := l.st.NoProgressCompactions + 1
	if l.st.ProgressSinceCompact {
		nextNoProgress = 0
	}
	steeringNotice := compactionReadOnlySteeringNotice
	if l.hasWriteTools() {
		steeringNotice = compactionSteeringNotice
	}
	steer := nextNoProgress >= compactionSteerThreshold && nextNoProgress < compactionStopThreshold
	baseRoom := l.budget() - l.estimateFixed() - tokens(runtime.SummaryPrefix) - tokens(summary)
	room := baseRoom
	if steer {
		room -= tokens(steeringNotice) + 8
	}
	retained := recentUserMessages(l.st.Messages, room)
	latest := latestUser(l.st.Messages)
	if steer && latest != "" && !slices.Contains(retained, latest) {
		retained = recentUserMessages(l.st.Messages, baseRoom)
	}
	replacement := runtime.Compacted(retained, summary)
	if err := runtime.ValidatePairing(replacement); err != nil {
		return fmt.Errorf("model runtime: compaction: %w", err)
	}
	if latest != "" && !keeps(replacement, latest) {
		return errors.New("model runtime: compaction dropped the latest user message; the turn's own message is larger than the context window")
	}
	if err := l.sink.Compacted(ctx, summary, retained); err != nil {
		return err
	}
	if steer {
		replacement = append(replacement, runtime.Message{Role: runtime.RoleUser, Content: steeringNotice})
	}
	l.st.Messages = replacement
	l.st.NoProgressCompactions = nextNoProgress
	l.st.ProgressSinceCompact = false
	return nil
}

// estimateFixed is the part of every request compaction cannot shrink.
func (l *loop) estimateFixed() int {
	saved := l.st.Messages
	l.st.Messages = nil
	defer func() { l.st.Messages = saved }()
	return l.estimate()
}

// isCompactionSteering reports a synthetic steering reminder injected by the
// compaction thrash guard. Compaction never retains it as user history.
func isCompactionSteering(m runtime.Message) bool {
	return m.Role == runtime.RoleUser && (m.Content == compactionSteeringNotice || m.Content == compactionReadOnlySteeringNotice)
}

// recentUserMessages keeps the newest user messages that fit in room,
// oldest first, leaving earlier summaries and synthetic compaction reminders
// out: the new summary covers them.
func recentUserMessages(messages []runtime.Message, room int) []string {
	var kept []string
	for i := len(messages) - 1; i >= 0 && room > 0; i-- {
		m := messages[i]
		if m.Role != runtime.RoleUser || runtime.IsSummary(m) || isCompactionSteering(m) || strings.TrimSpace(m.Content) == "" {
			continue
		}
		n := tokens(m.Content) + 8
		if n > room {
			break
		}
		room -= n
		kept = append(kept, m.Content)
	}
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}
	return kept
}

func latestUser(messages []runtime.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if m := messages[i]; m.Role == runtime.RoleUser && !runtime.IsSummary(m) && !isCompactionSteering(m) {
			return m.Content
		}
	}
	return ""
}

func keeps(messages []runtime.Message, content string) bool {
	for _, m := range messages {
		if m.Role == runtime.RoleUser && m.Content == content {
			return true
		}
	}
	return false
}

// dropOldestGroup removes the oldest message, with every tool message
// answering it when it is a call, so what is left still pairs. The last
// message is never dropped.
func dropOldestGroup(messages []runtime.Message) ([]runtime.Message, bool) {
	if len(messages) < 2 {
		return nil, false
	}
	end := 1
	for end < len(messages) && messages[end].Role == runtime.RoleTool {
		end++
	}
	if end >= len(messages) {
		return nil, false
	}
	return messages[end:], true
}
