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

package antigravity

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/acp"
)

func TestAntigravityHostEnvironmentMode(t *testing.T) {
	t.Setenv("HOME", "/real/alice")
	t.Setenv("XDG_CONFIG_HOME", "/real/alice/.config")
	t.Setenv("GIT_CONFIG_GLOBAL", "/real/alice/.gitconfig")
	t.Setenv("GIT_AUTHOR_NAME", "Alice")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/ssh.sock")
	t.Setenv("GH_TOKEN", "host-gh-token")
	t.Setenv("AWS_PROFILE", "work")
	t.Setenv("GEMINI_API_KEY", "host-gemini-key")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "/real/alice/adc.json")
	t.Setenv("RAILGRID_AGENT_SECRET", "railgrid-secret")

	runnerHome := t.TempDir()
	toMap := func(env []string) map[string]string {
		m := make(map[string]string, len(env))
		for _, item := range env {
			if k, v, ok := strings.Cut(item, "="); ok {
				m[k] = v
			}
		}
		return m
	}

	// Isolated mode stays sanitized and passes --sandbox with no --gemini-dir.
	isoAdapter := New(Config{Home: runnerHome}).(*Adapter)
	isoEnv := toMap(safeEnv(runnerHome))
	if isoEnv["HOME"] != runnerHome {
		t.Fatalf("isolated HOME = %q, want %q", isoEnv["HOME"], runnerHome)
	}
	for _, k := range []string{"SSH_AUTH_SOCK", "GH_TOKEN", "GEMINI_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "RAILGRID_AGENT_SECRET"} {
		if _, ok := isoEnv[k]; ok {
			t.Fatalf("isolated mode leaked %s", k)
		}
	}
	isoArgs := isoAdapter.acpArgs(PermissionAcceptEdits, "/tmp/acp.log", runnerHome)
	if !slices.Contains(isoArgs, "--sandbox") || slices.Contains(isoArgs, "--gemini-dir") {
		t.Fatalf("isolated acpArgs unexpected: %v", isoArgs)
	}

	// Host mode keeps workstation env, isolates --gemini-dir, omits --sandbox, strips LLM & Railgrid secrets.
	hostAdapter := New(Config{Home: runnerHome, HostEnvironment: true}).(*Adapter)
	hostEnv := toMap(acp.OverrideEnv(safeHostEnv(), []string{"GH_TOKEN=explicit-gh-token", "GEMINI_API_KEY=launch-gemini-key"}))
	for k, want := range map[string]string{
		"HOME":              "/real/alice",
		"XDG_CONFIG_HOME":   "/real/alice/.config",
		"GIT_CONFIG_GLOBAL": "/real/alice/.gitconfig",
		"GIT_AUTHOR_NAME":   "Alice",
		"SSH_AUTH_SOCK":     "/tmp/ssh.sock",
		"AWS_PROFILE":       "work",
		"GH_TOKEN":          "explicit-gh-token",
		"GEMINI_API_KEY":    "launch-gemini-key",
	} {
		if hostEnv[k] != want {
			t.Errorf("host[%s] = %q, want %q", k, hostEnv[k], want)
		}
	}
	for _, k := range []string{"GOOGLE_APPLICATION_CREDENTIALS", "RAILGRID_AGENT_SECRET"} {
		if _, ok := hostEnv[k]; ok {
			t.Errorf("host mode leaked %s", k)
		}
	}

	hostArgs := hostAdapter.acpArgs(PermissionAcceptEdits, "/tmp/acp.log", runnerHome)
	if slices.Contains(hostArgs, "--sandbox") {
		t.Errorf("host acpArgs should omit --sandbox: %v", hostArgs)
	}
	idx := slices.Index(hostArgs, "--gemini-dir")
	wantGemini := filepath.Join(runnerHome, ".gemini")
	if idx < 0 || idx+1 >= len(hostArgs) || hostArgs[idx+1] != wantGemini {
		t.Errorf("host acpArgs missing --gemini-dir %q: %v", wantGemini, hostArgs)
	}
	if !slices.Contains(hostArgs, "--include-default-customizations=false") {
		t.Errorf("host acpArgs missing --include-default-customizations=false: %v", hostArgs)
	}
}
