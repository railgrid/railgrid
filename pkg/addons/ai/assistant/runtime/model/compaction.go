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
	"encoding/json"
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

	// Tier-1 micro-compaction prunes stale oversized tool results before
	// resorting to full summary compaction, only when it reclaims at least
	// pruneMinSavingsPercent of the usable budget (avoiding per-round KV-cache
	// thrashing for tiny savings).
	pruneRetainToolRounds    = 4
	pruneMinToolBytes        = 2 << 10
	pruneMinSavingsPercent   = 10
	pruneImageTokensEstimate = 1000
	pruneMaxSpillHandles     = 6
	prunedToolOutputPrefix   = "[tool output cleared: "
	prunedToolErrorPrefix    = "[tool error cleared: "
	clearedToolImageNotice   = "[tool image cleared]"

	// Tier-2 tail-preserving compaction keeps up to compactionTailRounds of the
	// newest trailing complete tool-call rounds verbatim when they fit within
	// compactionTailPercent of the usable context budget.
	compactionTailRounds  = 2
	compactionTailPercent = 10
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
	for _, part := range l.in.TurnSystem {
		n += tokens(part)
	}
	for _, spec := range l.specs {
		n += tokens(spec.Name) + tokens(spec.Description) + tokens(string(spec.Schema))
	}
	heuristic := n + messagesTokens(l.st.Messages)
	if l.lastInputTokens > 0 && l.lastMsgCount <= len(l.st.Messages) {
		calibrated := int(l.lastInputTokens) + messagesTokens(l.st.Messages[l.lastMsgCount:])
		return max(heuristic, calibrated)
	}
	return heuristic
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

type toolGroup struct {
	start int // index of RoleAssistant with non-empty ToolCalls
	end   int // exclusive index after its contiguous RoleTool replies
}

func findToolGroups(messages []runtime.Message) []toolGroup {
	var groups []toolGroup
	for i := 0; i < len(messages); i++ {
		if messages[i].Role != runtime.RoleAssistant || len(messages[i].ToolCalls) == 0 {
			continue
		}
		j := i + 1
		for j < len(messages) && messages[j].Role == runtime.RoleTool {
			j++
		}
		if j > i+1 {
			groups = append(groups, toolGroup{start: i, end: j})
		}
		i = j - 1
	}
	return groups
}

// briefTargetFromMap scans a JSON object for the first non-empty display
// hint key used in pruned tool-result stubs.
func briefTargetFromMap(args map[string]any) string {
	for _, key := range []string{"path", "command", "argv", "query", "attachmentID", "name", "project", "url"} {
		v, ok := args[key]
		if !ok || v == nil {
			continue
		}
		var val string
		switch x := v.(type) {
		case string:
			val = x
		case []any:
			parts := make([]string, 0, len(x))
			for _, elem := range x {
				if s, ok := elem.(string); ok {
					parts = append(parts, s)
				}
			}
			val = strings.Join(parts, " ")
		}
		val = strings.Join(strings.Fields(val), " ")
		if val != "" {
			return val
		}
	}
	return ""
}

// briefToolTarget extracts a short display hint from a tool call's JSON
// arguments so a cleared tool result still tells the model what was inspected.
// For call_tool envelopes it drills into the nested "arguments" object.
func briefToolTarget(rawArgs string) string {
	var args map[string]any
	if err := json.Unmarshal([]byte(rawArgs), &args); err != nil || len(args) == 0 {
		return ""
	}
	var val string
	if name, ok := args["name"].(string); ok {
		name = strings.TrimSpace(name)
		if innerArgs, ok := args["arguments"].(map[string]any); ok && name != "" {
			if inner := briefTargetFromMap(innerArgs); inner != "" {
				val = name + ": " + inner
			} else {
				val = name
			}
		}
	}
	if val == "" {
		val = briefTargetFromMap(args)
	}
	const maxRunes = 60
	if utf8.RuneCountInString(val) > maxRunes {
		r := []rune(val)
		val = string(r[:maxRunes]) + "…"
	}
	return val
}

func (l *loop) minPruneSavings() int {
	return max(l.budget()*pruneMinSavingsPercent/100, 1)
}

func isPrunedToolResult(content string) bool {
	return strings.HasPrefix(content, prunedToolOutputPrefix) || strings.HasPrefix(content, prunedToolErrorPrefix)
}

