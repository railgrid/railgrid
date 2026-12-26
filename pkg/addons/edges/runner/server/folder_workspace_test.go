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
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

func initFolderTestRepo(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "initial")
	return run("rev-parse", "HEAD")
}

func TestPrepareAndDeleteFolderWorkspaceWorktreeAndDirect(t *testing.T) {
	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	repo1 := filepath.Join(base, "railgrid")
	repo2 := filepath.Join(base, "providers")
	head1 := initFolderTestRepo(t, repo1)
	initFolderTestRepo(t, repo2)

	cfg := Config{
		StateDir: stateDir,
		EnrolledFolders: []EnrolledFolder{
			{ID: "railgrid", Path: repo1, AllowDirect: true, DefaultMode: "worktree", IsGitRepo: true},
			{ID: "providers", Path: repo2, AllowDirect: false, DefaultMode: "worktree", IsGitRepo: true},
		},
	}

	// 1. Worktree mode with primary + sibling folder.
	req := runner.StartRequest{
		TaskID: "sess-abc123",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID:     "railgrid",
			AdditionalFolderIDs: []string{"providers"},
			Mode:                "worktree",
		},
	}
	rec1, err := prepareFolderWorkspace(t.Context(), cfg, req)
	if err != nil {
		t.Fatalf("prepare worktree failed: %v", err)
	}
	if rec1.Mode != "worktree" || rec1.BaseCommit != head1 || !strings.HasPrefix(rec1.Branch, "railgrid/") {
		t.Fatalf("unexpected receipt: %+v", rec1)
	}
	if len(rec1.AdditionalFolders) != 1 || rec1.AdditionalFolders[0].ID != "providers" {
		t.Fatalf("unexpected additional folders: %+v", rec1.AdditionalFolders)
	}
	if !strings.Contains(rec1.Workdir, folderWorktreesDir) {
		t.Fatalf("expected workdir under %s, got %s", folderWorktreesDir, rec1.Workdir)
	}

	// Modify file inside worktree and ensure turn 2 reuses the exact same worktree and edit.
	marker := filepath.Join(rec1.Workdir, "edit.txt")
	if err := os.WriteFile(marker, []byte("persisted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec2, err := prepareFolderWorkspace(t.Context(), cfg, req)
	if err != nil {
		t.Fatalf("reuse worktree failed: %v", err)
	}
	if rec2.Workdir != rec1.Workdir || rec2.Branch != rec1.Branch {
		t.Fatalf("expected reuse of %+v, got %+v", rec1, rec2)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "persisted\n" {
		t.Fatalf("expected edit preserved, got %q err=%v", data, err)
	}

	// Direct mode allowed on railgrid, refused when providers (allowDirect=false) is attached.
	directDenied := runner.StartRequest{
		TaskID: "sess-direct-bad",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID:     "railgrid",
			AdditionalFolderIDs: []string{"providers"},
			Mode:                "direct",
		},
	}
	if _, err := prepareFolderWorkspace(t.Context(), cfg, directDenied); err == nil {
		t.Fatal("expected direct mode denied when sibling allowDirect=false")
	}

	directOK := runner.StartRequest{
		TaskID: "sess-direct-ok",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID: "railgrid",
			Mode:            "direct",
		},
	}
	recDirect, err := prepareFolderWorkspace(t.Context(), cfg, directOK)
	if err != nil {
		t.Fatalf("expected direct mode allowed on railgrid: %v", err)
	}
	if recDirect.Workdir != repo1 || recDirect.Mode != "direct" {
		t.Fatalf("unexpected direct receipt: %+v", recDirect)
	}

	// DeleteFolderWorkspace removes worktrees and prunes registrations cleanly.
	r := &Runner{cfg: cfg, state: persistedState{Attempts: map[string]*attemptRecord{}}}
	if err := r.DeleteFolderWorkspace(t.Context(), "sess-abc123"); err != nil {
		t.Fatalf("DeleteFolderWorkspace failed: %v", err)
	}
	if _, err := os.Lstat(rec1.Workdir); !os.IsNotExist(err) {
		t.Fatalf("expected worktree dir removed, err=%v", err)
	}
	if _, err := os.Lstat(repo1); err != nil {
		t.Fatalf("expected main repo untouched, err=%v", err)
	}
}

