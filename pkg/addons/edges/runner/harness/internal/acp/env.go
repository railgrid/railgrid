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

package acp

import "github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"

// IsRailgridInternalEnvKey reports whether an upper-cased environment variable
// name belongs to Railgrid's own agent/runner control plane and must never be
// exposed to harness child processes, even in host workstation mode.
func IsRailgridInternalEnvKey(upper string) bool {
	return harness.IsRailgridInternalEnvKey(upper)
}

// OverrideEnv returns base with any keys present in overrides removed (matched
// case-insensitively), followed by overrides. This guarantees explicit launch
// credentials and config variables replace host values without duplicate keys.
func OverrideEnv(base, overrides []string) []string {
	return harness.OverrideEnv(base, overrides)
}
