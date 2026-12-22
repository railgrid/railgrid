//go:build windows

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

package supervisor

import (
	"os"
	"path/filepath"
)

// DefaultPath is the baseline search path used when SystemRoot/ProgramFiles
// are absent.
const DefaultPath = `C:\Windows\System32;C:\Windows;C:\Windows\System32\Wbem;C:\Windows\System32\WindowsPowerShell\v1.0`

// ChildEnv builds a sanitized Windows child environment from scratch so the
// agent's own credentials, kubeconfig, and API keys never reach a runner.
func ChildEnv(home, path string) []string {
	if home != "" {
		_ = os.MkdirAll(filepath.Join(home, "AppData", "Local", "Temp"), 0o700)
	}
	return buildWindowsChildEnv(home, path, os.LookupEnv)
}
