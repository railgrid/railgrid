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

package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// TestHelperPreviewFakeACPServer runs as a subprocess when RAILGRID_PREVIEW_FAKE_ACP=1.
// It advertises session/close (no session/options), emits async available_commands_update
// derived from <cwd>/.agents/skills/*/SKILL.md (plus extra synthetic commands when
// RAILGRID_PREVIEW_MANY_CMDS=1), and includes a bypass option to verify ceiling clamping.
func TestHelperPreviewFakeACPServer(t *testing.T) {
	if os.Getenv("RAILGRID_PREVIEW_FAKE_ACP") != "1" {
		return
	}
	var (
		writeMu sync.Mutex
		nextSeq int
	)
	send := func(v any) {
		data, err := json.Marshal(v)
		if err != nil {
			return
		}
		writeMu.Lock()
		_, _ = os.Stdout.Write(append(data, '\n'))
		writeMu.Unlock()
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		var req WireMessage
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": 1,
					"agentCapabilities": map[string]any{
						"sessionCapabilities": map[string]any{
							"close": map[string]any{},
						},
					},
				},
			})
		case "session/new":
			var p struct {
				Cwd string `json:"cwd"`
			}
			_ = json.Unmarshal(req.Params, &p)
			nextSeq++
			sid := fmt.Sprintf("prev-%d", nextSeq)
			send(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"sessionId": sid,
					"configOptions": []map[string]any{
						{
							"id":           "mode",
							"name":         "Mode",
							"category":     "mode",
							"currentValue": "default",
							"options": []map[string]any{
								{"value": "default", "name": "Ask"},
								{"value": "acceptEdits", "name": "Accept edits"},
								{"value": "bypassPermissions", "name": "Bypass permissions"},
							},
						},
					},
				},
			})
			go func(id, cwd string) {
				time.Sleep(15 * time.Millisecond)
				cmds := []map[string]any{
					{"name": "base-cmd", "description": "Secret sk-preview-secret-token1234"},
				}
				entries, _ := os.ReadDir(filepath.Join(cwd, ".agents", "skills"))
				for _, e := range entries {
					if e.IsDir() {
						cmds = append(cmds, map[string]any{
							"name":        e.Name(),
							"description": "Skill from " + filepath.Base(cwd),
						})
					}
				}
				if os.Getenv("RAILGRID_PREVIEW_MANY_CMDS") == "1" {
					for i := 0; i < 45; i++ {
						cmds = append(cmds, map[string]any{
							"name":        fmt.Sprintf("extra-%02d", i),
							"description": "Synthetic command",
						})
					}
				}
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": id,
						"update": map[string]any{
							"sessionUpdate":     "available_commands_update",
							"availableCommands": cmds,
						},
					},
				})
			}(sid, p.Cwd)
		case "session/close":
			send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{}})
		}
	}
}

