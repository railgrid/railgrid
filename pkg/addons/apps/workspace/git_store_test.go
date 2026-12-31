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

package workspace

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func initBareRemote(t *testing.T, files map[string]string) (remoteURL, bareDir string) {
	t.Helper()
	tmp := t.TempDir()
	bareDir = filepath.Join(tmp, "origin.git")
	workDir := filepath.Join(tmp, "seed")
	runTestGit(t, tmp, "init", "--bare", "-b", "main", bareDir)
	runTestGit(t, tmp, "clone", "file://"+bareDir, workDir)
	runTestGit(t, workDir, "config", "user.name", "Tester")
	runTestGit(t, workDir, "config", "user.email", "tester@example.com")
	for rel, content := range files {
		full := filepath.Join(workDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runTestGit(t, workDir, "add", "-A")
	runTestGit(t, workDir, "commit", "-m", "initial commit")
	runTestGit(t, workDir, "push", "origin", "main")
	return "file://" + bareDir, bareDir
}

func pushToBareRemote(t *testing.T, bareDir, message string, files map[string]string) string {
	t.Helper()
	workDir := t.TempDir()
	runTestGit(t, workDir, "clone", "file://"+bareDir, ".")
	runTestGit(t, workDir, "config", "user.name", "Upstream")
	runTestGit(t, workDir, "config", "user.email", "upstream@example.com")
	for rel, content := range files {
		full := filepath.Join(workDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runTestGit(t, workDir, "add", "-A")
	runTestGit(t, workDir, "commit", "-m", message)
	runTestGit(t, workDir, "push", "origin", "main")
	return strings.TrimSpace(runTestGit(t, workDir, "rev-parse", "HEAD"))
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return string(out)
}

func writeCheckoutFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestGitFileStoreUnattachedAndAttachRemote(t *testing.T) {
	remoteURL, _ := initBareRemote(t, map[string]string{
		"README.md": "# Hello\n",
	})
	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-local-1", UID: "uid-1"}

	st, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if st.Attached || st.Branch != "main" {
		t.Fatalf("unexpected initial status: %+v", st)
	}
	dir, err := store.CheckoutDir(scope)
	if err != nil {
		t.Fatal(err)
	}
	writeCheckoutFile(t, dir, "apps/web/index.ts", "export const ok = true;\n")

	st, err = store.AttachRemote(t.Context(), scope, CloneCredentials{RemoteURL: remoteURL}, "main")
	if err != nil {
		t.Fatal(err)
	}
	if !st.Attached {
		t.Fatalf("expected attached after AttachRemote, got %+v", st)
	}
	if !slices.Contains(st.DirtyPaths, "apps/web/index.ts") {
		t.Fatalf("expected local file preserved in dirty paths, got %v", st.DirtyPaths)
	}
}

func TestGitFileStoreSyncRebaseAndConflict(t *testing.T) {
	remoteURL, bareDir := initBareRemote(t, map[string]string{
		"apps/web/a.txt": "base-a\n",
		"apps/api/b.txt": "base-b\n",
	})
	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	store.Now = func() time.Time { return now }
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-mono", UID: "uid-1"}
	creds := CloneCredentials{RemoteURL: remoteURL}

	st, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main", Credentials: &creds})
	if err != nil {
		t.Fatal(err)
	}
	if !st.Attached || st.HeadCommitSHA == "" {
		t.Fatalf("unexpected clone status: %+v", st)
	}
	dir, _ := store.CheckoutDir(scope)

	// 1. Clean fast-forward sync.
	upstreamSHA := pushToBareRemote(t, bareDir, "upstream api change", map[string]string{
		"apps/api/b.txt": "upstream-b\n",
	})
	res, err := store.SyncRemote(t.Context(), scope, creds, "main")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Updated || res.Conflict || res.HeadCommitSHA != upstreamSHA || !slices.Equal(res.ChangedPaths, []string{"apps/api/b.txt"}) {
		t.Fatalf("unexpected fast-forward result: %+v", res)
	}

	// 2. Clean auto-rebase when local and upstream touch different files.
	writeCheckoutFile(t, dir, "apps/web/a.txt", "local-a\n")
	if _, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: "local web change"}); err != nil {
		t.Fatal(err)
	}
	pushToBareRemote(t, bareDir, "upstream api v2", map[string]string{
		"apps/api/b.txt": "upstream-b-v2\n",
	})
	res, err = store.SyncRemote(t.Context(), scope, creds, "main")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Updated || res.Conflict {
		t.Fatalf("expected clean rebase, got %+v", res)
	}
	gotA, _ := os.ReadFile(filepath.Join(dir, "apps/web/a.txt"))
	gotB, _ := os.ReadFile(filepath.Join(dir, "apps/api/b.txt"))
	if string(gotA) != "local-a\n" || string(gotB) != "upstream-b-v2\n" {
		t.Fatalf("unexpected files after rebase: a=%q b=%q", string(gotA), string(gotB))
	}

	// 3. Conflict detection when local and upstream modify the same file.
	writeCheckoutFile(t, dir, "apps/web/a.txt", "local-conflict-a\n")
	if _, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: "local conflicting edit"}); err != nil {
		t.Fatal(err)
	}
	pushToBareRemote(t, bareDir, "upstream conflicting edit", map[string]string{
		"apps/web/a.txt": "upstream-conflict-a\n",
	})
	res, err = store.SyncRemote(t.Context(), scope, creds, "main")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Conflict || !slices.Contains(res.ConflictPaths, "apps/web/a.txt") {
		t.Fatalf("expected SyncConflict on apps/web/a.txt, got %+v", res)
	}
	// Local edits must remain untouched.
	afterConflict, _ := os.ReadFile(filepath.Join(dir, "apps/web/a.txt"))
	if string(afterConflict) != "local-conflict-a\n" {
		t.Fatalf("conflict overwrote local file: %q", string(afterConflict))
	}
}

