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
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestAttachRemotePreservesPreExistingRemoteAndLocalFiles(t *testing.T) {
	remoteURL, _ := initBareRemote(t, map[string]string{
		"README.md":        "# Remote\n",
		"apps/api/main.go": "package main\n",
	})
	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	store.Now = func() time.Time { return now }
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-attach", UID: "uid-a"}

	if _, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{}); err != nil {
		t.Fatal(err)
	}
	dir, _ := store.CheckoutDir(scope)
	writeCheckoutFile(t, dir, "apps/web/index.ts", "export const local = 1;\n")

	st, err := store.AttachRemote(t.Context(), scope, CloneCredentials{RemoteURL: remoteURL}, "main")
	if err != nil {
		t.Fatal(err)
	}
	if !st.Attached {
		t.Fatalf("expected attached, got %+v", st)
	}
	// Pre-existing remote files MUST exist on disk and NOT appear as deleted!
	if data, err := os.ReadFile(filepath.Join(dir, "README.md")); err != nil || string(data) != "# Remote\n" {
		t.Fatalf("remote README.md missing or altered: %q %v (P0 #5)", string(data), err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "apps/api/main.go")); err != nil || string(data) != "package main\n" {
		t.Fatalf("remote apps/api/main.go missing or altered: %q %v (P0 #5)", string(data), err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "apps/web/index.ts")); err != nil || string(data) != "export const local = 1;\n" {
		t.Fatalf("local file missing or altered: %q %v", string(data), err)
	}
	if slices.Contains(st.DirtyPaths, "README.md") || slices.Contains(st.DirtyPaths, "apps/api/main.go") {
		t.Fatalf("remote files should not be dirty/deleted after AttachRemote: %v", st.DirtyPaths)
	}
}

func TestCommitLocalSquashesMultipleCommitsOntoExpectedHead(t *testing.T) {
	remoteURL, bareDir := initBareRemote(t, map[string]string{"a.txt": "v1\n"})
	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	store.Now = func() time.Time { return now }
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-squash", UID: "uid-s"}
	creds := CloneCredentials{RemoteURL: remoteURL}

	cs, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main", Credentials: &creds})
	if err != nil {
		t.Fatal(err)
	}
	baseSHA := cs.HeadCommitSHA
	dir, _ := store.CheckoutDir(scope)

	// Make commit B (without ExpectedHead).
	writeCheckoutFile(t, dir, "a.txt", "v2\n")
	if _, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: "commit B"}); err != nil {
		t.Fatal(err)
	}
	// Make commit C, requesting bundle directly against original remote baseSHA.
	writeCheckoutFile(t, dir, "b.txt", "new-b\n")
	pub, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: "commit C", ExpectedHead: baseSHA})
	if err != nil {
		t.Fatal(err)
	}
	if pub.BaseCommitSHA != baseSHA || len(pub.Bundle) == 0 {
		t.Fatalf("expected squashed bundle based on %s, got base=%s len=%d", baseSHA, pub.BaseCommitSHA, len(pub.Bundle))
	}
	// Verify bundle unbundles cleanly into bareDir and has EXACTLY one parent == baseSHA.
	bundlePath := filepath.Join(t.TempDir(), "squash.bundle")
	if err := os.WriteFile(bundlePath, pub.Bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, bareDir, "bundle", "verify", bundlePath)
	runTestGit(t, bareDir, "bundle", "unbundle", bundlePath)
	parents := strings.TrimSpace(runTestGit(t, bareDir, "show", "-s", "--format=%P", pub.CommitSHA))
	if parents != baseSHA {
		t.Fatalf("squashed commit parent = %q, want %q (P0 #7)", parents, baseSHA)
	}
}

