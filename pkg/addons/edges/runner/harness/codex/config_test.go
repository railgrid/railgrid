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
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

func TestManagedTrustConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, extra, level string
		invalid            bool
	}{
		{name: "network-enabled", level: "trusted", extra: "[sandbox_workspace_write]\nnetwork_access = true"},
		{name: "network-disabled", level: "trusted", extra: "[sandbox_workspace_write]\nnetwork_access = false"},
		{name: "network-no-extra-writes", level: "trusted", extra: "[sandbox_workspace_write]\nnetwork_access = true\nwritable_roots = [\"/\"]", invalid: true},
		{name: "trusted", level: "trusted"}, {name: "untrusted", level: "untrusted"},
		{name: "extra-project-key", level: "trusted", extra: "model = \"secret-marker\"", invalid: true},
		{name: "extra-table", level: "trusted", extra: "[mcp_servers.secret]\ncommand = \"secret-marker\"", invalid: true},
		{name: "empty-extra-table", level: "trusted", extra: "[hooks]", invalid: true},
		{name: "invalid-level", level: "secret-marker", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, root, work := trustFixture(t)
			writeTrustConfig(t, home, fmt.Sprintf("[projects.%q]\ntrust_level = %q\n%s\n", work, tc.level, tc.extra))
			a := &Adapter{cfg: Config{Home: home, WorktreeRoot: root}}
			err := a.ensureHome(home)
			if (err != nil) != tc.invalid {
				t.Fatalf("ensureHome error=%v invalid=%v", err, tc.invalid)
			}
			if err != nil && strings.Contains(err.Error(), "secret-marker") {
				t.Fatal("configuration contents leaked")
			}
			if !tc.invalid {
				if err := a.validateLaunchConfiguration(work); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestManagedTrustRejectsUnsafeScope(t *testing.T) {
	for _, kind := range []string{"parent", "root", "outside", "relative", "unclean", "missing", "symlink", "no-root", "malformed", "oversize", "file-symlink", "directory"} {
		t.Run(kind, func(t *testing.T) {
			home, root, work := trustFixture(t)
			target := work
			switch kind {
			case "parent":
				target = filepath.Dir(work)
			case "root":
				target = root
			case "outside":
				target = t.TempDir()
			case "relative":
				target = "task/attempt"
			case "unclean":
				target = work + "/../attempt"
			case "missing":
				target = filepath.Join(root, "absent", "attempt")
			case "symlink":
				target = filepath.Join(root, "task", "alias")
				if err := os.Symlink(work, target); err != nil {
					t.Fatal(err)
				}
			}
			content := fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"\n", target)
			if kind == "malformed" {
				content = "invalid = secret-marker"
			}
			if kind == "oversize" {
				content = strings.Repeat(" ", maxCodexConfigBytes+1)
			}
			writeTrustConfig(t, home, content)
			path := filepath.Join(home, codexConfigName)
			if kind == "file-symlink" || kind == "directory" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if kind == "directory" {
					if err := os.Mkdir(path, 0700); err != nil {
						t.Fatal(err)
					}
				} else {
					other := filepath.Join(t.TempDir(), "config")
					if err := os.WriteFile(other, []byte(content), 0600); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(other, path); err != nil {
						t.Fatal(err)
					}
				}
			}
			if kind == "no-root" {
				root = ""
			}
			a := &Adapter{cfg: Config{Home: home, WorktreeRoot: root}}
			if err := a.ensureHome(home); err == nil {
				t.Fatal("unsafe config accepted")
			}
		})
	}
}

func TestManagedTrustProbeAndLaunchIsolation(t *testing.T) {
	home, root, work := trustFixture(t)
	second := filepath.Join(root, "next", "attempt")
	if err := os.MkdirAll(second, 0700); err != nil {
		t.Fatal(err)
	}
	writeTrustConfig(t, home, fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"\n[projects.%q]\ntrust_level = \"trusted\"\n", work, second))
	stateDir := t.TempDir()
	binary := makeFakeCodexScript(t, stateDir, "host-ready")
	a := &Adapter{cfg: Config{Home: home, WorktreeRoot: root, Binary: binary, ExpectedVersion: "2.16.1"}}
	for range 2 {
		info, err := a.Probe(context.Background())
		if err != nil || !info.Ready {
			t.Fatalf("probe=%+v err=%v", info, err)
		}
	}
	if rawReqs, err := os.ReadFile(filepath.Join(stateDir, "requests.json")); err == nil {
		var reqs []map[string]any
		_ = json.Unmarshal(rawReqs, &reqs)
		for _, req := range reqs {
			method, _ := req["method"].(string)
			if method == "session/new" || method == "session/resume" || method == "session/prompt" {
				t.Fatalf("probe started model via %s", method)
			}
		}
	}
	for _, path := range []string{work, second} {
		if err := a.validateLaunchConfiguration(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.validateLaunchConfiguration(t.TempDir()); err == nil {
		t.Fatal("foreign launch allowed")
	}
	for _, base := range []string{root, filepath.Dir(work), work} {
		local := filepath.Join(base, ".codex")
		if err := os.Mkdir(local, 0700); err != nil {
			t.Fatal(err)
		}
		_, err := a.Run(context.Background(), harness.Launch{Workdir: work, Instructions: "approved", SessionID: "original"}, nil)
		if err == nil {
			t.Fatal("trusted local config reached harness")
		}
		if err := os.Remove(local); err != nil {
			t.Fatal(err)
		}
	}
}

func trustFixture(t *testing.T) (string, string, string) {
	t.Helper()
	home := t.TempDir()
	root := filepath.Join(t.TempDir(), "worktrees")
	work := filepath.Join(root, "task", "attempt")
	if err := os.MkdirAll(work, 0700); err != nil {
		t.Fatal(err)
	}
	return home, root, work
}
func writeTrustConfig(t *testing.T, home, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, codexConfigName), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWarmManagedTrustConfiguration(t *testing.T) {
	key := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, path string
		invalid    bool
	}{
		{"warm checkout", ".environments/" + key + "/attempt", false},
		{"namespace", ".environments", true},
		{"environment container", ".environments/" + key, true},
		{"uppercase key", ".environments/" + strings.Repeat("A", 64) + "/attempt", true},
		{"short key", ".environments/" + strings.Repeat("a", 63) + "/attempt", true},
		{"long key", ".environments/" + strings.Repeat("a", 65) + "/attempt", true},
		{"invalid key", ".environments/not-a-hash/attempt", true},
		{"nonhex key", ".environments/" + strings.Repeat("z", 64) + "/attempt", true},
		{"nested checkout", ".environments/" + key + "/attempt/nested", true},
		{"other namespace", "other/" + key + "/attempt", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, root, _ := trustFixture(t)
			work := filepath.Join(root, tc.path)
			if err := os.MkdirAll(work, 0700); err != nil {
				t.Fatal(err)
			}
			writeTrustConfig(t, home, fmt.Sprintf("[projects.%q]\ntrust_level = %q\n", work, "trusted"))
			a := &Adapter{cfg: Config{Home: home, WorktreeRoot: root}}
			if err := a.validateLaunchConfiguration(work); (err != nil) != tc.invalid {
				t.Fatalf("error=%v invalid=%v", err, tc.invalid)
			}
		})
	}
}