func TestSubdirectoryRejectedAsExternalWorktreeRepo(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	initFolderTestRepo(t, repo)
	sub := filepath.Join(repo, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		StateDir: filepath.Join(base, "state"),
		EnrolledFolders: []EnrolledFolder{
			{ID: "sub-repo", Path: sub, DefaultMode: "worktree", AllowDirect: false, IsGitRepo: true},
		},
	}
	_, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID: "sess-sub-ext",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID:       "sub-repo",
			Mode:                  "worktree",
			ExternalWorktreePaths: map[string]string{"sub-repo": repo},
		},
	})
	if err == nil {
		t.Fatal("expected parent repo root rejected when subdirectory is enrolled as git repo")
	}
}

func TestListFolderWorkspacesBusyUsesReceiptWorkspaceKey(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	initFolderTestRepo(t, repo)
	stateDir := filepath.Join(base, "state")
	cfg := Config{
		StateDir: stateDir,
		EnrolledFolders: []EnrolledFolder{
			{ID: "railgrid", Path: repo, DefaultMode: "worktree", AllowDirect: false, IsGitRepo: true},
		},
	}
	rec, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID: "ws-receipt-busy",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID: "railgrid",
			Mode:            "worktree",
		},
	})
	if err != nil {
		t.Fatalf("prepareFolderWorkspace: %v", err)
	}
	r := &Runner{
		cfg: cfg,
		state: persistedState{
			Attempts: map[string]*attemptRecord{
				"att-1": {
					Start: runner.StartRequest{
						TaskID: "other-task-id",
						FolderWorkspace: &runner.FolderWorkspaceRequest{
							PrimaryFolderID: "railgrid",
							Mode:            "worktree",
						},
					},
					Receipt: runner.Receipt{
						Phase:           runner.PhaseRunning,
						FolderWorkspace: rec,
					},
				},
			},
		},
	}
	if !r.isWorkspaceBusyLocked("ws-receipt-busy") {
		t.Fatal("expected isWorkspaceBusyLocked to treat receipt workspace key as busy")
	}
	req := httptest.NewRequest(http.MethodGet, "/runner/v1/folder-workspaces?primaryFolderId=railgrid", nil)
	rw := httptest.NewRecorder()
	r.serveListFolderWorkspaces(rw, req)
	if rw.Code != http.StatusOK {
		t.Fatalf("serveListFolderWorkspaces status=%d body=%s", rw.Code, rw.Body.String())
	}
	var resp runner.FolderWorktreesResponse
	if err := json.Unmarshal(rw.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if len(resp.Worktrees) != 1 || !resp.Worktrees[0].Busy {
		t.Fatalf("expected managed workspace Busy=true from receipt key, got %+v", resp.Worktrees)
	}
}

