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
	"path/filepath"
	"strings"
)

// windowsSafeHostVars are system-level Windows variables a child needs to
// resolve Win32 DLLs, COMSPEC, PATHEXT, and default install roots without
// leaking any user credentials or agent configuration.
var windowsSafeHostVars = []string{
	"SYSTEMROOT",
	"WINDIR",
	"COMSPEC",
	"SYSTEMDRIVE",
	"PROGRAMFILES",
	"PROGRAMFILES(X86)",
	"PROGRAMW6432",
	"PROGRAMDATA",
	"PATHEXT",
	"NUMBER_OF_PROCESSORS",
	"PROCESSOR_ARCHITECTURE",
	"OS",
}

func buildWindowsChildEnv(home, path string, lookup func(string) (string, bool)) []string {
	env := []string{
		"HOME=" + home,
		"USERPROFILE=" + home,
		"APPDATA=" + filepath.Join(home, "AppData", "Roaming"),
		"LOCALAPPDATA=" + filepath.Join(home, "AppData", "Local"),
		"TEMP=" + filepath.Join(home, "AppData", "Local", "Temp"),
		"TMP=" + filepath.Join(home, "AppData", "Local", "Temp"),
	}
	for _, key := range windowsSafeHostVars {
		if value, ok := lookup(key); ok && value != "" {
			env = append(env, key+"="+value)
		}
	}
	if path == "" {
		path = windowsDefaultPath(home, lookup)
	}
	env = append(env, "PATH="+path)
	return env
}

func windowsDefaultPath(home string, lookup func(string) (string, bool)) string {
	sysRoot, ok := lookup("SYSTEMROOT")
	if !ok || sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	progFiles, ok := lookup("PROGRAMFILES")
	if !ok || progFiles == "" {
		progFiles = `C:\Program Files`
	}
	parts := []string{
		sysRoot + `\System32`,
		sysRoot,
		sysRoot + `\System32\Wbem`,
		sysRoot + `\System32\WindowsPowerShell\v1.0`,
		progFiles + `\Git\cmd`,
		progFiles + `\nodejs`,
		progFiles + `\Go\bin`,
	}
	if home != "" {
		parts = append(parts,
			home+`\AppData\Roaming\npm`,
			home+`\.local\bin`,
		)
	}
	return strings.Join(parts, ";")
}
