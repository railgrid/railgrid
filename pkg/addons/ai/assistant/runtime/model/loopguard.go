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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
)

const (
	// repeatedToolErrorSteerThreshold triggers a targeted steering reminder when
	// the exact same (tool, canonicalArgs, normalizedError) fails this many times.
	repeatedToolErrorSteerThreshold = 2
	// repeatedToolErrorStopThreshold stops the turn cleanly when the exact same
	// (tool, canonicalArgs, normalizedError) fails this many times.
	repeatedToolErrorStopThreshold = 4

	// consecutiveToolErrorSteerThreshold triggers a recovery steering reminder
	// when any mix of tool calls fails consecutively this many times.
	consecutiveToolErrorSteerThreshold = 4
	// consecutiveToolErrorStopThreshold stops the turn cleanly when any mix of
	// tool calls fails consecutively this many times without a succeeding call.
	consecutiveToolErrorStopThreshold = 8

	// maxRecentToolLoops bounds the sliding window of recent succeeding call
	// signatures used to detect no-op polling and A<->B oscillation loops.
	maxRecentToolLoops = 12
	// recentLoopSteerThreshold triggers steering on >= 6 identical calls with
	// identical output or >= 6 strictly alternating A<->B calls with identical
	// outputs. (Exceeds the 5-call compaction loop sequence to avoid false trips.)
	recentLoopSteerThreshold = 6
	// recentLoopStopThreshold stops the turn cleanly if the model ignores loop
	// steering and reaches 8 identical or A<->B oscillating calls.
	recentLoopStopThreshold = 8

	// toolErrorSteeringPrefix identifies synthetic steering messages injected by
	// the tool error and oscillation loop guard so compaction drops them.
	toolErrorSteeringPrefix = "System reminder: Tool execution"
)

type loopGuardSnapshot struct {
	repeated map[string]int
	pollLen  int
	oscLen   int
}

func (l *loop) snapshotLoopGuard() loopGuardSnapshot {
	snap := loopGuardSnapshot{
		pollLen: trailingIdenticalRun(l.st.RecentToolLoops),
		oscLen:  trailingOscillationRun(l.st.RecentToolLoops),
	}
	if len(l.st.RepeatedToolErrors) > 0 {
		snap.repeated = make(map[string]int, len(l.st.RepeatedToolErrors))
		maps.Copy(snap.repeated, l.st.RepeatedToolErrors)
	}
	return snap
}

func shortDigest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:16])
}

func normalizeToolError(errText string) string {
	s := strings.TrimSpace(errText)
	if len(s) >= len("error:") && strings.EqualFold(s[:len("error:")], "error:") {
		s = strings.TrimSpace(s[len("error:"):])
	}
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	if len(s) > 512 {
		s = truncateUTF8Bytes(s, 512)
	}
	return s
}

func effectiveToolName(call runtime.ToolCall) string {
	effName, _, _ := unwrapToolCall(call)
	if effName != "" {
		return effName
	}
	return call.Name
}

func toolErrorSignature(call runtime.ToolCall, errText string) string {
	name := effectiveToolName(call)
	return name + "|" + readCallSignature(name, call.Arguments) + "|" + shortDigest(normalizeToolError(errText))
}

func toolOutcomeSignature(call runtime.ToolCall, output string) string {
	name := effectiveToolName(call)
	return name + "|" + readCallSignature(name, call.Arguments) + "|" + shortDigest(output)
}

func signatureToolName(sig string) string {
	name, _, _ := strings.Cut(sig, "|")
	return name
}

func (l *loop) recordToolError(call runtime.ToolCall, errText string) {
	l.st.ConsecutiveToolErrors++
	sig := toolErrorSignature(call, errText)
	if l.st.RepeatedToolErrors == nil {
		l.st.RepeatedToolErrors = map[string]int{}
	}
	l.st.RepeatedToolErrors[sig]++
}

func (l *loop) recordToolSuccess(call runtime.ToolCall, output string) {
	effName := effectiveToolName(call)
	l.st.ConsecutiveToolErrors = 0
	l.st.ToolErrorSteered = false
	l.clearToolRepeatedErrors(effName)

	outcomeSig := toolOutcomeSignature(call, output)
	l.appendRecentToolLoop(outcomeSig)

	switch {
	case l.isWrite(call):
		if !l.st.SeenWrites[outcomeSig] {
			// Replace SeenWrites on a novel write so later legitimate re-runs
			// of an earlier idempotent write (e.g. make fmt / go test) count as
			// forward progress again; RecentToolLoops still catches A<->B loops.
			l.st.SeenWrites = map[string]bool{outcomeSig: true}
			l.st.NoProgressCompactions = 0
			l.st.ProgressSinceCompact = true
			l.st.SeenReads = nil
			l.st.RepeatedToolErrors = nil
		}
	case l.isRead(call):
		sig := readCallSignature(call.Name, call.Arguments)
		if !l.st.SeenReads[sig] {
			if l.st.SeenReads == nil {
				l.st.SeenReads = map[string]bool{}
			}
			l.st.SeenReads[sig] = true
			l.st.ProgressSinceCompact = true
			l.st.NoProgressCompactions = 0
		}
	}
	l.pruneStalePendingToolErrorSteer()
}