func TestConcurrentFolderWorkspaceStartsOnSameRepo(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	initFolderTestRepo(t, repo)
	resolvedRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	const count = 4
	allActive := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	active := 0
	var closeOnce sync.Once
	workdirs := map[string]string{}

	adapter := &fakeAdapter{run: func(_ context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
		_ = emit(harness.Event{Type: runner.EventStarted, SessionID: "sess-" + launch.AttemptID})
		mu.Lock()
		workdirs[launch.AttemptID] = launch.Workdir
		active++
		if active == count {
			closeOnce.Do(func() { close(allActive) })
		}
		mu.Unlock()
		<-release
		return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: "sess-" + launch.AttemptID}, nil
	}}

	r, err := New(Config{
		RunnerID: "concurrent-folder-runner",
		Version:  "test",
		StateDir: filepath.Join(base, "state"),
		Token:    "test-token",
		Listen:   "127.0.0.1:0",
		EnrolledFolders: []EnrolledFolder{
			{ID: "railgrid", Path: resolvedRepo, DefaultMode: "worktree", AllowDirect: false, IsGitRepo: true},
		},
	}, adapter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })

	errs := make([]error, count)
	var wg sync.WaitGroup
	for i := range count {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req := runner.StartRequest{
				ProtocolVersion: runner.ProtocolVersion,
				RequestID:       fmt.Sprintf("start-fw-%d", idx),
				TaskID:          fmt.Sprintf("task-fw-%d", idx),
				AttemptID:       fmt.Sprintf("attempt-fw-%d", idx),
				AttemptEpoch:    1,
				Instructions:    "work concurrently",
				ApprovedInput:   json.RawMessage(`{"provenance":{"source":"test"}}`),
				FolderWorkspace: &runner.FolderWorkspaceRequest{
					PrimaryFolderID: "railgrid",
					Mode:            "worktree",
				},
				HarnessCredential: testHarnessCredential(),
			}
			_, errs[idx] = r.Start(context.Background(), req)
		}(i)
	}
	wg.Wait()
	for i, startErr := range errs {
		if startErr != nil {
			t.Fatalf("Start %d failed: %v", i, startErr)
		}
	}

	select {
	case <-allActive:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for all folder workspace attempts to run concurrently")
	}

	seenDirs := map[string]bool{}
	seenBranches := map[string]bool{}
	for i := range count {
		attemptID := fmt.Sprintf("attempt-fw-%d", i)
		rec, err := r.Inspect(context.Background(), attemptID)
		if err != nil {
			t.Fatalf("Inspect %s: %v", attemptID, err)
		}
		if rec.FolderWorkspace == nil {
			t.Fatalf("%s missing FolderWorkspace receipt", attemptID)
		}
		mu.Lock()
		launchedDir := workdirs[attemptID]
		mu.Unlock()
		if launchedDir != rec.Workdir {
			t.Fatalf("%s launched in %q, want receipt workdir %q", attemptID, launchedDir, rec.Workdir)
		}
		if seenDirs[rec.Workdir] {
			t.Fatalf("duplicate workdir %q across concurrent attempts", rec.Workdir)
		}
		seenDirs[rec.Workdir] = true
		if seenBranches[rec.FolderWorkspace.Branch] {
			t.Fatalf("duplicate branch %q across concurrent attempts", rec.FolderWorkspace.Branch)
		}
		seenBranches[rec.FolderWorkspace.Branch] = true
	}

	close(release)
	for i := range count {
		waitForPhase(t, r, fmt.Sprintf("attempt-fw-%d", i), runner.PhaseCompleted)
	}
}

func TestConcurrentAttemptsReusingSameFolderWorkspace(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	initFolderTestRepo(t, repo)
	resolvedRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	firstStarted := make(chan struct{})
	bothStarted := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	active := 0
	workdirs := map[string]string{}
	var firstOnce, bothOnce sync.Once

	adapter := &fakeAdapter{run: func(_ context.Context, launch harness.Launch, emit harness.Emit) (harness.Result, error) {
		_ = emit(harness.Event{Type: runner.EventStarted, SessionID: "sess-" + launch.AttemptID})
		mu.Lock()
		workdirs[launch.AttemptID] = launch.Workdir
		active++
		if active == 1 {
			firstOnce.Do(func() { close(firstStarted) })
		}
		if active == 2 {
			bothOnce.Do(func() { close(bothStarted) })
		}
		mu.Unlock()
		<-release
		return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: "sess-" + launch.AttemptID}, nil
	}}

	r, err := New(Config{
		RunnerID: "reuse-folder-runner",
		Version:  "test",
		StateDir: filepath.Join(base, "state"),
		Token:    "test-token",
		Listen:   "127.0.0.1:0",
		EnrolledFolders: []EnrolledFolder{
			{ID: "railgrid", Path: resolvedRepo, DefaultMode: "worktree", AllowDirect: false, IsGitRepo: true},
		},
	}, adapter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })

	req1 := runner.StartRequest{
		ProtocolVersion: runner.ProtocolVersion,
		RequestID:       "start-shared-1",
		TaskID:          "task-shared",
		AttemptID:       "attempt-shared-1",
		AttemptEpoch:    1,
		Instructions:    "first writer",
		ApprovedInput:   json.RawMessage(`{"provenance":{"source":"test"}}`),
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID: "railgrid",
			Mode:            "worktree",
		},
		HarnessCredential: testHarnessCredential(),
	}
	if _, err := r.Start(context.Background(), req1); err != nil {
		t.Fatalf("Start 1 failed: %v", err)
	}
	select {
	case <-firstStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first attempt to start")
	}

	req2 := runner.StartRequest{
		ProtocolVersion: runner.ProtocolVersion,
		RequestID:       "start-shared-2",
		TaskID:          "task-reuser",
		AttemptID:       "attempt-shared-2",
		AttemptEpoch:    1,
		Instructions:    "second writer",
		ApprovedInput:   json.RawMessage(`{"provenance":{"source":"test"}}`),
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID:   "railgrid",
			Mode:              "worktree",
			ReuseWorkspaceKey: "task-shared",
		},
		HarnessCredential: testHarnessCredential(),
	}
	if _, err := r.Start(context.Background(), req2); err != nil {
		t.Fatalf("Start 2 (reusing busy worktree) failed: %v", err)
	}
	select {
	case <-bothStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for both attempts to run simultaneously")
	}

	mu.Lock()
	dir1, dir2 := workdirs["attempt-shared-1"], workdirs["attempt-shared-2"]
	mu.Unlock()
	if dir1 == "" || dir1 != dir2 {
		t.Fatalf("reused worktree dirs = (%q, %q), want identical non-empty path", dir1, dir2)
	}

	// Deletion must still be refused while attempts are active in the worktree.
	assertProtocolCode(t, r.DeleteFolderWorkspace(context.Background(), "task-shared"), runner.ErrorBusy)

	close(release)
	waitForPhase(t, r, "attempt-shared-1", runner.PhaseCompleted)
	waitForPhase(t, r, "attempt-shared-2", runner.PhaseCompleted)

	if err := r.DeleteFolderWorkspace(context.Background(), "task-shared"); err != nil {
		t.Fatalf("DeleteFolderWorkspace after completion failed: %v", err)
	}
}

