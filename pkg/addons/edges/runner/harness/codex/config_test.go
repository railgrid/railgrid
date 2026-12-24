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

func workdirFixture(t *testing.T) (string, string, string) {
	t.Helper()
	home := t.TempDir()
	root := filepath.Join(t.TempDir(), "worktrees")
	work := filepath.Join(root, "task", "attempt")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	return home, root, work
}

func TestValidateWorkdirManagedAndAllowed(t *testing.T) {
	home, root, work := workdirFixture(t)
	allowed := t.TempDir()
	a := &Adapter{cfg: Config{Home: home, WorktreeRoot: root, AllowedWorkdirs: []string{allowed}}}

	for _, okDir := range []string{work, allowed} {
		if err := a.validateWorkdir(okDir); err != nil {
			t.Fatalf("expected %q to be allowed: %v", okDir, err)
		}
	}

	alias := filepath.Join(root, "task", "alias")
	if err := os.Symlink(work, alias); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		filepath.Dir(work),
		root,
		t.TempDir(),
		"task/attempt",
		work + "/../attempt",
		filepath.Join(root, "absent", "attempt"),
		alias,
	} {
		if err := a.validateWorkdir(bad); err == nil {
			t.Fatalf("expected %q to be rejected", bad)
		}
	}
}

func TestValidateWarmWorktreeContainment(t *testing.T) {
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
			home, root, _ := workdirFixture(t)
			work := filepath.Join(root, tc.path)
			if err := os.MkdirAll(work, 0o700); err != nil {
				t.Fatal(err)
			}
			a := &Adapter{cfg: Config{Home: home, WorktreeRoot: root}}
			if err := a.validateWorkdir(work); (err != nil) != tc.invalid {
				t.Fatalf("validateWorkdir(%q) err=%v invalid=%v", work, err, tc.invalid)
			}
		})
	}
}

func TestValidateWarmWorktreeRejectsSymlinks(t *testing.T) {
	for _, level := range []string{"namespace", "environment", "checkout"} {
		t.Run(level, func(t *testing.T) {
			home, root, _ := workdirFixture(t)
			namespace := filepath.Join(root, ".environments")
			environment := filepath.Join(namespace, strings.Repeat("b", 64))
			work := filepath.Join(environment, "attempt")
			if err := os.MkdirAll(work, 0o700); err != nil {
				t.Fatal(err)
			}
			target := map[string]string{"namespace": namespace, "environment": environment, "checkout": work}[level]
			moved := filepath.Join(t.TempDir(), "moved")
			if err := os.Rename(target, moved); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(moved, target); err != nil {
				t.Fatal(err)
			}
			a := &Adapter{cfg: Config{Home: home, WorktreeRoot: root}}
			if err := a.validateWorkdir(work); err == nil {
				t.Fatal("symlinked warm checkout accepted")
			}
		})
	}
}

func TestInteractiveConfigAcceptedInNativeHomeAndWorkdir(t *testing.T) {
	home, root, work := workdirFixture(t)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[mcp_servers.user]\ncommand = \"npx\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(work, ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	binary := makeFakeCodexScript(t, stateDir, "host-ready")
	a := New(Config{Binary: binary, Home: home, WorktreeRoot: root, AllowHostAuth: true})
	info, err := a.Probe(context.Background())
	if err != nil || !info.Ready {
		t.Fatalf("expected interactive config.toml to be accepted, got info=%+v err=%v", info, err)
	}
	res, err := a.Run(context.Background(), harness.Launch{
		AttemptID:    "interactive-ok",
		Workdir:      work,
		Instructions: "hello",
		Credential:   harness.Credential{Kind: harness.CredentialCodexHost},
	}, nil)
	if err != nil || res.Phase != "completed" {
		t.Fatalf("expected repo .codex and user config.toml to be accepted, got res=%+v err=%v", res, err)
	}
}

func TestFullAccessPolicyReachesStartAndResume(t *testing.T) {
	for _, resume := range []bool{false, true} {
		t.Run(fmt.Sprint(resume), func(t *testing.T) {
			stateDir := t.TempDir()
			binary := makeFakeCodexScript(t, stateDir, "host-ready")
			home, root, work := workdirFixture(t)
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