func TestWarmManagedTrustRejectsSymlinksAndLocalConfig(t *testing.T) {
	for _, level := range []string{"namespace", "environment", "checkout", "local-config"} {
		t.Run(level, func(t *testing.T) {
			home, root, _ := trustFixture(t)
			namespace := filepath.Join(root, ".environments")
			environment := filepath.Join(namespace, strings.Repeat("b", 64))
			work := filepath.Join(environment, "attempt")
			if err := os.MkdirAll(work, 0700); err != nil {
				t.Fatal(err)
			}
			if level == "local-config" {
				if err := os.Mkdir(filepath.Join(work, ".codex"), 0700); err != nil {
					t.Fatal(err)
				}
			} else {
				target := map[string]string{"namespace": namespace, "environment": environment, "checkout": work}[level]
				moved := filepath.Join(t.TempDir(), "moved")
				if err := os.Rename(target, moved); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(moved, target); err != nil {
					t.Fatal(err)
				}
			}
			writeTrustConfig(t, home, fmt.Sprintf("[projects.%q]\ntrust_level = %q\n", work, "trusted"))
			a := &Adapter{cfg: Config{Home: home, WorktreeRoot: root}}
			if err := a.validateLaunchConfiguration(work); err == nil {
				t.Fatal("unsafe warm checkout accepted")
			}
		})
	}
}

