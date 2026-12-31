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

package tools

import (
	"errors"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/klog/v2"

	sdkmetrics "github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
)

var (
	mcpMetricsOnce sync.Once

	mcpCatalogCacheTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "railgrid_ai_mcp_catalog_cache_total",
		Help: "Total MCP tool catalog cache operations by result.",
	}, []string{"result"})

	mcpDialDurationSeconds = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "railgrid_ai_mcp_dial_duration_seconds",
		Help:    "Duration of MCP server connect attempts in seconds by outcome (ok, unauthorized, forbidden, canceled, error).",
		Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 20, 30, 60},
	}, []string{"outcome"})

	mcpReconnectsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "railgrid_ai_mcp_reconnects_total",
		Help: "Total mid-turn MCP session reconnect actions by outcome.",
	}, []string{"outcome"})

	mcpSpillsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "railgrid_ai_mcp_spills_total",
		Help: "Total oversized MCP tool result spill and truncation events by outcome.",
	}, []string{"outcome"})

	toolSearchTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "railgrid_ai_tool_search_total",
		Help: "Total deferred tool_search invocations by result.",
	}, []string{"result"})
)

func ensureMCPMetrics() {
	mcpMetricsOnce.Do(func() {
		register := func(c prometheus.Collector) {
			if err := sdkmetrics.Registry.Register(c); err != nil {
				var already prometheus.AlreadyRegisteredError
				if !errors.As(err, &already) {
					klog.ErrorS(err, "failed to register MCP/tool metric")
				}
			}
		}
		register(mcpCatalogCacheTotal)
		register(mcpDialDurationSeconds)
		register(mcpReconnectsTotal)
		register(mcpSpillsTotal)
		register(toolSearchTotal)
	})
}

func recordMCPCatalogCache(result string) {
	ensureMCPMetrics()
	mcpCatalogCacheTotal.WithLabelValues(result).Inc()
}

func recordMCPDial(outcome string, d time.Duration) {
	ensureMCPMetrics()
	mcpDialDurationSeconds.WithLabelValues(outcome).Observe(d.Seconds())
}

func recordMCPReconnect(outcome string) {
	ensureMCPMetrics()
	mcpReconnectsTotal.WithLabelValues(outcome).Inc()
}

func recordMCPSpill(outcome string) {
	ensureMCPMetrics()
	mcpSpillsTotal.WithLabelValues(outcome).Inc()
}

func recordToolSearch(result string) {
	ensureMCPMetrics()
	toolSearchTotal.WithLabelValues(result).Inc()
}
