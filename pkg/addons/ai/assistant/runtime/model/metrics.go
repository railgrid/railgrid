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
	"errors"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/klog/v2"

	sdkmetrics "github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
)

var (
	runtimeMetricsOnce sync.Once

	runtimePrunesTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "railgrid_ai_runtime_prunes_total",
		Help: "Total number of Tier-1 tool-result pruning evaluations, labeled by result.",
	}, []string{"result"})

	runtimeCompactionsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "railgrid_ai_runtime_compactions_total",
		Help: "Total number of Tier-2 context compactions, labeled by outcome.",
	}, []string{"outcome"})

	runtimeCompactionLedgerEntriesTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "railgrid_ai_runtime_compaction_ledger_entries_total",
		Help: "Total number of working-memory ledger entries emitted during compaction, labeled by kind.",
	}, []string{"kind"})

	runtimeToolCallsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "railgrid_ai_runtime_tool_calls_total",
		Help: "Total number of runtime tool calls, labeled by effect and outcome.",
	}, []string{"effect", "outcome"})

	runtimeToolDurationSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "railgrid_ai_runtime_tool_duration_seconds",
		Help:    "Duration of runtime tool call executions in seconds, labeled by effect and outcome.",
		Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60},
	}, []string{"effect", "outcome"})

	runtimeLoopStopsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "railgrid_ai_runtime_loop_stops_total",
		Help: "Total number of runtime turns stopped by loop guards or stop reasons, labeled by reason.",
	}, []string{"reason"})

	runtimeOutputContinuationsTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "railgrid_ai_runtime_output_continuations_total",
		Help: "Total number of automatic output continuations triggered by max_tokens responses.",
	})
)

func registerRuntimeMetrics() {
	runtimeMetricsOnce.Do(func() {
		collectors := []prometheus.Collector{
			runtimePrunesTotal,
			runtimeCompactionsTotal,
			runtimeCompactionLedgerEntriesTotal,
			runtimeToolCallsTotal,
			runtimeToolDurationSeconds,
			runtimeLoopStopsTotal,
			runtimeOutputContinuationsTotal,
		}
		for _, c := range collectors {
			if err := sdkmetrics.Registry.Register(c); err != nil {
				var already prometheus.AlreadyRegisteredError
				if !errors.As(err, &already) {
					klog.ErrorS(err, "model runtime: register metric")
				}
			}
		}
	})
}

func recordPruneMetric(result string) {
	switch result {
	case "pruned", "skipped":
	default:
		return
	}
	registerRuntimeMetrics()
	runtimePrunesTotal.WithLabelValues(result).Inc()
}

func recordCompactionMetric(outcome string) {
	switch outcome {
	case "ok", "overflow_retry", "error":
	default:
		return
	}
	registerRuntimeMetrics()
	runtimeCompactionsTotal.WithLabelValues(outcome).Inc()
}

func recordLedgerEntriesMetric(kind string, count int) {
	if count <= 0 {
		return
	}
	switch kind {
	case "spill_handle", "file_modified", "file_read", "deferred_tool":
	default:
		return
	}
	registerRuntimeMetrics()
	runtimeCompactionLedgerEntriesTotal.WithLabelValues(kind).Add(float64(count))
}

func normalizeToolMetricLabels(effect, outcome string) (string, string, bool) {
	switch effect {
	case "read", "write", "unknown":
	default:
		effect = "unknown"
	}
	switch outcome {
	case "ok", "error", "parked", "truncated_args":
	default:
		return "", "", false
	}
	return effect, outcome, true
}

func recordToolCallMetric(effect, outcome string, duration time.Duration) {
	effect, outcome, ok := normalizeToolMetricLabels(effect, outcome)
	if !ok {
		return
	}
	registerRuntimeMetrics()
	secs := duration.Seconds()
	if secs < 0 {
		secs = 0
	}
	runtimeToolCallsTotal.WithLabelValues(effect, outcome).Inc()
	runtimeToolDurationSeconds.WithLabelValues(effect, outcome).Observe(secs)
}

func recordToolCallCountMetric(effect, outcome string) {
	effect, outcome, ok := normalizeToolMetricLabels(effect, outcome)
	if !ok {
		return
	}
	registerRuntimeMetrics()
	runtimeToolCallsTotal.WithLabelValues(effect, outcome).Inc()
}

func recordLoopStopMetric(reason string) {
	switch reason {
	case "tool_limit", "compaction_loop", "tool_error_loop", "max_tokens", "refusal":
	default:
		return
	}
	registerRuntimeMetrics()
	runtimeLoopStopsTotal.WithLabelValues(reason).Inc()
}

func recordOutputContinuationMetric() {
	registerRuntimeMetrics()
	runtimeOutputContinuationsTotal.Inc()
}