func TestRestoreSubpathRejectsSymlinkEscape(t *testing.T) {
	remoteURL, bareDir := initBareRemote(t, map[string]string{
		"apps/web/escape/file.txt": "safe-v1\n",
	})
	root := t.TempDir()
	store := NewGitFileStore(root)
	store.AllowFileProtocol = true
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-sym", UID: "uid-sym"}
	creds := CloneCredentials{RemoteURL: remoteURL}

	cs, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main", Credentials: &creds})
	if err != nil {
		t.Fatal(err)
	}
	safeSHA := cs.HeadCommitSHA
	dir, _ := store.CheckoutDir(scope)

	// Replace apps/web/escape with a symlink pointing outside the checkout.
	victimDir := t.TempDir()
	escapePath := filepath.Join(dir, "apps/web/escape")
	if err := os.RemoveAll(escapePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victimDir, escapePath); err != nil {
		t.Fatal(err)
	}
	_, err = store.RestoreSubpath(t.Context(), scope, safeSHA, "apps/web", nil)
	if err == nil {
		t.Fatal("expected RestoreSubpath to reject symlink escape (P0 #13)")
	}
	if _, statErr := os.Stat(filepath.Join(victimDir, "file.txt")); !os.IsNotExist(statErr) {
		t.Fatal("symlink escape wrote into victim directory!")
	}
	_ = bareDir
}

func TestNormalizeAndValidationRejectUnsafeInputs(t *testing.T) {
	for _, bad := range []string{"foo\nbar", "foo\rbar", "foo bar", "apps/${{ github.sha }}", "../etc"} {
		if _, err := NormalizeRepoPath(bad); err == nil {
			t.Errorf("NormalizeRepoPath(%q) succeeded, want error (P0 #12)", bad)
		}
		if _, err := NormalizeIncludeGlob(bad); err == nil {
			t.Errorf("NormalizeIncludeGlob(%q) succeeded, want error (P0 #12)", bad)
		}
	}
	// Fail-closed on invalid ownedPath (P1 #4).
	if MatchesClosure("apps/web/a.ts", ClosureSpec{Path: "../bad"}) {
		t.Fatal("MatchesClosure must fail closed on invalid ownedPath")
	}
	if got := ClassifyPathOwnership("apps/web/a.ts", "../bad", nil, "", nil); got != OwnershipWorkspace {
		t.Fatalf("ClassifyPathOwnership must fail closed to OwnershipWorkspace, got %q", got)
	}
	// Git argument/flag injection rejection (P1 #9).
	for _, bad := range []string{"-D", "--all", "main..dev", "main:other", "main.lock", "bad branch", "a\nb"} {
		if err := validateGitBranch(bad); err == nil {
			t.Errorf("validateGitBranch(%q) succeeded, want error", bad)
		}
	}
	for _, bad := range []string{"--output=/tmp/x", "HEAD:foo", "a..b", "bad ref"} {
		if err := validateGitRef(bad); err == nil {
			t.Errorf("validateGitRef(%q) succeeded, want error", bad)
		}
	}
	for _, bad := range []string{"", "not-hex", "abc", "--all"} {
		if err := validateCommitSHA(bad); err == nil {
			t.Errorf("validateCommitSHA(%q) succeeded, want error", bad)
		}
	}
	// UTF-8 & control-char sanitization (P2 #10).
	subj := sanitizeCommitSubject("fix\tthing\x01 " + strings.Repeat("é", 150))
	if strings.ContainsAny(subj, "\t\x01\r\n") || len(subj) > 200 || !utf8.ValidString(subj) {
		t.Fatalf("sanitizeCommitSubject produced unsafe/invalid string: len=%d valid=%v %q", len(subj), utf8.ValidString(subj), subj)
	}
}

