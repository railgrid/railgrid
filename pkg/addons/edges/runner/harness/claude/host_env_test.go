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

package claude

import (
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/acp"
)

func envToMap(env []string) map[string]string {
	m := make(map[string]string, len(env))
	for _, item := range env {
		if k, v, ok := strings.Cut(item, "="); ok {
			m[k] = v
		}
	}
	return m
}

func TestClaudeHostEnvironmentMode(t *testing.T) {
	t.Setenv("HOME", "/real/alice")
	t.Setenv("XDG_CONFIG_HOME", "/real/alice/.config")
	t.Setenv("GIT_CONFIG_GLOBAL", "/real/alice/.gitconfig")
	t.Setenv("GIT_AUTHOR_NAME", "Alice")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/ssh.sock")
	t.Setenv("GH_TOKEN", "host-gh-token")
	t.Setenv("AWS_PROFILE", "work")
	t.Setenv("ANTHROPIC_API_KEY", "host-anthropic-key")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "host-claude-oauth")
	t.Setenv("RAILGRID_AGENT_SECRET", "railgrid-secret")

	runnerHome := t.TempDir()

	// Isolated mode stays sanitized.
	iso := envToMap(New(Config{Home: runnerHome}).(*Adapter).baseEnv(runnerHome))
	if iso["HOME"] != runnerHome || iso["CLAUDE_CONFIG_DIR"] != runnerHome {
		t.Fatalf("isolated HOME/CLAUDE_CONFIG_DIR = %q / %q", iso["HOME"], iso["CLAUDE_CONFIG_DIR"])
	}
	if iso["GIT_CONFIG_GLOBAL"] == "/real/alice/.gitconfig" {
		t.Fatalf("isolated mode leaked host GIT_CONFIG_GLOBAL")
	}
	for _, k := range []string{"SSH_AUTH_SOCK", "GH_TOKEN", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "RAILGRID_AGENT_SECRET"} {
		if _, ok := iso[k]; ok {
			t.Fatalf("isolated mode leaked %s", k)
		}
	}

	// Host mode preserves workstation env while keeping CLAUDE_CONFIG_DIR, LLM keys, and Railgrid secrets isolated.
	hostEnv := acp.OverrideEnv(
		New(Config{Home: runnerHome, HostEnvironment: true}).(*Adapter).baseEnv(runnerHome),
		[]string{"GH_TOKEN=explicit-gh-token", "ANTHROPIC_API_KEY=launch-anthropic-key"},
	)
	host := envToMap(hostEnv)
	for k, want := range map[string]string{
		"HOME":              "/real/alice",
		"XDG_CONFIG_HOME":   "/real/alice/.config",
		"GIT_CONFIG_GLOBAL": "/real/alice/.gitconfig",
		"GIT_AUTHOR_NAME":   "Alice",
		"SSH_AUTH_SOCK":     "/tmp/ssh.sock",
		"AWS_PROFILE":       "work",
		"CLAUDE_CONFIG_DIR": runnerHome,
		"GH_TOKEN":          "explicit-gh-token",
		"ANTHROPIC_API_KEY": "launch-anthropic-key",
	} {
		if host[k] != want {
			t.Errorf("host[%s] = %q, want %q", k, host[k], want)
		}
	}
	for _, k := range []string{"CLAUDE_CODE_OAUTH_TOKEN", "RAILGRID_AGENT_SECRET"} {
		if _, ok := host[k]; ok {
			t.Errorf("host mode leaked %s", k)
		}
	}
	// Ensure GH_TOKEN appears only once (no duplicate key).
	ghCount := 0
	for _, item := range hostEnv {
		if strings.HasPrefix(item, "GH_TOKEN=") {
			ghCount++
		}
	}
	if ghCount != 1 {
		t.Errorf("expected single GH_TOKEN entry, got %d", ghCount)
	}
}
