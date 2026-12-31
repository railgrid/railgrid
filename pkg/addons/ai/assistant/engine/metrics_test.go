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
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	sdkmetrics "github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
)

func gatherEngineCounter(t *testing.T, name, runtimeLabel, statusLabel string) float64 {
	t.Helper()
	registerTurnMetrics()
	g, ok := sdkmetrics.Registry.(prometheus.Gatherer)
	if !ok {
		t.Fatal("sdkmetrics.Registry does not implement prometheus.Gatherer")
	}
	fams, err := g.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	for _, fam := range fams {
		if fam.GetName() != name {
			continue
		}
		for _, m := range fam.GetMetric() {
			var rt, st string
			for _, lp := range m.GetLabel() {
				switch lp.GetName() {
				case "runtime":
					rt = lp.GetValue()
				case "status":
					st = lp.GetValue()
				}
			}
			if rt == runtimeLabel && st == statusLabel {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

func gatherEngineHistogram(t *testing.T, name, runtimeLabel, statusLabel string) (uint64, float64) {
	t.Helper()
	registerTurnMetrics()
	g, ok := sdkmetrics.Registry.(prometheus.Gatherer)
	if !ok {
		t.Fatal("sdkmetrics.Registry does not implement prometheus.Gatherer")
	}
	fams, err := g.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	for _, fam := range fams {
		if fam.GetName() != name {
			continue
		}
		for _, m := range fam.GetMetric() {
			var rt, st string
			for _, lp := range m.GetLabel() {
				switch lp.GetName() {
				case "runtime":
					rt = lp.GetValue()
				case "status":
					st = lp.GetValue()
				}
			}
			if rt == runtimeLabel && st == statusLabel {
				h := m.GetHistogram()
				return h.GetSampleCount(), h.GetSampleSum()
			}
		}
	}
	return 0, 0
}

func TestRecordTurnMetric(t *testing.T) {
	const rt = "metrics-test-rt"

	beforeCompleted := gatherEngineCounter(t, "railgrid_ai_turns_total", rt, string(assistant.TurnCompleted))
	beforeCompletedCount, beforeCompletedSum := gatherEngineHistogram(t, "railgrid_ai_turn_duration_seconds", rt, string(assistant.TurnCompleted))
	beforeWaiting := gatherEngineCounter(t, "railgrid_ai_turns_total", rt, string(assistant.TurnWaiting))
	beforeUnknown := gatherEngineCounter(t, "railgrid_ai_turns_total", "unknown", string(assistant.TurnFailed))
	beforeQueued := gatherEngineCounter(t, "railgrid_ai_turns_total", rt, string(assistant.TurnQueued))
	beforeRunning := gatherEngineCounter(t, "railgrid_ai_turns_total", rt, string(assistant.TurnRunning))

	// Valid terminal and park statuses are recorded.
	recordTurnMetric(rt, assistant.TurnCompleted, 2500*time.Millisecond)
	recordTurnMetric(rt, assistant.TurnWaiting, 500*time.Millisecond)
	// Empty runtime maps to "unknown" and negative duration clamps to 0.
	recordTurnMetric("", assistant.TurnFailed, -3*time.Second)
	// Non-terminal/non-park statuses are ignored.
	recordTurnMetric(rt, assistant.TurnQueued, time.Second)
	recordTurnMetric(rt, assistant.TurnRunning, time.Second)

	if got := gatherEngineCounter(t, "railgrid_ai_turns_total", rt, string(assistant.TurnCompleted)); got != beforeCompleted+1 {
		t.Errorf("completed counter = %v, want %v", got, beforeCompleted+1)
	}
	count, sum := gatherEngineHistogram(t, "railgrid_ai_turn_duration_seconds", rt, string(assistant.TurnCompleted))
	if count != beforeCompletedCount+1 {
		t.Errorf("completed histogram count = %v, want %v", count, beforeCompletedCount+1)
	}
	if delta := sum - beforeCompletedSum; delta < 2.49 || delta > 2.51 {
		t.Errorf("completed histogram sum delta = %v, want ~2.5", delta)
	}
	if got := gatherEngineCounter(t, "railgrid_ai_turns_total", rt, string(assistant.TurnWaiting)); got != beforeWaiting+1 {
		t.Errorf("waiting counter = %v, want %v", got, beforeWaiting+1)
	}
	if got := gatherEngineCounter(t, "railgrid_ai_turns_total", "unknown", string(assistant.TurnFailed)); got != beforeUnknown+1 {
		t.Errorf("unknown failed counter = %v, want %v", got, beforeUnknown+1)
	}
	if got := gatherEngineCounter(t, "railgrid_ai_turns_total", rt, string(assistant.TurnQueued)); got != beforeQueued {
		t.Errorf("queued counter changed: got %v, want %v", got, beforeQueued)
	}
	if got := gatherEngineCounter(t, "railgrid_ai_turns_total", rt, string(assistant.TurnRunning)); got != beforeRunning {
		t.Errorf("running counter changed: got %v, want %v", got, beforeRunning)
	}
}

func TestTurnDuration(t *testing.T) {
	base := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)

	t.Run("prefers WorkedMS over wall clock", func(t *testing.T) {
		turn := assistant.Turn{
			StartedAt:  base,
			FinishedAt: base.Add(2 * time.Hour), // e.g., long approval wait
			WorkedMS:   2350,
		}
		if got := turnDuration(turn); got != 2350*time.Millisecond {
			t.Fatalf("turnDuration = %v, want 2.35s", got)
		}
	})

	t.Run("falls back to FinishedAt minus StartedAt when WorkedMS is zero", func(t *testing.T) {
		turn := assistant.Turn{
			StartedAt:  base,
			FinishedAt: base.Add(7 * time.Second),
		}
		if got := turnDuration(turn); got != 7*time.Second {
			t.Fatalf("turnDuration = %v, want 7s", got)
		}
	})

	t.Run("falls back to now minus StartedAt when FinishedAt is zero", func(t *testing.T) {
		turn := assistant.Turn{
			StartedAt: time.Now().Add(-200 * time.Millisecond),
		}
		got := turnDuration(turn)
		if got < 150*time.Millisecond || got > 5*time.Second {
			t.Fatalf("turnDuration = %v, expected ~200ms", got)
		}
	})

	t.Run("zero when StartedAt is zero and WorkedMS is zero", func(t *testing.T) {
		if got := turnDuration(assistant.Turn{}); got != 0 {
			t.Fatalf("turnDuration = %v, want 0", got)
		}
	})

	t.Run("zero when FinishedAt precedes StartedAt", func(t *testing.T) {
		turn := assistant.Turn{
			StartedAt:  base.Add(5 * time.Second),
			FinishedAt: base,
		}
		if got := turnDuration(turn); got != 0 {
			t.Fatalf("turnDuration = %v, want 0", got)
		}
	})
}

type noopRuntime struct{}

func (noopRuntime) Start(context.Context, runtime.Turn, runtime.Input, runtime.Sink) (runtime.Outcome, error) {
	return runtime.Outcome{Status: runtime.StatusCompleted}, nil
}

func (noopRuntime) Resume(context.Context, runtime.Turn, runtime.Resumption, runtime.Sink) (runtime.Outcome, error) {
	return runtime.Outcome{Status: runtime.StatusCompleted}, nil
}

func (noopRuntime) Stop(context.Context, runtime.Turn) error { return nil }

func TestRunnerRuntimeName(t *testing.T) {
	modelOnly := &Engine{cfg: Config{Runtimes: map[string]runtime.Runtime{modelruntime.Name: noopRuntime{}}}}
	bothRuntimes := &Engine{cfg: Config{Runtimes: map[string]runtime.Runtime{
		modelruntime.Name: noopRuntime{},
		"claude":          noopRuntime{},
	}}}
	otherOnly := &Engine{cfg: Config{Runtimes: map[string]runtime.Runtime{"claude": noopRuntime{}}}}

	tests := []struct {
		name string
		r    *runner
		want string
	}{
		{
			name: "checkpoint runtime wins",
			r:    &runner{e: bothRuntimes, ck: checkpoint{Runtime: "claude"}, session: assistant.Session{Runtime: modelruntime.Name}},
			want: "claude",
		},
		{
			name: "session runtime when checkpoint empty",
			r:    &runner{e: bothRuntimes, session: assistant.Session{Runtime: "claude"}},
			want: "claude",
		},
		{
			name: "defaults to model when registered",
			r:    &runner{e: modelOnly},
			want: modelruntime.Name,
		},
		{
			name: "returns unknown when model not registered",
			r:    &runner{e: otherOnly},
			want: "unknown",
		},
		{
			name: "returns unknown for unregistered session runtime",
			r:    &runner{e: modelOnly, session: assistant.Session{Runtime: "nonexistent"}},
			want: "unknown",
		},
		{
			name: "returns unknown when engine has no runtimes",
			r:    &runner{e: &Engine{}},
			want: "unknown",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.r.runtimeName(); got != tc.want {
				t.Fatalf("runtimeName() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLaunchWithRecordsFailedMetricOnBadCheckpoint(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	eng, err := New(Config{
		Store:    st,
		Worker:   "w1",
		LeaseTTL: 5 * time.Second,
		Hooks: Hooks{
			PrepareTurn: func(context.Context, TurnContext) (Plan, error) { return Plan{}, nil },
		},
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: noopRuntime{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	scope := assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "helper", OwnerUID: "uid-1"}
	sess, err := st.CreateSession(ctx, assistant.Session{
		Scope: scope, ID: "s-bad-ck", Runtime: modelruntime.Name, CreatedBy: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := st.CreateTurn(ctx, assistant.Turn{
		Cluster:    scope.Cluster,
		ID:         "t-bad-ck",
		SessionID:  sess.ID,
		Actor:      "alice",
		Status:     assistant.TurnQueued,
		StartedAt:  time.Now().Add(-500 * time.Millisecond),
		Checkpoint: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}

	beforeUnknown := gatherEngineCounter(t, "railgrid_ai_turns_total", "unknown", string(assistant.TurnFailed))
	_, launched, launchErr := eng.launchWith(ctx, turn, nil, nil)
	if launched || launchErr == nil {
		t.Fatalf("expected launchWith failure, got launched=%v err=%v", launched, launchErr)
	}
	if got := gatherEngineCounter(t, "railgrid_ai_turns_total", "unknown", string(assistant.TurnFailed)); got != beforeUnknown+1 {
		t.Fatalf("failed metric for bad checkpoint = %v, want %v", got, beforeUnknown+1)
	}
}

func TestLaunchWithNormalizesUnregisteredCheckpointRuntime(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	eng, err := New(Config{
		Store:    st,
		Worker:   "w1",
		LeaseTTL: 5 * time.Second,
		Hooks: Hooks{
			PrepareTurn: func(context.Context, TurnContext) (Plan, error) { return Plan{}, nil },
		},
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: noopRuntime{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	const legacyRT = "legacy-retired-rt"
	scope := assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "helper", OwnerUID: "uid-2"}
	sess, err := st.CreateSession(ctx, assistant.Session{
		Scope: scope, ID: "s-unreg-ck", Runtime: modelruntime.Name, CreatedBy: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Checkpoint carries a valid Scope that doesn't own the session, so
	// readCheckpoint succeeds with ck.Runtime == legacyRT and GetSession fails.
	wrongScope := assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "other-owner", OwnerUID: "uid-other"}
	ckRaw, err := json.Marshal(checkpoint{Scope: wrongScope, Runtime: legacyRT})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := st.CreateTurn(ctx, assistant.Turn{
		Cluster:    scope.Cluster,
		ID:         "t-unreg-ck",
		SessionID:  sess.ID,
		Actor:      "alice",
		Status:     assistant.TurnQueued,
		StartedAt:  time.Now().Add(-500 * time.Millisecond),
		Checkpoint: ckRaw,
	})
	if err != nil {
		t.Fatal(err)
	}

	beforeUnknown := gatherEngineCounter(t, "railgrid_ai_turns_total", "unknown", string(assistant.TurnFailed))
	beforeLegacy := gatherEngineCounter(t, "railgrid_ai_turns_total", legacyRT, string(assistant.TurnFailed))

	_, launched, launchErr := eng.launchWith(ctx, turn, nil, nil)
	if launched || launchErr == nil {
		t.Fatalf("expected launchWith failure for missing session, got launched=%v err=%v", launched, launchErr)
	}
	if got := gatherEngineCounter(t, "railgrid_ai_turns_total", "unknown", string(assistant.TurnFailed)); got != beforeUnknown+1 {
		t.Fatalf("failed metric for unregistered checkpoint runtime = %v, want %v", got, beforeUnknown+1)
	}
	if got := gatherEngineCounter(t, "railgrid_ai_turns_total", legacyRT, string(assistant.TurnFailed)); got != beforeLegacy {
		t.Fatalf("unregistered checkpoint runtime label %q must not be emitted: got %v, want %v", legacyRT, got, beforeLegacy)
	}
}

func TestUnknownPlanRuntimeReportsUnknownMetric(t *testing.T) {
	ctx := context.Background()
	st := memory.New()
	done := make(chan assistant.Turn, 1)
	eng, err := New(Config{
		Store:    st,
		Worker:   "w1",
		LeaseTTL: 5 * time.Second,
		Hooks: Hooks{
			PrepareTurn: func(context.Context, TurnContext) (Plan, error) {
				return Plan{Runtime: "nonexistent-plan-rt"}, nil
			},
			OnTurnEnd: func(_ context.Context, _ assistant.Session, turn assistant.Turn) {
				select {
				case done <- turn:
				default:
				}
			},
		},
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: noopRuntime{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	scope := assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "helper", OwnerUID: "uid-3"}
	sess, err := st.CreateSession(ctx, assistant.Session{
		Scope: scope, ID: "s-unknown-plan-rt", Runtime: modelruntime.Name, CreatedBy: "alice",
	})
	if err != nil {
		t.Fatal(err)
	}

	beforeUnknown := gatherEngineCounter(t, "railgrid_ai_turns_total", "unknown", string(assistant.TurnFailed))
	beforeModel := gatherEngineCounter(t, "railgrid_ai_turns_total", modelruntime.Name, string(assistant.TurnFailed))

	if _, err := eng.StartTurn(ctx, scope, assistant.Viewer{User: "alice"}, sess.ID, TurnRequest{Content: "hello"}); err != nil {
		t.Fatalf("StartTurn failed: %v", err)
	}

	select {
	case finished := <-done:
		if finished.Status != assistant.TurnFailed {
			t.Fatalf("expected TurnFailed, got %s", finished.Status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for turn to finish")
	}

	if got := gatherEngineCounter(t, "railgrid_ai_turns_total", "unknown", string(assistant.TurnFailed)); got != beforeUnknown+1 {
		t.Fatalf("unknown failed metric = %v, want %v", got, beforeUnknown+1)
	}
	if got := gatherEngineCounter(t, "railgrid_ai_turns_total", modelruntime.Name, string(assistant.TurnFailed)); got != beforeModel {
		t.Fatalf("model failed metric must not increment when plan.Runtime is unknown: got %v, want %v", got, beforeModel)
	}
}
