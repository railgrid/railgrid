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

import "strings"

// IsRailgridInternalEnvKey reports whether an upper-cased environment variable
// name belongs to Railgrid's own agent/runner control plane and must never be
// exposed to harness child processes, even in host workstation mode.
func IsRailgridInternalEnvKey(upper string) bool {
	if strings.HasPrefix(upper, "RAILGRID_") {
		return true
	}
	switch upper {
	case "RUNNER_TOKEN", "RUNNER_TOKEN_FILE", "AGENT_TOKEN", "AGENT_CREDENTIAL", "HUB_TOKEN":
		return true
	}
	return false
}

// OverrideEnv returns base with any keys present in overrides removed (matched
// case-insensitively), followed by overrides. This guarantees explicit launch
// credentials and config variables replace host values without duplicate keys.
func OverrideEnv(base, overrides []string) []string {
	if len(overrides) == 0 {
		return base
	}
	replaced := make(map[string]struct{}, len(overrides))
	for _, item := range overrides {
		if k, _, ok := strings.Cut(item, "="); ok {
			replaced[strings.ToUpper(k)] = struct{}{}
		}
	}
	out := make([]string, 0, len(base)+len(overrides))
	for _, item := range base {
		if k, _, ok := strings.Cut(item, "="); ok {
			if _, drop := replaced[strings.ToUpper(k)]; drop {
				continue
			}
		}
		out = append(out, item)
	}
	return append(out, overrides...)
}

// FilterHostEnv returns a copy of environ with entries rejected by blocked
// (called with the upper-cased variable name) removed, followed by extra.
func FilterHostEnv(environ []string, blocked func(upperKey string) bool, extra ...string) []string {
	out := make([]string, 0, len(environ)+len(extra))
	for _, item := range environ {
		key, _, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		if blocked != nil && blocked(strings.ToUpper(key)) {
			continue
		}
		out = append(out, item)
	}
	return append(out, extra...)
}

// AllowHostEnvKey wraps blocked so that allowedUpper is never filtered out.
func AllowHostEnvKey(allowedUpper string, blocked func(upperKey string) bool) func(upperKey string) bool {
	return func(upperKey string) bool {
		if upperKey == allowedUpper {
			return false
		}
		return blocked != nil && blocked(upperKey)
	}
}
