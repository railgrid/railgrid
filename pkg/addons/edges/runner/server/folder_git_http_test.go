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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

func TestInspectFolderGitStatusAndDiff(t *testing.T) {
	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	repo := filepath.Join(base, "railgrid")
	initFolderTestRepo(t, repo)

	cfg := Config{
		StateDir: stateDir,
		EnrolledFolders: []EnrolledFolder{
			{ID: "railgrid", Path: repo, AllowDirect: true, DefaultMode: "worktree", IsGitRepo: true},
		},
	}
	r := &Runner{cfg: cfg, state: persistedState{Attempts: map[string]*attemptRecord{}}}

	rec, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID:          "sess-diff1",
		FolderWorkspace: &runner.FolderWorkspaceRequest{PrimaryFolderID: "railgrid", Mode: "worktree"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Clean initially.
	st, err := inspectFolderGitStatus(t.Context(), "railgrid", "worktree", rec.Workdir, rec.BaseCommit)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Clean || len(st.Files) != 0 || !strings.HasPrefix(st.Branch, "railgrid/") {
		t.Fatalf("expected clean status, got %+v", st)
	}

	// Modify tracked file and create untracked text file.
	if err := os.WriteFile(filepath.Join(rec.Workdir, "README.md"), []byte("hello\nworld\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rec.Workdir, "new.txt"), []byte("brand new\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err = inspectFolderGitStatus(t.Context(), "railgrid", "worktree", rec.Workdir, rec.BaseCommit)
	if err != nil {
		t.Fatal(err)
	}
	if st.Clean || len(st.Files) != 2 {
		t.Fatalf("expected 2 changed files, got %+v", st)
	}

	// Diff tracked file.
	d1, err := inspectFolderGitDiff(t.Context(), "railgrid", "worktree", rec.Workdir, rec.BaseCommit, "README.md", "working")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d1.UnifiedDiff, "+world") {
		t.Fatalf("expected +world in diff, got %q", d1.UnifiedDiff)
	}

	// Diff untracked file.
	d2, err := inspectFolderGitDiff(t.Context(), "railgrid", "worktree", rec.Workdir, rec.BaseCommit, "new.txt", "working")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d2.UnifiedDiff, "+brand new") {
		t.Fatalf("expected +brand new in untracked diff, got %q", d2.UnifiedDiff)
	}

	// Path traversal rejected.
	if _, err := inspectFolderGitDiff(t.Context(), "railgrid", "worktree", rec.Workdir, rec.BaseCommit, "../secret", "working"); err == nil {
		t.Fatal("expected path traversal rejected")
	}

	// Cleanup via runner helper.
	if err := r.DeleteFolderWorkspace(t.Context(), "sess-diff1"); err != nil {
		t.Fatal(err)
	}
}
