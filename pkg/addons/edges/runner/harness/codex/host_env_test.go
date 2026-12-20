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

package codex

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/acp"
)

func TestCodexHostEnvironmentMode(t *testing.T) {
	t.Setenv("HOME", "/real/alice")
	t.Setenv("XDG_CONFIG_HOME", "/real/alice/.config")
	t.Setenv("GIT_CONFIG_GLOBAL", "/real/alice/.gitconfig")
	t.Setenv("GIT_AUTHOR_NAME", "Alice")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/ssh.sock")
	t.Setenv("GH_TOKEN", "host-gh-token")
	t.Setenv("AWS_PROFILE", "work")
	t.Setenv("OPENAI_API_KEY", "host-openai-key")
	t.Setenv("CODEX_API_KEY", "host-codex-key")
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

	// Isolated mode keeps sandbox workspace-write and strips host env.
	isoAdapter := New(Config{Home: runnerHome, PermissionMode: PermissionAcceptEdits}).(*Adapter)
	isoEnv := toMap(isoAdapter.baseEnv(runnerHome, ""))
	if isoEnv["HOME"] != runnerHome || isoEnv["CODEX_HOME"] != runnerHome {
		t.Fatalf("isolated HOME/CODEX_HOME = %q / %q", isoEnv["HOME"], isoEnv["CODEX_HOME"])
	}
	if _, ok := isoEnv["SSH_AUTH_SOCK"]; ok {
		t.Fatalf("isolated mode leaked SSH_AUTH_SOCK")
	}
	if isoAdapter.sandboxMode() != "workspace-write" {
		t.Fatalf("isolated sandboxMode = %q, want workspace-write", isoAdapter.sandboxMode())
	}

	// Host mode keeps real HOME/git/SSH/AWS, isolates CODEX_HOME & LLM keys, strips Railgrid secrets.
	hostAdapter := New(Config{Home: runnerHome, PermissionMode: PermissionAcceptEdits, HostEnvironment: true}).(*Adapter)
	base := hostAdapter.baseEnv(runnerHome, "")
	env := acp.OverrideEnv(base, []string{"GH_TOKEN=explicit-gh-token"})
	host := toMap(env)
	for k, want := range map[string]string{
		"HOME":              "/real/alice",
		"XDG_CONFIG_HOME":   "/real/alice/.config",
		"GIT_CONFIG_GLOBAL": "/real/alice/.gitconfig",
		"GIT_AUTHOR_NAME":   "Alice",
		"SSH_AUTH_SOCK":     "/tmp/ssh.sock",
		"AWS_PROFILE":       "work",
		"CODEX_HOME":        runnerHome,
		"GH_TOKEN":          "explicit-gh-token",
	} {
		if host[k] != want {
			t.Errorf("host[%s] = %q, want %q", k, host[k], want)
		}
	}
	for _, k := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "RAILGRID_AGENT_SECRET"} {
		if _, ok := host[k]; ok {
			t.Errorf("host mode leaked %s", k)
		}
	}

	// CODEX_CONFIG uses danger-full-access + shell_environment_policy inherit=all, while keeping approval_policy=on-request for acceptEdits.
	rawCfg, err := hostAdapter.buildCodexConfigJSON(t.TempDir(), nil, PermissionAcceptEdits, nil, base, []string{"GH_TOKEN=explicit-gh-token"})
	if err != nil {
		t.Fatalf("buildCodexConfigJSON: %v", err)
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(rawCfg), &cfg); err != nil {
		t.Fatalf("unmarshal CODEX_CONFIG: %v", err)
	}
	if cfg["sandbox_mode"] != "danger-full-access" {
		t.Errorf("host sandbox_mode = %v, want danger-full-access", cfg["sandbox_mode"])
	}
	if cfg["approval_policy"] != "on-request" {
		t.Errorf("host acceptEdits approval_policy = %v, want on-request", cfg["approval_policy"])
	}
	sep, ok := cfg["shell_environment_policy"].(map[string]any)
	if !ok || sep["inherit"] != "all" || sep["ignore_default_excludes"] != true {
		t.Errorf("host shell_environment_policy = %#v, want inherit=all & ignore_default_excludes=true", cfg["shell_environment_policy"])
	}

	// OverrideEnv ensures CODEX_CONFIG appears once.
	finalEnv := acp.OverrideEnv(base, []string{"GH_TOKEN=explicit-gh-token", "CODEX_CONFIG=" + rawCfg})
	cfgCount := 0
	for _, item := range finalEnv {
		if strings.HasPrefix(item, "CODEX_CONFIG=") {
			cfgCount++
		}
	}
	if cfgCount != 1 {
		t.Errorf("expected single CODEX_CONFIG entry, got %d", cfgCount)
	}
}
