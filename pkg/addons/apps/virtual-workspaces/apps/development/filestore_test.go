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

package development

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// The store's working copy reads as a SourceTree: text with content, binary
// with a size, the revision fencing a binary read.
func TestFileStoreTree(t *testing.T) {
	store := workspace.NewFileStore(t.TempDir())
	store.SetLedger(workspace.NewMemoryLedger())
	scope := Scope{Cluster: "ws1", Project: "shop", ProjectUID: "uid-1"}
	if err := store.ApplyFiles(t.Context(), storeScope(scope), []workspace.File{
		{Path: "web/package.json", Content: "{}"},
		{Path: "web/logo.png", Content: string([]byte{0x89, 'P', 'N', 'G', 0, 0, 1})},
	}); err != nil {
		t.Fatal(err)
	}
	tree := FileStoreTree(store)
	revision, err := tree.SourceRevision(t.Context(), scope)
	if err != nil {
		t.Fatal(err)
	}
	read, err := tree.Read(t.Context(), scope, maxTextBytes)
	if err != nil {
		t.Fatal(err)
	}
	if read.SourceRevision != revision || len(read.Files) != 2 {
		t.Fatalf("read %+v at revision %d", read, revision)
	}
	files := map[string]TreeFile{}
	for _, f := range read.Files {
		files[f.Path] = f
	}
	if f := files["web/package.json"]; f.Binary || f.Content != "{}" {
		t.Errorf("text file %+v", f)
	}
	if f := files["web/logo.png"]; !f.Binary || f.Size != 7 {
		t.Errorf("binary file %+v", f)
	}
	binaries, err := tree.ReadBinary(t.Context(), scope, revision, []string{"web/logo.png"}, binaryFileMaxBytes)
	if err != nil || len(binaries["web/logo.png"]) != 7 {
		t.Errorf("binary %v %v", binaries, err)
	}
	if _, err := tree.ReadBinary(t.Context(), scope, revision+1, []string{"web/logo.png"}, binaryFileMaxBytes); !errors.Is(err, ErrRevisionChanged) {
		t.Errorf("a read at another revision: %v", err)
	}
	if err := tree.RecordPreviewCheckpoint(t.Context(), scope, SourceChange{SourceRevision: revision}); err != nil {
		t.Fatal(err)
	}
}

func TestFileStoreTreeReadsLargeTextUpToMaxTextBytes(t *testing.T) {
	store := workspace.NewFileStore(t.TempDir())
	store.SetLedger(workspace.NewMemoryLedger())
	scope := Scope{Cluster: "ws1", Project: "shop", ProjectUID: "uid-2"}

	largeText := strings.Repeat("a", 300<<10)
	largeBin := make([]byte, 300<<10)
	copy(largeBin, []byte{0x89, 'P', 'N', 'G', 0, 0, 1})
	hugeText := strings.Repeat("b", maxTextBytes+1)

	if err := store.ApplyFiles(t.Context(), storeScope(scope), []workspace.File{
		{Path: "web/templates.json", Content: largeText},
		{Path: "web/asset.bin", Content: string(largeBin)},
		{Path: "web/huge.txt", Content: hugeText},
	}); err != nil {
		t.Fatal(err)
	}

	tree := FileStoreTree(store)
	read, err := tree.Read(t.Context(), scope, maxTextBytes)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]TreeFile, len(read.Files))
	for _, f := range read.Files {
		files[f.Path] = f
	}
	if f := files["web/templates.json"]; f.Binary || f.Truncated || f.Size != int64(len(largeText)) || f.Content != largeText {
		t.Errorf("300 KiB text file = binary:%v truncated:%v size:%d contentLen:%d, want complete text", f.Binary, f.Truncated, f.Size, len(f.Content))
	}
	if f := files["web/asset.bin"]; !f.Binary || f.Truncated || f.Size != int64(len(largeBin)) {
		t.Errorf("300 KiB binary file = binary:%v truncated:%v size:%d, want binary size %d", f.Binary, f.Truncated, f.Size, len(largeBin))
	}
	if f := files["web/huge.txt"]; f.Binary || !f.Truncated || f.Size != int64(len(hugeText)) {
		t.Errorf("oversized text file = binary:%v truncated:%v size:%d, want truncated text", f.Binary, f.Truncated, f.Size)
	}
}

type fakeSnapshotHistory struct {
	head     string
	headErr  error
	gotSHA   string
	deltaRes workspace.ClosureDelta
	deltaSet bool
}

