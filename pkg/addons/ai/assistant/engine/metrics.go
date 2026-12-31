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
	"errors"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	sdkmetrics "github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
)

var (
	turnMetricsOnce sync.Once

	turnsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "railgrid_ai_turns_total",
		Help: "Total number of assistant turn transitions labeled by runtime and status. Note: status=\"waiting\" counts park transitions, while terminal statuses (completed, failed, interrupted) count finished turns.",
	}, []string{"runtime", "status"})

	turnDurationSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "railgrid_ai_turn_duration_seconds",
		Help:    "Duration of assistant turns in seconds when finishing or parking, labeled by runtime and status. Measures active worked time (WorkedMS) when available, falling back to wall-clock duration since StartedAt.",
		Buckets: []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30, 60, 120, 300, 600, 1200, 1800},
	}, []string{"runtime", "status"})
)

func registerTurnMetrics() {
	turnMetricsOnce.Do(func() {
		for _, c := range []prometheus.Collector{turnsTotal, turnDurationSeconds} {
			if err := sdkmetrics.Registry.Register(c); err != nil {
				var already prometheus.AlreadyRegisteredError
				if !errors.As(err, &already) {
					klog.ErrorS(err, "assistant engine: register turn metric")
				}
			}
		}
	})
}

func recordTurnMetric(runtimeName string, status assistant.TurnStatus, duration time.Duration) {
	switch status {
	case assistant.TurnCompleted, assistant.TurnFailed, assistant.TurnInterrupted, assistant.TurnWaiting:
	default:
		return
	}
	if runtimeName == "" {
		runtimeName = "unknown"
	}
	registerTurnMetrics()
	secs := duration.Seconds()
	if secs < 0 {
		secs = 0
	}
	turnsTotal.WithLabelValues(runtimeName, string(status)).Inc()
	turnDurationSeconds.WithLabelValues(runtimeName, string(status)).Observe(secs)
}

func turnDuration(t assistant.Turn) time.Duration {
	if t.WorkedMS > 0 {
		return time.Duration(t.WorkedMS) * time.Millisecond
	}
	if t.StartedAt.IsZero() {
		return 0
	}
	end := t.FinishedAt
	if end.IsZero() {
		end = time.Now()
	}
	if end.Before(t.StartedAt) {
		return 0
	}
	return end.Sub(t.StartedAt)
}