func appendClearedImageNotice(content string) string {
	if strings.Contains(content, clearedToolImageNotice) {
		return content
	}
	if strings.TrimSpace(content) == "" {
		return clearedToolImageNotice
	}
	return content + "\n" + clearedToolImageNotice
}

func uniqueSpillHandles(content string, maxHandles int) []string {
	matches := extractSpillHandles(content)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	capOut := len(matches)
	if maxHandles > 0 && maxHandles < capOut {
		capOut = maxHandles
	}
	out := make([]string, 0, capOut)
	// Scan backward so the most recent handles (e.g. a spill notice appended at
	// the tail of a tool output) survive when capped, then reverse to preserve
	// original order.
	for i := len(matches) - 1; i >= 0; i-- {
		h := matches[i]
		if seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
		if maxHandles > 0 && len(out) >= maxHandles {
			break
		}
	}
	slices.Reverse(out)
	return out
}

// pruneToolResults replaces oversized tool outputs older than the newest
// pruneRetainToolRounds tool-call groups with compact stubs inside runtime
// state only (never modifying the durable user-facing transcript). Mutations
// are applied only if they reclaim at least minSavingsTokens tokens so small
// per-round clearances do not repeatedly bust the prompt KV cache.
func (l *loop) pruneToolResults(minSavingsTokens int) int {
	groups := findToolGroups(l.st.Messages)
	if len(groups) <= pruneRetainToolRounds {
		recordPruneMetric("skipped")
		return 0
	}
	type pruneEdit struct {
		idx   int
		stub  string
		saved int
	}
	var edits []pruneEdit
	totalSaved := 0
	for _, g := range groups[:len(groups)-pruneRetainToolRounds] {
		callByID := make(map[string]runtime.ToolCall, len(l.st.Messages[g.start].ToolCalls))
		for _, c := range l.st.Messages[g.start].ToolCalls {
			callByID[c.ID] = c
		}
		for idx := g.start + 1; idx < g.end; idx++ {
			m := &l.st.Messages[idx]
			if m.Role != runtime.RoleTool {
				continue
			}
			origBytes := len(m.Content)
			if origBytes <= pruneMinToolBytes || isPrunedToolResult(m.Content) {
				if len(m.Images) > 0 {
					stub := appendClearedImageNotice(m.Content)
					saved := len(m.Images) * pruneImageTokensEstimate
					edits = append(edits, pruneEdit{idx: idx, stub: stub, saved: saved})
					totalSaved += saved
				}
				continue
			}
			call := callByID[m.ToolCallID]
			name := m.Name
			if name == "" {
				name = call.Name
			}
			if name == "" {
				name = "tool"
			}
			failed := isFailedToolMessage(*m)
			prefix := prunedToolOutputPrefix
			if failed {
				prefix = prunedToolErrorPrefix
			}
			target := briefToolTarget(call.Arguments)
			var handles []string
			if !failed {
				handles = uniqueSpillHandles(m.Content, pruneMaxSpillHandles)
			}
			var stub string
			if target != "" {
				stub = fmt.Sprintf("%s%s(%s), %d bytes", prefix, name, target, origBytes)
			} else {
				stub = fmt.Sprintf("%s%s, %d bytes", prefix, name, origBytes)
			}
			if len(handles) > 0 {
				stub += fmt.Sprintf("; saved attachment: %s (inspect with read_chat_attachment)", strings.Join(handles, ", "))
			}
			stub += "]"
			if tokens(stub) >= tokens(m.Content) {
				if len(m.Images) > 0 {
					imgStub := appendClearedImageNotice(m.Content)
					saved := len(m.Images) * pruneImageTokensEstimate
					edits = append(edits, pruneEdit{idx: idx, stub: imgStub, saved: saved})
					totalSaved += saved
				}
				continue
			}
			saved := tokens(m.Content) - tokens(stub) + len(m.Images)*pruneImageTokensEstimate
			if saved <= 0 {
				continue
			}
			edits = append(edits, pruneEdit{idx: idx, stub: stub, saved: saved})
			totalSaved += saved
		}
	}
	if len(edits) == 0 || totalSaved < minSavingsTokens {
		recordPruneMetric("skipped")
		return 0
	}
	savedBeforeCalib := 0
	for _, e := range edits {
		l.st.Messages[e.idx].Content = e.stub
		l.st.Messages[e.idx].Images = nil
		if e.idx < l.lastMsgCount {
			savedBeforeCalib += e.saved
		}
	}
	if l.lastInputTokens > 0 {
		l.lastInputTokens = max(l.lastInputTokens-int64(savedBeforeCalib), 0)
	}
	recordPruneMetric("pruned")
	return len(edits)
}

