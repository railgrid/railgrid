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
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

func initTestRepoWithBranch(t *testing.T, dir, branch string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-b", branch},
		{"config", "user.email", "test@railgrid.ai"},
		{"config", "user.name", "Test"},
	} {
		if out, err := runFolderGit(t.Context(), dir, args...); err != nil {
			t.Fatalf("git %v failed: %v: %s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runFolderGit(t.Context(), dir, "add", "."); err != nil {
		t.Fatalf("git add failed: %v: %s", err, out)
	}
	if out, err := runFolderGit(t.Context(), dir, "commit", "-m", "init"); err != nil {
		t.Fatalf("git commit failed: %v: %s", err, out)
	}
}

func newTestCatalogRunner(cfg Config) *Runner {
	return &Runner{
		cfg:   cfg,
		state: persistedState{Attempts: map[string]*attemptRecord{}},
	}
}

func callRunnerGET(r *Runner, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("Authorization", "Bearer "+r.cfg.Token)
	rec := httptest.NewRecorder()
	r.serveHTTP(rec, req)
	return rec
}

func TestFolderCatalogBrowseSecurityAndGitDetection(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	repo := filepath.Join(home, "my-repo")
	plain := filepath.Join(home, "plain-dir")
	t.Setenv("HOME", home)
	initTestRepoWithBranch(t, repo, "main")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".gemini"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".ssh"), filepath.Join(home, "ssh-link")); err != nil {
		t.Fatal(err)
	}

	r := newTestCatalogRunner(Config{
		Token:    "tok",
		StateDir: filepath.Join(tmp, "s2"),
	})
	rec := callRunnerGET(r, "/runner/v1/folders/browse")
	if rec.Code != http.StatusOK {
		t.Fatalf("browse failed: %d: %s", rec.Code, rec.Body.String())
	}
	var resp runner.FolderBrowseResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	// .gemini is visible; .ssh and ssh-link pointing to .ssh are excluded.
	if len(resp.Entries) != 3 {
		t.Fatalf("expected 3 visible entries (.gemini, my-repo, plain-dir), got %+v", resp.Entries)
	}
	if resp.Entries[0].Name != ".gemini" {
		t.Fatalf("expected .gemini entry, got %+v", resp.Entries[0])
	}
	if resp.Entries[1].Name != "my-repo" || !resp.Entries[1].IsGitRepo {
		t.Fatalf("expected my-repo git entry, got %+v", resp.Entries[1])
	}
	if resp.Entries[2].Name != "plain-dir" || resp.Entries[2].IsGitRepo {
		t.Fatalf("expected plain-dir non-git entry, got %+v", resp.Entries[2])
	}

	// Direct browse of system or sensitive credential directories must be 403.
	for _, blocked := range []string{"/", "/etc", filepath.Join(home, ".ssh"), filepath.Join(home, "ssh-link")} {
		if rec := callRunnerGET(r, "/runner/v1/folders/browse?path="+url.QueryEscape(blocked)); rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for blocked path %q, got %d: %s", blocked, rec.Code, rec.Body.String())
		}
	}
}

