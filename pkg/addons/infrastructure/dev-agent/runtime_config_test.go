//go:build linux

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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMatchGlobAndReloadExecutions(t *testing.T) {
	for _, tc := range []struct {
		pattern string
		target  string
		want    bool
	}{
		{"packages/ui/**", "packages/ui/src/Button.tsx", true},
		{"packages/ui/**", "packages/ui/index.ts", true},
		{"packages/ui/**", "packages/ui-kit/index.ts", false},
		{"**/*.lock", "uv.lock", true},
		{"**/*.lock", "apps/web/uv.lock", true},
		{"apps/web/package.json", "apps/web/package.json", true},
		{"apps/web/package.json", "apps/api/package.json", false},
		{"packages/**/**/foo.ts", "packages/a/b/foo.ts", true},
		{"packages/ui", "packages/ui/Button.tsx", true},
		{"packages/ui", "packages/ui-kit/Button.tsx", false},
		{"", "packages/ui/Button.tsx", false},
	} {
		if got := matchGlob(tc.pattern, tc.target); got != tc.want {
			t.Errorf("matchGlob(%q, %q) = %v, want %v", tc.pattern, tc.target, got, tc.want)
		}
	}

	rules := []reloadRule{
		{Paths: []string{"package.json", "pnpm-lock.yaml"}, Command: "npm install"},
		{Paths: []string{"migrations/*.sql"}, Command: "make migrate"},
	}
	rtCfg := sandboxRuntimeConfig{
		AppDir:         "apps/web",
		InstallCommand: "pnpm install --frozen-lockfile",
		WatchPaths:     []string{"packages/ui/**"},
	}
	items := matchReloadExecutions(rules, rtCfg, []string{"pnpm-lock.yaml", "apps/web/migrations/001.sql"})
	want := []reloadExecution{
		{Command: "pnpm install --frozen-lockfile", Dir: "."},
		{Command: "make migrate", Dir: "apps/web"},
	}
	if !slices.Equal(items, want) {
		t.Fatalf("matchReloadExecutions = %+v, want %+v", items, want)
	}

	// Shared package manifest change (outside appDir) promotes to "." only when
	// a root manifest of the same ecosystem exists at ".".
	items = matchReloadExecutionsWithEcosystems(rules, rtCfg, []string{"packages/ui/package.json"}, map[manifestEcosystem]bool{ecosystemNode: true})
	if !slices.Equal(items, []reloadExecution{{Command: "pnpm install --frozen-lockfile", Dir: "."}}) {
		t.Fatalf("shared package manifest with root Node manifest = %+v, want root installCommand", items)
	}
	items = matchReloadExecutionsWithEcosystems(rules, rtCfg, []string{"packages/ui/package.json"}, nil)
	if !slices.Equal(items, []reloadExecution{{Command: "pnpm install --frozen-lockfile", Dir: "apps/web"}}) {
		t.Fatalf("shared package manifest without root Node manifest = %+v, want appDir installCommand", items)
	}

	// Without an override, a root lockfile runs the template rule at "." and
	// an app-local manifest runs it at appDir (or "." when a root workspace manifest exists).
	items = matchReloadExecutions(rules, sandboxRuntimeConfig{AppDir: "apps/web"}, []string{"pnpm-lock.yaml"})
	if !slices.Equal(items, []reloadExecution{{Command: "npm install", Dir: "."}}) {
		t.Fatalf("root lockfile rule = %+v", items)
	}
	items = matchReloadExecutions(rules, sandboxRuntimeConfig{AppDir: "apps/web"}, []string{"apps/web/package.json"})
	if !slices.Equal(items, []reloadExecution{{Command: "npm install", Dir: "apps/web"}}) {
		t.Fatalf("app manifest rule = %+v", items)
	}
	items = matchReloadExecutionsWithRoot(rules, sandboxRuntimeConfig{AppDir: "apps/web"}, []string{"apps/web/package.json"}, true)
	if !slices.Equal(items, []reloadExecution{{Command: "npm install", Dir: "."}}) {
		t.Fatalf("app manifest rule with root manifest = %+v, want dir='.'", items)
	}
	items = matchReloadExecutionsWithRoot(rules, sandboxRuntimeConfig{AppDir: "apps/web"}, []string{"apps/web/src/index.ts"}, true)
	if len(items) != 0 {
		t.Fatalf("unmatched rule with root manifest must not fire, got %+v", items)
	}
}

func TestNormalizeRuntimeConfigRejectsEscape(t *testing.T) {
	if _, err := normalizeRuntimeConfig(sandboxRuntimeConfig{AppDir: "../etc"}); err == nil {
		t.Fatal("expected error for escaping appDir")
	}
	if _, err := normalizeRuntimeConfig(sandboxRuntimeConfig{AppDir: "/abs"}); err == nil {
		t.Fatal("expected error for absolute appDir")
	}
	if _, err := normalizeRuntimeConfig(sandboxRuntimeConfig{AppDir: ".git/hooks"}); err == nil {
		t.Fatal("expected error for reserved appDir")
	}
	if _, err := normalizeRuntimeConfig(sandboxRuntimeConfig{WatchPaths: []string{"packages/../secret"}}); err == nil {
		t.Fatal("expected error for escaping watchPath")
	}
	norm, err := normalizeRuntimeConfig(sandboxRuntimeConfig{AppDir: "apps/web/", WatchPaths: []string{"packages/ui/**", "packages/ui/**"}})
	if err != nil {
		t.Fatalf("normalizeRuntimeConfig: %v", err)
	}
	if norm.AppDir != "apps/web" || !slices.Equal(norm.WatchPaths, []string{"packages/ui/**"}) {
		t.Fatalf("unexpected normalized config: %+v", norm)
	}
}

type recordingRuntime struct {
	mu           sync.Mutex
	configs      []sandboxRuntimeConfig
	reloads      [][]reloadExecution
	restarts     int
	configured   bool
	running      bool
	appliedCfg   sandboxRuntimeConfig
	applyErr     error
	restartErr   error
	restartErrs  []error
	mutateOnLoad func()
}