func TestSandboxModeConfiguration(t *testing.T) {
	for _, mode := range []string{"workspace-write", "danger-full-access", "read-only", "", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			home, root, _ := trustFixture(t)
			writeTrustConfig(t, home, fmt.Sprintf("sandbox_mode = %q\n", mode))
			config, err := loadCodexConfig(home, root)
			valid := mode == "workspace-write" || mode == "danger-full-access"
			if (err == nil) != valid {
				t.Fatalf("mode %q: %v", mode, err)
			}
			if valid && config.SandboxMode != mode {
				t.Fatal("sandbox mode lost")
			}
		})
	}
}

func TestFullAccessPolicyReachesStartAndResume(t *testing.T) {
	for _, resume := range []bool{false, true} {
		t.Run(fmt.Sprint(resume), func(t *testing.T) {
			stateDir := t.TempDir()
			binary := makeFakeCodexScript(t, stateDir, "host-ready")
			home, root, work := trustFixture(t)
			writeTrustConfig(t, home, "sandbox_mode = \"danger-full-access\"\n")
			a := New(Config{Binary: binary, Home: home, WorktreeRoot: root, RegistryURLs: []string{}})
			info, err := a.Probe(t.Context())
			if err != nil || info.SandboxMode != "danger-full-access" {
				t.Fatalf("probe policy: %+v %v", info, err)
			}
			launch := harness.Launch{AttemptID: "full-access-test", Workdir: work, Instructions: "hello", Credential: harness.Credential{Kind: harness.CredentialCodexAuth, Value: `{"access_token":"tok"}`}}
			if resume {
				launch.SessionID = "codex-sess-1"
			}
			_, err = a.Run(context.Background(), launch, func(harness.Event) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			rawCfg, err := os.ReadFile(filepath.Join(stateDir, "codex_config.json"))
			if err != nil {
				t.Fatal(err)
			}
			var cfg map[string]any
			if err := json.Unmarshal(rawCfg, &cfg); err != nil {
				t.Fatal(err)
			}
			if cfg["sandbox_mode"] != "danger-full-access" {
				t.Fatalf("sandbox_mode = %v, want danger-full-access", cfg["sandbox_mode"])
			}
			rawReqs, _ := os.ReadFile(filepath.Join(stateDir, "requests.json"))
			var requests []map[string]any
			_ = json.Unmarshal(rawReqs, &requests)
			sessionSeen, promptSeen := false, false
			for _, request := range requests {
				switch request["method"] {
				case "session/new", "session/resume":
					sessionSeen = true
				case "session/prompt":
					promptSeen = true
				}
			}
			if !sessionSeen || !promptSeen {
				t.Fatal("missing session or prompt request")
			}
		})
	}
}

func TestPolicyConfigRejectsWritableFile(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	path := filepath.Join(home, codexConfigName)
	if err := os.WriteFile(path, []byte(`sandbox_mode = "danger-full-access"`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadCodexConfig(home, root); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0620, 0602} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := loadCodexConfig(home, root); err == nil {
			t.Fatal("accepted writable privilege policy")
		}
	}
}
