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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestGitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "initial")
}

func TestEvaluateFoldersSecurityAndGit(t *testing.T) {
	base := t.TempDir()
	allowedRoot := filepath.Join(base, "repos")
	siblingRoot := filepath.Join(base, "repos-secret")
	repoDir := filepath.Join(allowedRoot, "railgrid")
	nonGitDir := filepath.Join(allowedRoot, "notes")
	secretDir := filepath.Join(siblingRoot, "private")
	symlinkEscape := filepath.Join(allowedRoot, "escape")

	initTestGitRepo(t, repoDir)
	if err := os.MkdirAll(nonGitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(secretDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretDir, symlinkEscape); err != nil {
		t.Fatal(err)
	}

	acct := RunAsAccount{Home: base, UID: InheritUID, GID: InheritUID}

	t.Run("admits normal directories without allowedRoots and rejects blocked paths", func(t *testing.T) {
		sshDir := filepath.Join(base, ".ssh")
		if err := os.MkdirAll(sshDir, 0o700); err != nil {
			t.Fatal(err)
		}
		specs := []FolderSpec{
			{ID: "railgrid", Path: repoDir, AllowDirect: true},
			{ID: "ssh-dir", Path: sshDir, DefaultMode: FolderModeDirect, AllowDirect: true},
			{ID: "root-dir", Path: "/", DefaultMode: FolderModeDirect, AllowDirect: true},
			{ID: "etc-dir", Path: "/etc", DefaultMode: FolderModeDirect, AllowDirect: true},
			{ID: "notes-wt", Path: nonGitDir, DefaultMode: FolderModeWorktree},
			{ID: "notes-direct", Path: nonGitDir, DefaultMode: FolderModeDirect, AllowDirect: true},
			{ID: "direct-denied", Path: repoDir, DefaultMode: FolderModeDirect, AllowDirect: false},
			{ID: "railgrid", Path: repoDir}, // duplicate ID
		}
		statuses, enrolled := EvaluateFolders(t.Context(), acct, specs)
		if len(statuses) != len(specs) {
			t.Fatalf("got %d statuses, want %d", len(statuses), len(specs))
		}
		if !statuses[0].Ready || !statuses[0].IsGitRepo || statuses[0].CurrentBranch != "main" || statuses[0].DefaultBranch != "main" {
			t.Fatalf("railgrid status unexpected: %+v", statuses[0])
		}
		if statuses[1].Ready || !strings.Contains(statuses[1].Reason, "sensitive") {
			t.Fatalf("expected .ssh rejected: %+v", statuses[1])
		}
		if statuses[2].Ready || !strings.Contains(statuses[2].Reason, "sensitive") {
			t.Fatalf("expected / rejected: %+v", statuses[2])
		}
		if statuses[3].Ready || !strings.Contains(statuses[3].Reason, "sensitive") {
			t.Fatalf("expected /etc rejected: %+v", statuses[3])
		}
		if statuses[4].Ready || !strings.Contains(statuses[4].Reason, "git repository") {
			t.Fatalf("expected non-git worktree rejected: %+v", statuses[4])
		}
		if !statuses[5].Ready || statuses[5].IsGitRepo || statuses[5].DefaultMode != FolderModeDirect {
			t.Fatalf("expected non-git direct allowed: %+v", statuses[5])
		}
		if statuses[6].Ready || !strings.Contains(statuses[6].Reason, "allowDirect") {
			t.Fatalf("expected direct without allowDirect rejected: %+v", statuses[6])
		}
		if statuses[7].Ready || !strings.Contains(statuses[7].Reason, "duplicate") {
			t.Fatalf("expected duplicate rejected: %+v", statuses[7])
		}
		if len(enrolled) != 2 || enrolled[0].ID != "railgrid" || enrolled[1].ID != "notes-direct" {
			t.Fatalf("unexpected enrolled folders: %+v", enrolled)
		}
	})

	t.Run("subdirectory of git repo is not treated as repo root", func(t *testing.T) {
		subDir := filepath.Join(repoDir, "sub")
		if err := os.MkdirAll(subDir, 0o755); err != nil {
			t.Fatal(err)
		}
		statuses, enrolled := EvaluateFolders(t.Context(), acct, []FolderSpec{
			{ID: "sub-worktree", Path: subDir, DefaultMode: FolderModeWorktree},
			{ID: "sub-direct", Path: subDir, DefaultMode: FolderModeDirect, AllowDirect: true},
		})
		if statuses[0].Ready || statuses[0].IsGitRepo {
			t.Fatalf("expected repo subdir worktree rejected and IsGitRepo=false, got %+v", statuses[0])
		}
		if !statuses[1].Ready || statuses[1].IsGitRepo {
			t.Fatalf("expected repo subdir direct allowed with IsGitRepo=false, got %+v", statuses[1])
		}
		if len(enrolled) != 1 || enrolled[0].IsGitRepo {
			t.Fatalf("unexpected enrolled entries: %+v", enrolled)
		}
	})
}
