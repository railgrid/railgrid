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