func TestFolderRollbackKeepsWorkspacePreparingUntilComplete(t *testing.T) {
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	initFolderTestRepo(t, repo)
	resolvedRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	adapter := &fakeAdapter{run: func(_ context.Context, launch harness.Launch, _ harness.Emit) (harness.Result, error) {
		return harness.Result{Phase: string(runner.PhaseCompleted), SessionID: "sess-" + launch.AttemptID}, nil
	}}
	stateDir := filepath.Join(base, "state")
	r, err := New(Config{
		RunnerID: "rollback-window-runner",
		Version:  "test",
		StateDir: stateDir,
		Token:    "test-token",
		Listen:   "127.0.0.1:0",
		EnrolledFolders: []EnrolledFolder{
			{ID: "railgrid", Path: resolvedRepo, DefaultMode: "worktree", AllowDirect: false, IsGitRepo: true},
		},
	}, adapter)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })

	enteredRollback := make(chan struct{})
	releaseRollback := make(chan struct{})
	var once sync.Once
	r.testBeforeFolderRollback = func() {
		once.Do(func() { close(enteredRollback) })
		<-releaseRollback
	}

	const wsKey = "task-rollback-ws"
	req1 := runner.StartRequest{
		ProtocolVersion: runner.ProtocolVersion,
		RequestID:       "start-rb-1",
		TaskID:          wsKey,
		AttemptID:       "attempt-rb-1",
		AttemptEpoch:    1,
		Instructions:    "will fail after worktree creation",
		ApprovedInput:   json.RawMessage(`{"provenance":{"source":"test"}}`),
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID: "railgrid",
			Mode:            "worktree",
		},
		InputFiles: []runner.InputFile{{
			ID:        "missing-input",
			Name:      "missing.txt",
			MediaType: "text/plain",
			Digest:    "sha256:" + strings.Repeat("a", 64),
			Size:      4,
		}},
		HarnessCredential: testHarnessCredential(),
	}

	start1Err := make(chan error, 1)
	go func() {
		_, err := r.Start(context.Background(), req1)
		start1Err <- err
	}()

	select {
	case <-enteredRollback:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for rollback to start")
	}

	// r.mu must NOT be held while rollback is pending/running.
	capsDone := make(chan struct{})
	go func() {
		_ = r.Capabilities()
		close(capsDone)
	}()
	select {
	case <-capsDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Capabilities blocked while folder rollback was pending (r.mu held)")
	}

	// Both a concurrent Start and Delete for wsKey must be refused as busy.
	req2 := runner.StartRequest{
		ProtocolVersion: runner.ProtocolVersion,
		RequestID:       "start-rb-2",
		TaskID:          wsKey,
		AttemptID:       "attempt-rb-2",
		AttemptEpoch:    1,
		Instructions:    "competing start",
		ApprovedInput:   json.RawMessage(`{"provenance":{"source":"test"}}`),
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID: "railgrid",
			Mode:            "worktree",
		},
		HarnessCredential: testHarnessCredential(),
	}
	_, err = r.Start(context.Background(), req2)
	assertProtocolCode(t, err, runner.ErrorBusy)
	assertProtocolCode(t, r.DeleteFolderWorkspace(context.Background(), wsKey), runner.ErrorBusy)

	// Allow rollback to complete; start1 fails and removes the created worktree.
	close(releaseRollback)
	if err := <-start1Err; err == nil {
		t.Fatal("expected start1 with missing staged input to fail")
	}
	wtDir := filepath.Join(folderWorkspaceBaseDir(stateDir, wsKey), "railgrid")
	if _, statErr := os.Lstat(wtDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected rolled-back worktree %s to be removed, stat err=%v", wtDir, statErr)
	}

	// Subsequent Start for the same wsKey must now succeed cleanly.
	r.testBeforeFolderRollback = nil
	if _, err := r.Start(context.Background(), req2); err != nil {
		t.Fatalf("Start after rollback completed failed: %v", err)
	}
	waitForPhase(t, r, req2.AttemptID, runner.PhaseCompleted)
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s %v failed: %v\n%s", dir, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// initBareOriginAndClone creates a bare origin repository with an initial commit
// on defaultBranch, clones it to localDir, and returns (bareDir, initialSHA).
func initBareOriginAndClone(t *testing.T, base, name, defaultBranch string) (bareDir, localDir, initSHA string) {
	t.Helper()
	bareDir = filepath.Join(base, name+"-origin.git")
	seedDir := filepath.Join(base, name+"-seed")
	localDir = filepath.Join(base, name)

	if err := os.MkdirAll(bareDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, bareDir, "init", "--bare", "-b", defaultBranch)

	if err := os.MkdirAll(seedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, seedDir, "init", "-b", defaultBranch)
	if err := os.WriteFile(filepath.Join(seedDir, "README.md"), []byte("initial "+name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, seedDir, "add", "README.md")
	runTestGit(t, seedDir, "commit", "-m", "initial")
	initSHA = runTestGit(t, seedDir, "rev-parse", "HEAD")
	runTestGit(t, seedDir, "remote", "add", "origin", bareDir)
	runTestGit(t, seedDir, "push", "-u", "origin", defaultBranch)

	cmd := exec.Command("git", "clone", bareDir, localDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git clone %s %s failed: %v\n%s", bareDir, localDir, err, out)
	}
	return bareDir, localDir, initSHA
}

// pushNewCommitToBare clones bareDir into a temp dir, commits fileName=content
// on branch (creating it if needed), pushes to origin, and returns the new SHA.
func pushNewCommitToBare(t *testing.T, bareDir, branch, fileName, content string) string {
	t.Helper()
	pusher := filepath.Join(t.TempDir(), "pusher")
	cmd := exec.Command("git", "clone", bareDir, pusher)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git clone for push failed: %v\n%s", err, out)
	}
	if _, err := exec.Command("git", "-C", pusher, "checkout", branch).CombinedOutput(); err != nil {
		runTestGit(t, pusher, "checkout", "-b", branch)
	}
	if err := os.WriteFile(filepath.Join(pusher, fileName), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, pusher, "add", fileName)
	runTestGit(t, pusher, "commit", "-m", "push "+fileName)
	sha := runTestGit(t, pusher, "rev-parse", "HEAD")
	runTestGit(t, pusher, "push", "-u", "origin", branch)
	return sha
}

