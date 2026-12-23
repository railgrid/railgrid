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

package dispatch

import (
	"bytes"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const (
	maxTrackedSubagents      = 256
	maxSubagentSteps         = 200
	maxSubagentFieldBytes    = 8 << 10
	maxSubagentSnapshotBytes = 256 << 10
)

func parseSubagentEvent(data json.RawMessage) (harness.SubagentEvent, bool) {
	if len(data) == 0 {
		return harness.SubagentEvent{}, false
	}
	var ev harness.SubagentEvent
	if json.Unmarshal(data, &ev) == nil && ev.Type == harness.SubagentEventType && strings.TrimSpace(ev.SubagentID) != "" {
		return ev, true
	}
	// Tolerant fallback for older Codex runners that emitted raw
	// {"method","threadId","turnId","params"} subagent_progress payloads.
	var legacy struct {
		Type     string          `json:"type"`
		Method   string          `json:"method"`
		ThreadID string          `json:"threadId"`
		Params   json.RawMessage `json:"params"`
	}
	if json.Unmarshal(data, &legacy) != nil || strings.TrimSpace(legacy.Type) != "" || strings.TrimSpace(legacy.ThreadID) == "" || strings.TrimSpace(legacy.Method) == "" {
		return harness.SubagentEvent{}, false
	}
	paramsTrimmed := bytes.TrimSpace(legacy.Params)
	if len(paramsTrimmed) == 0 || bytes.Equal(paramsTrimmed, []byte("null")) {
		return harness.SubagentEvent{}, false
	}
	return legacyCodexSubagentEvent(legacy.Method, legacy.ThreadID, legacy.Params), true
}

func legacyCodexSubagentEvent(method, threadID string, params json.RawMessage) harness.SubagentEvent {
	ev := harness.SubagentEvent{
		Type:       harness.SubagentEventType,
		Action:     harness.SubagentActionUpdated,
		SubagentID: threadID,
		ThreadID:   threadID,
		Method:     method,
	}
	switch method {
	case "thread/started":
		var p struct {
			Thread struct {
				ParentID string `json:"parentThreadId"`
				Name     string `json:"name"`
			} `json:"thread"`
		}
		_ = json.Unmarshal(params, &p)
		ev.Action = harness.SubagentActionStarted
		ev.ParentSubagentID = p.Thread.ParentID
		ev.Role = firstNonEmpty(p.Thread.Name, "Subagent")
	case "turn/completed":
		var p struct {
			Turn struct {
				Status     string `json:"status"`
				DurationMS *int64 `json:"durationMs"`
			} `json:"turn"`
		}
		_ = json.Unmarshal(params, &p)
		if p.Turn.DurationMS != nil {
			ev.DurationMS = *p.Turn.DurationMS
		}
		switch strings.ToLower(strings.TrimSpace(p.Turn.Status)) {
		case "failed":
			ev.Action = harness.SubagentActionFailed
		case "interrupted", "cancelled":
			ev.Action = harness.SubagentActionCancelled
		default:
			ev.Action = harness.SubagentActionCompleted
		}
	case "error":
		ev.Action = harness.SubagentActionFailed
	}
	return ev
}

func (s *stream) observeSubagent(ev harness.SubagentEvent) {
	id := strings.TrimSpace(ev.SubagentID)
	if id == "" {
		return
	}
	if s.subagents == nil {
		s.subagents = map[string]*SubagentState{}
	}
	st := s.subagents[id]
	var before SubagentState
	hasBefore := false
	isNew := st == nil
	if st == nil {
		if len(s.subagents) >= maxTrackedSubagents {
			return
		}
		st = &SubagentState{
			ID:     id,
			Role:   boundSubagentText(firstNonEmpty(ev.Role, ev.AgentType, "Subagent")),
			Status: SubagentRunning,
		}
		s.subagents[id] = st
	} else {
		before = cloneSubagentState(*st)
		hasBefore = true
		if ev.Action == harness.SubagentActionStarted && st.Status != SubagentRunning {
			st.Status = SubagentRunning
			st.Inferred = false
			st.Error = ""
			st.Final = ""
		}
	}
	if v := strings.TrimSpace(ev.ParentSubagentID); v != "" && st.ParentSubagentID == "" {
		st.ParentSubagentID = v
	}
	if v := strings.TrimSpace(ev.CallID); v != "" && st.CallID == "" {
		st.CallID = v
	}
	if v := strings.TrimSpace(ev.ConversationID); v != "" {
		st.ConversationID = v
	}
	if v := strings.TrimSpace(ev.Role); v != "" {
		if st.Role == "" || st.Role == "Subagent" || v != "Subagent" {
			st.Role = boundSubagentText(v)
		}
	}
	if v := strings.TrimSpace(ev.AgentType); v != "" {
		st.AgentType = boundSubagentText(v)
	}
	if v := strings.TrimSpace(ev.Model); v != "" {
		st.Model = boundSubagentText(v)
	}
	if v := strings.TrimSpace(ev.Prompt); v != "" && (st.Prompt == "" || (!isNew && ev.Action == harness.SubagentActionStarted)) {
		st.Prompt = boundSubagentText(v)
	}
	if ev.DurationMS > 0 {
		st.DurationMS = ev.DurationMS
	}

	switch ev.Action {
	case harness.SubagentActionTool:
		if ev.Tool != nil {
			upsertSubagentToolStep(st, *ev.Tool)
		}
	case harness.SubagentActionMessage:
		if strings.TrimSpace(ev.Text) != "" {
			upsertSubagentMessageStep(st, ev.MessageID, ev.Phase, ev.Text)
		}
	case harness.SubagentActionReasoning:
		if strings.TrimSpace(ev.Text) != "" {
			upsertSubagentReasoningStep(st, ev.MessageID, ev.Text)
		}
	case harness.SubagentActionCompleted:
		if st.Status == SubagentRunning {
			settleOpenSubagentToolSteps(st, "completed", false)
			st.Status = SubagentCompleted
			st.Inferred = ev.Inferred
			final := strings.TrimSpace(ev.Text)
			if final == "" {
				final = lastSubagentMessageText(st)
			}
			st.Final = boundSubagentText(final)
		}
	case harness.SubagentActionFailed:
		if st.Status == SubagentRunning {
			settleOpenSubagentToolSteps(st, "failed", true)
			st.Status = SubagentFailed
			st.Inferred = ev.Inferred
			st.Error = boundSubagentText(firstNonEmpty(ev.Text, "Subagent failed"))
		}
	case harness.SubagentActionCancelled:
		if st.Status == SubagentRunning {
			settleOpenSubagentToolSteps(st, "cancelled", false)
			st.Status = SubagentCancelled
			st.Inferred = ev.Inferred
		}
	}

	if hasBefore && reflect.DeepEqual(before, *st) {
		return
	}
	if observer, ok := s.obs.(SubagentObserver); ok {
		observer.Subagent(cloneSubagentState(*st))
	}
}

func isOpenSubagentToolStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "in_progress", "inprogress", "pending", "running", "started":
		return true
	default:
		return false
	}
}