func (f *fakeSnapshotHistory) ReadClosureSnapshot(context.Context, workspace.SourceWorkspaceScope, workspace.ClosureSpec) (workspace.ClosureSnapshot, error) {
	return workspace.ClosureSnapshot{}, nil
}

func (f *fakeSnapshotHistory) ReadClosureDelta(_ context.Context, _ workspace.SourceWorkspaceScope, _ uint64, sinceSHA string, _ workspace.ClosureSpec) (workspace.ClosureDelta, error) {
	f.gotSHA = sinceSHA
	if f.deltaSet {
		return f.deltaRes, nil
	}
	return workspace.ClosureDelta{FullRequired: true}, nil
}

func (f *fakeSnapshotHistory) HeadCommit(context.Context, workspace.SourceWorkspaceScope) (string, error) {
	return f.head, f.headErr
}

func (f *fakeSnapshotHistory) Log(context.Context, workspace.SourceWorkspaceScope, workspace.LogOptions) ([]workspace.CommitSummary, error) {
	return nil, nil
}

func (f *fakeSnapshotHistory) ReadAtCommit(context.Context, workspace.SourceWorkspaceScope, string, string) ([]byte, error) {
	return nil, nil
}

func (f *fakeSnapshotHistory) ListTreeAtCommit(context.Context, workspace.SourceWorkspaceScope, string, string) ([]workspace.FileInfo, error) {
	return nil, nil
}

func (f *fakeSnapshotHistory) RestoreSubpath(context.Context, workspace.SourceWorkspaceScope, string, string, []string) (workspace.ReplaceTreeResult, error) {
	return workspace.ReplaceTreeResult{}, nil
}

