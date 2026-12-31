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

package resolve

import (
	"strings"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

func hasModelFamily(id, fam string) bool {
	return id == fam || strings.HasPrefix(id, fam+"-") || strings.HasPrefix(id, fam+".")
}

// DefaultContextWindow returns the built-in context window size in tokens for
// well-known model families when a Model CR does not set spec.contextWindow.
// Unknown models return 0 so callers keep their own fallback.
func DefaultContextWindow(_ aiv1alpha1.ModelProviderType, modelID string) int64 {
	id := strings.ToLower(strings.TrimSpace(modelID))
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	switch {
	case hasModelFamily(id, "gpt-5-chat"):
		return 128_000
	case hasModelFamily(id, "gemini-2.5"),
		hasModelFamily(id, "gemini-3"),
		hasModelFamily(id, "gemini-4"),
		hasModelFamily(id, "gpt-4.1"),
		hasModelFamily(id, "gpt-6"):
		return 1_000_000
	case hasModelFamily(id, "gpt-5"):
		return 400_000
	case hasModelFamily(id, "o3"),
		hasModelFamily(id, "o4"),
		hasModelFamily(id, "claude-opus-4"),
		hasModelFamily(id, "claude-sonnet-4"),
		hasModelFamily(id, "claude-haiku-4"),
		hasModelFamily(id, "claude-opus-5"),
		hasModelFamily(id, "claude-sonnet-5"),
		hasModelFamily(id, "claude-haiku-5"):
		return 200_000
	default:
		return 0
	}
}
