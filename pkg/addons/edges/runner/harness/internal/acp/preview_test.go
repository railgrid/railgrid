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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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
			if delayStr := os.Getenv("RAILGRID_PREVIEW_NEW_DELAY_MS"); delayStr != "" {
				slowBase := os.Getenv("RAILGRID_PREVIEW_SLOW_BASENAME")
				if slowBase == "" || filepath.Base(p.Cwd) == slowBase {
					if ms, err := strconv.Atoi(delayStr); err == nil && ms > 0 {
						time.Sleep(time.Duration(ms) * time.Millisecond)
					}
				}
			}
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
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if logPath := os.Getenv("RAILGRID_PREVIEW_CLOSE_LOG"); logPath != "" && p.SessionID != "" {
				if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
					_, _ = f.WriteString(p.SessionID + "\n")
					_ = f.Close()
				}
			}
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

func TestPreviewManagerSingleFlightDetachedFromLeaderCancel(t *testing.T) {
	var (
		starts      atomic.Int32
		startedOnce sync.Once
		startedCh   = make(chan struct{})
	)
	mgr := NewPreviewManager(PreviewConfig{
		MaxFolders:        4,
		IdleTTL:           10 * time.Minute,
		FreshnessTTL:      3 * time.Minute,
		ReapInterval:      time.Hour,
		CommandsGraceWait: 500 * time.Millisecond,
		ProbeTimeout:      5 * time.Second,
		SupportsMultiplex: true,
		PrepareProcess: func(cwd string) (ProcessSpec, error) {
			starts.Add(1)
			startedOnce.Do(func() { close(startedCh) })
			return ProcessSpec{
				Label:   "preview detached fake",
				Binary:  os.Args[0],
				Args:    []string{"-test.run=^TestHelperPreviewFakeACPServer$"},
				Env:     append(os.Environ(), "RAILGRID_PREVIEW_FAKE_ACP=1", "RAILGRID_PREVIEW_NEW_DELAY_MS=180"),
				Workdir: cwd,
			}, nil
		},
		GlobalSkillDirs: func() []string { return nil },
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

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderErrCh := make(chan error, 1)
	go func() {
		_, err := mgr.Probe(leaderCtx, dirA)
		leaderErrCh <- err
	}()

	// Wait until the leader has registered the single-flight call and started probing.
	select {
	case <-startedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for leader probe to start")
	}

	// Start a second live waiter on the same folder, then cancel the leader.
	waiterMetaCh := make(chan harness.SessionMeta, 1)
	waiterErrCh := make(chan error, 1)
	go func() {
		meta, err := mgr.Probe(context.Background(), dirA)
		waiterMetaCh <- meta
		waiterErrCh <- err
	}()
	time.Sleep(25 * time.Millisecond)
	cancelLeader()

	if err := <-leaderErrCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v, want context.Canceled", err)
	}
	if err := <-waiterErrCh; err != nil {
		t.Fatalf("waiter failed after leader cancel: %v", err)
	}
	waiterMeta := <-waiterMetaCh
	foundGrill := false
	for _, cmd := range waiterMeta.AvailableCommands {
		if cmd.Name == "grill-me" {
			foundGrill = true
		}
	}
	if !foundGrill {
		t.Fatalf("expected waiter to receive grill-me command, got %+v", waiterMeta.AvailableCommands)
	}
	if starts.Load() != 1 {
		t.Fatalf("expected 1 shared probe process start, got %d", starts.Load())
	}
}

func TestPreviewManagerAbandonedMultiplexSessionNewClosesLateSession(t *testing.T) {
	closeLog := filepath.Join(t.TempDir(), "closed.log")
	mgr := NewPreviewManager(PreviewConfig{
		MaxFolders:        4,
		IdleTTL:           10 * time.Minute,
		FreshnessTTL:      3 * time.Minute,
		ReapInterval:      time.Hour,
		CommandsGraceWait: 200 * time.Millisecond,
		ProbeTimeout:      5 * time.Second,
		SupportsMultiplex: true,
		PrepareProcess: func(cwd string) (ProcessSpec, error) {
			return ProcessSpec{
				Label:  "preview abandon fake",
				Binary: os.Args[0],
				Args:   []string{"-test.run=^TestHelperPreviewFakeACPServer$"},
				Env: append(
					os.Environ(),
					"RAILGRID_PREVIEW_FAKE_ACP=1",
					"RAILGRID_PREVIEW_SLOW_BASENAME=slow-dir",
					"RAILGRID_PREVIEW_NEW_DELAY_MS=250",
					"RAILGRID_PREVIEW_CLOSE_LOG="+closeLog,
				),
				Workdir: cwd,
			}, nil
		},
		GlobalSkillDirs: func() []string { return nil },
	})
	defer func() { _ = mgr.Close() }()

	// Warm up the shared preview process with a fast folder (prev-1).
	fastDir := filepath.Join(t.TempDir(), "fast-dir")
	if err := os.MkdirAll(fastDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Probe(context.Background(), fastDir); err != nil {
		t.Fatalf("warm fastDir probe failed: %v", err)
	}

	// Tighten ProbeTimeout for the slow folder so session/new times out after the
	// request is written but before the server sends its late response (prev-2).
	mgr.mu.Lock()
	mgr.cfg.ProbeTimeout = 80 * time.Millisecond
	mgr.mu.Unlock()

	slowDir := filepath.Join(t.TempDir(), "slow-dir")
	if err := os.MkdirAll(slowDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := mgr.Probe(context.Background(), slowDir)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("slowDir probe err = %v, want context.DeadlineExceeded", err)
	}

	// Wait for the late session/new response (prev-2) to arrive and trigger session/close.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data, readErr := os.ReadFile(closeLog)
		if readErr == nil && strings.Contains(string(data), "prev-2") {
			if strings.Contains(string(data), "prev-1") {
				t.Fatalf("unexpectedly closed live warm session prev-1: %q", string(data))
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	data, _ := os.ReadFile(closeLog)
	t.Fatalf("expected abandoned late session prev-2 to be closed via session/close; closeLog=%q", string(data))
}