func (l *loop) updatePendingToolErrorSteer(before loopGuardSnapshot) {
	if steer := l.toolErrorSteering(before); steer != "" {
		l.st.PendingToolErrorSteer = steer
	}
}

func (l *loop) pruneStalePendingToolErrorSteer() {
	steer := l.st.PendingToolErrorSteer
	if steer == "" {
		return
	}
	switch {
	case strings.Contains(steer, "with the same arguments and error"):
		for k, count := range l.st.RepeatedToolErrors {
			if count >= repeatedToolErrorSteerThreshold && strings.Contains(steer, fmt.Sprintf("%q", signatureToolName(k))) {
				return
			}
		}
		l.st.PendingToolErrorSteer = ""
	case strings.Contains(steer, "in a row"):
		if l.st.ConsecutiveToolErrors < consecutiveToolErrorSteerThreshold {
			l.st.PendingToolErrorSteer = ""
		}
	case strings.Contains(steer, "with identical arguments and output"):
		if trailingIdenticalRun(l.st.RecentToolLoops) < recentLoopSteerThreshold {
			l.st.PendingToolErrorSteer = ""
		}
	case strings.Contains(steer, "oscillating"):
		if trailingOscillationRun(l.st.RecentToolLoops) < recentLoopSteerThreshold {
			l.st.PendingToolErrorSteer = ""
		}
	}
}

func (l *loop) ensurePendingToolErrorSteer() {
	if l.st.PendingToolErrorSteer == "" {
		return
	}
	for i := len(l.st.Messages) - 1; i >= 0 && l.st.Messages[i].Role == runtime.RoleUser; i-- {
		if l.st.Messages[i].Content == l.st.PendingToolErrorSteer {
			return
		}
	}
	l.st.Messages = append(l.st.Messages, runtime.Message{Role: runtime.RoleUser, Content: l.st.PendingToolErrorSteer})
}

func (l *loop) clearToolRepeatedErrors(toolName string) {
	if len(l.st.RepeatedToolErrors) == 0 {
		return
	}
	prefix := toolName + "|"
	for k := range l.st.RepeatedToolErrors {
		if strings.HasPrefix(k, prefix) {
			delete(l.st.RepeatedToolErrors, k)
		}
	}
	if len(l.st.RepeatedToolErrors) == 0 {
		l.st.RepeatedToolErrors = nil
	}
}

func (l *loop) appendRecentToolLoop(sig string) {
	l.st.RecentToolLoops = append(l.st.RecentToolLoops, sig)
	if len(l.st.RecentToolLoops) > maxRecentToolLoops {
		l.st.RecentToolLoops = append([]string(nil), l.st.RecentToolLoops[len(l.st.RecentToolLoops)-maxRecentToolLoops:]...)
	}
}

// trailingIdenticalRun returns the count of consecutive identical signatures at
// the end of recent.
func trailingIdenticalRun(recent []string) int {
	n := len(recent)
	if n == 0 {
		return 0
	}
	last := recent[n-1]
	run := 1
	for i := n - 2; i >= 0 && recent[i] == last; i-- {
		run++
	}
	return run
}

// trailingOscillationRun returns the length of a strict period-2 alternating
// suffix (..., A, B, A, B with A != B) at the end of recent.
func trailingOscillationRun(recent []string) int {
	n := len(recent)
	if n < 2 {
		return 0
	}
	b := recent[n-1]
	a := recent[n-2]
	if a == b {
		return 0
	}
	run := 2
	for i := n - 3; i >= 0; i-- {
		expected := a
		if (n-1-i)%2 == 0 {
			expected = b
		}
		if recent[i] != expected {
			break
		}
		run++
	}
	return run
}