func (r *recordingRuntime) ApplyConfig(_ context.Context, cfg sandboxRuntimeConfig) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.applyErr != nil {
		return r.applyErr
	}
	r.configs = append(r.configs, cfg)
	r.appliedCfg = cfg
	if strings.TrimSpace(cfg.StartCommand) != "" {
		r.configured = true
	}
	return nil
}
func (r *recordingRuntime) Restart(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.restarts++
	if len(r.restartErrs) > 0 {
		err := r.restartErrs[0]
		r.restartErrs = r.restartErrs[1:]
		return err
	}
	if r.restartErr != nil {
		return r.restartErr
	}
	r.running = true
	return nil
}
func (r *recordingRuntime) ExitContainer(context.Context) error { return nil }
func (r *recordingRuntime) Reload(ctx context.Context, cmds []string) error {
	return r.ReloadItems(ctx, reloadExecutionsFromCommands(cmds, "."))
}
func (r *recordingRuntime) ReloadItems(_ context.Context, items []reloadExecution) error {
	r.mu.Lock()
	r.reloads = append(r.reloads, slices.Clone(items))
	fn := r.mutateOnLoad
	r.mu.Unlock()
	if fn != nil {
		fn()
	}
	return nil
}
func (r *recordingRuntime) SetEnv(context.Context, map[string]string) ([]string, error) {
	return nil, nil
}
func (r *recordingRuntime) Logs(context.Context) (string, error) { return "", nil }
func (r *recordingRuntime) Status(context.Context) (processStatusResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return processStatusResponse{
		Configured:   r.configured,
		Running:      r.running,
		AppDir:       r.appliedCfg.normalizedAppDir(),
		ConfigDigest: r.appliedCfg.digest(),
	}, nil
}