func TestSyncRemoteThreeDotDiffNoFalseConflict(t *testing.T) {
	remoteURL, bareDir := initBareRemote(t, map[string]string{
		"apps/web/a.txt": "base-a\n",
		"apps/api/b.txt": "base-b\n",
	})
	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-3dot", UID: "uid-3dot"}
	creds := CloneCredentials{RemoteURL: remoteURL}
	if _, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main", Credentials: &creds}); err != nil {
		t.Fatal(err)
	}
	dir, _ := store.CheckoutDir(scope)
	// Commit local change to apps/web/a.txt and leave dirty unrelated edit on apps/web/a.txt.
	writeCheckoutFile(t, dir, "apps/web/a.txt", "local-committed\n")
	if _, err := store.CommitLocal(t.Context(), scope, PublishOptions{Message: "web commit"}); err != nil {
		t.Fatal(err)
	}
	writeCheckoutFile(t, dir, "apps/web/a.txt", "local-dirty\n")
	// Upstream only modifies apps/api/b.txt (NOT apps/web/a.txt).
	pushToBareRemote(t, bareDir, "upstream api", map[string]string{"apps/api/b.txt": "up-b\n"})

	res, err := store.SyncRemote(t.Context(), scope, creds, "main")
	if err != nil {
		t.Fatal(err)
	}
	if res.Conflict {
		t.Fatalf("3-dot diff must NOT report false conflict on apps/web/a.txt: %+v (P1 #2)", res)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "apps/api/b.txt"))
	if string(got) != "up-b\n" {
		t.Fatalf("expected upstream api edit applied, got %q", string(got))
	}
}

func TestDeleteCheckoutCleansMetaDir(t *testing.T) {
	root := t.TempDir()
	store := NewGitFileStore(root)
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-del", UID: "uid-del"}
	if _, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{}); err != nil {
		t.Fatal(err)
	}
	metaDir, err := sourceWorkspaceMetaDir(root, scope)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteCheckout(t.Context(), scope); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(metaDir); !os.IsNotExist(err) {
		t.Fatalf("expected meta dir %s removed by DeleteCheckout, got err=%v (P2 #8)", metaDir, err)
	}
}

type strictProjectLedger struct {
	record LedgerRecord
}

func (l *strictProjectLedger) Read(_ context.Context, scope Scope) (LedgerRecord, error) {
	if strings.TrimSpace(scope.ProjectName) == "" {
		return LedgerRecord{}, errors.New("scope carries no project name")
	}
	return l.record.DeepCopy(), nil
}
func (l *strictProjectLedger) Update(_ context.Context, scope Scope, _ func(*LedgerRecord) (bool, error)) (LedgerRecord, error) {
	if strings.TrimSpace(scope.ProjectName) == "" {
		return LedgerRecord{}, errors.New("scope carries no project name")
	}
	return l.record.DeepCopy(), nil
}

func TestReadClosureDeltaUsesLedgerScopeFromContext(t *testing.T) {
	remoteURL, _ := initBareRemote(t, map[string]string{
		"apps/web/a.txt": "v1\n",
	})
	store := NewGitFileStore(t.TempDir())
	store.AllowFileProtocol = true
	scope := SourceWorkspaceScope{Cluster: "ws1", Name: "sws-delta-l", UID: "uid-dl"}
	creds := CloneCredentials{RemoteURL: remoteURL}
	cs, err := store.EnsureCheckout(t.Context(), scope, CheckoutOptions{Branch: "main", Credentials: &creds})
	if err != nil {
		t.Fatal(err)
	}
	ledger := &strictProjectLedger{
		record: LedgerRecord{
			SourceRevision: 3,
			SourceDeletions: []SourceDeletion{
				{Path: "apps/web/untracked-temp.ts", Revision: 2},
			},
		},
	}
	ctx := ContextWithLedger(t.Context(), ledger)
	ctx = ContextWithLedgerScope(ctx, Scope{
		Cluster:             "ws1",
		ProjectName:         "web",
		ProjectUID:          "uid-web",
		SourceWorkspaceName: scope.Name,
		SourceWorkspaceUID:  scope.UID,
	})
	delta, err := store.ReadClosureDelta(ctx, scope, 1, cs.HeadCommitSHA, ClosureSpec{Path: "apps/web"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(delta.Deleted, "apps/web/untracked-temp.ts") {
		t.Fatalf("expected SourceDeletion from project-scoped ledger in delta.Deleted, got %+v", delta)
	}
}
