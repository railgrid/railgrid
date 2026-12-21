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

package claude

import (
	"encoding/json"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/acp"
)

func defaultClaudeModels() []harness.Model {
	return []harness.Model{
		{ID: "opus", DisplayName: "Claude Opus"},
		{ID: "sonnet", DisplayName: "Claude Sonnet"},
		{ID: "haiku", DisplayName: "Claude Haiku"},
	}
}

func parseClaudeModels(raw json.RawMessage) []harness.Model {
	opts := acp.ExtractConfigOptions(raw)
	modelOpt, ok := acp.FindConfigOption(opts, "model", "model")
	if !ok || len(modelOpt.Options) == 0 {
		return nil
	}
	var efforts []string
	var defaultEffort string
	if effortOpt, hasEffort := acp.FindConfigOption(opts, "effort", "thought_level"); hasEffort {
		for _, entry := range effortOpt.Options {
			v := strings.TrimSpace(entry.Value)
			if v == "" || v == "default" {
				continue
			}
			efforts = append(efforts, v)
		}
		if d := strings.TrimSpace(effortOpt.CurrentValue); d != "" && d != "default" {
			defaultEffort = d
		}
	}
	out := make([]harness.Model, 0, len(modelOpt.Options))
	for _, entry := range modelOpt.Options {
		id := strings.TrimSpace(entry.Value)
		if id == "" || id == "default" {
			continue
		}
		m := harness.Model{
			ID:          id,
			DisplayName: strings.TrimSpace(entry.Name),
		}
		if len(efforts) > 0 {
			m.ReasoningEfforts = append([]string(nil), efforts...)
			m.DefaultReasoningEffort = defaultEffort
		}
		out = append(out, m)
		if len(out) >= 64 {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