func TestHandleSyncDeltaAndResyncRequired(t *testing.T) {
	workdir := t.TempDir()
	stateDir := t.TempDir()
	rt := &recordingRuntime{configured: true, running: true}
	cfg := &agentConfig{
		WorkDir:              workdir,
		StateDir:             stateDir,
		AllowInsecureControl: true,
		ReloadStrategy:       "process",
		ReloadRules:          []reloadRule{{Paths: []string{"pnpm-lock.yaml", "package.json"}, Command: "npm install"}},
	}
	srv := newCoordinatorServer(cfg, rt, &sync.Mutex{})

	post := func(req syncRequest) *httptest.ResponseRecorder {
		body, _ := json.Marshal(req)
		httpReq := httptest.NewRequest(http.MethodPost, "/sync", bytes.NewReader(body))
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httpReq)
		return w
	}

	// 1. Delta with no baseline -> 409 resyncRequired: true.
	baseFiles := []syncFile{
		{Path: "pnpm-lock.yaml", Content: "lockfileVersion: 9\n"},
		{Path: "packages/ui/Button.tsx", Content: "export const Button = 1;\n"},
		{Path: "apps/web/index.ts", Content: "import './b';\n"},
		{Path: "apps/web/old.ts", Content: "old\n"},
	}
	baseDigest, err := digestSyncFiles(baseFiles)
	if err != nil {
		t.Fatal(err)
	}
	w := post(syncRequest{
		Mode:           syncModeDelta,
		BaseRevision:   1,
		SourceRevision: 2,
		SourceDigest:   baseDigest,
		Files:          []syncFile{{Path: "apps/web/index.ts", Content: "v2\n"}},
		Restart:        "auto",
	})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"resyncRequired":true`) {
		t.Fatalf("expected 409 resyncRequired, got %d: %s", w.Code, w.Body.String())
	}

	// 2. Full sync seeds baseline + runtimeConfig.
	rtCfg := &sandboxRuntimeConfig{
		AppDir:         "apps/web",
		InstallCommand: "pnpm install --frozen-lockfile",
		WatchPaths:     []string{"packages/ui/**"},
	}
	w = post(syncRequest{
		Mode:           syncModeFull,
		SourceRevision: 1,
		SourceDigest:   baseDigest,
		Files:          baseFiles,
		RuntimeConfig:  rtCfg,
		Restart:        "auto",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("full sync failed: %d: %s", w.Code, w.Body.String())
	}
	// Verify runtimeConfig persisted in coordinator-only stateDir (not workdir).
	if _, err := os.Stat(filepath.Join(stateDir, runtimeConfigFileName)); err != nil {
		t.Fatalf("expected persisted runtime config in stateDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workdir, runtimeConfigFileName)); !os.IsNotExist(err) {
		t.Fatalf("runtime config must never be written into workspace")
	}

	// Verify /status advertises syncModes, appDir, configDigest.
	statusRec := httptest.NewRecorder()
	srv.ServeHTTP(statusRec, httptest.NewRequest(http.MethodGet, "/status", nil))
	var statusResp processStatusResponse
	if err := json.Unmarshal(statusRec.Body.Bytes(), &statusResp); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(statusResp.SyncModes, []string{"full", "delta"}) || statusResp.AppDir != "apps/web" || statusResp.ConfigDigest == "" {
		t.Fatalf("unexpected /status: %+v", statusResp)
	}

	// 3. Delta sync changes root lockfile + shared package + deletes old.ts.
	targetFiles := []syncFile{
		{Path: "pnpm-lock.yaml", Content: "lockfileVersion: 9\n# updated\n"},
		{Path: "packages/ui/Button.tsx", Content: "export const Button = 2;\n"},
		{Path: "apps/web/index.ts", Content: "import './b';\n"},
	}
	targetDigest, err := digestSyncFiles(targetFiles)
	if err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.reloads = nil
	rt.restarts = 0
	rt.mu.Unlock()
	w = post(syncRequest{
		Mode:           syncModeDelta,
		BaseRevision:   1,
		BaseDigest:     baseDigest,
		SourceRevision: 2,
		SourceDigest:   targetDigest,
		Files: []syncFile{
			{Path: "pnpm-lock.yaml", Content: "lockfileVersion: 9\n# updated\n"},
			{Path: "packages/ui/Button.tsx", Content: "export const Button = 2;\n"},
		},
		DeletePaths: []string{"apps/web/old.ts"},
		Restart:     "auto",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("delta sync failed: %d: %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(workdir, "apps/web/old.ts")); !os.IsNotExist(err) {
		t.Fatalf("expected old.ts deleted")
	}
	rt.mu.Lock()
	gotReloads := slices.Clone(rt.reloads)
	gotRestarts := rt.restarts
	rt.mu.Unlock()
	wantReload := []reloadExecution{{Command: "pnpm install --frozen-lockfile", Dir: "."}}
	if len(gotReloads) != 1 || !slices.Equal(gotReloads[0], wantReload) || gotRestarts != 1 {
		t.Fatalf("reloads=%+v restarts=%d, want %+v and 1", gotReloads, gotRestarts, wantReload)
	}

	// 4. Repeating the same delta is idempotent (200 OK).
	w = post(syncRequest{
		Mode:           syncModeDelta,
		BaseRevision:   1,
		BaseDigest:     baseDigest,
		SourceRevision: 2,
		SourceDigest:   targetDigest,
		Files: []syncFile{
			{Path: "pnpm-lock.yaml", Content: "lockfileVersion: 9\n# updated\n"},
			{Path: "packages/ui/Button.tsx", Content: "export const Button = 2;\n"},
		},
		DeletePaths: []string{"apps/web/old.ts"},
		Restart:     "auto",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("idempotent delta retry failed: %d: %s", w.Code, w.Body.String())
	}

	// 5. Delta with wrong target digest -> 409 resyncRequired and disk untouched.
	w = post(syncRequest{
		Mode:           syncModeDelta,
		BaseRevision:   2,
		SourceRevision: 3,
		SourceDigest:   strings.Repeat("0", 64),
		Files:          []syncFile{{Path: "apps/web/index.ts", Content: "should not land\n"}},
		Restart:        "auto",
	})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"resyncRequired":true`) {
		t.Fatalf("expected 409 resyncRequired on bad digest, got %d: %s", w.Code, w.Body.String())
	}
	gotIndex, _ := os.ReadFile(filepath.Join(workdir, "apps/web/index.ts"))
	if string(gotIndex) != "import './b';\n" {
		t.Fatalf("disk mutated despite failed delta preflight: %q", string(gotIndex))
	}

	// 6. WatchPaths-only delta triggers restart even without reload rules firing.
	v3Files := []syncFile{
		{Path: "pnpm-lock.yaml", Content: "lockfileVersion: 9\n# updated\n"},
		{Path: "packages/ui/Button.tsx", Content: "export const Button = 3;\n"},
		{Path: "apps/web/index.ts", Content: "import './b';\n"},
	}
	v3Digest, _ := digestSyncFiles(v3Files)
	rt.mu.Lock()
	rt.reloads = nil
	rt.restarts = 0
	rt.mu.Unlock()
	w = post(syncRequest{
		Mode:           syncModeDelta,
		BaseRevision:   2,
		SourceRevision: 3,
		SourceDigest:   v3Digest,
		Files:          []syncFile{{Path: "packages/ui/Button.tsx", Content: "export const Button = 3;\n"}},
		Restart:        "auto",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("watchPath delta failed: %d: %s", w.Code, w.Body.String())
	}
	rt.mu.Lock()
	if len(rt.reloads) != 0 || rt.restarts != 1 {
		t.Fatalf("expected restart without reload for watchPath edit, got reloads=%+v restarts=%d", rt.reloads, rt.restarts)
	}
	rt.restarts = 0
	rt.mu.Unlock()

	// 7. Config-only update with identical (sourceRevision, sourceDigest) must
	// NOT short-circuit; it must apply the new config and restart the supervisor.
	w = post(syncRequest{
		Mode:           syncModeFull,
		SourceRevision: 3,
		SourceDigest:   v3Digest,
		Files:          v3Files,
		RuntimeConfig: &sandboxRuntimeConfig{
			AppDir:       "apps/web",
			StartCommand: "vite --port 5173",
		},
		Restart: "auto",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("config-only sync failed: %d: %s", w.Code, w.Body.String())
	}
	rt.mu.Lock()
	if rt.restarts != 1 || rt.appliedCfg.StartCommand != "vite --port 5173" {
		t.Fatalf("expected config-only restart with new StartCommand, got restarts=%d cfg=%+v", rt.restarts, rt.appliedCfg)
	}
	rt.mu.Unlock()
}

func TestExecDefaultsToAppDirAndAllowsRepoRelativeWorkdir(t *testing.T) {
	workdir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workdir, "apps/web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workdir, "packages/ui"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := []syncFile{
		{Path: "apps/web/hello.txt", Content: "web\n"},
		{Path: "packages/ui/ui.txt", Content: "ui\n"},
	}
	digest, err := digestSyncFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(workdir, f.Path), []byte(f.Content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeExecTestManifest(t, workdir, workspaceManifest{
		SourceRevision: 1,
		SourceDigest:   digest,
		Files:          []string{"apps/web/hello.txt", "packages/ui/ui.txt"},
	})

	// Empty WorkDir defaults to DefaultWorkDir (apps/web).
	res, err := runPersistentExec(context.Background(), workdir, persistentExecRequest{
		Argv:           []string{"/bin/sh", "-c", "pwd"},
		DefaultWorkDir: "apps/web",
		SourceRevision: 1,
		SourceDigest:   digest,
	})
	if err != nil {
		t.Fatalf("exec default appDir failed: %v", err)
	}
	if got := strings.TrimSpace(res.Stdout); got != filepath.Join(workdir, "apps/web") {
		t.Fatalf("default exec pwd = %q, want %q", got, filepath.Join(workdir, "apps/web"))
	}

	// Explicit "." runs at workspace root.
	res, err = runPersistentExec(context.Background(), workdir, persistentExecRequest{
		Argv:           []string{"/bin/sh", "-c", "pwd"},
		WorkDir:        ".",
		DefaultWorkDir: "apps/web",
		SourceRevision: 1,
		SourceDigest:   digest,
	})
	if err != nil {
		t.Fatalf("exec root failed: %v", err)
	}
	if got := strings.TrimSpace(res.Stdout); got != workdir {
		t.Fatalf("root exec pwd = %q, want %q", got, workdir)
	}

	// Explicit repo-relative sibling package workdir succeeds.
	res, err = runPersistentExec(context.Background(), workdir, persistentExecRequest{
		Argv:           []string{"/bin/sh", "-c", "pwd"},
		WorkDir:        "packages/ui",
		DefaultWorkDir: "apps/web",
		SourceRevision: 1,
		SourceDigest:   digest,
	})
	if err != nil {
		t.Fatalf("exec packages/ui failed: %v", err)
	}
	if got := strings.TrimSpace(res.Stdout); got != filepath.Join(workdir, "packages/ui") {
		t.Fatalf("packages/ui exec pwd = %q, want %q", got, filepath.Join(workdir, "packages/ui"))
	}

	// Path escape is rejected.
	if _, err := runPersistentExec(context.Background(), workdir, persistentExecRequest{
		Argv:           []string{"/bin/sh", "-c", "pwd"},
		WorkDir:        "../outside",
		DefaultWorkDir: "apps/web",
		SourceRevision: 1,
		SourceDigest:   digest,
	}); err == nil {
		t.Fatal("expected escaping workDir to be rejected")
	}

	// External /exec callers cannot spoof defaultWorkDir.
	coord, err := newExecCoordinator(workdir, t.TempDir(), "tok", &httpExecDispatcher{}, &sync.Mutex{})
	if err != nil {
		t.Fatal(err)
	}
	spoofReq, _ := json.Marshal(map[string]any{
		"action":         "start",
		"sessionID":      strings.Repeat("a", 32),
		"requestID":      "r1",
		"callerKey":      "c1",
		"fingerprint":    strings.Repeat("b", 64),
		"argv":           []string{"pwd"},
		"defaultWorkDir": "apps/web",
		"sourceRevision": 1,
		"sourceDigest":   digest,
	})
	httpReq := httptest.NewRequest(http.MethodPost, "/exec", bytes.NewReader(spoofReq))
	httpReq.Header.Set(controlTokenHeader, "tok")
	w := httptest.NewRecorder()
	coord.ServeHTTP(w, httpReq)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting spoofed defaultWorkDir, got %d: %s", w.Code, w.Body.String())
	}
}

