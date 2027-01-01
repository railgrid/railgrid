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
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func assertCanonicalSnapshotHeaders(t *testing.T, dir, commitSHA, treeSHA, baseSHA, subject string) {
	t.Helper()
	raw := runTestGit(t, dir, "cat-file", "commit", commitSHA)
	headers, body, ok := strings.Cut(raw, "\n\n")
	if !ok || body != subject+"\n" {
		t.Fatalf("unexpected commit body: got %q want %q", body, subject+"\n")
	}
	lines := strings.Split(headers, "\n")
	var authorIdx int
	if baseSHA == "" {
		if len(lines) != 3 || lines[0] != "tree "+treeSHA {
			t.Fatalf("expected 3 root headers with tree %s, got %q", treeSHA, lines)
		}
		authorIdx = 1
	} else {
		if len(lines) != 4 || lines[0] != "tree "+treeSHA || lines[1] != "parent "+baseSHA {
			t.Fatalf("expected 4 headers with tree %s parent %s, got %q", treeSHA, baseSHA, lines)
		}
		authorIdx = 2
	}
	author, ok := strings.CutPrefix(lines[authorIdx], "author ")
	if !ok {
		t.Fatalf("missing author header: %q", lines)
	}
	committer, ok := strings.CutPrefix(lines[authorIdx+1], "committer ")
	if !ok || committer != author {
		t.Fatalf("author != committer: %q vs %q", author, committer)
	}
	wantID := SnapshotCommitAuthorName + " <" + SnapshotCommitAuthorEmail + "> "
	stamp, ok := strings.CutPrefix(author, wantID)
	if !ok {
		t.Fatalf("author identity mismatch: %q", author)
	}
	secs, zone, ok := strings.Cut(stamp, " ")
	if !ok || zone != "+0000" {
		t.Fatalf("timestamp timezone mismatch: %q", stamp)
	}
	unix, err := strconv.ParseInt(secs, 10, 64)
	if err != nil || strconv.FormatInt(unix, 10) != secs {
		t.Fatalf("timestamp seconds invalid: %q", secs)
	}
}

// P0 #1: Cold empty remote falls back to git init and preserves existing files.
func TestEnsureCheckoutColdEmptyRemotePreservesFiles(t *testing.T) {
	tmp := t.TempDir()
	bareDir := filepath.Join(tmp, "empty.git")
	runTestGit(t, tmp, "init", "--bare", "-b", "main", bareDir)
	remoteURL := "file://" + bareDir

	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-cold-empty", UID: "uid-ce"}
	dir, err := store.CheckoutDir(scope)
	if err != nil {
		t.Fatal(err)
	}
	writeCheckoutFile(t, dir, "keep.txt", "preserved\n")

	creds := CloneCredentials{RemoteURL: remoteURL}
	st, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main", Credentials: &creds})
	if err != nil {
		t.Fatalf("cold empty remote checkout failed: %v", err)
	}
	if !st.Attached || st.Branch != "main" || !slices.Contains(st.DirtyPaths, "keep.txt") {
		t.Fatalf("unexpected cold empty checkout status: %+v", st)
	}
	got, err := os.ReadFile(filepath.Join(dir, "keep.txt"))
	if err != nil || string(got) != "preserved\n" {
		t.Fatalf("existing file lost: %q (%v)", string(got), err)
	}
}

// P0 #2: Rebased local commit (committer != author) is rewritten to canonical headers.
func TestRebasedCommitRewrittenToCanonicalHeaders(t *testing.T) {
	remoteURL, bareDir := initBareRemote(t, map[string]string{
		"apps/web/a.txt": "base-a\n",
		"apps/api/b.txt": "base-b\n",
	})
	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	t1 := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	store.Now = func() time.Time { return t1 }
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-rebase-canon", UID: "uid-rc"}
	creds := CloneCredentials{RemoteURL: remoteURL}

	if _, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main", Credentials: &creds}); err != nil {
		t.Fatal(err)
	}
	dir, _ := store.CheckoutDir(scope)
	writeCheckoutFile(t, dir, "apps/web/a.txt", "local-a\n")
	if _, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: "local web edit"}); err != nil {
		t.Fatal(err)
	}
	u2 := pushToBareRemote(t, bareDir, "upstream api", map[string]string{"apps/api/b.txt": "up-b\n"})
	// Advance clock so rebase creates committer != author.
	t2 := time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)
	store.Now = func() time.Time { return t2 }
	res, err := store.SyncRemote(t.Context(), scope, creds, "main")
	if err != nil || res.Conflict || !res.Updated {
		t.Fatalf("expected clean rebase: res=%+v err=%v", res, err)
	}
	rawBefore := runTestGit(t, dir, "cat-file", "commit", res.HeadCommitSHA)
	if !strings.Contains(rawBefore, "committer ") {
		t.Fatalf("expected commit headers: %s", rawBefore)
	}
	pub, err := store.CommitLocal(t.Context(), scope, PublishOptions{
		Message:      "local web edit",
		Branch:       "main",
		ExpectedHead: u2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pub.Bundle) == 0 || pub.BaseCommitSHA != u2 {
		t.Fatalf("expected canonical bundle on %s, got %+v", u2, pub)
	}
	assertCanonicalSnapshotHeaders(t, dir, pub.CommitSHA, pub.TreeSHA, u2, pub.Message)
}

