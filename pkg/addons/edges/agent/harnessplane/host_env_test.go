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
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestEnvironmentModeValidationAndCache(t *testing.T) {
	if got := (Setting{Mode: ModeAuto}).ResolveEnvironmentMode(); got != EnvironmentIsolated {
		t.Fatalf("default ResolveEnvironmentMode = %q, want %q", got, EnvironmentIsolated)
	}
	if got := (Setting{Mode: ModeAuto, EnvironmentMode: EnvironmentHost}).ResolveEnvironmentMode(); got != EnvironmentHost {
		t.Fatalf("host ResolveEnvironmentMode = %q, want %q", got, EnvironmentHost)
	}
	if err := (Setting{Mode: ModeAuto, EnvironmentMode: "bogus"}).Validate(); err == nil {
		t.Fatal("expected invalid environmentMode to fail validation")
	}

	cachePath := filepath.Join(t.TempDir(), "edge.harness.json")
	want := Setting{Mode: ModeAuto, EnvironmentMode: EnvironmentHost}
	if err := WriteCache(cachePath, want); err != nil {
		t.Fatalf("WriteCache: %v", err)
	}
	got, ok, err := LoadCache(cachePath)
	if err != nil || !ok {
		t.Fatalf("LoadCache = (%+v, %v, %v)", got, ok, err)
	}
	if got.EnvironmentMode != EnvironmentHost {
		t.Fatalf("cached EnvironmentMode = %q, want %q", got.EnvironmentMode, EnvironmentHost)
	}
}

func TestChildEnvAndArgsForEnvironmentMode(t *testing.T) {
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

	// Isolated mode: minimal env, no --environment-mode flag.
	c.permissionMode = PermissionAcceptEdits
	c.environmentMode = EnvironmentIsolated
	isoEnv := envMap(c.childEnv())
	if isoEnv["HOME"] != "/fallback/home" {
		t.Fatalf("isolated HOME = %q, want /fallback/home", isoEnv["HOME"])
	}
	if _, ok := isoEnv["SSH_AUTH_SOCK"]; ok {
		t.Fatalf("isolated env leaked SSH_AUTH_SOCK")
	}
	if slices.Contains(c.childArgs("/usr/bin/claude-agent-acp"), "--environment-mode") {
		t.Fatalf("isolated childArgs unexpectedly included --environment-mode: %v", c.childArgs("/usr/bin/claude-agent-acp"))
	}

	// Host mode: inherits real HOME & SSH_AUTH_SOCK, strips RAILGRID_*, replaces NODE_EXTRA_CA_CERTS, passes --environment-mode host.
	c.environmentMode = EnvironmentHost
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
	idx := slices.Index(args, "--environment-mode")
	if idx < 0 || idx+1 >= len(args) || args[idx+1] != EnvironmentHost {
		t.Fatalf("host childArgs missing --environment-mode host: %v", args)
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