func TestGitFileStoreCommitBundleFormat(t *testing.T) {
	remoteURL, bareDir := initBareRemote(t, map[string]string{
		"README.md": "v1\n",
	})
	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	store.Now = func() time.Time { return now }
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-bundle", UID: "uid-1"}
	creds := CloneCredentials{RemoteURL: remoteURL}

	if _, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main", Credentials: &creds}); err != nil {
		t.Fatal(err)
	}
	dir, _ := store.CheckoutDir(scope)
	writeCheckoutFile(t, dir, "README.md", "v2\n")

	pub, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: "update readme"})
	if err != nil {
		t.Fatal(err)
	}
	if pub.CommitSHA == "" || pub.TreeSHA == "" || pub.BaseCommitSHA == "" || len(pub.Bundle) == 0 {
		t.Fatalf("incomplete publish result: sha=%q tree=%q base=%q bundle=%d", pub.CommitSHA, pub.TreeSHA, pub.BaseCommitSHA, len(pub.Bundle))
	}
	bundlePath := filepath.Join(t.TempDir(), "test.bundle")
	if err := os.WriteFile(bundlePath, pub.Bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	heads := strings.TrimSpace(runTestGit(t, bareDir, "bundle", "list-heads", bundlePath))
	if heads != pub.CommitSHA+" refs/heads/runner-result" {
		t.Fatalf("bundle heads = %q, want %q", heads, pub.CommitSHA+" refs/heads/runner-result")
	}
	runTestGit(t, bareDir, "bundle", "verify", bundlePath)
	runTestGit(t, bareDir, "bundle", "unbundle", bundlePath)
	rawCommit := runTestGit(t, bareDir, "cat-file", "commit", pub.CommitSHA)
	if !strings.Contains(rawCommit, "author Railgrid Runner <runner@localhost>") ||
		!strings.Contains(rawCommit, "committer Railgrid Runner <runner@localhost>") ||
		!strings.Contains(rawCommit, "+0000") {
		t.Fatalf("commit does not match canonical snapshot format:\n%s", rawCommit)
	}
}