func TestFolderWorkspaceDefaultsToFetchedOriginMainWithoutMutatingLocalMain(t *testing.T) {
	base := t.TempDir()
	bareDir, localRepo, _ := initBareOriginAndClone(t, base, "railgrid", "main")

	// Diverge local main so local HEAD != origin/main.
	if err := os.WriteFile(filepath.Join(localRepo, "local-only.txt"), []byte("local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, localRepo, "add", "local-only.txt")
	runTestGit(t, localRepo, "commit", "-m", "local diverged commit")
	localMainSHA := runTestGit(t, localRepo, "rev-parse", "refs/heads/main")

	// Push a newer commit to origin/main after clone (not yet fetched locally).
	remoteMainSHA := pushNewCommitToBare(t, bareDir, "main", "remote-update.txt", "from origin\n")

	cfg := Config{
		StateDir: filepath.Join(base, "state"),
		EnrolledFolders: []EnrolledFolder{
			{ID: "railgrid", Path: localRepo, AllowDirect: true, DefaultMode: "worktree", IsGitRepo: true},
		},
	}

	rec, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID: "ws-origin-main",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID: "railgrid",
			Mode:            "worktree",
		},
	})
	if err != nil {
		t.Fatalf("prepareFolderWorkspace failed: %v", err)
	}
	if rec.BaseCommit != remoteMainSHA {
		t.Fatalf("BaseCommit = %s, want fetched origin/main %s (local main was %s)", rec.BaseCommit, remoteMainSHA, localMainSHA)
	}
	if gotHead := runTestGit(t, rec.Workdir, "rev-parse", "HEAD"); gotHead != remoteMainSHA {
		t.Fatalf("worktree HEAD = %s, want %s", gotHead, remoteMainSHA)
	}
	if _, err := os.Stat(filepath.Join(rec.Workdir, "remote-update.txt")); err != nil {
		t.Fatalf("expected remote-update.txt in worktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rec.Workdir, "local-only.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected local diverged file absent from origin/main worktree, err=%v", err)
	}
	// Local refs/heads/main must never be mutated.
	if afterLocalMain := runTestGit(t, localRepo, "rev-parse", "refs/heads/main"); afterLocalMain != localMainSHA {
		t.Fatalf("local refs/heads/main mutated from %s to %s", localMainSHA, afterLocalMain)
	}
	if afterOriginMain := runTestGit(t, localRepo, "rev-parse", "refs/remotes/origin/main"); afterOriginMain != remoteMainSHA {
		t.Fatalf("refs/remotes/origin/main = %s, want %s", afterOriginMain, remoteMainSHA)
	}
	// Best-effort fetch passes --no-write-fetch-head so .git/FETCH_HEAD is not written into the enrolled repo.
	if _, err := os.Stat(filepath.Join(localRepo, ".git", "FETCH_HEAD")); !os.IsNotExist(err) {
		t.Fatalf("expected .git/FETCH_HEAD absent after best-effort fetch, err=%v", err)
	}

	// Offline / unreachable origin remote falls back seamlessly to cached refs/remotes/origin/main.
	runTestGit(t, localRepo, "remote", "set-url", "origin", filepath.Join(base, "unreachable-origin.git"))
	recOffline, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID: "ws-offline-fallback",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID: "railgrid",
			Mode:            "worktree",
		},
	})
	if err != nil {
		t.Fatalf("prepareFolderWorkspace offline fallback failed: %v", err)
	}
	if recOffline.BaseCommit != remoteMainSHA {
		t.Fatalf("offline fallback BaseCommit = %s, want cached origin/main %s", recOffline.BaseCommit, remoteMainSHA)
	}
	if afterLocalMain := runTestGit(t, localRepo, "rev-parse", "refs/heads/main"); afterLocalMain != localMainSHA {
		t.Fatalf("local refs/heads/main mutated during offline fallback: %s != %s", afterLocalMain, localMainSHA)
	}
}