// extractRecentToolTail returns up to maxRounds trailing complete assistant
// tool-call groups (never crossing backward over a user message, summary, or
// plain assistant text message) whose combined estimate fits in tokenBudget.
func extractRecentToolTail(messages []runtime.Message, maxRounds, tokenBudget int) []runtime.Message {
	if maxRounds <= 0 || tokenBudget <= 0 || len(messages) == 0 {
		return nil
	}
	var groups []toolGroup
	i := len(messages) - 1
	for i >= 0 && len(groups) < maxRounds {
		if messages[i].Role != runtime.RoleTool {
			break
		}
		end := i + 1
		for i >= 0 && messages[i].Role == runtime.RoleTool {
			i--
		}
		if i < 0 || messages[i].Role != runtime.RoleAssistant || len(messages[i].ToolCalls) == 0 {
			break
		}
		groups = append(groups, toolGroup{start: i, end: end})
		i--
	}
	if len(groups) == 0 {
		return nil
	}
	slices.Reverse(groups)
	for len(groups) > 0 {
		var flat []runtime.Message
		for _, g := range groups {
			flat = append(flat, messages[g.start:g.end]...)
		}
		if messagesTokens(flat) <= tokenBudget && runtime.ValidatePairing(flat) == nil {
			out := make([]runtime.Message, len(flat))
			copy(out, flat)
			return out
		}
		groups = groups[1:]
	}
	return nil
}

