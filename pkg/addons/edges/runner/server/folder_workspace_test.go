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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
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
