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
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const (
	maxTrackedSubagents   = 256
	maxSubagentSteps      = 200
	maxSubagentFieldBytes = 8 << 10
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
		Method   string          `json:"method"`
		ThreadID string          `json:"threadId"`
		Params   json.RawMessage `json:"params"`
	}
	if json.Unmarshal(data, &legacy) != nil || strings.TrimSpace(legacy.ThreadID) == "" || legacy.Method == "" {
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
		st.Role = boundSubagentText(v)
	}
	if v := strings.TrimSpace(ev.AgentType); v != "" {
		st.AgentType = boundSubagentText(v)
	}
	if v := strings.TrimSpace(ev.Model); v != "" {
		st.Model = boundSubagentText(v)
	}
	if v := strings.TrimSpace(ev.Prompt); v != "" && st.Prompt == "" {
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
	case harness.SubagentActionCompleted:
		if st.Status == SubagentRunning {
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
			st.Status = SubagentFailed
			st.Error = boundSubagentText(firstNonEmpty(ev.Text, "Subagent failed"))
		}
	case harness.SubagentActionCancelled:
		if st.Status == SubagentRunning {
			st.Status = SubagentCancelled
		}
	}

	if observer, ok := s.obs.(SubagentObserver); ok {
		observer.Subagent(cloneSubagentState(*st))
	}
}

func (s *stream) endOpenSubagents(phase runner.Phase) {
	if len(s.subagents) == 0 {
		return
	}
	observer, hasObs := s.obs.(SubagentObserver)
	for _, st := range s.subagents {
		if st == nil || st.Status != SubagentRunning {
			continue
		}
		for i := range st.Steps {
			if st.Steps[i].Kind == "tool" && (st.Steps[i].Status == "" || st.Steps[i].Status == "in_progress") {
				if phase == runner.PhaseCompleted {
					st.Steps[i].Status = "completed"
				} else {
					st.Steps[i].Status = "failed"
					st.Steps[i].Failed = true
				}
			}
		}
		switch phase {
		case runner.PhaseCancelled:
			st.Status = SubagentCancelled
		case runner.PhaseFailed:
			st.Status = SubagentFailed
			if st.Error == "" {
				st.Error = "The parent attempt failed before this subagent finished"
			}
		default:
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
	if status == "" {
		status = "in_progress"
	}
	for i := range st.Steps {
		if st.Steps[i].Kind == "tool" && st.Steps[i].ID == id {
			if tool.Name != "" {
				st.Steps[i].Name = boundSubagentText(tool.Name)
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

func boundSubagentText(text string) string {
	if len(text) <= maxSubagentFieldBytes {
		return text
	}
	cut := maxSubagentFieldBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "…[truncated]"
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