func TestSupervisorStartAndReloadDirs(t *testing.T) {
	workdir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workdir, "apps/web"), 0o755); err != nil {
		t.Fatal(err)
	}
	logs := newRingLog(100)
	sup := newSupervisor(context.Background(), &agentConfig{WorkDir: workdir, StartCommand: "pwd"}, logs)
	sup.applyRuntimeConfig(sandboxRuntimeConfig{AppDir: "apps/web"})

	if err := sup.runReloadExecutions(context.Background(), []reloadExecution{
		{Command: "pwd", Dir: "."},
		{Command: "pwd", Dir: "apps/web"},
	}); err != nil {
		t.Fatalf("runReloadExecutions: %v", err)
	}
	gotLogs := strings.Join(logs.lines(), "\n")
	if !strings.Contains(gotLogs, workdir) || !strings.Contains(gotLogs, filepath.Join(workdir, "apps/web")) {
		t.Fatalf("expected both root and appDir reload pwd in logs, got:\n%s", gotLogs)
	}
}

func TestHandleSyncRuntimeConfigApplyFailureAndDrift(t *testing.T) {
	workdir := t.TempDir()
	stateDir := t.TempDir()
	rt := &recordingRuntime{configured: true, running: true, appliedCfg: sandboxRuntimeConfig{AppDir: "."}}
	cfg := &agentConfig{WorkDir: workdir, StateDir: stateDir, AllowInsecureControl: true, ReloadStrategy: "process"}
	srv := newCoordinatorServer(cfg, rt, &sync.Mutex{})

	post := func(req syncRequest) *httptest.ResponseRecorder {
		body, _ := json.Marshal(req)
		httpReq := httptest.NewRequest(http.MethodPost, "/sync", bytes.NewReader(body))
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httpReq)
		return w
	}

	files := []syncFile{{Path: "apps/web/package.json", Content: `{}`}}
	digest, _ := digestSyncFiles(files)

	// 1. Transient /internal/config failure must NOT update coordinator runtimeConfig or persist it.
	rt.applyErr = errors.New("supervisor unavailable")
	nextCfg := &sandboxRuntimeConfig{AppDir: "apps/web", StartCommand: "npm run dev"}
	w := post(syncRequest{Mode: syncModeFull, SourceRevision: 1, SourceDigest: digest, Files: files, RuntimeConfig: nextCfg, Restart: "auto"})
	if w.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on ApplyConfig failure, got %d: %s", w.Code, w.Body.String())
	}
	if srv.getRuntimeConfig().normalizedAppDir() != "." {
		t.Fatalf("coordinator updated runtimeConfig despite ApplyConfig failure: %+v", srv.getRuntimeConfig())
	}
	if _, err := os.Stat(filepath.Join(stateDir, runtimeConfigFileName)); !os.IsNotExist(err) {
		t.Fatal("runtime-config.json must not be persisted when ApplyConfig fails")
	}

	// 2. Retry succeeds and applies config to supervisor.
	rt.applyErr = nil
	w = post(syncRequest{Mode: syncModeFull, SourceRevision: 1, SourceDigest: digest, Files: files, RuntimeConfig: nextCfg, Restart: "auto"})
	if w.Code != http.StatusOK {
		t.Fatalf("retry sync failed: %d: %s", w.Code, w.Body.String())
	}

	// 3. Simulate supervisor container restart resetting appliedCfg to default ".".
	rt.mu.Lock()
	rt.appliedCfg = sandboxRuntimeConfig{AppDir: "."}
	rt.restarts = 0
	rt.mu.Unlock()

	// /status must report supervisor's REAL AppDir/ConfigDigest (not masked by coordinator).
	statusRec := httptest.NewRecorder()
	srv.ServeHTTP(statusRec, httptest.NewRequest(http.MethodGet, "/status", nil))
	var statusResp processStatusResponse
	if err := json.Unmarshal(statusRec.Body.Bytes(), &statusResp); err != nil {
		t.Fatal(err)
	}
	if statusResp.AppDir != "." {
		t.Fatalf("/status masked supervisor drift: got AppDir=%q, want '.'", statusResp.AppDir)
	}

	// Next /sync with identical rev/digest must detect drift, NOT short-circuit, re-push config, and restart.
	w = post(syncRequest{Mode: syncModeFull, SourceRevision: 1, SourceDigest: digest, Files: files, RuntimeConfig: nextCfg, Restart: "auto"})
	if w.Code != http.StatusOK {
		t.Fatalf("drift-repair sync failed: %d: %s", w.Code, w.Body.String())
	}
	rt.mu.Lock()
	gotAppDir := rt.appliedCfg.normalizedAppDir()
	gotRestarts := rt.restarts
	rt.mu.Unlock()
	if gotAppDir != "apps/web" || gotRestarts != 1 {
		t.Fatalf("expected drift repair to apply apps/web and restart, got appDir=%q restarts=%d", gotAppDir, gotRestarts)
	}

	// 4. Background reconciler re-pushes persisted config after supervisor drift
	// (including when supervisor boots with Running=false because template default StartCommand is empty).
	rt.mu.Lock()
	rt.appliedCfg = sandboxRuntimeConfig{AppDir: "."}
	rt.configured = false
	rt.running = false
	rt.restarts = 0
	rt.mu.Unlock()
	prevPoll := runtimeConfigPollInterval
	runtimeConfigPollInterval = 10 * time.Millisecond
	defer func() { runtimeConfigPollInterval = prevPoll }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go startRuntimeConfigReconciler(ctx, srv, rt, srv.mutationMu)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		rt.mu.Lock()
		ok := rt.appliedCfg.normalizedAppDir() == "apps/web" && rt.restarts == 1
		rt.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("startRuntimeConfigReconciler did not re-push drifted runtime config and start process")
}

