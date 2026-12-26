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
	"os"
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

	// Native host mode preserves workstation env and ambient CLAUDE_CONFIG_DIR while stripping LLM keys and Railgrid secrets.
	t.Setenv("CLAUDE_CONFIG_DIR", "/real/alice/.claude-custom")
	nativeEnv := acp.OverrideEnv(
		New(Config{}).(*Adapter).baseEnv(""),
		[]string{"GH_TOKEN=explicit-gh-token"},
	)
	native := envToMap(nativeEnv)
	for k, want := range map[string]string{
		"HOME":              "/real/alice",
		"XDG_CONFIG_HOME":   "/real/alice/.config",
		"GIT_CONFIG_GLOBAL": "/real/alice/.gitconfig",
		"GIT_AUTHOR_NAME":   "Alice",
		"SSH_AUTH_SOCK":     "/tmp/ssh.sock",
		"AWS_PROFILE":       "work",
		"CLAUDE_CONFIG_DIR": "/real/alice/.claude-custom",
		"GH_TOKEN":          "explicit-gh-token",
	} {
		if native[k] != want {
			t.Errorf("native[%s] = %q, want %q", k, native[k], want)
		}
	}
	for _, k := range []string{"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "RAILGRID_AGENT_SECRET"} {
		if _, ok := native[k]; ok {
			t.Errorf("native mode leaked %s", k)
		}
	}

	// Override / BYO mode forces CLAUDE_CONFIG_DIR to the isolated directory while keeping workstation env.
	hostEnv := acp.OverrideEnv(
		New(Config{Home: runnerHome}).(*Adapter).baseEnv(runnerHome),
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

func TestClaudePreviewProcessSpecUsesScratchConfigDir(t *testing.T) {
	enrolledRepo := t.TempDir()
	runnerHome := t.TempDir()

	// AllowHostAuth=false must isolate CLAUDE_CONFIG_DIR into a scratch dir
	// rather than pointing it at the user's enrolled repository cwd.
	noHostAdapter := New(Config{Home: runnerHome, AllowHostAuth: false}).(*Adapter)
	spec, err := noHostAdapter.previewProcessSpec(enrolledRepo)
	if err != nil {
		t.Fatalf("previewProcessSpec(no host auth): %v", err)
	}
	if spec.Workdir != enrolledRepo {
		t.Fatalf("Workdir = %q, want %q", spec.Workdir, enrolledRepo)
	}
	env := envToMap(spec.Env)
	cfgDir := env["CLAUDE_CONFIG_DIR"]
	if cfgDir == "" {
		t.Fatal("expected CLAUDE_CONFIG_DIR to be set for non-host-auth preview")
	}
	if cfgDir == enrolledRepo {
		t.Fatalf("CLAUDE_CONFIG_DIR must not point at enrolled repo cwd %q", enrolledRepo)
	}
	if _, err := os.Stat(cfgDir); err != nil {
		t.Fatalf("expected scratch CLAUDE_CONFIG_DIR %q to exist: %v", cfgDir, err)
	}
	if spec.OnStop == nil {
		t.Fatal("expected OnStop to remove scratch CLAUDE_CONFIG_DIR")
	}
	spec.OnStop()
	if _, err := os.Stat(cfgDir); !os.IsNotExist(err) {
		t.Fatalf("expected OnStop to remove scratch dir %q, got err=%v", cfgDir, err)
	}

	// AllowHostAuth=true should keep the configured Home without creating a scratch dir.
	hostAdapter := New(Config{Home: runnerHome, AllowHostAuth: true}).(*Adapter)
	hostSpec, err := hostAdapter.previewProcessSpec(enrolledRepo)
	if err != nil {
		t.Fatalf("previewProcessSpec(host auth): %v", err)
	}
	hostEnv := envToMap(hostSpec.Env)
	if hostEnv["CLAUDE_CONFIG_DIR"] != runnerHome {
		t.Fatalf("host-auth CLAUDE_CONFIG_DIR = %q, want %q", hostEnv["CLAUDE_CONFIG_DIR"], runnerHome)
	}
	if hostSpec.OnStop != nil {
		t.Fatal("expected no scratch-dir OnStop when AllowHostAuth=true")
	}
}
