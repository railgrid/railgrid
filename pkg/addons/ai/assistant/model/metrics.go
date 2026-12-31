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

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	sdkmetrics "github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
)

var (
	metricsOnce sync.Once

	modelRequestsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "railgrid_ai_model_requests_total",
			Help: "Total number of model API request attempts by provider, wire protocol, outcome, and stop reason.",
		},
		[]string{"provider", "wire", "outcome", "stop_reason"},
	)

	modelRetriesTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "railgrid_ai_model_retries_total",
			Help: "Total number of model API retry decisions by provider, wire protocol, and reason.",
		},
		[]string{"provider", "wire", "reason"},
	)

	modelTTFTSeconds = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "railgrid_ai_model_ttft_seconds",
			Help:    "Time from model API request start to first streamed token or tool-call arrival in seconds.",
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 20, 40, 60},
		},
		[]string{"provider", "wire"},
	)

	modelRequestDurationSeconds = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "railgrid_ai_model_request_duration_seconds",
			Help:    "Duration of a model API request attempt in seconds.",
			Buckets: []float64{0.1, 0.25, 0.5, 1, 2, 5, 10, 20, 40, 60, 120, 300},
		},
		[]string{"provider", "wire", "outcome"},
	)

	modelTokensTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "railgrid_ai_model_tokens_total",
			Help: "Total number of model tokens reported by provider, wire protocol, and token kind. Note: kind=\"input\" is a superset that includes cache_read and cache_write tokens; exclude \"input\" or subtract cache kinds to avoid double-counting.",
		},
		[]string{"provider", "wire", "kind"},
	)
)

func registerMetrics() {
	metricsOnce.Do(func() {
		for _, c := range []prometheus.Collector{
			modelRequestsTotal,
			modelRetriesTotal,
			modelTTFTSeconds,
			modelRequestDurationSeconds,
			modelTokensTotal,
		} {
			if err := sdkmetrics.Registry.Register(c); err != nil {
				var already prometheus.AlreadyRegisteredError
				if !errors.As(err, &already) {
					klog.ErrorS(err, "model metrics: register collector")
				}
			}
		}
	})
}

func metricLabels(s resolve.Settings) (provider, wire string) {
	switch s.Type {
	case aiv1alpha1.ModelProviderOpenAICompatible,
		aiv1alpha1.ModelProviderOpenAI,
		aiv1alpha1.ModelProviderAnthropic,
		aiv1alpha1.ModelProviderGoogle,
		aiv1alpha1.ModelProviderClaudeCode,
		aiv1alpha1.ModelProviderCodex,
		aiv1alpha1.ModelProviderAntigravity:
		provider = string(s.Type)
	default:
		provider = "unknown"
	}
	switch s.Wire {
	case aiv1alpha1.ModelWireChat, "":
		wire = string(aiv1alpha1.ModelWireChat)
	case aiv1alpha1.ModelWireResponses, aiv1alpha1.ModelWireMessages:
		wire = string(s.Wire)
	default:
		wire = "unknown"
	}
	return provider, wire
}

func recordModelRequest(s resolve.Settings, outcome, stopReason string, duration time.Duration) {
	registerMetrics()
	provider, wire := metricLabels(s)
	modelRequestsTotal.WithLabelValues(provider, wire, outcome, stopReason).Inc()
	modelRequestDurationSeconds.WithLabelValues(provider, wire, outcome).Observe(duration.Seconds())
}

func recordModelRetry(s resolve.Settings, reason string) {
	registerMetrics()
	provider, wire := metricLabels(s)
	modelRetriesTotal.WithLabelValues(provider, wire, reason).Inc()
}

func recordModelTTFT(s resolve.Settings, ttft time.Duration) {
	registerMetrics()
	provider, wire := metricLabels(s)
	modelTTFTSeconds.WithLabelValues(provider, wire).Observe(ttft.Seconds())
}

func recordModelTokens(s resolve.Settings, u assistant.Usage) {
	if u.Completeness == assistant.UsageUnavailable {
		return
	}
	registerMetrics()
	provider, wire := metricLabels(s)
	if u.InputTokens > 0 {
		modelTokensTotal.WithLabelValues(provider, wire, "input").Add(float64(u.InputTokens))
	}
	if u.OutputTokens > 0 {
		modelTokensTotal.WithLabelValues(provider, wire, "output").Add(float64(u.OutputTokens))
	}
	if u.CacheReadTokens > 0 {
		modelTokensTotal.WithLabelValues(provider, wire, "cache_read").Add(float64(u.CacheReadTokens))
	}
	if u.CacheWriteTokens > 0 {
		modelTokensTotal.WithLabelValues(provider, wire, "cache_write").Add(float64(u.CacheWriteTokens))
	}
}