// toolErrorLoopStop inspects checkpointed state and returns a user-facing stop
// notice when any error-loop, no-op polling, or oscillation stop threshold is
// reached.
func (l *loop) toolErrorLoopStop() (string, bool) {
	if len(l.st.RepeatedToolErrors) > 0 {
		keys := slices.Sorted(maps.Keys(l.st.RepeatedToolErrors))
		for _, k := range keys {
			if count := l.st.RepeatedToolErrors[k]; count >= repeatedToolErrorStopThreshold {
				toolName := signatureToolName(k)
				return fmt.Sprintf("Stopped because tool %q failed %d times with the same arguments and error without recovery. Inspect the error and send a message to continue.", toolName, count), true
			}
		}
	}
	if l.st.ConsecutiveToolErrors >= consecutiveToolErrorStopThreshold {
		return fmt.Sprintf("Stopped after %d consecutive tool errors without recovery. Inspect the errors and send a message to continue.", l.st.ConsecutiveToolErrors), true
	}
	if poll := trailingIdenticalRun(l.st.RecentToolLoops); poll >= recentLoopStopThreshold {
		toolName := signatureToolName(l.st.RecentToolLoops[len(l.st.RecentToolLoops)-1])
		return fmt.Sprintf("Stopped because tool %q repeated %d times with identical arguments and output without progress. Send a message to continue.", toolName, poll), true
	}
	if osc := trailingOscillationRun(l.st.RecentToolLoops); osc >= recentLoopStopThreshold {
		n := len(l.st.RecentToolLoops)
		toolA := signatureToolName(l.st.RecentToolLoops[n-2])
		toolB := signatureToolName(l.st.RecentToolLoops[n-1])
		if toolA == toolB {
			return fmt.Sprintf("Stopped because tool %q oscillated between the same two calls with identical outputs without progress. Send a message to continue.", toolA), true
		}
		return fmt.Sprintf("Stopped because tool calls oscillated between %q and %q with identical outputs without progress. Send a message to continue.", toolA, toolB), true
	}
	return "", false
}

// toolErrorSteering returns a synthetic user reminder when a round crosses a
// steering threshold without yet hitting a stop threshold.
func (l *loop) toolErrorSteering(before loopGuardSnapshot) string {
	if len(l.st.RepeatedToolErrors) > 0 {
		keys := slices.Sorted(maps.Keys(l.st.RepeatedToolErrors))
		for _, k := range keys {
			count := l.st.RepeatedToolErrors[k]
			if count >= repeatedToolErrorSteerThreshold && before.repeated[k] < repeatedToolErrorSteerThreshold {
				if l.st.ConsecutiveToolErrors >= consecutiveToolErrorSteerThreshold {
					l.st.ToolErrorSteered = true
				}
				toolName := signatureToolName(k)
				return fmt.Sprintf("%s failed %d times for %q with the same arguments and error. Stop repeating the same failing call—inspect the error, check arguments or preconditions, and change your approach.", toolErrorSteeringPrefix, count, toolName)
			}
		}
	}
	if l.st.ConsecutiveToolErrors >= consecutiveToolErrorSteerThreshold && !l.st.ToolErrorSteered {
		l.st.ToolErrorSteered = true
		return fmt.Sprintf("%s has failed %d times in a row. Stop retrying failing calls—diagnose the underlying error, change your approach, or report the blocker to the user.", toolErrorSteeringPrefix, l.st.ConsecutiveToolErrors)
	}
	if poll := trailingIdenticalRun(l.st.RecentToolLoops); poll >= recentLoopSteerThreshold && before.pollLen < recentLoopSteerThreshold {
		toolName := signatureToolName(l.st.RecentToolLoops[len(l.st.RecentToolLoops)-1])
		return fmt.Sprintf("%s repeated %q %d times with identical arguments and output. Stop repeating the same call—use the output you already have, change your approach, or report progress to the user.", toolErrorSteeringPrefix, toolName, poll)
	}
	if osc := trailingOscillationRun(l.st.RecentToolLoops); osc >= recentLoopSteerThreshold && before.oscLen < recentLoopSteerThreshold {
		n := len(l.st.RecentToolLoops)
		toolA := signatureToolName(l.st.RecentToolLoops[n-2])
		toolB := signatureToolName(l.st.RecentToolLoops[n-1])
		if toolA == toolB {
			return fmt.Sprintf("%s is oscillating between the same two %q calls with identical outputs. Stop alternating—use what you already have, change your approach, or report progress to the user.", toolErrorSteeringPrefix, toolA)
		}
		return fmt.Sprintf("%s is oscillating between %q and %q with identical outputs. Stop alternating between these calls—synthesize what you have, change your approach, or report progress to the user.", toolErrorSteeringPrefix, toolA, toolB)
	}
	return ""
}

func (l *loop) stopToolErrorLoop(ctx context.Context, notice string) (runtime.Outcome, error) {
	if err := l.sink.AssistantMessage(ctx, runtime.AssistantMessage{
		Content: notice, Phase: assistant.PhaseFinal, StopReason: runtime.StopReasonToolErrorLoop,
	}); err != nil {
		return runtime.Outcome{Status: runtime.StatusFailed}, err
	}
	recordLoopStopMetric(runtime.StopReasonToolErrorLoop)
	return runtime.Outcome{Status: runtime.StatusCompleted, Final: notice}, nil
}
