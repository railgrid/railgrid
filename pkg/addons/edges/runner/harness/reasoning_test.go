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

import "testing"

func TestValidateReasoningEffort(t *testing.T) {
	for _, tc := range []struct {
		name, effort string
		valid        bool
	}{
		{"codex", "max", true}, {"codex", "", true}, {"claude-code", "", true},
		{"claude-code", "low", true}, {"claude-code", "medium", true}, {"claude-code", "high", true},
		{"claude-code", "xhigh", true}, {"claude-code", "max", true}, {"claude-code", "MAX", false},
		{"antigravity", "", true}, {"antigravity", "low", true}, {"antigravity", "medium", true},
		{"antigravity", "high", true}, {"antigravity", "xhigh", true}, {"antigravity", "max", true},
		{"antigravity", "MAX", false}, {"antigravity", "minimal", true}, {"antigravity", "unknown", false},
		{"other", "max", false}, {"codex", "MAX", false}, {"codex", " max", false},
	} {
		if err := ValidateReasoningEffort(tc.name, tc.effort); (err == nil) != tc.valid {
			t.Errorf("%s/%q: %v", tc.name, tc.effort, err)
		}
	}
}