func TestFolderWorkspaceDefaultBaseRefFallbacks(t *testing.T) {
	base := t.TempDir()

	// 1. Unset origin/HEAD with origin/main present -> uses origin/main and fetches.
	bareMain, repoMain, _ := initBareOriginAndClone(t, base, "unset-head-main", "main")
	runTestGit(t, repoMain, "symbolic-ref", "-d", "refs/remotes/origin/HEAD")
	remoteMainSHA := pushNewCommitToBare(t, bareMain, "main", "main-tip.txt", "main tip\n")

	// 2. Unset origin/HEAD with only origin/master present -> uses origin/master and fetches.
	bareMaster, repoMaster, _ := initBareOriginAndClone(t, base, "unset-head-master", "master")
	runTestGit(t, repoMaster, "symbolic-ref", "-d", "refs/remotes/origin/HEAD")
	remoteMasterSHA := pushNewCommitToBare(t, bareMaster, "master", "master-tip.txt", "master tip\n")

	// 3. Local-only repo (no origin remote) -> falls back to HEAD.
	localOnly := filepath.Join(base, "local-only")
	localOnlySHA := initFolderTestRepo(t, localOnly)

	cfg := Config{
		StateDir: filepath.Join(base, "state"),
		EnrolledFolders: []EnrolledFolder{
			{ID: "repo-main", Path: repoMain, DefaultMode: "worktree", IsGitRepo: true},
			{ID: "repo-master", Path: repoMaster, DefaultMode: "worktree", IsGitRepo: true},
			{ID: "local-only", Path: localOnly, DefaultMode: "worktree", IsGitRepo: true},
		},
	}

	// Single multi-repo request exercises independent default resolution across all three.
	rec, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID: "ws-multi-defaults",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID:     "repo-main",
			AdditionalFolderIDs: []string{"repo-master", "local-only"},
			Mode:                "worktree",
		},
	})
	if err != nil {
		t.Fatalf("prepareFolderWorkspace multi-repo failed: %v", err)
	}
	if rec.BaseCommit != remoteMainSHA {
		t.Fatalf("primary repo-main BaseCommit = %s, want %s", rec.BaseCommit, remoteMainSHA)
	}
	if len(rec.AdditionalFolders) != 2 {
		t.Fatalf("expected 2 additional folders, got %+v", rec.AdditionalFolders)
	}
	if rec.AdditionalFolders[0].BaseCommit != remoteMasterSHA {
		t.Fatalf("sibling repo-master BaseCommit = %s, want %s", rec.AdditionalFolders[0].BaseCommit, remoteMasterSHA)
	}
	if rec.AdditionalFolders[1].BaseCommit != localOnlySHA {
		t.Fatalf("sibling local-only BaseCommit = %s, want %s", rec.AdditionalFolders[1].BaseCommit, localOnlySHA)
	}
}