func TestFolderBranchesAndBaseRefs(t *testing.T) {
	tmp := t.TempDir()
	allowed := filepath.Join(tmp, "allowed")
	repo1 := filepath.Join(allowed, "repo1")
	repo2 := filepath.Join(allowed, "repo2")
	initTestRepoWithBranch(t, repo1, "main")
	initTestRepoWithBranch(t, repo2, "main")

	// Create a distinct feature branch in repo1 and repo2 with unique commits.
	if out, err := runFolderGit(t.Context(), repo1, "checkout", "-b", "feat-one"); err != nil {
		t.Fatalf("checkout feat-one: %v: %s", err, out)
	}
	_ = os.WriteFile(filepath.Join(repo1, "f1.txt"), []byte("1\n"), 0o644)
	_, _ = runFolderGit(t.Context(), repo1, "add", ".")
	_, _ = runFolderGit(t.Context(), repo1, "commit", "-m", "feat one")
	feat1SHA, _ := runFolderGit(t.Context(), repo1, "rev-parse", "HEAD")
	_, _ = runFolderGit(t.Context(), repo1, "checkout", "main")

	if out, err := runFolderGit(t.Context(), repo2, "checkout", "-b", "feat-two"); err != nil {
		t.Fatalf("checkout feat-two: %v: %s", err, out)
	}
	_ = os.WriteFile(filepath.Join(repo2, "f2.txt"), []byte("2\n"), 0o644)
	_, _ = runFolderGit(t.Context(), repo2, "add", ".")
	_, _ = runFolderGit(t.Context(), repo2, "commit", "-m", "feat two")
	feat2SHA, _ := runFolderGit(t.Context(), repo2, "rev-parse", "HEAD")
	_, _ = runFolderGit(t.Context(), repo2, "checkout", "main")

	cfg := Config{
		Token:    "tok",
		StateDir: filepath.Join(tmp, "state"),
		EnrolledFolders: []EnrolledFolder{
			{ID: "repo1", Path: repo1, AllowDirect: false, DefaultMode: "worktree", IsGitRepo: true},
			{ID: "repo2", Path: repo2, AllowDirect: false, DefaultMode: "worktree", IsGitRepo: true},
		},
	}
	r := newTestCatalogRunner(cfg)

	// Branch list returns main and feat-one.
	rec := callRunnerGET(r, "/runner/v1/folders/repo1/branches")
	if rec.Code != http.StatusOK {
		t.Fatalf("branches failed: %d: %s", rec.Code, rec.Body.String())
	}
	var br runner.FolderBranchesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &br); err != nil {
		t.Fatal(err)
	}
	if br.CurrentBranch != "main" || len(br.Branches) < 2 {
		t.Fatalf("unexpected branches: %+v", br)
	}

	// Reject flag-injection in baseRefs.
	bad := runner.StartRequest{
		TaskID: "sess-badref",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID: "repo1",
			Mode:            "worktree",
			BaseRefs:        map[string]string{"repo1": "--upload-pack=bad"},
		},
	}
	if _, err := prepareFolderWorkspace(t.Context(), cfg, bad); err == nil {
		t.Fatal("expected flag-injection baseRefs rejected")
	}

	// Per-folder baseRefs resolve independently for primary and sibling.
	okReq := runner.StartRequest{
		TaskID: "sess-multiref",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID:     "repo1",
			AdditionalFolderIDs: []string{"repo2"},
			Mode:                "worktree",
			BaseRefs:            map[string]string{"repo1": "feat-one", "repo2": "feat-two"},
		},
	}
	receipt, err := prepareFolderWorkspace(t.Context(), cfg, okReq)
	if err != nil {
		t.Fatalf("prepareFolderWorkspace failed: %v", err)
	}
	if receipt.BaseCommit != trimNL(feat1SHA) {
		t.Fatalf("expected repo1 baseCommit %s, got %s", trimNL(feat1SHA), receipt.BaseCommit)
	}
	if len(receipt.AdditionalFolders) != 1 || receipt.AdditionalFolders[0].BaseCommit != trimNL(feat2SHA) {
		t.Fatalf("expected repo2 baseCommit %s, got %+v", trimNL(feat2SHA), receipt.AdditionalFolders)
	}
}

func TestExternalAndManagedWorktreesLifecycle(t *testing.T) {
	tmp := t.TempDir()
	allowed := filepath.Join(tmp, "allowed")
	outside := filepath.Join(tmp, "outside")
	repo := filepath.Join(allowed, "railgrid")
	extInside := filepath.Join(allowed, "ext-wt")
	extOutside := filepath.Join(outside, "ext-out")
	fakeDir := filepath.Join(allowed, "not-a-worktree")
	initTestRepoWithBranch(t, repo, "main")
	_ = os.MkdirAll(outside, 0o755)
	_ = os.MkdirAll(fakeDir, 0o755)

	if out, err := runFolderGit(t.Context(), repo, "worktree", "add", "-b", "ext-branch", extInside, "HEAD"); err != nil {
		t.Fatalf("add extInside: %v: %s", err, out)
	}
	if out, err := runFolderGit(t.Context(), repo, "worktree", "add", "-b", "out-branch", extOutside, "HEAD"); err != nil {
		t.Fatalf("add extOutside: %v: %s", err, out)
	}

	cfg := Config{
		Token:    "tok",
		StateDir: filepath.Join(tmp, "state"),
		EnrolledFolders: []EnrolledFolder{
			// allowDirect=false to confirm external worktrees are still attachable!
			{ID: "railgrid", Path: repo, AllowDirect: false, DefaultMode: "worktree", IsGitRepo: true},
		},
	}
	r := newTestCatalogRunner(cfg)

	// Create one managed worktree.
	_, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID:          "sess-managed",
		FolderWorkspace: &runner.FolderWorkspaceRequest{PrimaryFolderID: "railgrid", Mode: "worktree"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Mark managed workspace busy with a non-terminal attempt.
	r.state.Attempts["att-1"] = &attemptRecord{
		Start: runner.StartRequest{
			TaskID:          "sess-managed",
			FolderWorkspace: &runner.FolderWorkspaceRequest{PrimaryFolderID: "railgrid", Mode: "worktree"},
		},
		Receipt: runner.Receipt{
			AttemptID: "att-1",
			Phase:     runner.PhaseRunning,
			FolderWorkspace: &runner.FolderWorkspaceReceipt{
				WorkspaceKey: "sess-managed",
			},
		},
	}

	// Listing must include managed (busy=true) + both external worktrees (ext-wt and ext-out).
	rec := callRunnerGET(r, "/runner/v1/folder-workspaces?primaryFolderId=railgrid")
	if rec.Code != http.StatusOK {
		t.Fatalf("list workspaces failed: %d: %s", rec.Code, rec.Body.String())
	}
	var list runner.FolderWorktreesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Worktrees) != 3 {
		t.Fatalf("expected 3 worktrees (managed + 2 external), got %+v", list.Worktrees)
	}
	if !list.Worktrees[0].Managed || !list.Worktrees[0].Busy {
		t.Fatalf("expected busy managed worktree first, got %+v", list.Worktrees[0])
	}
	if !list.Worktrees[1].External || !list.Worktrees[2].External {
		t.Fatalf("expected external worktrees after managed, got %+v", list.Worktrees)
	}

	// Reject fake directory that is not a registered git worktree.
	if _, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID: "sess-fake-ext",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID:       "railgrid",
			Mode:                  "worktree",
			ExternalWorktreePaths: map[string]string{"railgrid": fakeDir},
		},
	}); err == nil {
		t.Fatal("expected non-worktree external path rejected")
	}

	// Attach to real external worktree inside allowed roots even with allowDirect=false.
	extRec, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID: "sess-ext",
		FolderWorkspace: &runner.FolderWorkspaceRequest{
			PrimaryFolderID:       "railgrid",
			Mode:                  "worktree",
			ExternalWorktreePaths: map[string]string{"railgrid": extInside},
		},
	})
	if err != nil {
		t.Fatalf("attach external worktree failed: %v", err)
	}
	if !extRec.External || extRec.Branch != "ext-branch" {
		t.Fatalf("unexpected external receipt: %+v", extRec)
	}

	// Deleting an external worktree must be refused (400 / ErrorInvalidRequest).
	if err := r.DeleteFolderWorkspace(t.Context(), "sess-ext"); err == nil {
		t.Fatal("expected DeleteFolderWorkspace to refuse external worktree")
	}
}