// P0 #7: Second edit on an unborn remote squashes into a parent-less root commit.
func TestUnbornRemoteSecondEditProducesRootSnapshot(t *testing.T) {
	tmp := t.TempDir()
	bareDir := filepath.Join(tmp, "empty.git")
	runTestGit(t, tmp, "init", "--bare", "-b", "main", bareDir)
	remoteURL := "file://" + bareDir

	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	store.Now = func() time.Time { return now }
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-unborn-2nd", UID: "uid-u2"}
	creds := CloneCredentials{RemoteURL: remoteURL}
	if _, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main", Credentials: &creds}); err != nil {
		t.Fatal(err)
	}
	dir, _ := store.CheckoutDir(scope)
	writeCheckoutFile(t, dir, "one.txt", "1\n")
	if _, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: "first", Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	writeCheckoutFile(t, dir, "two.txt", "2\n")
	pub, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: "second", Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if pub.BaseCommitSHA != "" {
		t.Fatalf("expected empty BaseCommitSHA for unborn remote 2nd edit, got %q", pub.BaseCommitSHA)
	}
	assertCanonicalSnapshotHeaders(t, dir, pub.CommitSHA, pub.TreeSHA, "", pub.Message)
}

// P1 #7: recoverRepoStateLocked restores leftover railgrid-sync stash entries.
func TestRecoverRepoStateRestoresRailgridSyncStash(t *testing.T) {
	remoteURL, _ := initBareRemote(t, map[string]string{"base.txt": "base\n"})
	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-stash-rec", UID: "uid-sr"}
	creds := CloneCredentials{RemoteURL: remoteURL}
	if _, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main", Credentials: &creds}); err != nil {
		t.Fatal(err)
	}
	dir, _ := store.CheckoutDir(scope)
	writeCheckoutFile(t, dir, "untracked.txt", "important\n")
	runTestGit(t, dir, "stash", "push", "--include-untracked", "-m", "railgrid-sync")
	if _, err := os.Stat(filepath.Join(dir, "untracked.txt")); !os.IsNotExist(err) {
		t.Fatal("expected untracked.txt stashed away")
	}
	store.recoverRepoStateLocked(t.Context(), dir)
	got, err := os.ReadFile(filepath.Join(dir, "untracked.txt"))
	if err != nil || string(got) != "important\n" {
		t.Fatalf("expected railgrid-sync stash restored: got=%q err=%v", string(got), err)
	}
}