func TestFolderWorkspaceExplicitLocalAndRemoteBaseRefsAndReuseSkipFetch(t *testing.T) {
	base := t.TempDir()
	bareDir, localRepo, initSHA := initBareOriginAndClone(t, base, "railgrid", "main")

	// Local diverged commit on main + a local feature branch.
	if err := os.WriteFile(filepath.Join(localRepo, "local-main.txt"), []byte("local main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, localRepo, "add", "local-main.txt")
	runTestGit(t, localRepo, "commit", "-m", "local main commit")
	localMainSHA := runTestGit(t, localRepo, "rev-parse", "refs/heads/main")

	runTestGit(t, localRepo, "checkout", "-b", "feat-local")
	if err := os.WriteFile(filepath.Join(localRepo, "feat.txt"), []byte("feat\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, localRepo, "add", "feat.txt")
	runTestGit(t, localRepo, "commit", "-m", "feat local")
	featLocalSHA := runTestGit(t, localRepo, "rev-parse", "HEAD")
	runTestGit(t, localRepo, "checkout", "main")

	// Push an unfetched commit to origin/main and a remote release branch.
	remoteMainSHA := pushNewCommitToBare(t, bareDir, "main", "origin-ahead.txt", "ahead\n")
	releaseSHA := pushNewCommitToBare(t, bareDir, "release", "rel.txt", "rel1\n")
	// Fetch release once so refs/remotes/origin/release exists, then push a newer release commit.
	runTestGit(t, localRepo, "fetch", "origin", "release:refs/remotes/origin/release")
	releaseSHA2 := pushNewCommitToBare(t, bareDir, "release", "rel2.txt", "rel2\n")

	cfg := Config{
		StateDir: filepath.Join(base, "state"),
		EnrolledFolders: []EnrolledFolder{
			{ID: "railgrid", Path: localRepo, DefaultMode: "worktree", IsGitRepo: true},
		},
	}

	// 1. Explicit local "main" override uses localMainSHA and does NOT fetch origin/main.
	recLocalMain, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID: "ws-explicit-local-main",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID: "railgrid",
			Mode:            "worktree",
			BaseRefs:        map[string]string{"railgrid": "main"},
		},
	})
	if err != nil {
		t.Fatalf("explicit local main failed: %v", err)
	}
	if recLocalMain.BaseCommit != localMainSHA {
		t.Fatalf("explicit local main BaseCommit = %s, want %s", recLocalMain.BaseCommit, localMainSHA)
	}
	if cachedOriginMain := runTestGit(t, localRepo, "rev-parse", "refs/remotes/origin/main"); cachedOriginMain != initSHA {
		t.Fatalf("explicit local main unexpectedly fetched origin/main: got %s, want initial %s", cachedOriginMain, initSHA)
	}

	// 2. Explicit local feature branch override uses featLocalSHA and does NOT fetch.
	recLocalFeat, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID: "ws-explicit-local-feat",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID: "railgrid",
			Mode:            "worktree",
			BaseRefs:        map[string]string{"railgrid": "feat-local"},
		},
	})
	if err != nil {
		t.Fatalf("explicit local feat failed: %v", err)
	}
	if recLocalFeat.BaseCommit != featLocalSHA {
		t.Fatalf("explicit local feat BaseCommit = %s, want %s", recLocalFeat.BaseCommit, featLocalSHA)
	}

	// 3. Explicit remote "origin/release" override fetches and branches off releaseSHA2.
	recRemoteRel, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID: "ws-explicit-origin-release",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID: "railgrid",
			Mode:            "worktree",
			BaseRefs:        map[string]string{"railgrid": "origin/release"},
		},
	})
	if err != nil {
		t.Fatalf("explicit origin/release failed: %v", err)
	}
	if recRemoteRel.BaseCommit != releaseSHA2 {
		t.Fatalf("explicit origin/release BaseCommit = %s, want %s (old was %s)", recRemoteRel.BaseCommit, releaseSHA2, releaseSHA)
	}

	// 4. Create a default worktree (fetches remoteMainSHA), commit inside it, then push
	// another commit to origin/main and verify ReuseWorkspaceKey neither fetches nor resets.
	recOrig, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID: "ws-reuse-target",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID: "railgrid",
			Mode:            "worktree",
		},
	})
	if err != nil {
		t.Fatalf("create ws-reuse-target failed: %v", err)
	}
	if recOrig.BaseCommit != remoteMainSHA {
		t.Fatalf("ws-reuse-target BaseCommit = %s, want %s", recOrig.BaseCommit, remoteMainSHA)
	}
	if err := os.WriteFile(filepath.Join(recOrig.Workdir, "work.txt"), []byte("in progress\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, recOrig.Workdir, "add", "work.txt")
	runTestGit(t, recOrig.Workdir, "commit", "-m", "worktree commit")
	wtCommit := runTestGit(t, recOrig.Workdir, "rev-parse", "HEAD")

	_ = pushNewCommitToBare(t, bareDir, "main", "newer-after-create.txt", "newer\n")

	// 4a. Reuse while worktree directory exists on disk.
	recReused, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID: "ws-reuse-caller-1",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID:   "railgrid",
			Mode:              "worktree",
			ReuseWorkspaceKey: "ws-reuse-target",
		},
	})
	if err != nil {
		t.Fatalf("reuse existing worktree failed: %v", err)
	}
	if recReused.Workdir != recOrig.Workdir {
		t.Fatalf("reused workdir = %s, want %s", recReused.Workdir, recOrig.Workdir)
	}
	if gotHead := runTestGit(t, recReused.Workdir, "rev-parse", "HEAD"); gotHead != wtCommit {
		t.Fatalf("reused worktree HEAD = %s, want preserved %s", gotHead, wtCommit)
	}
	if cachedOriginMain := runTestGit(t, localRepo, "rev-parse", "refs/remotes/origin/main"); cachedOriginMain != remoteMainSHA {
		t.Fatalf("reusing worktree unexpectedly fetched origin/main: got %s, want %s", cachedOriginMain, remoteMainSHA)
	}

	// 4b. Reuse when worktree directory was removed but the managed branch still exists.
	runTestGit(t, localRepo, "worktree", "remove", "--force", recOrig.Workdir)
	recReattached, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID: "ws-reuse-caller-2",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID:   "railgrid",
			Mode:              "worktree",
			ReuseWorkspaceKey: "ws-reuse-target",
		},
	})
	if err != nil {
		t.Fatalf("reattach existing managed branch failed: %v", err)
	}
	if gotHead := runTestGit(t, recReattached.Workdir, "rev-parse", "HEAD"); gotHead != wtCommit {
		t.Fatalf("reattached branch HEAD = %s, want preserved %s", gotHead, wtCommit)
	}
	if cachedOriginMain := runTestGit(t, localRepo, "rev-parse", "refs/remotes/origin/main"); cachedOriginMain != remoteMainSHA {
		t.Fatalf("reattaching existing branch unexpectedly fetched origin/main: got %s, want %s", cachedOriginMain, remoteMainSHA)
	}
}