func TestHandleSyncStartCommandStartsUnconfiguredTemplate(t *testing.T) {
	workdir := t.TempDir()
	stateDir := t.TempDir()
	rt := &recordingRuntime{configured: false, running: false, appliedCfg: sandboxRuntimeConfig{AppDir: "."}}
	cfg := &agentConfig{WorkDir: workdir, StateDir: stateDir, AllowInsecureControl: true, ReloadStrategy: "process"}
	srv := newCoordinatorServer(cfg, rt, &sync.Mutex{})

	files := []syncFile{{Path: "apps/web/package.json", Content: `{}`}}
	digest, _ := digestSyncFiles(files)
	body, _ := json.Marshal(syncRequest{
		Mode:           syncModeFull,
		SourceRevision: 1,
		SourceDigest:   digest,
		Files:          files,
		RuntimeConfig:  &sandboxRuntimeConfig{AppDir: "apps/web", StartCommand: "npm run dev"},
		Restart:        "auto",
	})
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sync", bytes.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("sync failed: %d: %s", w.Code, w.Body.String())
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.restarts != 1 || !rt.running {
		t.Fatalf("expected unconfigured template with StartCommand override to start, got restarts=%d running=%v", rt.restarts, rt.running)
	}
}

func TestDeltaSyncInvariantsAndPendingReloadExecutions(t *testing.T) {
	workdir := t.TempDir()
	stateDir := t.TempDir()
	rt := &recordingRuntime{configured: true, running: true, appliedCfg: sandboxRuntimeConfig{AppDir: "apps/web"}}
	cfg := &agentConfig{
		WorkDir:              workdir,
		StateDir:             stateDir,
		AllowInsecureControl: true,
		ReloadStrategy:       "process",
		ReloadRules:          []reloadRule{{Paths: []string{"package.json", "pnpm-lock.yaml"}, Command: "pnpm install"}},
	}
	srv := newCoordinatorServer(cfg, rt, &sync.Mutex{})
	post := func(req syncRequest) *httptest.ResponseRecorder {
		body, _ := json.Marshal(req)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sync", bytes.NewReader(body)))
		return w
	}

	// Seed rev 1 with root pnpm-workspace.yaml + apps/web/package.json.
	baseFiles := []syncFile{
		{Path: "pnpm-workspace.yaml", Content: "packages:\n  - apps/*\n"},
		{Path: "apps/web/package.json", Content: `{"name":"web"}`},
	}
	baseDigest, _ := digestSyncFiles(baseFiles)
	if w := post(syncRequest{Mode: syncModeFull, SourceRevision: 1, SourceDigest: baseDigest, Files: baseFiles, RuntimeConfig: &sandboxRuntimeConfig{AppDir: "apps/web", InstallCommand: "pnpm install --frozen-lockfile"}, Restart: "auto"}); w.Code != http.StatusOK {
		t.Fatalf("seed failed: %d: %s", w.Code, w.Body.String())
	}

	// 1. Same revision with different digest -> 409 "already applied with a different digest".
	w := post(syncRequest{Mode: syncModeDelta, BaseRevision: 1, SourceRevision: 1, SourceDigest: strings.Repeat("f", 64), Files: []syncFile{{Path: "apps/web/package.json", Content: `{"name":"x"}`}}, Restart: "auto"})
	if w.Code != http.StatusConflict || !strings.Contains(strings.ToLower(w.Body.String()), "different digest") {
		t.Fatalf("expected 409 different digest, got %d: %s", w.Code, w.Body.String())
	}

	// 2. Target file count > syncMaxFiles -> 413.
	many := make([]syncFile, 0, syncMaxFiles)
	for i := range syncMaxFiles {
		many = append(many, syncFile{Path: fmt.Sprintf("f/file-%04d.txt", i), Content: "x"})
	}
	if w := post(syncRequest{Mode: syncModeDelta, BaseRevision: 1, SourceRevision: 2, SourceDigest: strings.Repeat("a", 64), Files: many, Restart: "auto"}); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 on delta targetPaths > syncMaxFiles, got %d: %s", w.Code, w.Body.String())
	}

	// 3. App-only package.json edit when root pnpm-workspace.yaml exists runs InstallCommand at ".".
	v2Files := []syncFile{
		{Path: "pnpm-workspace.yaml", Content: "packages:\n  - apps/*\n"},
		{Path: "apps/web/package.json", Content: `{"name":"web","v":2}`},
	}
	v2Digest, _ := digestSyncFiles(v2Files)
	rt.mu.Lock()
	rt.reloads = nil
	rt.mu.Unlock()
	w = post(syncRequest{Mode: syncModeDelta, BaseRevision: 1, BaseDigest: baseDigest, SourceRevision: 2, SourceDigest: v2Digest, Files: []syncFile{{Path: "apps/web/package.json", Content: `{"name":"web","v":2}`}}, Restart: "auto"})
	if w.Code != http.StatusOK {
		t.Fatalf("delta v2 failed: %d: %s", w.Code, w.Body.String())
	}
	rt.mu.Lock()
	gotReloads := slices.Clone(rt.reloads)
	rt.mu.Unlock()
	wantReload := []reloadExecution{{Command: "pnpm install --frozen-lockfile", Dir: "."}}
	if len(gotReloads) != 1 || !slices.Equal(gotReloads[0], wantReload) {
		t.Fatalf("expected root InstallCommand on app-only package.json edit, got %+v", gotReloads)
	}

	// 4. 504 retry after failed reload on delta rev 3 (base 2) replays reload preserving exact Dir instead of 409 resyncRequired.
	root, _ := openWorkspaceRoot(workdir)
	v3Files := []syncFile{
		{Path: "pnpm-workspace.yaml", Content: "packages:\n  - apps/*\n"},
		{Path: "apps/web/package.json", Content: `{"name":"web","v":3}`},
	}
	v3Digest, _ := digestSyncFiles(v3Files)
	if err := os.WriteFile(filepath.Join(workdir, "apps/web/package.json"), []byte(`{"name":"web","v":3}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeWorkspaceManifest(root, workspaceManifest{
		SourceRevision:          3,
		SourceDigest:            v3Digest,
		Files:                   []string{"apps/web/package.json", "pnpm-workspace.yaml"},
		PendingReloadExecutions: []reloadExecution{{Command: "pnpm install", Dir: "apps/web"}},
		PendingReloadCommands:   []string{"pnpm install"},
		PendingRestart:          true,
	}); err != nil {
		t.Fatal(err)
	}
	_ = root.Close()
	rt.mu.Lock()
	rt.reloads = nil
	rt.mu.Unlock()
	w = post(syncRequest{Mode: syncModeDelta, BaseRevision: 2, BaseDigest: v2Digest, SourceRevision: 3, SourceDigest: v3Digest, Files: []syncFile{{Path: "apps/web/package.json", Content: `{"name":"web","v":3}`}}, Restart: "auto"})
	if w.Code != http.StatusOK {
		t.Fatalf("expected 504 retry of delta rev 3 to replay reload, got %d: %s", w.Code, w.Body.String())
	}
	rt.mu.Lock()
	gotReloads = slices.Clone(rt.reloads)
	rt.mu.Unlock()
	if len(gotReloads) != 1 || !slices.Equal(gotReloads[0], []reloadExecution{{Command: "pnpm install", Dir: "apps/web"}}) {
		t.Fatalf("expected carried PendingReloadExecutions with Dir=apps/web, got %+v", gotReloads)
	}
}

func TestMatchGlobLinearDotAndWatchPathsRejectGit(t *testing.T) {
	pat := strings.Repeat("**/a", 16) + "/**/b"
	target := strings.Repeat("a/", 32) + "c"
	if matchGlob(pat, target) {
		t.Fatal("expected non-matching ReDoS pattern to return false")
	}
	if !matchGlob(".", "apps/web/index.ts") {
		t.Fatal("expected '.' glob to match workspace file")
	}
	if _, err := normalizeRuntimeConfig(sandboxRuntimeConfig{WatchPaths: []string{".git/config"}}); err == nil {
		t.Fatal("expected error rejecting .git in WatchPaths")
	}
}

func TestRuntimeSupervisorRequiresBearerToken(t *testing.T) {
	logs := newRingLog(10)
	sup := newSupervisor(t.Context(), &agentConfig{WorkDir: t.TempDir(), RuntimeToken: "rt-secret"}, logs)
	srv := httptest.NewServer(newRuntimeSupervisorServer(sup, logs, nil))
	defer srv.Close()

	// Missing token -> 401.
	resp, err := http.Get(srv.URL + "/internal/status")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing bearer token = %d, want 401", resp.StatusCode)
	}

	// Valid token via httpRuntimeClient -> 200.
	client := &httpRuntimeClient{baseURL: srv.URL, token: "rt-secret", client: srv.Client()}
	if _, err := client.Status(t.Context()); err != nil {
		t.Fatalf("authenticated runtime client failed: %v", err)
	}
}

func TestPolyglotMonorepoManifestEcosystemPromotion(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"private":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.work"), []byte("go 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	ecos := workspaceRootManifestEcosystems(root)
	if !ecos[ecosystemNode] || !ecos[ecosystemGo] || ecos[ecosystemPython] || ecos[ecosystemRust] || ecos[ecosystemRuby] {
		t.Fatalf("unexpected workspaceRootManifestEcosystems: %+v", ecos)
	}

	nodeOnlyRoot := map[manifestEcosystem]bool{ecosystemNode: true}
	goRules := []reloadRule{{Paths: []string{"go.mod", "go.sum"}, Command: "go mod download"}}
	pyRules := []reloadRule{{Paths: []string{"pyproject.toml", "uv.lock", "poetry.lock", "requirements.txt"}, Command: "uv sync"}}
	rustRules := []reloadRule{{Paths: []string{"Cargo.toml", "Cargo.lock"}, Command: "cargo fetch"}}
	rubyRules := []reloadRule{{Paths: []string{"Gemfile", "Gemfile.lock"}, Command: "bundle install"}}

	for _, tc := range []struct {
		name    string
		rules   []reloadRule
		cfg     sandboxRuntimeConfig
		touched []string
		rootEco map[manifestEcosystem]bool
		want    []reloadExecution
	}{
		{
			name:    "go sub-app with only root package.json stays in appDir",
			rules:   goRules,
			cfg:     sandboxRuntimeConfig{AppDir: "services/api"},
			touched: []string{"services/api/go.mod"},
			rootEco: nodeOnlyRoot,
			want:    []reloadExecution{{Command: "go mod download", Dir: "services/api"}},
		},
		{
			name:    "go sub-app with root go.work promotes to root",
			rules:   goRules,
			cfg:     sandboxRuntimeConfig{AppDir: "services/api"},
			touched: []string{"services/api/go.mod"},
			rootEco: ecos,
			want:    []reloadExecution{{Command: "go mod download", Dir: "."}},
		},
		{
			name:    "python installCommand with only root package.json stays in appDir",
			rules:   pyRules,
			cfg:     sandboxRuntimeConfig{AppDir: "services/ml", InstallCommand: "uv sync --frozen"},
			touched: []string{"services/ml/pyproject.toml"},
			rootEco: nodeOnlyRoot,
			want:    []reloadExecution{{Command: "uv sync --frozen", Dir: "services/ml"}},
		},
		{
			name:    "rust sub-app with only root package.json stays in appDir",
			rules:   rustRules,
			cfg:     sandboxRuntimeConfig{AppDir: "crates/worker"},
			touched: []string{"crates/worker/Cargo.toml"},
			rootEco: nodeOnlyRoot,
			want:    []reloadExecution{{Command: "cargo fetch", Dir: "crates/worker"}},
		},
		{
			name:    "ruby sub-app with only root package.json stays in appDir",
			rules:   rubyRules,
			cfg:     sandboxRuntimeConfig{AppDir: "apps/admin"},
			touched: []string{"apps/admin/Gemfile.lock"},
			rootEco: nodeOnlyRoot,
			want:    []reloadExecution{{Command: "bundle install", Dir: "apps/admin"}},
		},
		{
			name:    "shared non-root python manifest without root python manifest stays in appDir",
			rules:   pyRules,
			cfg:     sandboxRuntimeConfig{AppDir: "services/ml", InstallCommand: "uv sync --frozen"},
			touched: []string{"packages/common/requirements.txt"},
			rootEco: nodeOnlyRoot,
			want:    []reloadExecution{{Command: "uv sync --frozen", Dir: "services/ml"}},
		},
		{
			name:    "empty reload rule pattern never matches appDir",
			rules:   []reloadRule{{Paths: []string{""}, Command: "echo bad"}},
			cfg:     sandboxRuntimeConfig{AppDir: "apps/web"},
			touched: []string{"apps/web/src/index.ts"},
			rootEco: nodeOnlyRoot,
			want:    nil,
		},
		{
			name:    "mixed rule matching non-root go and root node stays in appDir",
			rules:   []reloadRule{{Paths: []string{"go.mod", "package.json"}, Command: "make deps"}},
			cfg:     sandboxRuntimeConfig{AppDir: "services/api"},
			touched: []string{"services/api/go.mod", "packages/ui/package.json"},
			rootEco: nodeOnlyRoot,
			want:    []reloadExecution{{Command: "make deps", Dir: "services/api"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := matchReloadExecutionsWithEcosystems(tc.rules, tc.cfg, tc.touched, tc.rootEco)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestRuntimeConfigReconcilerTemplateDefaultStartAndRetryRestart(t *testing.T) {
	workdir := t.TempDir()
	// Mark workspace as already synced so shouldStartBeforeFirstSync returns true.
	if err := os.WriteFile(filepath.Join(workdir, "app.js"), []byte("console.log(1)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := &recordingRuntime{
		configured:  true, // Template provides default StartCommand
		running:     false,
		appliedCfg:  sandboxRuntimeConfig{AppDir: "."},
		restartErrs: []error{errors.New("transient supervisor error")},
	}
	srv := newCoordinatorServer(&agentConfig{
		WorkDir:              workdir,
		StateDir:             t.TempDir(),
		AllowInsecureControl: true,
		ReloadStrategy:       "process",
	}, rt, &sync.Mutex{})
	// Desired runtimeConfig has empty StartCommand (uses Template default).
	srv.setRuntimeConfigLocked(sandboxRuntimeConfig{AppDir: "apps/web"})
	srv.setRuntimeConfigPersisted(true)

	prevPoll := runtimeConfigPollInterval
	runtimeConfigPollInterval = 10 * time.Millisecond
	defer func() { runtimeConfigPollInterval = prevPoll }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go startRuntimeConfigReconciler(ctx, srv, rt, srv.mutationMu)

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		rt.mu.Lock()
		restarts := rt.restarts
		running := rt.running
		appDir := rt.appliedCfg.normalizedAppDir()
		rt.mu.Unlock()
		if appDir == "apps/web" && restarts >= 2 && running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	t.Fatalf("expected reconciler to apply apps/web, retry failed restart, and start Template-default app; got appDir=%q restarts=%d running=%v", rt.appliedCfg.normalizedAppDir(), rt.restarts, rt.running)
}

func TestHandleSyncDefersRuntimeConfigUntilAfterFileWrites(t *testing.T) {
	workdir := t.TempDir()
	stateDir := t.TempDir()
	rt := &recordingRuntime{configured: true, running: true, appliedCfg: sandboxRuntimeConfig{AppDir: "."}}
	cfg := &agentConfig{WorkDir: workdir, StateDir: stateDir, AllowInsecureControl: true, ReloadStrategy: "process"}
	srv := newCoordinatorServer(cfg, rt, &sync.Mutex{})

	// Create a symlink at the target path so file write fails mid-sync.
	if err := os.MkdirAll(filepath.Join(workdir, "apps/web"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", filepath.Join(workdir, "apps/web/index.ts")); err != nil {
		t.Fatal(err)
	}
	files := []syncFile{{Path: "apps/web/index.ts", Content: "export const ok = true;\n"}}
	digest, _ := digestSyncFiles(files)
	nextCfg := &sandboxRuntimeConfig{AppDir: "apps/web", StartCommand: "npm run dev"}
	post := func(req syncRequest) *httptest.ResponseRecorder {
		body, _ := json.Marshal(req)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sync", bytes.NewReader(body)))
		return w
	}

	w := post(syncRequest{
		Mode:           syncModeFull,
		SourceRevision: 1,
		SourceDigest:   digest,
		Files:          files,
		RuntimeConfig:  nextCfg,
		Restart:        "auto",
	})
	if w.Code != http.StatusConflict {
		t.Fatalf("expected 409 on symlink write failure, got %d: %s", w.Code, w.Body.String())
	}
	rt.mu.Lock()
	configsCount := len(rt.configs)
	restarts := rt.restarts
	rt.mu.Unlock()
	if configsCount != 0 || restarts != 0 {
		t.Fatalf("ApplyConfig/Restart must not run before file writes succeed: configs=%d restarts=%d", configsCount, restarts)
	}
	if srv.getRuntimeConfig().normalizedAppDir() != "." {
		t.Fatalf("coordinator runtimeConfig mutated on failed sync: %+v", srv.getRuntimeConfig())
	}
	if _, err := os.Stat(filepath.Join(stateDir, runtimeConfigFileName)); !os.IsNotExist(err) {
		t.Fatal("runtime-config.json must not be persisted on failed sync")
	}

	// Remove symlink and retry: config MUST now apply and supervisor MUST restart.
	if err := os.Remove(filepath.Join(workdir, "apps/web/index.ts")); err != nil {
		t.Fatal(err)
	}
	w = post(syncRequest{
		Mode:           syncModeFull,
		SourceRevision: 1,
		SourceDigest:   digest,
		Files:          files,
		RuntimeConfig:  nextCfg,
		Restart:        "auto",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("retry sync failed: %d: %s", w.Code, w.Body.String())
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.appliedCfg.normalizedAppDir() != "apps/web" || rt.restarts != 1 {
		t.Fatalf("expected retry to apply apps/web and restart, got appDir=%q restarts=%d", rt.appliedCfg.normalizedAppDir(), rt.restarts)
	}
}

func TestShouldRestartStopsRunningProcessWhenUnconfigured(t *testing.T) {
	if !shouldRestartAfterSyncStatus(processStatusResponse{Configured: false, Running: true}, false, false, nil) {
		t.Fatal("expected unconfigured running process to be stopped via restart")
	}
	if shouldRestartAfterSyncStatus(processStatusResponse{Configured: false, Running: false}, true, false, nil) {
		t.Fatal("expected unconfigured stopped process not to restart")
	}
}

func TestManifestHasPendingReloadChecksExecutions(t *testing.T) {
	m := workspaceManifest{
		PendingReloadExecutions: []reloadExecution{{Command: "npm install", Dir: "apps/web"}},
	}
	if !manifestHasPendingReload(m) {
		t.Fatal("expected manifestHasPendingReload to return true when PendingReloadExecutions is non-empty")
	}
	if manifestHasPendingReload(workspaceManifest{}) {
		t.Fatal("expected manifestHasPendingReload to return false for empty manifest")
	}
}

func TestHandleSyncDeferredRestartConfigChangeTriggersNextAutoRestart(t *testing.T) {
	workdir := t.TempDir()
	stateDir := t.TempDir()
	rt := &recordingRuntime{configured: true, running: true, appliedCfg: sandboxRuntimeConfig{AppDir: "."}}
	cfg := &agentConfig{WorkDir: workdir, StateDir: stateDir, AllowInsecureControl: true, ReloadStrategy: "process"}
	srv := newCoordinatorServer(cfg, rt, &sync.Mutex{})

	files := []syncFile{{Path: "apps/web/index.ts", Content: "export const v = 1;\n"}}
	digest, _ := digestSyncFiles(files)
	nextCfg := &sandboxRuntimeConfig{AppDir: "apps/web", StartCommand: "npm run dev"}
	post := func(req syncRequest) (*httptest.ResponseRecorder, syncResponse) {
		body, _ := json.Marshal(req)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sync", bytes.NewReader(body)))
		var resp syncResponse
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		return w, resp
	}

	// 1. Deferred restart (Restart: "") with RuntimeConfig change applies config
	// without restarting yet, but MUST persist PendingRestart=true.
	w, resp := post(syncRequest{
		Mode:           syncModeFull,
		SourceRevision: 1,
		SourceDigest:   digest,
		Files:          files,
		RuntimeConfig:  nextCfg,
		Restart:        "",
	})
	if w.Code != http.StatusOK || resp.Restarted {
		t.Fatalf("deferred sync status=%d resp=%+v body=%s", w.Code, resp, w.Body.String())
	}
	rt.mu.Lock()
	if rt.appliedCfg.normalizedAppDir() != "apps/web" || rt.restarts != 0 {
		rt.mu.Unlock()
		t.Fatalf("expected config applied without immediate restart, got appDir=%q restarts=%d", rt.appliedCfg.normalizedAppDir(), rt.restarts)
	}
	rt.mu.Unlock()
	root := mustOpenWorkspaceRoot(t, workdir)
	defer func() { _ = root.Close() }()
	manifest, found, err := readWorkspaceManifest(root)
	if err != nil || !found || !manifest.PendingRestart {
		t.Fatalf("expected PendingRestart=true after deferred config change, got manifest=%+v found=%t err=%v", manifest, found, err)
	}

	// 2. Follow-up auto sync at identical (SourceRevision, SourceDigest, RuntimeConfig)
	// must NOT short-circuit; it must restart and clear PendingRestart.
	w, resp = post(syncRequest{
		Mode:           syncModeFull,
		SourceRevision: 1,
		SourceDigest:   digest,
		Files:          files,
		RuntimeConfig:  nextCfg,
		Restart:        "auto",
	})
	if w.Code != http.StatusOK || !resp.Restarted {
		t.Fatalf("follow-up auto sync did not restart: status=%d resp=%+v body=%s", w.Code, resp, w.Body.String())
	}
	rt.mu.Lock()
	if rt.restarts != 1 {
		rt.mu.Unlock()
		t.Fatalf("expected 1 restart on follow-up auto sync, got %d", rt.restarts)
	}
	rt.mu.Unlock()
	manifest, found, err = readWorkspaceManifest(root)
	if err != nil || !found || manifest.PendingRestart {
		t.Fatalf("expected PendingRestart=false after follow-up restart, got manifest=%+v found=%t err=%v", manifest, found, err)
	}

	// 3. Unconfigured + stopped sandbox with Restart:"auto" and AppDir-only
	// config change must NOT leave PendingRestart wedged true.
	uWork := t.TempDir()
	uRT := &recordingRuntime{configured: false, running: false, appliedCfg: sandboxRuntimeConfig{AppDir: "."}}
	uSrv := newCoordinatorServer(&agentConfig{WorkDir: uWork, StateDir: t.TempDir(), AllowInsecureControl: true, ReloadStrategy: "process"}, uRT, &sync.Mutex{})
	uBody, _ := json.Marshal(syncRequest{
		Mode:           syncModeFull,
		SourceRevision: 1,
		SourceDigest:   digest,
		Files:          files,
		RuntimeConfig:  &sandboxRuntimeConfig{AppDir: "apps/web"},
		Restart:        "auto",
	})
	uw := httptest.NewRecorder()
	uSrv.ServeHTTP(uw, httptest.NewRequest(http.MethodPost, "/sync", bytes.NewReader(uBody)))
	if uw.Code != http.StatusOK {
		t.Fatalf("unconfigured auto sync failed: %d: %s", uw.Code, uw.Body.String())
	}
	uRoot := mustOpenWorkspaceRoot(t, uWork)
	defer func() { _ = uRoot.Close() }()
	uManifest, uFound, uErr := readWorkspaceManifest(uRoot)
	if uErr != nil || !uFound || uManifest.PendingRestart {
		t.Fatalf("unconfigured stopped sandbox should not stick PendingRestart=true: manifest=%+v found=%t err=%v", uManifest, uFound, uErr)
	}
}
