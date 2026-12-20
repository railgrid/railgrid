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
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

func TestServeFolderFilesListAndRead(t *testing.T) {
	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	repo := filepath.Join(base, "railgrid")
	outside := filepath.Join(base, "secret.txt")
	if err := os.WriteFile(outside, []byte("top-secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	initFolderTestRepo(t, repo)

	cfg := Config{
		StateDir: stateDir,
		Token:    "test-token",
		EnrolledFolders: []EnrolledFolder{
			{ID: "railgrid", Path: repo, AllowDirect: true, DefaultMode: "worktree", IsGitRepo: true},
		},
	}
	r := newTestCatalogRunner(cfg)
	rec, err := prepareFolderWorkspace(t.Context(), cfg, runner.StartRequest{
		TaskID:          "sess-files1",
		FolderWorkspace: &runner.FolderWorkspaceRequest{PrimaryFolderID: "railgrid", Mode: "worktree"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.DeleteFolderWorkspace(t.Context(), "sess-files1") })

	// Create subdirectory, nested UTF-8 file, binary file, large file (>512 KiB with multibyte rune on boundary), and escaping symlink.
	if err := os.MkdirAll(filepath.Join(rec.Workdir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rec.Workdir, "src", "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rec.Workdir, "blob.bin"), []byte{0x89, 0x50, 0x4e, 0x47, 0x00, 0x0d, 0x0a}, 0o644); err != nil {
		t.Fatal(err)
	}
	large := append(bytes.Repeat([]byte("a"), maxWorkspaceFileReadBytes-1), []byte("é-tail")...)
	if err := os.WriteFile(filepath.Join(rec.Workdir, "large.txt"), large, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(rec.Workdir, "escape-link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(rec.Workdir, "src", "main.go"), filepath.Join(rec.Workdir, "good-link.go")); err != nil {
		t.Fatal(err)
	}

	// 1. List root: dirs first, .git omitted, escaping symlink omitted, internal symlink retained.
	res := callRunnerGET(r, "/runner/v1/folder-workspaces/sess-files1/files/list?folderId=railgrid&mode=worktree")
	if res.Code != http.StatusOK {
		t.Fatalf("list root = %d: %s", res.Code, res.Body.String())
	}
	var rootList runner.WorkspaceFileList
	if err := json.Unmarshal(res.Body.Bytes(), &rootList); err != nil {
		t.Fatal(err)
	}
	if len(rootList.Entries) == 0 || !rootList.Entries[0].Dir || rootList.Entries[0].Name != "src" {
		t.Fatalf("expected src directory first, got %+v", rootList.Entries)
	}
	names := make(map[string]runner.WorkspaceFileEntry, len(rootList.Entries))
	for _, e := range rootList.Entries {
		names[e.Name] = e
	}
	if _, ok := names[".git"]; ok {
		t.Fatalf("expected .git omitted, got %+v", rootList.Entries)
	}
	if _, ok := names["escape-link.txt"]; ok {
		t.Fatalf("expected escaping symlink omitted, got %+v", rootList.Entries)
	}
	if _, ok := names["good-link.go"]; !ok {
		t.Fatalf("expected internal symlink retained, got %+v", rootList.Entries)
	}
	if names["README.md"].Size <= 0 {
		t.Fatalf("expected README.md size populated, got %+v", names["README.md"])
	}

	// 2. List subdirectory.
	res = callRunnerGET(r, "/runner/v1/folder-workspaces/sess-files1/files/list?folderId=railgrid&mode=worktree&path=src")
	if res.Code != http.StatusOK {
		t.Fatalf("list src = %d: %s", res.Code, res.Body.String())
	}
	var subList runner.WorkspaceFileList
	if err := json.Unmarshal(res.Body.Bytes(), &subList); err != nil {
		t.Fatal(err)
	}
	if len(subList.Entries) != 1 || subList.Entries[0].Path != "src/main.go" {
		t.Fatalf("unexpected src list: %+v", subList)
	}

	// 3. Read UTF-8 file.
	res = callRunnerGET(r, "/runner/v1/folder-workspaces/sess-files1/files/read?folderId=railgrid&mode=worktree&path="+url.QueryEscape("src/main.go"))
	if res.Code != http.StatusOK {
		t.Fatalf("read main.go = %d: %s", res.Code, res.Body.String())
	}
	var content runner.WorkspaceFileContent
	if err := json.Unmarshal(res.Body.Bytes(), &content); err != nil {
		t.Fatal(err)
	}
	if content.Binary || content.Truncated || !strings.Contains(content.Content, "package main") {
		t.Fatalf("unexpected file content: %+v", content)
	}

	// 4. Read binary file.
	res = callRunnerGET(r, "/runner/v1/folder-workspaces/sess-files1/files/read?folderId=railgrid&mode=worktree&path=blob.bin")
	if res.Code != http.StatusOK {
		t.Fatalf("read blob.bin = %d: %s", res.Code, res.Body.String())
	}
	var bin runner.WorkspaceFileContent
	if err := json.Unmarshal(res.Body.Bytes(), &bin); err != nil {
		t.Fatal(err)
	}
	if !bin.Binary || bin.Content != "" {
		t.Fatalf("expected binary with empty content, got %+v", bin)
	}

	// 5. Read >512 KiB file with split UTF-8 rune on truncation boundary.
	res = callRunnerGET(r, "/runner/v1/folder-workspaces/sess-files1/files/read?folderId=railgrid&mode=worktree&path=large.txt")
	if res.Code != http.StatusOK {
		t.Fatalf("read large.txt = %d: %s", res.Code, res.Body.String())
	}
	var largeRes runner.WorkspaceFileContent
	if err := json.Unmarshal(res.Body.Bytes(), &largeRes); err != nil {
		t.Fatal(err)
	}
	if !largeRes.Truncated || largeRes.Binary {
		t.Fatalf("expected truncated non-binary result, got truncated=%v binary=%v", largeRes.Truncated, largeRes.Binary)
	}

	// 6. Security rejections: traversal, absolute path, .git access, escaping symlink, missing file.
	for _, tc := range []struct {
		name string
		path string
		want int
	}{
		{"traversal", "../secret.txt", http.StatusBadRequest},
		{"absolute", "/etc/passwd", http.StatusBadRequest},
		{"git-internal", ".git/config", http.StatusForbidden},
		{"symlink-escape", "escape-link.txt", http.StatusForbidden},
		{"missing", "does-not-exist.txt", http.StatusNotFound},
		{"empty", "", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := "/runner/v1/folder-workspaces/sess-files1/files/read?folderId=railgrid&mode=worktree&path=" + url.QueryEscape(tc.path)
			got := callRunnerGET(r, u)
			if got.Code != tc.want {
				t.Fatalf("%s: status = %d %s, want %d", tc.name, got.Code, got.Body.String(), tc.want)
			}
		})
	}

	// 7. Direct mode works against enrolled repo path.
	res = callRunnerGET(r, "/runner/v1/folder-workspaces/direct/files/read?folderId=railgrid&mode=direct&path=README.md")
	if res.Code != http.StatusOK {
		t.Fatalf("direct read README.md = %d: %s", res.Code, res.Body.String())
	}
}
