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
	"testing"
	"time"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

func TestProjectCopiesCacheTokenUsage(t *testing.T) {
	started := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
	finished := started.Add(1500 * time.Millisecond)

	turn := assistant.Turn{
		ID:         "turn-1",
		SessionID:  "sess-1",
		Status:     assistant.TurnCompleted,
		StartedAt:  started,
		FinishedAt: finished,
		WorkedMS:   1200,
		Usage: assistant.Usage{
			InputTokens:      1000,
			OutputTokens:     250,
			CacheReadTokens:  700,
			CacheWriteTokens: 150,
			USDMicros:        4200,
			Completeness:     assistant.UsageComplete,
			CostBasis:        assistant.CostCatalogEstimate,
		},
	}

	run := &agentsv1alpha1.Run{}
	if !Project(run, turn) {
		t.Fatal("Project returned false for updated run status")
	}
	if run.Status.Usage == nil {
		t.Fatal("expected status.usage to be populated")
	}
	got := run.Status.Usage
	if got.InputTokens != 1000 || got.OutputTokens != 250 {
		t.Fatalf("unexpected input/output tokens: %+v", got)
	}
	if got.CacheReadTokens != 700 {
		t.Errorf("CacheReadTokens = %d, want 700", got.CacheReadTokens)
	}
	if got.CacheWriteTokens != 150 {
		t.Errorf("CacheWriteTokens = %d, want 150", got.CacheWriteTokens)
	}
	if got.USDMicros != 4200 || got.DurationMS != 1500 || got.WorkedDurationMS != 1200 {
		t.Errorf("unexpected cost/duration fields: %+v", got)
	}
}