func TestFileStoreAndGitTreeCapturesHeadAtSnapshotAndKeysByUID(t *testing.T) {
	store := workspace.NewFileStore(t.TempDir())
	store.SetLedger(workspace.NewMemoryLedger())
	scope1 := Scope{Cluster: "ws1", Project: "web", ProjectUID: "uid-web", SourceWorkspaceName: "sws-mono", SourceWorkspaceUID: "sws-uid-1"}
	if err := store.ApplyFiles(t.Context(), storeScope(scope1), []workspace.File{{Path: "apps/web/a.txt", Content: "hi"}}); err != nil {
		t.Fatal(err)
	}
	git := &fakeSnapshotHistory{head: "commit-at-snapshot"}
	tr := FileStoreAndGitTree(store, git).(*fileStoreAndGitTree)

	read, err := tr.ReadFiltered(t.Context(), scope1, maxTextBytes, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Advance HEAD before RecordPreviewCheckpoint: checkpoint must NOT overwrite snapshot SHA.
	git.head = "newer-unrelated-commit"
	if err := tr.RecordPreviewCheckpoint(t.Context(), scope1, SourceChange{SourceRevision: read.SourceRevision}); err != nil {
		t.Fatal(err)
	}
	sw1 := workspace.SourceWorkspaceScope{Cluster: "ws1", Name: "sws-mono", UID: "sws-uid-1"}
	if _, err := tr.ReadClosureDelta(t.Context(), scope1, sw1, read.SourceRevision, "", workspace.ClosureSpec{Path: "apps/web"}); err != nil {
		t.Fatal(err)
	}
	if git.gotSHA != "commit-at-snapshot" {
		t.Fatalf("expected snapshot-time commit SHA, got %q", git.gotSHA)
	}
	// Different SourceWorkspace UID with same name & revision must not alias.
	sw2 := workspace.SourceWorkspaceScope{Cluster: "ws1", Name: "sws-mono", UID: "sws-uid-2"}
	scope2 := scope1
	scope2.SourceWorkspaceUID = "sws-uid-2"
	if _, err := tr.ReadClosureDelta(t.Context(), scope2, sw2, read.SourceRevision, "", workspace.ClosureSpec{Path: "apps/web"}); err != nil {
		t.Fatal(err)
	}
	if git.gotSHA != "" {
		t.Fatalf("expected empty SHA for distinct SourceWorkspace UID, got %q", git.gotSHA)
	}
}

// Regression test: FileStore and GitFileStore sharing the same root directory
// share a non-reentrant SourceWorkspace scope lock, so ReadFiltered must not
// call HeadCommit while WithReadSnapshot holds the lock.
func TestFileStoreAndGitTreeRealSharedRootNoDeadlock(t *testing.T) {
	dir := t.TempDir()
	store := workspace.NewFileStore(dir)
	store.SetLedger(workspace.NewMemoryLedger())
	git := workspace.NewGitFileStore(dir)

	scope := Scope{
		Cluster:             "ws1",
		Project:             "mono-web",
		ProjectUID:          "uid-web",
		SourceWorkspaceName: "sws-mono",
		SourceWorkspaceUID:  "sws-uid-1",
	}
	sw := workspace.SourceWorkspaceScope{
		Cluster: scope.Cluster,
		Name:    scope.SourceWorkspaceName,
		UID:     scope.SourceWorkspaceUID,
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	if err := store.ApplyFiles(ctx, storeScope(scope), []workspace.File{
		{Path: "apps/web/index.ts", Content: "export const ok = true;\n"},
	}); err != nil {
		t.Fatal(err)
	}
	checkoutDir, err := git.CheckoutDir(sw)
	if err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = checkoutDir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")
	runGit("add", ".")
	runGit("commit", "-m", "initial")
	headSHA := runGit("rev-parse", "HEAD")

	tr := FileStoreAndGitTree(store, git).(*fileStoreAndGitTree)
	read, err := tr.ReadFiltered(ctx, scope, maxTextBytes, nil)
	if err != nil {
		t.Fatalf("ReadFiltered failed: %v", err)
	}
	if len(read.Files) != 1 || read.Files[0].Path != "apps/web/index.ts" {
		t.Fatalf("unexpected files: %+v", read.Files)
	}
	if got := tr.lookupCommit(sw, read.SourceRevision); got != headSHA {
		t.Fatalf("cached commit SHA = %q, want %q", got, headSHA)
	}
	// Ensure subsequent ReadClosureDelta also completes without deadlocking.
	delta, err := tr.ReadClosureDelta(ctx, scope, sw, read.SourceRevision, "", workspace.ClosureSpec{Path: "apps/web"})
	if err != nil {
		t.Fatalf("ReadClosureDelta failed: %v", err)
	}
	if delta.HeadCommitSHA != headSHA {
		t.Fatalf("delta HeadCommitSHA = %q, want %q", delta.HeadCommitSHA, headSHA)
	}
}

func TestReadClosureDeltaDoesNotCacheUnfencedRevision(t *testing.T) {
	store := workspace.NewFileStore(t.TempDir())
	store.SetLedger(workspace.NewMemoryLedger())
	scope := Scope{Cluster: "ws1", Project: "web", ProjectUID: "uid-web", SourceWorkspaceName: "sws-mono", SourceWorkspaceUID: "sws-uid-1"}
	if err := store.ApplyFiles(t.Context(), storeScope(scope), []workspace.File{{Path: "apps/web/a.txt", Content: "hi"}}); err != nil {
		t.Fatal(err)
	}
	rev, err := store.SourceRevision(t.Context(), storeScope(scope))
	if err != nil {
		t.Fatal(err)
	}
	git := &fakeSnapshotHistory{
		deltaSet: true,
		deltaRes: workspace.ClosureDelta{HeadCommitSHA: "unfenced-sha", Revision: 0},
	}
	tr := FileStoreAndGitTree(store, git).(*fileStoreAndGitTree)
	sw := workspace.SourceWorkspaceScope{Cluster: "ws1", Name: "sws-mono", UID: "sws-uid-1"}
	if _, err := tr.ReadClosureDelta(t.Context(), scope, sw, rev, "", workspace.ClosureSpec{Path: "apps/web"}); err != nil {
		t.Fatal(err)
	}
	if got := tr.lookupCommit(sw, rev); got != "" {
		t.Fatalf("expected ReadClosureDelta with Revision==0 not to cache unfenced SHA, got %q", got)
	}
	// With an explicit atomic Revision > 0, it caches cleanly.
	git.deltaRes = workspace.ClosureDelta{HeadCommitSHA: "fenced-sha", Revision: rev}
	if _, err := tr.ReadClosureDelta(t.Context(), scope, sw, rev, "", workspace.ClosureSpec{Path: "apps/web"}); err != nil {
		t.Fatal(err)
	}
	if got := tr.lookupCommit(sw, rev); got != "fenced-sha" {
		t.Fatalf("expected ReadClosureDelta with Revision==%d to cache fenced SHA, got %q", rev, got)
	}
}
