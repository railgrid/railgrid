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

package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

type workdirTrackingAdapter struct {
	fakeAdapter
	mu      sync.Mutex
	allowed []string
}

func (a *workdirTrackingAdapter) SetAllowedWorkdirs(dirs []string) {
	a.mu.Lock()
	a.allowed = append([]string(nil), dirs...)
	a.mu.Unlock()
}

func (a *workdirTrackingAdapter) getAllowed() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.allowed...)
}

func (a *workdirTrackingAdapter) ProbeSessionMeta(_ context.Context, _ string) (harness.SessionMeta, error) {
	return harness.SessionMeta{}, nil
}

func writeRunnerConfigJSONAtomic(path string, folders []EnrolledFolder) error {
	body, err := json.MarshalIndent(map[string]any{
		"protocolVersion": runner.ProtocolVersion,
		"runnerID":        "reload-test",
		"enrolledFolders": folders,
	}, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "runner-*.json.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(body); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func writeTestRunnerConfigJSON(t *testing.T, path string, folders []EnrolledFolder) {
	t.Helper()
	if err := writeRunnerConfigJSONAtomic(path, folders); err != nil {
		t.Fatal(err)
	}
}

func TestRunnerHotReloadsEnrolledFoldersFromConfigPath(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	cfgPath := filepath.Join(dir, "runner.json")
	repoA := filepath.Join(dir, "repo-a")
	repoB := filepath.Join(dir, "repo-b")
	initTestRepoWithBranch(t, repoA, "main")
	initTestRepoWithBranch(t, repoB, "develop")
	var err error
	repoA, err = filepath.EvalSymlinks(repoA)
	if err != nil {
		t.Fatal(err)
	}
	repoB, err = filepath.EvalSymlinks(repoB)
	if err != nil {
		t.Fatal(err)
	}

	initial := []EnrolledFolder{{ID: "repo-a", Path: repoA, DefaultMode: "worktree", IsGitRepo: true}}
	writeTestRunnerConfigJSON(t, cfgPath, initial)

	adapter := &workdirTrackingAdapter{fakeAdapter: fakeAdapter{name: "antigravity"}}
	r, err := New(Config{
		RunnerID:        "reload-test",
		StateDir:        stateDir,
		Token:           "test-token",
		ConfigPath:      cfgPath,
		EnrolledFolders: initial,
	}, adapter)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()

	// Initially repo-a exists and repo-b does not.
	if _, err := r.SessionMeta(t.Context(), "repo-a"); err != nil {
		t.Fatalf("expected repo-a meta ok initially: %v", err)
	}
	if _, err := r.SessionMeta(t.Context(), "repo-b"); err == nil {
		t.Fatal("expected repo-b not found initially")
	}

	// Add repo-b atomically via runner.json.
	updated := []EnrolledFolder{
		{ID: "repo-a", Path: repoA, DefaultMode: "worktree", IsGitRepo: true},
		{ID: "repo-b", Path: repoB, DefaultMode: "worktree", IsGitRepo: true},
	}
	writeTestRunnerConfigJSON(t, cfgPath, updated)

	if _, err := r.SessionMeta(t.Context(), "repo-b"); err != nil {
		t.Fatalf("expected repo-b meta ok after reload: %v", err)
	}
	if got := adapter.getAllowed(); !slices.Equal(got, []string{repoA, repoB}) {
		t.Fatalf("adapter allowed workdirs = %v, want [%s %s]", got, repoA, repoB)
	}

	// Branch catalog endpoint sees repo-b without restart.
	req := httptest.NewRequest(http.MethodGet, "/runner/v1/folders/repo-b/branches", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	r.serveHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /runner/v1/folders/repo-b/branches status = %d, body = %s", w.Code, w.Body.String())
	}

	// Corrupt JSON leaves last valid folders intact.
	if err := os.WriteFile(cfgPath, []byte("{not valid json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.SessionMeta(t.Context(), "repo-b"); err != nil {
		t.Fatalf("expected previous valid folders preserved on corrupt JSON: %v", err)
	}

	// Blocked host path (/etc) leaves last valid folders intact.
	writeTestRunnerConfigJSON(t, cfgPath, []EnrolledFolder{{ID: "bad", Path: "/etc", DefaultMode: "direct", AllowDirect: true}})
	if _, err := r.SessionMeta(t.Context(), "repo-b"); err != nil {
		t.Fatalf("expected previous valid folders preserved on blocked path: %v", err)
	}
	if _, err := r.SessionMeta(t.Context(), "bad"); err == nil {
		t.Fatal("expected blocked folder rejected")
	}

	// Remove all folders; repo-a and repo-b are immediately gone and adapter cleared.
	writeTestRunnerConfigJSON(t, cfgPath, nil)
	if _, err := r.SessionMeta(t.Context(), "repo-a"); err == nil {
		t.Fatal("expected repo-a not found after removal")
	}
	if got := adapter.getAllowed(); len(got) != 0 {
		t.Fatalf("adapter allowed workdirs after clear = %v, want empty", got)
	}

	// Concurrent reload + read stress under -race using unique temp files and
	// reporting any writer error back to the main test goroutine.
	errCh := make(chan error, 4*25)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				folders := initial
				if j%2 == 0 {
					folders = updated
				}
				if wErr := writeRunnerConfigJSONAtomic(cfgPath, folders); wErr != nil {
					errCh <- wErr
				}
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				_, _ = r.SessionMeta(t.Context(), "repo-a")
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for wErr := range errCh {
		t.Errorf("concurrent writeRunnerConfigJSONAtomic failed: %v", wErr)
	}
}

func TestRunnerHotReloadsFolderWrittenDuringStartup(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	cfgPath := filepath.Join(dir, "runner.json")
	repoA := filepath.Join(dir, "repo-a")
	repoB := filepath.Join(dir, "repo-b")
	initTestRepoWithBranch(t, repoA, "main")
	initTestRepoWithBranch(t, repoB, "main")
	var err error
	repoA, err = filepath.EvalSymlinks(repoA)
	if err != nil {
		t.Fatal(err)
	}
	repoB, err = filepath.EvalSymlinks(repoB)
	if err != nil {
		t.Fatal(err)
	}

	initial := []EnrolledFolder{{ID: "repo-a", Path: repoA, DefaultMode: "worktree", IsGitRepo: true}}
	updated := []EnrolledFolder{
		{ID: "repo-a", Path: repoA, DefaultMode: "worktree", IsGitRepo: true},
		{ID: "repo-b", Path: repoB, DefaultMode: "worktree", IsGitRepo: true},
	}
	// Simulate runner.json being rewritten between LoadConfig and server.New.
	writeTestRunnerConfigJSON(t, cfgPath, updated)

	adapter := &workdirTrackingAdapter{fakeAdapter: fakeAdapter{name: "antigravity"}}
	r, err := New(Config{
		RunnerID:        "reload-startup-test",
		StateDir:        stateDir,
		Token:           "test-token",
		ConfigPath:      cfgPath,
		EnrolledFolders: initial,
	}, adapter)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()

	if _, err := r.SessionMeta(t.Context(), "repo-b"); err != nil {
		t.Fatalf("expected repo-b visible on first sync after startup race: %v", err)
	}
	if got := adapter.getAllowed(); !slices.Equal(got, []string{repoA, repoB}) {
		t.Fatalf("adapter allowed workdirs = %v, want [%s %s]", got, repoA, repoB)
	}
}