func TestIsBlockedHostPath(t *testing.T) {
	t.Run("unix", func(t *testing.T) {
		cases := []struct {
			path string
			want bool
		}{
			{"/", true},
			{".", true},
			{"/etc", true},
			{"/etc/ssh", true},
			{"/home/alice/.ssh", true},
			{"/home/alice/.AWS/config", true},
			{"/home/alice/repos/app", false},
		}
		for _, tc := range cases {
			if got := isBlockedHostPathForOS("linux", tc.path, nil); got != tc.want {
				t.Errorf("isBlockedHostPathForOS(linux, %q) = %v, want %v", tc.path, got, tc.want)
			}
		}
	})

	t.Run("windows", func(t *testing.T) {
		defaultEnv := func(string) (string, bool) { return "", false }
		customEnv := func(key string) (string, bool) {
			if key == "SystemRoot" {
				return `D:\Win`, true
			}
			return "", false
		}
		cases := []struct {
			path   string
			lookup func(string) (string, bool)
			want   bool
		}{
			{`C:\`, defaultEnv, true},
			{`c:/`, defaultEnv, true},
			{`D:\`, defaultEnv, true},
			{`C:`, defaultEnv, true},
			{`\\server`, defaultEnv, true},
			{`\\server\share`, defaultEnv, true},
			{`\\server\share\`, defaultEnv, true},
			{`C:\Windows`, defaultEnv, true},
			{`C:\Windows\System32`, defaultEnv, true},
			{`c:/windows/system32/drivers`, defaultEnv, true},
			{`C:\Program Files`, defaultEnv, true},
			{`C:\Program Files (x86)\App`, defaultEnv, true},
			{`C:\ProgramData\Secrets`, defaultEnv, true},
			{`D:\Win`, customEnv, true},
			{`D:\win\System32`, customEnv, true},
			{`C:\Users\alice\.ssh`, defaultEnv, true},
			{`C:\Users\alice\.AWS\creds`, defaultEnv, true},
			{`C:\Users\alice\repos\app`, defaultEnv, false},
			{`\\server\share\repo`, defaultEnv, false},
		}
		for _, tc := range cases {
			if got := isBlockedHostPathForOS("windows", tc.path, tc.lookup); got != tc.want {
				t.Errorf("isBlockedHostPathForOS(windows, %q) = %v, want %v", tc.path, got, tc.want)
			}
		}
		if !isHiddenBrowseDir(".SSH") || !isHiddenBrowseDir(".GIT") {
			t.Errorf("expected case-insensitive hidden browse dirs to be hidden")
		}
	})
}

func trimNL(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}
