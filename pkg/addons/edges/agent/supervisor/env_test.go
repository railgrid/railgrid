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
	"testing"
)

func TestBuildWindowsChildEnv(t *testing.T) {
	host := map[string]string{
		"RAILGRID_AGENT_CREDENTIAL": "secret-agent-token",
		"KUBECONFIG":                `C:\Users\alice\.kube\config`,
		"OPENAI_API_KEY":            "sk-host-secret",
		"GITHUB_TOKEN":              "ghp-host-secret",
		"SYSTEMROOT":                `C:\Windows`,
		"COMSPEC":                   `C:\Windows\System32\cmd.exe`,
		"PROGRAMFILES":              `C:\Program Files`,
		"PATHEXT":                   ".COM;.EXE;.BAT;.CMD",
	}
	lookup := func(key string) (string, bool) {
		v, ok := host[key]
		return v, ok
	}

	home := `C:\Users\runner`
	env := buildWindowsChildEnv(home, "", lookup)
	joined := strings.Join(env, "\n")

	for _, secret := range []string{"RAILGRID_AGENT_CREDENTIAL", "KUBECONFIG", "OPENAI_API_KEY", "GITHUB_TOKEN", "secret-agent-token", "sk-host-secret", "ghp-host-secret"} {
		if strings.Contains(joined, secret) {
			t.Errorf("Windows child env leaked %q:\n%s", secret, joined)
		}
	}
	for _, want := range []string{
		"HOME=" + home,
		"USERPROFILE=" + home,
		"APPDATA=" + filepath.Join(home, "AppData", "Roaming"),
		"LOCALAPPDATA=" + filepath.Join(home, "AppData", "Local"),
		"TEMP=" + filepath.Join(home, "AppData", "Local", "Temp"),
		"TMP=" + filepath.Join(home, "AppData", "Local", "Temp"),
		`SYSTEMROOT=C:\Windows`,
		`COMSPEC=C:\Windows\System32\cmd.exe`,
		`PATHEXT=.COM;.EXE;.BAT;.CMD`,
		`PATH=C:\Windows\System32;C:\Windows;C:\Windows\System32\Wbem;C:\Windows\System32\WindowsPowerShell\v1.0;C:\Program Files\Git\cmd;C:\Program Files\nodejs;C:\Program Files\Go\bin;C:\Users\runner\AppData\Roaming\npm;C:\Users\runner\.local\bin`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("Windows child env missing %q:\n%s", want, joined)
		}
	}
}