// P1 #10: RestoreSubpath handles file<->dir transitions, 0o755 mode, and skips temp/snapshots.
func TestRestoreSubpathTransitionsModeAndSkipsTemp(t *testing.T) {
	remoteURL, _ := initBareRemote(t, map[string]string{
		"apps/web/item":     "was-file\n",
		"apps/web/run.sh":   "#!/bin/sh\necho hi\n",
		"apps/web/keep.txt": "keep\n",
	})
	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-restore", UID: "uid-rst"}
	creds := CloneCredentials{RemoteURL: remoteURL}
	if _, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main", Credentials: &creds}); err != nil {
		t.Fatal(err)
	}
	dir, _ := store.CheckoutDir(scope)
	if err := os.Chmod(filepath.Join(dir, "apps/web/run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	c1, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: "exec mode"})
	if err != nil {
		t.Fatal(err)
	}
	// Replace file `apps/web/item` with directory `apps/web/item/nested.txt`, drop exec bit, add temp/snapshot files.
	if err := os.Remove(filepath.Join(dir, "apps/web/item")); err != nil {
		t.Fatal(err)
	}
	writeCheckoutFile(t, dir, "apps/web/item/nested.txt", "nested\n")
	if err := os.Chmod(filepath.Join(dir, "apps/web/run.sh"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeCheckoutFile(t, dir, "apps/web/.workspace-write-tmp", "tmp\n")
	writeCheckoutFile(t, dir, "apps/web/.assistant-snapshots/s1/entry.json", "{}\n")

	res, err := store.RestoreSubpath(t.Context(), scope, c1.CommitSHA, "apps/web", nil)
	if err != nil {
		t.Fatalf("RestoreSubpath failed: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "apps/web/item")); err != nil || string(got) != "was-file\n" {
		t.Fatalf("file<-dir transition failed: %q (%v)", string(got), err)
	}
	info, err := os.Stat(filepath.Join(dir, "apps/web/run.sh"))
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("expected 0755 preserved on run.sh, got %v (%v)", info.Mode().Perm(), err)
	}
	if slices.Contains(res.Deleted, "apps/web/.workspace-write-tmp") || slices.Contains(res.Deleted, "apps/web/.assistant-snapshots/s1/entry.json") {
		t.Fatalf("RestoreSubpath must skip temp/snapshot files: %+v", res.Deleted)
	}
}

// P1 #11 & P2 #9: AttachRemote fresh clone configures author/exclude; SyncRemote updates origin URL.
func TestAttachRemoteFreshCloneConfiguresAuthorAndSyncUpdatesURL(t *testing.T) {
	remoteURL1, _ := initBareRemote(t, map[string]string{"a.txt": "1\n"})
	remoteURL2, _ := initBareRemote(t, map[string]string{"a.txt": "1\n", "b.txt": "2\n"})
	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-attach-fresh", UID: "uid-af"}

	if _, err := store.AttachRemote(t.Context(), scope, CloneCredentials{RemoteURL: remoteURL1}, "main"); err != nil {
		t.Fatal(err)
	}
	dir, _ := store.CheckoutDir(scope)
	name := strings.TrimSpace(runTestGit(t, dir, "config", "--get", "user.name"))
	email := strings.TrimSpace(runTestGit(t, dir, "config", "--get", "user.email"))
	if name != SnapshotCommitAuthorName || email != SnapshotCommitAuthorEmail {
		t.Fatalf("expected author configured on fresh AttachRemote clone, got %q <%q>", name, email)
	}
	exclude, err := os.ReadFile(filepath.Join(dir, ".git/info/exclude"))
	if err != nil || !strings.Contains(string(exclude), workspaceTempFilePrefix) {
		t.Fatalf("expected .git/info/exclude populated on fresh AttachRemote clone, got %q (%v)", string(exclude), err)
	}
	if _, err := store.SyncRemote(t.Context(), scope, CloneCredentials{RemoteURL: remoteURL2}, "main"); err != nil {
		t.Fatal(err)
	}
	gotURL := strings.TrimSpace(runTestGit(t, dir, "remote", "get-url", "origin"))
	if gotURL != remoteURL2 {
		t.Fatalf("expected SyncRemote to update origin URL to %q, got %q", remoteURL2, gotURL)
	}
}

// P1 #22, P2 #1, P2 #2, P2 #10: spaces in closure filenames, poetry.lock, MatchRepoGlob, pathspec magic, URL validation, nil lockMutation.
func TestRound2WorkspaceHelpersAndSafety(t *testing.T) {
	if !IsRootWorkspaceManifest("poetry.lock") {
		t.Fatal("expected poetry.lock in IsRootWorkspaceManifest")
	}
	closure := ClosureSpec{Path: "apps/web", IncludePaths: []string{"packages/ui/**"}}
	if !MatchesClosure("apps/web/public/My Logo.png", closure) {
		t.Fatal("expected MatchesClosure to allow spaces in file paths")
	}
	if !MatchRepoGlob("packages/ui/**", "packages/ui/My Button.tsx") {
		t.Fatal("expected exported MatchRepoGlob to match file with spaces")
	}
	if _, err := NormalizeRepoPath("apps/my web"); err == nil {
		t.Fatal("NormalizeRepoPath must still reject whitespace")
	}
	if _, err := NormalizeIncludeGlob(":(exclude)apps/api"); err == nil {
		t.Fatal("NormalizeIncludeGlob must reject leading ':' Git pathspec magic")
	}
	if _, err := normalizePathspecs([]string{":(top)apps/web"}); err == nil {
		t.Fatal("normalizePathspecs must reject leading ':' Git pathspec magic")
	}
	if _, err := normalizePathspecs([]string{"../escape"}); err == nil {
		t.Fatal("normalizePathspecs must reject '..'")
	}
	// Nil FileStore receiver must not panic.
	var nilStore *FileStore
	unlock := nilStore.lockMutation(Scope{Cluster: "c", ProjectName: "p", ProjectUID: "u"})
	unlock()

	// EnsureCheckout validates requested remote URL before formatting mismatch error.
	remoteURL, _ := initBareRemote(t, map[string]string{"a.txt": "1\n"})
	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-url-val", UID: "uid-uv"}
	creds := CloneCredentials{RemoteURL: remoteURL}
	if _, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main", Credentials: &creds}); err != nil {
		t.Fatal(err)
	}
	badCreds := CloneCredentials{RemoteURL: "https://user:supersecret@example.com/org/repo.git"}
	_, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main", Credentials: &badCreds})
	if err == nil || strings.Contains(err.Error(), "supersecret") {
		t.Fatalf("expected credentials-embedded URL rejected without leaking secret, got %v", err)
	}
}

// Enhancement from #147: ReplaceTree with OwnedPath skips unrelated siblings so
// restoring a subpath succeeds even when siblings contain >500 files.
func TestReplaceTreeOwnedPathSkipsLargeSibling(t *testing.T) {
	root := t.TempDir()
	fsStore := NewFileStore(root)
	scope := Scope{Cluster: "ws1", ProjectName: "web", ProjectUID: "uid-web", SourceWorkspaceName: "sws-big", SourceWorkspaceUID: "sws-uid-big"}
	dir, err := fsStore.scopeDir(scope)
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxWorkspaceTreeFiles + 20 {
		writeCheckoutFile(t, dir, filepath.ToSlash(filepath.Join("apps/api/gen", "f-"+strconv.Itoa(i)+".go")), "package gen\n")
	}
	writeCheckoutFile(t, dir, "apps/web/old.ts", "old\n")
	writeCheckoutFile(t, dir, "apps/web/index.ts", "v1\n")

	res, err := fsStore.ReplaceTree(t.Context(), scope, ReplaceTreeOptions{
		OwnedPath: "apps/web",
		Files:     []File{{Path: "apps/web/index.ts", Content: "v2\n"}},
	})
	if err != nil {
		t.Fatalf("ReplaceTree with OwnedPath failed across large sibling: %v", err)
	}
	if !slices.Equal(res.Written, []string{"apps/web/index.ts"}) || !slices.Equal(res.Deleted, []string{"apps/web/old.ts"}) {
		t.Fatalf("unexpected ReplaceTree result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(dir, "apps/api/gen/f-0.go")); err != nil {
		t.Fatalf("sibling file must remain untouched: %v", err)
	}
}

func TestCommitLocalChunksLargeUploadAndDeleteRemovesEmptyParent(t *testing.T) {
	root := t.TempDir()
	store := NewGitFileStore(root)
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-big-upload", UID: "uid-big-1"}
	dir, err := store.CheckoutDir(scope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	// Seed an initial commit so subsequent chunks produce incremental bundles.
	writeCheckoutFile(t, dir, "README.md", "init\n")
	initPub, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: "init", Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}

	// Write three 6 MiB incompressible-ish files (18 MiB total > 14 MiB chunk limit).
	writePseudoRandom := func(name string, seed byte) {
		t.Helper()
		buf := make([]byte, 6<<20)
		for i := range buf {
			buf[i] = byte((uint32(i)*2654435761)>>24) ^ seed
		}
		if err := os.WriteFile(filepath.Join(dir, name), buf, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writePseudoRandom("a.bin", 0x11)
	writePseudoRandom("b.bin", 0x22)
	writePseudoRandom("c.bin", 0x33)

	pub1, err := store.CommitLocal(t.Context(), scope, PublishOptions{
		Message:      "chunk 1",
		Branch:       "main",
		ExpectedHead: initPub.CommitSHA,
	})
	if err != nil {
		t.Fatalf("chunk 1 failed: %v", err)
	}
	if !pub1.HasMore {
		t.Fatalf("expected HasMore=true on chunk 1 of 18 MiB upload")
	}
	if int64(len(pub1.Bundle)) > maxSnapshotBundleBytes {
		t.Fatalf("chunk 1 bundle %d exceeds %d", len(pub1.Bundle), maxSnapshotBundleBytes)
	}

	pub2, err := store.CommitLocal(t.Context(), scope, PublishOptions{
		Message:      "chunk 2",
		Branch:       "main",
		ExpectedHead: pub1.CommitSHA,
	})
	if err != nil {
		t.Fatalf("chunk 2 failed: %v", err)
	}
	if pub2.HasMore {
		t.Fatalf("expected HasMore=false on final chunk")
	}
	if pub2.BaseCommitSHA != pub1.CommitSHA {
		t.Fatalf("chunk 2 base = %q, want %q", pub2.BaseCommitSHA, pub1.CommitSHA)
	}

	parentDir := filepath.Dir(dir)
	if err := store.DeleteCheckout(t.Context(), scope); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(parentDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected empty parent dir %q removed after DeleteCheckout, got err=%v", parentDir, err)
	}
}

func TestHumanWriteOmitsEmptySourcePathAttributions(t *testing.T) {
	root := t.TempDir()
	store := NewFileStore(root)
	ledger := NewMemoryLedger()
	store.SetLedger(ledger)
	scope := Scope{Cluster: "ws1", ProjectName: "website", ProjectUID: "uid-web"}
	if _, err := store.ApplyManagedTransaction(t.Context(), scope, []ManagedFileChange{
		{Path: "a.txt", Operation: ManagedFileCreate, Data: []byte("one")},
		{Path: "b.txt", Operation: ManagedFileCreate, Data: []byte("two")},
	}); err != nil {
		t.Fatal(err)
	}
	rec, err := ledger.Read(t.Context(), scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.SourcePathAttributions) != 0 {
		t.Fatalf("expected no empty-author attributions for human upload, got %+v", rec.SourcePathAttributions)
	}
	if len(rec.UncommittedPaths) != 2 {
		t.Fatalf("expected 2 uncommitted paths, got %+v", rec.UncommittedPaths)
	}
}

func TestLiteralPathspecsAndNoOpCommitSubject(t *testing.T) {
	root := t.TempDir()
	store := NewGitFileStore(root)
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-literal", UID: "uid-lit-1"}
	dir, err := store.CheckoutDir(scope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main"}); err != nil {
		t.Fatal(err)
	}

	// Literal filenames with glob metacharacters must not match sibling files.
	writeCheckoutFile(t, dir, "[ab].ts", "literal bracket\n")
	writeCheckoutFile(t, dir, "a.ts", "should stay unstaged\n")
	writeCheckoutFile(t, dir, "*.json", "literal star\n")
	writeCheckoutFile(t, dir, "config.json", "should also stay unstaged\n")

	if err := store.stagePathsBatchedLocked(t.Context(), dir, []string{"[ab].ts", "*.json"}); err != nil {
		t.Fatalf("stagePathsBatchedLocked failed: %v", err)
	}
	staged, err := store.stagedPathsLocked(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(staged, []string{"*.json", "[ab].ts"}) {
		t.Fatalf("staged paths = %v, want [*.json [ab].ts] (glob must not match a.ts or config.json)", staged)
	}

	// Commit with a distinct subject, then verify the no-op CommitLocal path
	// (when head != expectedHead) returns that real commit subject message.
	const wantSubject = "Distinct snapshot subject"
	pub1, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: wantSubject, Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	// Make a second commit so expectedHead != head with zero staged changes.
	writeCheckoutFile(t, dir, "second.txt", "two\n")
	pub2, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: "Second subject", Branch: "main", ExpectedHead: pub1.CommitSHA})
	if err != nil {
		t.Fatal(err)
	}
	noopPub, err := store.CommitLocal(t.Context(), scope, PublishOptions{
		Message:      "fallback ignored",
		Branch:       "main",
		ExpectedHead: pub1.CommitSHA,
		PublishMode:  "pullRequest",
	})
	if err != nil {
		t.Fatal(err)
	}
	if noopPub.CommitSHA != pub2.CommitSHA {
		t.Fatalf("expected noop CommitSHA %q, got %q", pub2.CommitSHA, noopPub.CommitSHA)
	}
	if noopPub.Message != "Second subject" {
		t.Fatalf("expected real commit subject %q, got %q", "Second subject", noopPub.Message)
	}
}

func TestClassifyPathOwnershipSiblingPrecedesOverlappingOwned(t *testing.T) {
	if got := ClassifyPathOwnership("apps/api/main.go", ".", nil, "", []string{"apps/api"}); got != OwnershipSibling {
		t.Fatalf("overlapping owned path '.' must yield to sibling apps/api, got %q", got)
	}
}