// compact replaces the conversation with the user messages that fit, a
// summary the model writes of the whole of it, and (when preserveTail is true
// and steering is not active) a token-bounded tail of recent complete tool
// rounds. The summary request carries no tools, so nothing it says can be a
// call.
func (l *loop) compact(ctx context.Context, preserveTail bool) error {
	if len(l.st.Pending) > 0 {
		recordCompactionMetric("error")
		return errors.New("model runtime: compaction with calls unanswered")
	}
	history := l.st.Messages
	if err := runtime.ValidatePairing(history); err != nil {
		recordCompactionMetric("error")
		return fmt.Errorf("model runtime: the conversation to compact: %w", err)
	}
	var summary string
	for attempt := 0; ; attempt++ {
		input := append(append([]runtime.Message(nil), history...), runtime.Message{Role: runtime.RoleUser, Content: runtime.CompactionPrompt})
		compactReq := l.request(input, nil)
		compactReq.DynamicSystem = nil
		resp, err := l.client.Stream(ctx, compactReq, nil)
		if err == nil {
			l.st.Usage = addUsage(l.st.Usage, resp.Usage)
			summary = strings.TrimSpace(resp.Content)
			break
		}
		if !llm.IsContextOverflow(err) || attempt == compactionAttempts-1 {
			recordCompactionMetric("error")
			return fmt.Errorf("model runtime: compacting the conversation: %w", err)
		}
		trimmed, ok := dropOldestGroup(history)
		if !ok {
			recordCompactionMetric("error")
			return fmt.Errorf("model runtime: compacting the conversation: %w", err)
		}
		recordCompactionMetric("overflow_retry")
		history = trimmed
	}

	summary = stripCompactionLedger(summary)
	latest := latestUser(l.st.Messages)
	latestTokens := 0
	if latest != "" {
		latestTokens = tokens(latest) + 8
	}
	fixedTokens := l.estimateFixed()
	ledgerRoomTokens := l.budget() - fixedTokens - tokens(runtime.SummaryPrefix) - tokens(summary) - latestTokens
	if summary != "" {
		ledgerRoomTokens -= 2
	}
	ledgerByteCap := min(maxLedgerBytes, max(ledgerRoomTokens*4, 0))
	var ledger string
	var ledgerCounts ledgerStats
	if ledgerByteCap > 0 {
		ledger, ledgerCounts = buildCompactionLedgerWithBudget(l.st.Messages, ledgerByteCap)
	}
	if ledger != "" {
		if summary != "" {
			summary = summary + "\n\n" + ledger
		} else {
			summary = ledger
		}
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
	baseRoom := l.budget() - fixedTokens - tokens(runtime.SummaryPrefix) - tokens(summary)
	room := baseRoom
	if steer {
		room -= tokens(steeringNotice) + 8
	}
	pendingSteerTokens := 0
	if l.st.PendingToolErrorSteer != "" {
		pendingSteerTokens = tokens(l.st.PendingToolErrorSteer) + 8
		room -= pendingSteerTokens
	}
	retained := recentUserMessages(l.st.Messages, room)
	if (steer || pendingSteerTokens > 0) && latest != "" && !slices.Contains(retained, latest) {
		retained = recentUserMessages(l.st.Messages, baseRoom)
	}
	var tail []runtime.Message
	if preserveTail && !steer {
		retainedTokens := 0
		for _, text := range retained {
			retainedTokens += tokens(text) + 8
		}
		if remaining := baseRoom - pendingSteerTokens - retainedTokens - 8; remaining > 0 {
			tailBudget := min(l.budget()*compactionTailPercent/100, remaining)
			tail = extractRecentToolTail(l.st.Messages, compactionTailRounds, tailBudget)
		}
	}
	replacement := runtime.CompactedWithTail(retained, summary, tail)
	if err := runtime.ValidatePairing(replacement); err != nil {
		recordCompactionMetric("error")
		return fmt.Errorf("model runtime: compaction: %w", err)
	}
	if latest != "" && !keeps(replacement, latest) {
		recordCompactionMetric("error")
		return errors.New("model runtime: compaction dropped the latest user message; the turn's own message is larger than the context window")
	}
	if err := l.sink.Compacted(ctx, summary, retained); err != nil {
		recordCompactionMetric("error")
		return err
	}
	recordCompactionMetric("ok")
	recordLedgerEntriesMetric("spill_handle", ledgerCounts.spillHandles)
	recordLedgerEntriesMetric("file_modified", ledgerCounts.filesModified)
	recordLedgerEntriesMetric("file_read", ledgerCounts.filesRead)
	recordLedgerEntriesMetric("deferred_tool", ledgerCounts.deferredTools)
	if steer {
		replacement = append(replacement, runtime.Message{Role: runtime.RoleUser, Content: steeringNotice})
	}
	if l.st.PendingToolErrorSteer != "" {
		replacement = append(replacement, runtime.Message{Role: runtime.RoleUser, Content: l.st.PendingToolErrorSteer})
	}
	l.st.Messages = replacement
	l.lastInputTokens = 0
	l.lastMsgCount = 0
	l.st.NoProgressCompactions = nextNoProgress
	l.st.ProgressSinceCompact = false
	return nil
}

// estimateFixed is the part of every request compaction cannot shrink.
func (l *loop) estimateFixed() int {
	saved := l.st.Messages
	savedInput := l.lastInputTokens
	savedCount := l.lastMsgCount
	l.st.Messages = nil
	l.lastInputTokens = 0
	l.lastMsgCount = 0
	defer func() {
		l.st.Messages = saved
		l.lastInputTokens = savedInput
		l.lastMsgCount = savedCount
	}()
	return l.estimate()
}

// isCompactionSteering reports a synthetic steering reminder injected by the
// compaction thrash guard. Compaction never retains it as user history.
func isCompactionSteering(m runtime.Message) bool {
	return m.Role == runtime.RoleUser && (m.Content == compactionSteeringNotice || m.Content == compactionReadOnlySteeringNotice)
}

// isSyntheticUserMessage reports any runtime-injected synthetic user prompt
// (compaction steering, output continuation nudges, or tool-error loop
// steering) that compaction must never preserve as a user turn.
func isSyntheticUserMessage(m runtime.Message) bool {
	if m.Role != runtime.RoleUser {
		return false
	}
	return isCompactionSteering(m) ||
		m.Content == outputContinuationPrompt ||
		strings.HasPrefix(m.Content, toolErrorSteeringPrefix)
}

// recentUserMessages keeps the newest user messages that fit in room,
// oldest first, leaving earlier summaries and synthetic runtime reminders
// out: the new summary covers them.
func recentUserMessages(messages []runtime.Message, room int) []string {
	var kept []string
	for i := len(messages) - 1; i >= 0 && room > 0; i-- {
		m := messages[i]
		if m.Role != runtime.RoleUser || runtime.IsSummary(m) || isSyntheticUserMessage(m) || strings.TrimSpace(m.Content) == "" {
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
		if m := messages[i]; m.Role == runtime.RoleUser && !runtime.IsSummary(m) && !isSyntheticUserMessage(m) && strings.TrimSpace(m.Content) != "" {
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
