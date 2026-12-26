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

package harness

// MaxToolDiffs bounds the number of per-file diff summaries kept on a tool call.
const MaxToolDiffs = 16

// ToolLocation represents a file path and optional 1-based line referenced by a tool call.
type ToolLocation struct {
	Path string `json:"path"`
	Line *int   `json:"line,omitempty"`
}

// ToolDiff summarizes a file diff emitted by a tool call.
type ToolDiff struct {
	Path      string `json:"path"`
	Additions int    `json:"additions,omitempty"`
	Deletions int    `json:"deletions,omitempty"`
}

// PlanEntry is one step of an ACP session plan notification.
type PlanEntry struct {
	Content  string `json:"content"`
	Status   string `json:"status"`
	Priority string `json:"priority,omitempty"`
}

// PlanUpdate carries a normalized ACP plan or plan_update payload (either a
// structured items checklist or a markdown document with an optional path).
type PlanUpdate struct {
	PlanID   string      `json:"planId,omitempty"`
	PlanType string      `json:"planType,omitempty"`
	Title    string      `json:"title,omitempty"`
	Entries  []PlanEntry `json:"entries,omitempty"`
	Content  string      `json:"content,omitempty"`
	Path     string      `json:"path,omitempty"`
}

// ConfigOptionEntry is one selectable choice in an ACP ConfigOption.
type ConfigOptionEntry struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// ConfigOption mirrors one entry of ACP's configOptions array.
type ConfigOption struct {
	ID           string              `json:"id"`
	Name         string              `json:"name"`
	Category     string              `json:"category,omitempty"`
	Type         string              `json:"type,omitempty"`
	CurrentValue string              `json:"currentValue,omitempty"`
	Options      []ConfigOptionEntry `json:"options,omitempty"`
}

// AvailableCommand represents one slash command advertised by an ACP harness.
type AvailableCommand struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	InputHint   string `json:"inputHint,omitempty"`
}

// SessionMeta holds pre-turn ACP session metadata (non-model ceiling-filtered
// configOptions and bounded availableCommands) discovered for a workspace.
type SessionMeta struct {
	ConfigOptions     []ConfigOption     `json:"configOptions,omitempty"`
	AvailableCommands []AvailableCommand `json:"availableCommands,omitempty"`
}

// CloneConfigOptions returns a deep copy of a ConfigOption slice.
func CloneConfigOptions(opts []ConfigOption) []ConfigOption {
	if len(opts) == 0 {
		return nil
	}
	out := make([]ConfigOption, len(opts))
	for i, opt := range opts {
		out[i] = opt
		if len(opt.Options) > 0 {
			out[i].Options = append([]ConfigOptionEntry(nil), opt.Options...)
		}
	}
	return out
}

// CloneAvailableCommands returns a defensive copy of an AvailableCommand slice.
func CloneAvailableCommands(cmds []AvailableCommand) []AvailableCommand {
	if len(cmds) == 0 {
		return nil
	}
	return append([]AvailableCommand(nil), cmds...)
}

// MergeToolDiffs merges incoming diff summaries into existing by file Path,
// updating matching paths in place and appending new paths up to MaxToolDiffs.
func MergeToolDiffs(existing, incoming []ToolDiff) []ToolDiff {
	if len(incoming) == 0 {
		return existing
	}
	out := append([]ToolDiff(nil), existing...)
	index := make(map[string]int, len(out))
	for i, d := range out {
		index[d.Path] = i
	}
	for _, d := range incoming {
		if idx, ok := index[d.Path]; ok {
			out[idx] = d
		} else if len(out) < MaxToolDiffs {
			index[d.Path] = len(out)
			out = append(out, d)
		}
	}
	return out
}