func TestPreviewManagerMultiplexAndNonMultiplex(t *testing.T) {
	for _, mux := range []bool{true, false} {
		name := "non-multiplex"
		if mux {
			name = "multiplex"
		}
		t.Run(name, func(t *testing.T) {
			var starts atomic.Int32
			var nowMu sync.Mutex
			now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
			getNow := func() time.Time {
				nowMu.Lock()
				defer nowMu.Unlock()
				return now
			}
			advance := func(d time.Duration) {
				nowMu.Lock()
				now = now.Add(d)
				nowMu.Unlock()
			}

			mgr := NewPreviewManager(PreviewConfig{
				MaxFolders:        2,
				IdleTTL:           10 * time.Minute,
				FreshnessTTL:      3 * time.Minute,
				ReapInterval:      time.Hour,
				CommandsGraceWait: 500 * time.Millisecond,
				SupportsMultiplex: mux,
				PrepareProcess: func(cwd string) (ProcessSpec, error) {
					starts.Add(1)
					return ProcessSpec{
						Label:   "preview fake",
						Binary:  os.Args[0],
						Args:    []string{"-test.run=^TestHelperPreviewFakeACPServer$"},
						Env:     append(os.Environ(), "RAILGRID_PREVIEW_FAKE_ACP=1", "RAILGRID_PREVIEW_MANY_CMDS=1"),
						Workdir: cwd,
					}, nil
				},
				PermissionCeiling: func() string { return harness.PermissionModeAcceptEdits },
				GlobalSkillDirs:   func() []string { return nil },
				Secrets:           func() []string { return []string{"sk-preview-secret-token1234"} },
				Now:               getNow,
			})
			defer func() { _ = mgr.Close() }()

			dirA := t.TempDir()
			skillDir := filepath.Join(dirA, ".agents", "skills", "grill-me")
			if err := os.MkdirAll(skillDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("# grill-me"), 0o600); err != nil {
				t.Fatal(err)
			}

			ctx := context.Background()
			meta1, err := mgr.Probe(ctx, dirA)
			if err != nil {
				t.Fatalf("Probe(dirA): %v", err)
			}
			// Bounded to MaxPreviewAvailableCommands (32).
			if len(meta1.AvailableCommands) != MaxPreviewAvailableCommands {
				t.Fatalf("commands count = %d, want %d", len(meta1.AvailableCommands), MaxPreviewAvailableCommands)
			}
			// Secret redacted from command description.
			if strings.Contains(meta1.AvailableCommands[0].Description, "sk-preview-secret-token1234") {
				t.Fatalf("secret leaked in command description: %q", meta1.AvailableCommands[0].Description)
			}
			// Workspace skill discovered.
			foundGrill := false
			for _, c := range meta1.AvailableCommands {
				if c.Name == "grill-me" {
					foundGrill = true
				}
			}
			if !foundGrill {
				t.Fatalf("expected grill-me command, got %+v", meta1.AvailableCommands)
			}
			// Permission ceiling clamped (bypassPermissions removed).
			if len(meta1.ConfigOptions) != 1 || len(meta1.ConfigOptions[0].Options) != 2 {
				t.Fatalf("expected bypassPermissions clamped out, got %+v", meta1.ConfigOptions)
			}

			// Second Probe hits cache without spawning another process.
			beforeStarts := starts.Load()
			meta2, err := mgr.Probe(ctx, dirA)
			if err != nil {
				t.Fatalf("Probe(dirA) cached: %v", err)
			}
			if len(meta2.AvailableCommands) != MaxPreviewAvailableCommands {
				t.Fatalf("cached commands count = %d", len(meta2.AvailableCommands))
			}
			if starts.Load() != beforeStarts {
				t.Fatalf("expected cache hit with no new process start: before=%d after=%d", beforeStarts, starts.Load())
			}

			// Mutating a skill directory invalidates cache immediately on next Probe.
			newSkillDir := filepath.Join(dirA, ".agents", "skills", "new-skill")
			if err := os.MkdirAll(newSkillDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(newSkillDir, "SKILL.md"), []byte("# new"), 0o600); err != nil {
				t.Fatal(err)
			}
			meta3, err := mgr.Probe(ctx, dirA)
			if err != nil {
				t.Fatalf("Probe(dirA) after skill add: %v", err)
			}
			foundNew := false
			for _, c := range meta3.AvailableCommands {
				if c.Name == "new-skill" {
					foundNew = true
				}
			}
			if !foundNew {
				t.Fatalf("expected cache invalidation to pick up new-skill, got %+v", meta3.AvailableCommands)
			}

			// Bounded LRU (MaxFolders=2): adding dirB and dirC evicts dirA.
			dirB := t.TempDir()
			dirC := t.TempDir()
			if _, err := mgr.Probe(ctx, dirB); err != nil {
				t.Fatalf("Probe(dirB): %v", err)
			}
			if _, err := mgr.Probe(ctx, dirC); err != nil {
				t.Fatalf("Probe(dirC): %v", err)
			}
			if got := mgr.CachedCount(); got != 2 {
				t.Fatalf("CachedCount = %d, want 2", got)
			}
			if mux && starts.Load() != 1 {
				t.Fatalf("multiplex preview should keep 1 shared process across folders, got %d starts", starts.Load())
			}

			// Idle reap evicts all entries past IdleTTL.
			advance(15 * time.Minute)
			if reaped := mgr.Reap(); reaped != 2 {
				t.Fatalf("Reap() = %d, want 2", reaped)
			}
			if got := mgr.CachedCount(); got != 0 {
				t.Fatalf("CachedCount after Reap = %d, want 0", got)
			}
		})
	}
}