func TestGitFileStoreHistoryRestoreClosureAndSearch(t *testing.T) {
	remoteURL, _ := initBareRemote(t, map[string]string{
		"pnpm-workspace.yaml": "packages:\n  - apps/*\n  - packages/*\n",
		"packages/ui/btn.tsx": "export const Btn = () => 'v1';\n",
		"apps/web/index.tsx":  "web-v1\n",
		"apps/api/main.go":    "api-v1\n",
	})
	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-hist", UID: "uid-1"}
	creds := CloneCredentials{RemoteURL: remoteURL}
	if _, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main", Credentials: &creds}); err != nil {
		t.Fatal(err)
	}
	dir, _ := store.CheckoutDir(scope)
	c1, _ := store.HeadCommit(t.Context(), scope)

	// Commit only in apps/web.
	writeCheckoutFile(t, dir, "apps/web/index.tsx", "web-v2\n")
	writeCheckoutFile(t, dir, "apps/web/extra.tsx", "extra\n")
	if _, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: "web v2"}); err != nil {
		t.Fatal(err)
	}
	// Commit only in apps/api.
	writeCheckoutFile(t, dir, "apps/api/main.go", "api-v2\n")
	if _, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: "api v2"}); err != nil {
		t.Fatal(err)
	}
	// Commit in shared package.
	writeCheckoutFile(t, dir, "packages/ui/btn.tsx", "export const Btn = () => 'v2';\n")
	c3, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: "ui v2"})
	if err != nil {
		t.Fatal(err)
	}

	// Path-scoped log for web + shared ui should exclude "api v2".
	webLog, err := store.Log(t.Context(), scope, LogOptions{ClosurePaths: []string{"apps/web", "packages/ui/**"}})
	if err != nil {
		t.Fatal(err)
	}
	var subjects []string
	for _, c := range webLog {
		subjects = append(subjects, c.Subject)
	}
	if !slices.Equal(subjects, []string{"ui v2", "web v2", "initial commit"}) {
		t.Fatalf("webLog subjects = %v", subjects)
	}

	// Subpath restore of apps/web to c1 must NOT revert apps/api or packages/ui.
	rr, err := store.RestoreSubpath(t.Context(), scope, c1, "apps/web", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rr.Written, []string{"apps/web/index.tsx"}) || !slices.Equal(rr.Deleted, []string{"apps/web/extra.tsx"}) {
		t.Fatalf("unexpected RestoreSubpath result: %+v", rr)
	}
	webData, _ := os.ReadFile(filepath.Join(dir, "apps/web/index.tsx"))
	apiData, _ := os.ReadFile(filepath.Join(dir, "apps/api/main.go"))
	uiData, _ := os.ReadFile(filepath.Join(dir, "packages/ui/btn.tsx"))
	if string(webData) != "web-v1\n" || string(apiData) != "api-v2\n" || string(uiData) != "export const Btn = () => 'v2';\n" {
		t.Fatalf("restore leaked across paths: web=%q api=%q ui=%q", string(webData), string(apiData), string(uiData))
	}

	// Closure snapshot & >500-file check.
	for i := range 520 {
		writeCheckoutFile(t, dir, fmt.Sprintf("apps/web/gen/f-%03d.ts", i), fmt.Sprintf("export const n = %d;\n", i))
	}
	closure := ClosureSpec{Path: "apps/web", IncludePaths: []string{"pnpm-workspace.yaml", "packages/ui/**"}}
	snap, err := store.ReadClosureSnapshot(t.Context(), scope, closure)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Files) < 520 {
		t.Fatalf("expected >=520 files in closure snapshot (no 500-file cap), got %d", len(snap.Files))
	}
	if slices.Contains(snap.Paths, "apps/api/main.go") {
		t.Fatalf("closure snapshot leaked sibling apps/api/main.go")
	}

	// Delta since c3 should include restored web-v1 + generated files + deleted extra.tsx, excluding apps/api.
	delta, err := store.ReadClosureDelta(t.Context(), scope, 1, c3.CommitSHA, closure)
	if err != nil {
		t.Fatal(err)
	}
	if delta.FullRequired {
		t.Fatalf("expected incremental delta, got FullRequired")
	}
	if !slices.Contains(delta.Deleted, "apps/web/extra.tsx") {
		t.Fatalf("expected deleted apps/web/extra.tsx in delta, got %v", delta.Deleted)
	}
	// Unknown baseline falls back to FullRequired.
	missing, err := store.ReadClosureDelta(t.Context(), scope, 1, "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", closure)
	if err != nil || !missing.FullRequired {
		t.Fatalf("expected FullRequired for unknown commit, got (%+v, %v)", missing, err)
	}

	// SearchFiles repo-wide vs closure-scoped.
	allMatches, err := store.SearchFiles(t.Context(), scope, SearchOptions{Query: "v2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(allMatches) < 2 {
		t.Fatalf("expected repo-wide matches across api and ui, got %+v", allMatches)
	}
	scopedMatches, err := store.SearchFiles(t.Context(), scope, SearchOptions{Query: "api-v2", Closure: &closure})
	if err != nil {
		t.Fatal(err)
	}
	if len(scopedMatches) != 0 {
		t.Fatalf("expected closure-scoped search to exclude api-v2, got %+v", scopedMatches)
	}
}

func TestGitFileStoreUnbornRemoteAndCustomUsernameRedaction(t *testing.T) {
	tmp := t.TempDir()
	bareDir := filepath.Join(tmp, "empty.git")
	runTestGit(t, tmp, "init", "--bare", "-b", "main", bareDir)
	remoteURL := "file://" + bareDir

	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-empty", UID: "uid-empty"}
	if _, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	res, err := store.SyncRemote(t.Context(), scope, CloneCredentials{RemoteURL: remoteURL}, "main")
	if err != nil {
		t.Fatalf("expected unborn remote branch to succeed cleanly, got %v", err)
	}
	if res.UpstreamCommitSHA != "" || res.Conflict {
		t.Fatalf("unexpected unborn sync result: %+v", res)
	}

	// Custom Basic auth username must be redacted alongside raw token.
	msg := "Authorization: Basic Y3VzdG9tLXVzZXI6c3VwZXItc2VjcmV0"
	redacted := redactToken(msg, "custom-user", "super-secret")
	if strings.Contains(redacted, "Y3VzdG9tLXVzZXI6c3VwZXItc2VjcmV0") {
		t.Fatalf("custom username Basic auth header was not redacted: %q", redacted)
	}
}