func settleOpenSubagentToolSteps(st *SubagentState, status string, failed bool) {
	for i := range st.Steps {
		if st.Steps[i].Kind == "tool" && isOpenSubagentToolStatus(st.Steps[i].Status) {
			st.Steps[i].Status = status
			if failed {
				st.Steps[i].Failed = true
			}
		}
	}
}

func (s *stream) endOpenSubagents(phase runner.Phase) {
	if len(s.subagents) == 0 {
		return
	}
	observer, hasObs := s.obs.(SubagentObserver)
	ids := make([]string, 0, len(s.subagents))
	for id, st := range s.subagents {
		if st != nil && st.Status == SubagentRunning {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		st := s.subagents[id]
		switch phase {
		case runner.PhaseCancelled:
			settleOpenSubagentToolSteps(st, "cancelled", false)
			st.Status = SubagentCancelled
		case runner.PhaseFailed:
			settleOpenSubagentToolSteps(st, "failed", true)
			st.Status = SubagentFailed
			if st.Error == "" {
				st.Error = "The parent attempt failed before this subagent finished"
			}
		default:
			settleOpenSubagentToolSteps(st, "completed", false)
			st.Status = SubagentCompleted
			st.Inferred = true
			if st.Final == "" {
				st.Final = lastSubagentMessageText(st)
			}
		}
		if hasObs {
			observer.Subagent(cloneSubagentState(*st))
		}
	}
}

func upsertSubagentToolStep(st *SubagentState, tool harness.SubagentToolEvent) {
	id := strings.TrimSpace(tool.ID)
	if id == "" {
		id = strings.TrimSpace(tool.Name)
	}
	if id == "" {
		id = "tool"
	}
	status := strings.ToLower(strings.TrimSpace(tool.Status))
	if isOpenSubagentToolStatus(status) {
		status = "in_progress"
	}
	for i := range st.Steps {
		if st.Steps[i].Kind == "tool" && st.Steps[i].ID == id {
			if name := strings.TrimSpace(tool.Name); name != "" && (st.Steps[i].Name == "" || st.Steps[i].Name == "tool" || name != "tool") {
				st.Steps[i].Name = boundSubagentText(name)
			}
			if tool.Args != "" {
				st.Steps[i].Args = boundSubagentText(tool.Args)
			}
			st.Steps[i].Status = status
			if tool.Result != "" {
				st.Steps[i].Result = boundSubagentText(tool.Result)
			}
			st.Steps[i].Failed = tool.Failed
			if tool.ExitCode != nil {
				v := *tool.ExitCode
				st.Steps[i].ExitCode = &v
			}
			if tool.DurationMS > 0 {
				st.Steps[i].DurationMS = tool.DurationMS
			}
			return
		}
	}
	if len(st.Steps) >= maxSubagentSteps {
		return
	}
	var exitCode *int64
	if tool.ExitCode != nil {
		v := *tool.ExitCode
		exitCode = &v
	}
	st.Steps = append(st.Steps, SubagentStep{
		ID:         id,
		Kind:       "tool",
		Name:       boundSubagentText(firstNonEmpty(tool.Name, "tool")),
		Args:       boundSubagentText(tool.Args),
		Status:     status,
		Result:     boundSubagentText(tool.Result),
		Failed:     tool.Failed,
		ExitCode:   exitCode,
		DurationMS: tool.DurationMS,
	})
}

func upsertSubagentMessageStep(st *SubagentState, msgID, phase, text string) {
	id := strings.TrimSpace(msgID)
	bounded := boundSubagentText(text)
	if id != "" {
		for i := range st.Steps {
			if st.Steps[i].Kind == "message" && st.Steps[i].ID == id {
				st.Steps[i].Text = bounded
				if phase != "" {
					st.Steps[i].Phase = phase
				}
				return
			}
		}
	}
	if len(st.Steps) >= maxSubagentSteps {
		return
	}
	if id == "" {
		id = st.ID + "-msg-" + itoa(len(st.Steps)+1)
	}
	st.Steps = append(st.Steps, SubagentStep{
		ID:    id,
		Kind:  "message",
		Phase: phase,
		Text:  bounded,
	})
}

func upsertSubagentReasoningStep(st *SubagentState, msgID, text string) {
	id := strings.TrimSpace(msgID)
	bounded := boundSubagentText(text)
	if id != "" {
		for i := range st.Steps {
			if st.Steps[i].Kind == "reasoning" && st.Steps[i].ID == id {
				st.Steps[i].Text = bounded
				return
			}
		}
	}
	if len(st.Steps) >= maxSubagentSteps {
		return
	}
	if id == "" {
		id = st.ID + "-reasoning-" + itoa(len(st.Steps)+1)
	}
	st.Steps = append(st.Steps, SubagentStep{
		ID:   id,
		Kind: "reasoning",
		Text: bounded,
	})
}

func lastSubagentMessageText(st *SubagentState) string {
	for i := len(st.Steps) - 1; i >= 0; i-- {
		if st.Steps[i].Kind == "message" && strings.TrimSpace(st.Steps[i].Text) != "" {
			return st.Steps[i].Text
		}
	}
	return ""
}

func cloneSubagentState(st SubagentState) SubagentState {
	if len(st.Steps) > 0 {
		steps := make([]SubagentStep, len(st.Steps))
		for i, step := range st.Steps {
			if step.ExitCode != nil {
				v := *step.ExitCode
				step.ExitCode = &v
			}
			steps[i] = step
		}
		st.Steps = steps
	}
	return st
}

func cloneSubagentsMap(src map[string]*SubagentState) map[string]*SubagentState {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]*SubagentState, len(src))
	for id, st := range src {
		if st == nil {
			continue
		}
		cp := cloneSubagentState(*st)
		out[id] = &cp
	}
	return out
}

