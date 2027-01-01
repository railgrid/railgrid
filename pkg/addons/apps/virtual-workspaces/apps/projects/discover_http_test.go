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

package projects

import (
	"bytes"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

func TestDiscoverViaPartialCloneHTTPBackend(t *testing.T) {
	gitExecPathOut, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skipf("git unavailable: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(gitExecPathOut)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skipf("git-http-backend unavailable at %s", backend)
	}

	root := t.TempDir()
	run := func(dir string, env []string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		cmd.Env = append(cmd.Env, env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}

	// Create bare repos served via git-http-backend (with uploadpack.allowFilter for partial clone).
	monoBare := filepath.Join(root, "mono.git")
	emptyBare := filepath.Join(root, "empty.git")
	for _, bare := range []string{monoBare, emptyBare} {
		run(root, nil, "init", "--bare", "-b", "main", bare)
		run(bare, nil, "config", "http.uploadpack", "true")
		run(bare, nil, "config", "uploadpack.allowFilter", "true")
		run(bare, nil, "config", "uploadpack.allowAnySHA1InWant", "true")
	}

	// Populate mono.git with space-in-path manifest, oversized manifest (>2 MiB), and symlink manifest.
	work := filepath.Join(root, "work")
	run(root, nil, "init", "-b", "main", work)
	mustWrite := func(rel string, data []byte) {
		t.Helper()
		full := filepath.Join(work, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("pnpm-workspace.yaml", []byte("packages:\n  - 'apps/*'\n"))
	mustWrite("apps/my web/package.json", []byte(`{"name":"@acme/my-web"}`))
	mustWrite("apps/big/package.json", bytes.Repeat([]byte("a"), discoverMaxBlobBytes+64))
	if err := os.MkdirAll(filepath.Join(work, "apps/link"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../my web/package.json", filepath.Join(work, "apps/link/package.json")); err != nil {
		t.Fatal(err)
	}
	run(work, nil, "add", "-A")
	run(work, nil, "commit", "-m", "initial")
	run(work, nil, "remote", "add", "origin", monoBare)
	run(work, nil, "push", "origin", "main")

	handler := &cgi.Handler{
		Path: backend,
		Env: []string{
			"GIT_PROJECT_ROOT=" + root,
			"GIT_HTTP_EXPORT_ALL=1",
		},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	// 1. Populated monorepo: reads space-in-path manifest, skips oversized blob and symlink.
	paths, contents, err := discoverViaPartialCloneWithCredsOpt(t.Context(), workspace.CloneCredentials{
		RemoteURL: srv.URL + "/mono.git",
	}, "main", true)
	if err != nil {
		t.Fatalf("discoverViaPartialCloneWithCredsOpt(mono): %v", err)
	}
	if !slices.Contains(paths, "apps/my web/package.json") {
		t.Fatalf("expected space-in-path file in paths, got %v", paths)
	}
	if got := contents["apps/my web/package.json"]; !strings.Contains(got, "@acme/my-web") {
		t.Fatalf("expected space-in-path manifest content, got %q", got)
	}
	if _, ok := contents["apps/big/package.json"]; ok {
		t.Fatalf("oversized manifest (>2 MiB) should have been filtered out")
	}
	if _, ok := contents["apps/link/package.json"]; ok {
		t.Fatalf("symlink manifest should have been filtered out")
	}

	// 2. Empty/unborn repo returns empty results cleanly without error.
	emptyPaths, emptyContents, err := discoverViaPartialCloneWithCredsOpt(t.Context(), workspace.CloneCredentials{
		RemoteURL: srv.URL + "/empty.git",
	}, "", true)
	if err != nil {
		t.Fatalf("discoverViaPartialCloneWithCredsOpt(empty): %v", err)
	}
	if len(emptyPaths) != 0 || len(emptyContents) != 0 {
		t.Fatalf("expected empty discovery on unborn repo, got paths=%v contents=%v", emptyPaths, emptyContents)
	}

	// 3. ParseCatFileBatch handles space-in-path missing/ambiguous/excluded headers cleanly.
	batch := []byte(
		"HEAD:apps/my web/package.json missing\n" +
			"HEAD:apps/other app/package.json ambiguous\n" +
			"HEAD:apps/ext app/package.json excluded\n" +
			"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa blob 12\n{\"name\":\"x\"}\n",
	)
	out := map[string]string{}
	parseCatFileBatch(batch, []string{
		"apps/my web/package.json",
		"apps/other app/package.json",
		"apps/ext app/package.json",
		"apps/ok/package.json",
	}, out)
	if out["apps/ok/package.json"] != `{"name":"x"}` {
		t.Fatalf("parseCatFileBatch failed to continue after space-in-path missing headers: %+v", out)
	}
}
