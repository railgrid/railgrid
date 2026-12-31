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

// DefaultContextWindow returns the built-in context window size in tokens for
// well-known model families when a Model CR does not set spec.contextWindow.
// Unknown models return 0 so callers keep their own fallback.
func DefaultContextWindow(_ aiv1alpha1.ModelProviderType, modelID string) int64 {
	id := strings.ToLower(strings.TrimSpace(modelID))
	if _, after, ok := strings.Cut(id, "/"); ok {
		id = after
	}
	switch {
	case strings.HasPrefix(id, "gemini-2.5"),
		strings.HasPrefix(id, "gemini-3"),
		strings.HasPrefix(id, "gemini-4"):
		return 1_000_000
	case strings.HasPrefix(id, "claude-opus-4"),
		strings.HasPrefix(id, "claude-sonnet-4"),
		strings.HasPrefix(id, "claude-haiku-4"),
		strings.HasPrefix(id, "claude-opus-5"),
		strings.HasPrefix(id, "claude-sonnet-5"),
		strings.HasPrefix(id, "claude-haiku-5"):
		return 200_000
	case strings.HasPrefix(id, "gpt-4.1"):
		return 1_000_000
	case strings.HasPrefix(id, "gpt-5"),
		strings.HasPrefix(id, "o3"),
		strings.HasPrefix(id, "o4"):
		return 400_000
	default:
		return 0
	}
}
