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

package harnessplane

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLoadCacheIgnoresLegacyEnvironmentMode(t *testing.T) {
	cachePath := filepath.Join(t.TempDir(), "edge.harness.json")
	legacy := `{"mode":"auto","environmentMode":"isolated","updatedAt":"2026-12-20T00:00:00Z"}`
	if err := os.WriteFile(cachePath, []byte(legacy), 0600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	got, ok, err := LoadCache(cachePath)
	if err != nil || !ok {
		t.Fatalf("LoadCache = (%+v, %v, %v)", got, ok, err)
	}
	if got.Mode != ModeAuto {
		t.Fatalf("cached Mode = %q, want %q", got.Mode, ModeAuto)
	}
}

func TestChildEnvAndArgsHostWorkstation(t *testing.T) {
	t.Setenv("HOME", "/real/alice")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/ssh.sock")
	t.Setenv("GIT_AUTHOR_NAME", "Alice")
	t.Setenv("RAILGRID_AGENT_SECRET", "must-strip")
	t.Setenv("NODE_EXTRA_CA_CERTS", "/old/ca.pem")

	stateRoot := filepath.Join(t.TempDir(), ".railgrid", "runner")
	c := newChild(HarnessClaude, 9001, childConfig{
		EdgeName:  "workstation",
		StateRoot: stateRoot,
		Account:   RunAsAccount{Home: "/fallback/home", UID: InheritUID, GID: InheritUID},
		HubCA:     []byte("fake-ca"),
	})
	c.permissionMode = PermissionAcceptEdits

	// Inherited account preserves real HOME & ambient env, strips RAILGRID_*, replaces NODE_EXTRA_CA_CERTS, and never passes --environment-mode.
	rawHostEnv := c.childEnv()
	hostEnv := envMap(rawHostEnv)
	if hostEnv["HOME"] != "/real/alice" {
		t.Fatalf("host HOME = %q, want /real/alice", hostEnv["HOME"])
	}
	if hostEnv["SSH_AUTH_SOCK"] != "/tmp/ssh.sock" || hostEnv["GIT_AUTHOR_NAME"] != "Alice" {
		t.Fatalf("host env missing SSH/GIT vars: %v", hostEnv)
	}
	if _, ok := hostEnv["RAILGRID_AGENT_SECRET"]; ok {
		t.Fatalf("host env leaked RAILGRID_AGENT_SECRET")
	}
	caCount := 0
	for _, item := range rawHostEnv {
		if strings.HasPrefix(strings.ToUpper(item), "NODE_EXTRA_CA_CERTS=") {
			caCount++
		}
	}
	if caCount != 1 || hostEnv["NODE_EXTRA_CA_CERTS"] != c.hubCAPath() {
		t.Fatalf("expected exactly one NODE_EXTRA_CA_CERTS=%q, count=%d got=%q", c.hubCAPath(), caCount, hostEnv["NODE_EXTRA_CA_CERTS"])
	}
	args := c.childArgs("/usr/bin/claude-agent-acp")
	if slices.Contains(args, "--environment-mode") {
		t.Fatalf("childArgs unexpectedly included --environment-mode: %v", args)
	}

	// Non-inherited account (e.g. dropping privileges from root) overrides HOME to Account.Home while still preserving ambient env.
	dropped := newChild(HarnessClaude, 9002, childConfig{
		EdgeName:  "workstation",
		StateRoot: stateRoot,
		Account:   RunAsAccount{Home: "/home/runner", UID: 1000, GID: 1000},
		HubCA:     []byte("fake-ca"),
	})
	droppedEnv := envMap(dropped.childEnv())
	if droppedEnv["HOME"] != "/home/runner" {
		t.Fatalf("non-inherited HOME = %q, want /home/runner", droppedEnv["HOME"])
	}
	if droppedEnv["SSH_AUTH_SOCK"] != "/tmp/ssh.sock" {
		t.Fatalf("non-inherited host env missing SSH_AUTH_SOCK: %v", droppedEnv)
	}
}

func envMap(env []string) map[string]string {
	out := make(map[string]string, len(env))
	for _, item := range env {
		if k, v, ok := strings.Cut(item, "="); ok {
			out[k] = v
		}
	}
	return out
}
