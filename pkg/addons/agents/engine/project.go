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
	"strings"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/api/equality"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

// maxOutput bounds status.output; the whole answer is in the transcript.
const maxOutput = 4096

// Phase is the Run phase of a turn status.
func Phase(status assistant.TurnStatus) string {
	switch status {
	case assistant.TurnRunning:
		return agentsv1alpha1.RunPhaseRunning
	case assistant.TurnWaiting:
		return agentsv1alpha1.RunPhasePendingApproval
	case assistant.TurnCompleted:
		return agentsv1alpha1.RunPhaseSucceeded
	case assistant.TurnFailed:
		return agentsv1alpha1.RunPhaseFailed
	case assistant.TurnInterrupted:
		return agentsv1alpha1.RunPhaseAborted
	default:
		return agentsv1alpha1.RunPhasePending
	}
}

// Project writes what turn says about the run onto its status, and reports
// whether anything changed. The turn is the record: a finished Run is never
// moved by it again.
func Project(run *agentsv1alpha1.Run, turn assistant.Turn) bool {
	if agentsv1alpha1.RunFinished(run.Status.Phase) {
		return false
	}
	before := run.Status.DeepCopy()
	status := &run.Status
	status.Phase = Phase(turn.Status)
	status.Turn = &agentsv1alpha1.RunTurnRef{SessionID: turn.SessionID, TurnID: turn.ID}
	if !turn.StartedAt.IsZero() {
		status.StartedAt = &metav1.Time{Time: turn.StartedAt.UTC().Truncate(1e9)}
	}
	if !turn.FinishedAt.IsZero() {
		status.FinishedAt = &metav1.Time{Time: turn.FinishedAt.UTC().Truncate(1e9)}
	}
	if u := turn.Usage; u != (assistant.Usage{}) || turn.WorkedMS > 0 {
		usage := &agentsv1alpha1.RunUsage{
			InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
			CacheReadTokens: u.CacheReadTokens, CacheWriteTokens: u.CacheWriteTokens,
			USDMicros:        u.USDMicros,
			WorkedDurationMS: turn.WorkedMS, Completeness: string(u.Completeness), CostBasis: string(u.CostBasis),
		}
		if !turn.StartedAt.IsZero() && !turn.FinishedAt.IsZero() {
			usage.DurationMS = turn.FinishedAt.Sub(turn.StartedAt).Milliseconds()
		}
		status.Usage = usage
	}
	switch turn.Status {
	case assistant.TurnCompleted:
		status.Message = ""
		status.Output = clip(Text(turn.Result), maxOutput)
	case assistant.TurnFailed:
		status.Message = clip(firstNonEmpty(Text(turn.Error), "the turn failed"), 2048)
	case assistant.TurnInterrupted:
		status.Message = "the run was cancelled"
	case assistant.TurnWaiting:
		status.Message = "waiting on a person: see the agent's inbox"
	default:
		status.Message = ""
	}
	apimeta.SetStatusCondition(&status.Conditions, working(run, turn.Status == assistant.TurnRunning))
	return !equality.Semantic.DeepEqual(before, status)
}

// Text is the readable part of a turn's result or error: the engine writes a
// result as {"text": ...} and an error as {"message": ...}; a runtime's own
// result may be a JSON string, or an object with "output".
func Text(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var object map[string]any
	if json.Unmarshal(raw, &object) == nil {
		// "final" is a repository attempt's (harness.Result).
		for _, key := range []string{"text", "output", "message", "final"} {
			if v, ok := object[key].(string); ok && v != "" {
				return v
			}
		}
	}
	return string(raw)
}

// clip cuts s to at most n bytes without splitting a rune.
func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