func boundedSubagentsSnapshot(src map[string]*SubagentState) map[string]*SubagentState {
	out := cloneSubagentsMap(src)
	if len(out) == 0 {
		return nil
	}
	// Strip verbose reasoning steps so they are never persisted into turn checkpoints.
	for _, st := range out {
		if len(st.Steps) == 0 {
			continue
		}
		hasReasoning := false
		for _, step := range st.Steps {
			if step.Kind == "reasoning" {
				hasReasoning = true
				break
			}
		}
		if !hasReasoning {
			continue
		}
		filtered := make([]SubagentStep, 0, len(st.Steps))
		for _, step := range st.Steps {
			if step.Kind == "reasoning" {
				continue
			}
			filtered = append(filtered, step)
		}
		st.Steps = filtered
	}
	if raw, err := json.Marshal(out); err == nil && len(raw) <= maxSubagentSnapshotBytes {
		return out
	}
	// Pass 1: drop bulky step payloads while keeping step structure and lifecycle state.
	for _, st := range out {
		for i := range st.Steps {
			st.Steps[i].Args = ""
			st.Steps[i].Result = ""
			st.Steps[i].Text = ""
		}
	}
	if raw, err := json.Marshal(out); err == nil && len(raw) <= maxSubagentSnapshotBytes {
		return out
	}
	// Pass 2: trim subagent prose and drop steps on settled subagents first.
	for _, st := range out {
		st.Prompt = ""
		if len(st.Final) > 512 {
			cut := 512
			for cut > 0 && !utf8.RuneStart(st.Final[cut]) {
				cut--
			}
			st.Final = st.Final[:cut]
		}
		if st.Status != SubagentRunning {
			st.Steps = nil
		}
	}
	if raw, err := json.Marshal(out); err == nil && len(raw) <= maxSubagentSnapshotBytes {
		return out
	}
	for _, st := range out {
		st.Steps = nil
		st.Final = ""
		st.Error = ""
	}
	if raw, err := json.Marshal(out); err == nil && len(raw) <= maxSubagentSnapshotBytes {
		return out
	}
	// Pass 4: trim metadata fields tightly if 256 entries still exceed the budget.
	for _, st := range out {
		st.Role = trimUTF8Bytes(st.Role, 128)
		st.AgentType = trimUTF8Bytes(st.AgentType, 128)
		st.Model = trimUTF8Bytes(st.Model, 128)
	}
	if raw, err := json.Marshal(out); err == nil && len(raw) <= maxSubagentSnapshotBytes {
		return out
	}
	// Pass 5: evict settled entries first, then remaining entries in sorted order.
	ids := make([]string, 0, len(out))
	for id := range out {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, settledOnly := range []bool{true, false} {
		for _, id := range ids {
			st := out[id]
			if st == nil || (settledOnly && st.Status == SubagentRunning) {
				continue
			}
			delete(out, id)
			if raw, err := json.Marshal(out); err == nil && len(raw) <= maxSubagentSnapshotBytes {
				return out
			}
		}
	}
	return out
}

func trimUTF8Bytes(s string, maxBytes int) string {
	return harness.TruncateUTF8(s, maxBytes, "")
}

func boundSubagentText(text string) string {
	return harness.TruncateUTF8(text, maxSubagentFieldBytes, "…[truncated]")
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
