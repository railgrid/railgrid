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
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultSourceBranch is the fallback branch for unattached checkouts.
	DefaultSourceBranch = "main"
	// SnapshotCommitAuthorName / Email match code's canonical snapshot format
	// (pkg/addons/code/backend/github/snapshot.go) so generated git bundles
	// pass verifySnapshotCommit without re-encoding.
	SnapshotCommitAuthorName  = "Railgrid Runner"
	SnapshotCommitAuthorEmail = "runner@localhost"

	defaultLogLimit    = 50
	maxLogLimit        = 200
	defaultSearchLimit = 100
	maxSearchLimit     = 500
	maxGitOutputBytes  = 32 << 20
	maxSearchFileBytes = 2 << 20
	maxSnapshotFileCap = 25 << 20
)

// GitFileStore implements GitWorkspace backed by real local git checkouts
// stored under <root>/sourceworkspaces/<cluster>/<name>/<uid>/.
type GitFileStore struct {
	root string
	// AllowFileProtocol permits file:// remotes for local unit tests. Must be
	// false in production.
	AllowFileProtocol bool
	// Now overrides time.Now for deterministic snapshot commit timestamps in
	// tests.
	Now func() time.Time
}

var _ GitWorkspace = (*GitFileStore)(nil)

// NewGitFileStore creates a git-backed SourceWorkspace store rooted at root.
func NewGitFileStore(root string) *GitFileStore {
	return &GitFileStore{
		root: strings.TrimSpace(root),
	}
}

// Root returns the filesystem root used by this store.
func (g *GitFileStore) Root() string {
	if g == nil {
		return ""
	}
	return g.root
}

// CheckoutDir returns the absolute checkout path for scope after validating
// scope segments.
func (g *GitFileStore) CheckoutDir(scope SourceWorkspaceScope) (string, error) {
	if g == nil || strings.TrimSpace(g.root) == "" {
		return "", errors.New("git workspace store is not configured")
	}
	for _, seg := range []string{scope.Cluster, scope.Name, scope.UID} {
		if err := validateScopeSegment(seg); err != nil {
			return "", fmt.Errorf("source workspace scope: %w", err)
		}
	}
	return filepath.Join(g.root, sourceWorkspacesDir, scope.Cluster, scope.Name, scope.UID), nil
}

func (g *GitFileStore) lockScope(scope SourceWorkspaceScope) func() {
	return lockSourceWorkspaceScope(g.root, scope)
}

func (g *GitFileStore) now() time.Time {
	if g != nil && g.Now != nil {
		return g.Now().UTC()
	}
	return time.Now().UTC()
}

// EnsureCheckout ensures a local git checkout exists for scope: initializing an
// unattached repo when opts.Credentials is nil/empty, or performing a shallow
// partial clone (--depth=1 --filter=blob:none) when remote credentials exist.
func (g *GitFileStore) EnsureCheckout(ctx context.Context, scope SourceWorkspaceScope, opts CheckoutOptions) (CheckoutStatus, error) {
	unlock := g.lockScope(scope)
	defer unlock()
	dir, err := g.CheckoutDir(scope)
	if err != nil {
		return CheckoutStatus{}, err
	}
	branch := strings.TrimSpace(opts.Branch)
	if branch == "" {
		branch = DefaultSourceBranch
	}
	if err := validateGitBranch(branch); err != nil {
		return CheckoutStatus{}, err
	}
	hasGit := dirExists(filepath.Join(dir, ".git"))
	hasRemoteCreds := opts.Credentials != nil && strings.TrimSpace(opts.Credentials.RemoteURL) != ""

	if !hasGit {
		if !hasRemoteCreds {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return CheckoutStatus{}, fmt.Errorf("create unattached checkout directory: %w", err)
			}
			if _, _, err := g.runGit(ctx, dir, nil, "init", "-b", branch); err != nil {
				// Fallback for older git versions without init -b.
				if _, _, err2 := g.runGit(ctx, dir, nil, "init"); err2 != nil {
					return CheckoutStatus{}, err
				}
				_, _, _ = g.runGit(ctx, dir, nil, "symbolic-ref", "HEAD", "refs/heads/"+branch)
			}
			if err := g.ensureGitInfoExcludeLocked(dir); err != nil {
				return CheckoutStatus{}, err
			}
			if err := g.configureAuthor(ctx, dir, opts.DefaultAuthorName, opts.DefaultAuthorEmail); err != nil {
				return CheckoutStatus{}, err
			}
			return g.statusLocked(ctx, dir)
		}
		if err := g.cloneShallowLocked(ctx, dir, *opts.Credentials, opts.Branch); err != nil {
			return CheckoutStatus{}, err
		}
		if err := g.ensureGitInfoExcludeLocked(dir); err != nil {
			return CheckoutStatus{}, err
		}
		if err := g.configureAuthor(ctx, dir, opts.DefaultAuthorName, opts.DefaultAuthorEmail); err != nil {
			return CheckoutStatus{}, err
		}
		return g.statusLocked(ctx, dir)
	}

	g.recoverRepoStateLocked(ctx, dir)
	_ = g.ensureGitInfoExcludeLocked(dir)

	if hasRemoteCreds {
		wantRemote := strings.TrimSpace(opts.Credentials.RemoteURL)
		if err := g.validateRemoteURL(wantRemote); err != nil {
			return CheckoutStatus{}, err
		}
		currentRemote, err := g.remoteURL(ctx, dir)
		if err != nil || currentRemote == "" {
			return g.attachRemoteLocked(ctx, dir, *opts.Credentials, opts.Branch)
		}
		if currentRemote != wantRemote {
			safeCurrent := currentRemote
			if u, perr := url.Parse(currentRemote); perr == nil && u.User != nil {
				u.User = nil
				safeCurrent = u.String()
			}
			return CheckoutStatus{}, fmt.Errorf("checkout remote %q does not match requested %q", safeCurrent, wantRemote)
		}
	}
	return g.statusLocked(ctx, dir)
}

func (g *GitFileStore) cloneShallowLocked(ctx context.Context, dir string, creds CloneCredentials, branch string) error {
	remote := strings.TrimSpace(creds.RemoteURL)
	if err := g.validateRemoteURL(remote); err != nil {
		return err
	}
	br := strings.TrimSpace(branch)
	if br != "" {
		if err := validateGitBranch(br); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return fmt.Errorf("create checkout parent directory: %w", err)
	}
	tmpDir, err := os.MkdirTemp(filepath.Dir(dir), ".clone-*")
	if err != nil {
		return fmt.Errorf("create temporary clone directory: %w", err)
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	// Use a non-promisor shallow clone (--depth=50) so Log, ReadAtCommit,
	// RestoreSubpath, ReadClosureDelta, and bundle creation never fail trying
	// to lazily fetch promisor blobs without credentials on private repos.
	args := []string{"clone", "--depth=50", "--single-branch"}
	if br != "" {
		args = append(args, "--branch", br)
	}
	args = append(args, "--", remote, tmpDir)
	if _, stderr, err := g.runGit(ctx, filepath.Dir(dir), &creds, args...); err != nil {
		if g.isUnbornRemoteBranch(ctx, filepath.Dir(dir), creds, remote, br, stderr) {
			initBr := br
			if initBr == "" {
				initBr = DefaultSourceBranch
			}
			if err := g.initUnbornRemoteCheckoutLocked(ctx, dir, remote, initBr); err != nil {
				return err
			}
			return nil
		}
		return fmt.Errorf("clone repository: %w", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.Rename(tmpDir, dir); err != nil {
		return fmt.Errorf("activate cloned checkout: %w", err)
	}
	cleanupTmp = false
	return nil
}

// isUnbornRemoteBranch reports whether a git clone --branch failure occurred
// because the remote repository or target branch has no commits yet.
func (g *GitFileStore) isUnbornRemoteBranch(ctx context.Context, workDir string, creds CloneCredentials, remote, br, stderr string) bool {
	lower := strings.ToLower(stderr)
	if strings.Contains(lower, "remote branch") && strings.Contains(lower, "not found in upstream") {
		return true
	}
	if strings.Contains(lower, "couldn't find remote ref") || strings.Contains(lower, "could not find remote ref") {
		return true
	}
	if br == "" {
		return false
	}
	out, _, err := g.runGit(ctx, workDir, &creds, "ls-remote", "--heads", "--", remote, "refs/heads/"+br)
	return err == nil && strings.TrimSpace(out) == ""
}

// initUnbornRemoteCheckoutLocked initializes dir in place for an unborn/empty
// remote branch, preserving any existing working-tree files.
func (g *GitFileStore) initUnbornRemoteCheckoutLocked(ctx context.Context, dir, remote, branch string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create checkout directory for empty remote: %w", err)
	}
	if !dirExists(filepath.Join(dir, ".git")) {
		if _, _, err := g.runGit(ctx, dir, nil, "init", "-b", branch); err != nil {
			if _, _, err2 := g.runGit(ctx, dir, nil, "init"); err2 != nil {
				return err
			}
			_, _, _ = g.runGit(ctx, dir, nil, "symbolic-ref", "HEAD", "refs/heads/"+branch)
		}
	}
	existing, _ := g.remoteURL(ctx, dir)
	if existing == "" {
		if _, _, err := g.runGit(ctx, dir, nil, "remote", "add", "origin", remote); err != nil {
			return fmt.Errorf("add remote origin: %w", err)
		}
	} else if existing != remote {
		if _, _, err := g.runGit(ctx, dir, nil, "remote", "set-url", "origin", remote); err != nil {
			return fmt.Errorf("update remote origin: %w", err)
		}
	}
	if err := g.ensureGitInfoExcludeLocked(dir); err != nil {
		return err
	}
	return g.configureAuthor(ctx, dir, "", "")
}

// AttachRemote attaches a remote repository to an existing unattached local
// git checkout (used when a repo-less Project invokes set-repository), keeping
// all existing local files intact.
func (g *GitFileStore) AttachRemote(ctx context.Context, scope SourceWorkspaceScope, creds CloneCredentials, branch string) (CheckoutStatus, error) {
	unlock := g.lockScope(scope)
	defer unlock()
	dir, err := g.CheckoutDir(scope)
	if err != nil {
		return CheckoutStatus{}, err
	}
	if !dirExists(filepath.Join(dir, ".git")) {
		if err := g.cloneShallowLocked(ctx, dir, creds, branch); err != nil {
			return CheckoutStatus{}, err
		}
		if err := g.ensureGitInfoExcludeLocked(dir); err != nil {
			return CheckoutStatus{}, err
		}
		if err := g.configureAuthor(ctx, dir, "", ""); err != nil {
			return CheckoutStatus{}, err
		}
		return g.statusLocked(ctx, dir)
	}
	return g.attachRemoteLocked(ctx, dir, creds, branch)
}

func (g *GitFileStore) attachRemoteLocked(ctx context.Context, dir string, creds CloneCredentials, branch string) (CheckoutStatus, error) {
	remote := strings.TrimSpace(creds.RemoteURL)
	if err := g.validateRemoteURL(remote); err != nil {
		return CheckoutStatus{}, err
	}
	existing, _ := g.remoteURL(ctx, dir)
	if existing == "" {
		if _, _, err := g.runGit(ctx, dir, nil, "remote", "add", "origin", remote); err != nil {
			return CheckoutStatus{}, fmt.Errorf("add remote origin: %w", err)
		}
	} else if existing != remote {
		if _, _, err := g.runGit(ctx, dir, nil, "remote", "set-url", "origin", remote); err != nil {
			return CheckoutStatus{}, fmt.Errorf("update remote origin: %w", err)
		}
	}
	br := strings.TrimSpace(branch)
	if br == "" {
		br = g.currentBranch(ctx, dir)
	}
	if br == "" {
		br = DefaultSourceBranch
	}
	if err := validateGitBranch(br); err != nil {
		return CheckoutStatus{}, err
	}
	// Best-effort fetch if remote branch already exists; empty newly-created
	// remotes succeed without upstream commits.
	if _, _, err := g.runGit(ctx, dir, &creds, "fetch", "--depth=50", "--no-tags", "origin", "+refs/heads/"+br+":refs/remotes/origin/"+br); err == nil {
		head, _ := g.headCommitLocked(ctx, dir)
		if head == "" {
			if upstream, uerr := g.revParse(ctx, dir, "refs/remotes/origin/"+br); uerr == nil && upstream != "" {
				// Attach local HEAD to upstream non-destructively: materialize
				// remote files that do not already exist locally so CommitLocal
				// (git add -A) never deletes pre-existing remote files, while
				// preserving every local file intact.
				if err := g.attachUnbornHeadLocked(ctx, dir, &creds, br, upstream); err != nil {
					return CheckoutStatus{}, err
				}
			}
		}
		_, _, _ = g.runGit(ctx, dir, &creds, "branch", "--set-upstream-to=origin/"+br, "--", br)
	}
	_ = g.ensureGitInfoExcludeLocked(dir)
	return g.statusLocked(ctx, dir)
}

// attachUnbornHeadLocked moves an unborn local HEAD to upstream on branch br
// without overwriting any local working-tree file, and materializes every
// remote file absent on disk so subsequent commits do not delete them.
func (g *GitFileStore) attachUnbornHeadLocked(ctx context.Context, dir string, creds *CloneCredentials, br, upstream string) error {
	if _, _, err := g.runGit(ctx, dir, creds, "update-ref", "refs/heads/"+br, upstream); err != nil {
		return fmt.Errorf("update local branch %s: %w", br, err)
	}
	if _, _, err := g.runGit(ctx, dir, creds, "symbolic-ref", "HEAD", "refs/heads/"+br); err != nil {
		return fmt.Errorf("point HEAD to %s: %w", br, err)
	}
	if _, _, err := g.runGit(ctx, dir, creds, "read-tree", upstream); err != nil {
		return fmt.Errorf("load remote tree into index: %w", err)
	}
	remotePaths, err := g.treePathsLocked(ctx, dir, creds, upstream)
	if err != nil {
		return fmt.Errorf("list remote tree paths: %w", err)
	}
	var missing []string
	for _, p := range remotePaths {
		target := filepath.Join(dir, filepath.FromSlash(p))
		if _, statErr := os.Lstat(target); errors.Is(statErr, fs.ErrNotExist) {
			missing = append(missing, p)
		}
	}
	// Check out missing remote files in bounded batches so existing local
	// files are never touched or marked deleted.
	const batchSize = 200
	for i := 0; i < len(missing); i += batchSize {
		end := min(i+batchSize, len(missing))
		args := append([]string{"checkout", upstream, "--"}, missing[i:end]...)
		if _, _, err := g.runGitWithEnv(ctx, dir, creds, []string{"GIT_LITERAL_PATHSPECS=1"}, args...); err != nil {
			return fmt.Errorf("materialize remote files: %w", err)
		}
	}
	return nil
}

// Status returns the working tree, index, HEAD, upstream, and conflict state.
func (g *GitFileStore) Status(ctx context.Context, scope SourceWorkspaceScope) (GitStatus, error) {
	unlock := g.lockScope(scope)
	defer unlock()
	dir, err := g.CheckoutDir(scope)
	if err != nil {
		return GitStatus{}, err
	}
	cs, err := g.statusLocked(ctx, dir)
	if err != nil {
		return GitStatus{}, err
	}
	staged, err := g.stagedPathsLocked(ctx, dir)
	if err != nil {
		return GitStatus{}, err
	}
	conflicts, err := g.conflictPathsLocked(ctx, dir)
	if err != nil {
		return GitStatus{}, err
	}
	return GitStatus{
		Attached:          cs.Attached,
		Branch:            cs.Branch,
		HeadCommitSHA:     cs.HeadCommitSHA,
		UpstreamCommitSHA: cs.UpstreamCommitSHA,
		DirtyPaths:        cs.DirtyPaths,
		StagedPaths:       staged,
		ConflictPaths:     conflicts,
	}, nil
}

func (g *GitFileStore) statusLocked(ctx context.Context, dir string) (CheckoutStatus, error) {
	if !dirExists(filepath.Join(dir, ".git")) {
		return CheckoutStatus{}, fmt.Errorf("checkout %q is not initialized", dir)
	}
	remote, _ := g.remoteURL(ctx, dir)
	branch := g.currentBranch(ctx, dir)
	head, _ := g.headCommitLocked(ctx, dir)
	upstream := ""
	if branch != "" {
		upstream, _ = g.revParse(ctx, dir, "refs/remotes/origin/"+branch)
	}
	dirty, err := g.dirtyPathsLocked(ctx, dir)
	if err != nil {
		return CheckoutStatus{}, err
	}
	return CheckoutStatus{
		Attached:          remote != "",
		Branch:            branch,
		HeadCommitSHA:     head,
		UpstreamCommitSHA: upstream,
		DirtyPaths:        dirty,
	}, nil
}

// SyncRemote fetches upstream changes for branch and fast-forwards or rebases
// when clean. When local and upstream changes overlap on the same path, it
// aborts the rebase cleanly without overwriting local files and returns
// SyncResult{Conflict: true, ConflictPaths: [...]}.
func (g *GitFileStore) SyncRemote(ctx context.Context, scope SourceWorkspaceScope, creds CloneCredentials, branch string) (SyncResult, error) {
	unlock := g.lockScope(scope)
	defer unlock()
	dir, err := g.CheckoutDir(scope)
	if err != nil {
		return SyncResult{}, err
	}
	if !dirExists(filepath.Join(dir, ".git")) {
		return SyncResult{}, errors.New("checkout is not initialized")
	}
	g.recoverRepoStateLocked(ctx, dir)
	_ = g.ensureGitInfoExcludeLocked(dir)
	br := strings.TrimSpace(branch)
	if br == "" {
		br = g.currentBranch(ctx, dir)
	}
	if br == "" {
		br = DefaultSourceBranch
	}
	if err := validateGitBranch(br); err != nil {
		return SyncResult{}, err
	}
	oldHead, _ := g.headCommitLocked(ctx, dir)
	remote := strings.TrimSpace(creds.RemoteURL)
	if err := g.validateRemoteURL(remote); err != nil {
		return SyncResult{}, err
	}
	if existing, _ := g.remoteURL(ctx, dir); existing == "" {
		if _, _, err := g.runGit(ctx, dir, nil, "remote", "add", "origin", remote); err != nil {
			return SyncResult{}, err
		}
	} else if existing != remote {
		if _, _, err := g.runGit(ctx, dir, nil, "remote", "set-url", "origin", remote); err != nil {
			return SyncResult{}, err
		}
	}
	// Fetch remote branch tip. Treat an unborn/missing remote branch gracefully
	// so brand-new empty repositories don't trap SourceWorkspace in Error.
	if _, stderr, err := g.runGit(ctx, dir, &creds, "fetch", "--no-tags", "origin", "+refs/heads/"+br+":refs/remotes/origin/"+br); err != nil {
		if strings.Contains(strings.ToLower(stderr), "couldn't find remote ref") ||
			strings.Contains(strings.ToLower(stderr), "could not find remote ref") {
			return SyncResult{HeadCommitSHA: oldHead}, nil
		}
		return SyncResult{}, fmt.Errorf("fetch origin/%s: %w", br, err)
	}
	upstream, err := g.revParse(ctx, dir, "refs/remotes/origin/"+br)
	if err != nil || upstream == "" {
		return SyncResult{HeadCommitSHA: oldHead}, nil
	}
	if oldHead == "" {
		// No local commits yet; move HEAD to remote non-destructively when
		// dirty files do not conflict with upstream paths.
		dirty, _ := g.dirtyPathsLocked(ctx, dir)
		if len(dirty) == 0 {
			if _, _, err := g.runGit(ctx, dir, &creds, "checkout", "-B", br, upstream); err != nil {
				return SyncResult{}, err
			}
			changed, _ := g.treePathsLocked(ctx, dir, &creds, upstream)
			return SyncResult{Updated: true, HeadCommitSHA: upstream, UpstreamCommitSHA: upstream, ChangedPaths: changed}, nil
		}
		remotePaths, _ := g.treePathsLocked(ctx, dir, &creds, upstream)
		conflicts := intersectSorted(dirty, remotePaths)
		if len(conflicts) > 0 {
			return SyncResult{HeadCommitSHA: oldHead, UpstreamCommitSHA: upstream, Conflict: true, ConflictPaths: conflicts}, nil
		}
		if err := g.attachUnbornHeadLocked(ctx, dir, &creds, br, upstream); err != nil {
			return SyncResult{}, err
		}
		return SyncResult{Updated: true, HeadCommitSHA: upstream, UpstreamCommitSHA: upstream, ChangedPaths: remotePaths}, nil
	}
	if oldHead == upstream {
		return SyncResult{HeadCommitSHA: oldHead, UpstreamCommitSHA: upstream}, nil
	}

	// Ensure we have enough history to compute merge-base/conflicts on shallow repos.
	if _, _, err := g.runGit(ctx, dir, &creds, "merge-base", oldHead, upstream); err != nil {
		_, _, _ = g.runGit(ctx, dir, &creds, "fetch", "--unshallow", "--no-tags", "origin", "+refs/heads/"+br+":refs/remotes/origin/"+br)
	}

	// Fast-forward check: if oldHead is an ancestor of upstream.
	_, _, ffErr := g.runGit(ctx, dir, &creds, "merge-base", "--is-ancestor", oldHead, upstream)
	upstreamChanged, _ := g.diffNameOnlyThreeDotLocked(ctx, dir, &creds, oldHead, upstream)
	dirty, _ := g.dirtyPathsLocked(ctx, dir)

	if len(dirty) > 0 {
		if conflicts := intersectSorted(dirty, upstreamChanged); len(conflicts) > 0 {
			return SyncResult{
				HeadCommitSHA:     oldHead,
				UpstreamCommitSHA: upstream,
				Conflict:          true,
				ConflictPaths:     conflicts,
			}, nil
		}
	}

	if ffErr == nil {
		// Clean fast-forward. Stash untracked/dirty non-conflicting files if present.
		stashed := false
		if len(dirty) > 0 {
			if _, _, err := g.runGit(ctx, dir, &creds, "stash", "push", "--include-untracked", "-m", "railgrid-sync"); err != nil {
				return SyncResult{}, fmt.Errorf("stash local changes before fast-forward: %w", err)
			}
			stashed = true
		}
		_, _, mergeErr := g.runGit(ctx, dir, &creds, "merge", "--ff-only", upstream)
		if stashed {
			if _, _, popErr := g.runGit(ctx, dir, &creds, "stash", "pop"); popErr != nil {
				conflicts, _ := g.conflictPathsLocked(ctx, dir)
				if len(conflicts) == 0 {
					conflicts = intersectSorted(dirty, upstreamChanged)
				}
				// Roll HEAD back to oldHead before restoring the stashed local edits.
				if _, _, resetErr := g.runGit(ctx, dir, &creds, "reset", "--hard", oldHead); resetErr != nil {
					return SyncResult{}, fmt.Errorf("rollback fast-forward after stash pop conflict (stash retained): %w", resetErr)
				}
				if _, _, applyErr := g.runGit(ctx, dir, &creds, "stash", "apply", "--index"); applyErr != nil {
					return SyncResult{}, fmt.Errorf("restore stashed local changes after conflict (stash retained): %w", applyErr)
				}
				// Drop stash only after verified restore onto oldHead.
				_, _, _ = g.runGit(ctx, dir, &creds, "stash", "drop")
				return SyncResult{
					HeadCommitSHA:     oldHead,
					UpstreamCommitSHA: upstream,
					Conflict:          true,
					ConflictPaths:     conflicts,
				}, nil
			}
		}
		if mergeErr != nil {
			return SyncResult{}, fmt.Errorf("fast-forward %s: %w", br, mergeErr)
		}
		return SyncResult{
			Updated:           true,
			HeadCommitSHA:     upstream,
			UpstreamCommitSHA: upstream,
			ChangedPaths:      upstreamChanged,
		}, nil
	}

	// Upstream is already an ancestor of local HEAD (we are strictly ahead).
	if _, _, aheadErr := g.runGit(ctx, dir, &creds, "merge-base", "--is-ancestor", upstream, oldHead); aheadErr == nil {
		return SyncResult{
			Updated:           false,
			HeadCommitSHA:     oldHead,
			UpstreamCommitSHA: upstream,
		}, nil
	}

	// Diverged: attempt rebase onto upstream. On conflict, abort cleanly and
	// return ConflictPaths without overwriting local work.
	rebaseArgs := []string{"rebase"}
	if len(dirty) > 0 {
		rebaseArgs = append(rebaseArgs, "--autostash")
	}
	rebaseArgs = append(rebaseArgs, upstream)
	if _, _, err := g.runGit(ctx, dir, &creds, rebaseArgs...); err != nil {
		conflicts, _ := g.conflictPathsLocked(ctx, dir)
		if len(conflicts) == 0 {
			localChanged, _ := g.diffNameOnlyThreeDotLocked(ctx, dir, &creds, upstream, oldHead)
			conflicts = intersectSorted(append(append([]string(nil), localChanged...), dirty...), upstreamChanged)
		}
		_, _, _ = g.runGit(ctx, dir, &creds, "rebase", "--abort")
		return SyncResult{
			HeadCommitSHA:     oldHead,
			UpstreamCommitSHA: upstream,
			Conflict:          true,
			ConflictPaths:     conflicts,
		}, nil
	}
	newHead, _ := g.headCommitLocked(ctx, dir)
	changed, _ := g.diffNameOnlyThreeDotLocked(ctx, dir, &creds, oldHead, newHead)
	return SyncResult{
		Updated:           newHead != oldHead,
		HeadCommitSHA:     newHead,
		UpstreamCommitSHA: upstream,
		ChangedPaths:      changed,
	}, nil
}

const (
	// maxCommitChunkBytes targets ~14 MiB of working-tree bytes per commit so
	// large multi-file uploads stay comfortably below code's 25 MiB bundle cap.
	maxCommitChunkBytes = int64(14 << 20)
	// maxSnapshotBundleBytes is the hard client-side ceiling before splitting a
	// multi-file chunk smaller (code rejects bundles over 25 MiB).
	maxSnapshotBundleBytes = int64(24 << 20)
)

type dirtyEntry struct {
	paths []string
	bytes int64
}

func (g *GitFileStore) dirtyEntriesLocked(ctx context.Context, dir string) ([]dirtyEntry, int64, error) {
	out, _, err := g.runGit(ctx, dir, nil, "status", "--porcelain=v1", "-z", "-uall")
	if err != nil {
		return nil, 0, err
	}
	var (
		entries    []dirtyEntry
		totalBytes int64
	)
	tokens := strings.Split(out, "\x00")
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if len(tok) < 4 {
			continue
		}
		xy := tok[:2]
		p := tok[3:]
		e := dirtyEntry{}
		if p != "" {
			e.paths = append(e.paths, p)
		}
		if strings.ContainsAny(xy, "RC") && i+1 < len(tokens) {
			i++
			if tokens[i] != "" {
				e.paths = append(e.paths, tokens[i])
			}
		}
		if len(e.paths) == 0 {
			continue
		}
		for _, ep := range e.paths {
			if info, statErr := os.Lstat(filepath.Join(dir, ep)); statErr == nil && !info.IsDir() {
				e.bytes += info.Size()
			}
		}
		totalBytes += e.bytes
		entries = append(entries, e)
	}
	return entries, totalBytes, nil
}

func selectDirtyChunk(entries []dirtyEntry, limit int64, maxEntries int) ([]string, int) {
	if len(entries) == 0 {
		return nil, 0
	}
	seen := map[string]struct{}{}
	var used int64
	taken := 0
	for _, e := range entries {
		if taken > 0 && (used+e.bytes > limit || (maxEntries > 0 && taken >= maxEntries)) {
			break
		}
		for _, p := range e.paths {
			seen[p] = struct{}{}
		}
		used += e.bytes
		taken++
	}
	return sortedKeys(seen), len(entries) - taken
}

func (g *GitFileStore) stagePathsBatchedLocked(ctx context.Context, dir string, paths []string) error {
	const batchSize = 200
	for i := 0; i < len(paths); i += batchSize {
		end := i + batchSize
		if end > len(paths) {
			end = len(paths)
		}
		args := append([]string{"add", "-A", "--"}, paths[i:end]...)
		if _, _, err := g.runGitWithEnv(ctx, dir, nil, []string{"GIT_LITERAL_PATHSPECS=1"}, args...); err != nil {
			return fmt.Errorf("stage chunk paths: %w", err)
		}
	}
	return nil
}

func (g *GitFileStore) resetCommitAndIndexLocked(ctx context.Context, dir, prevHead string) {
	if prevHead == "" {
		_, _, _ = g.runGit(ctx, dir, nil, "update-ref", "-d", "HEAD")
		_, _, _ = g.runGit(ctx, dir, nil, "read-tree", "--empty")
		return
	}
	_, _, _ = g.runGit(ctx, dir, nil, "reset", "--mixed", prevHead)
}

// CommitLocal stages the requested paths (or all dirty paths when empty),
// commits with canonical Railgrid Runner metadata (single parent, UTC +0000),
// and when a base commit exists produces a git bundle suitable for code's
// stage-snapshot and publish-snapshot verbs. Large dirty trees (>14 MiB) are
// committed in chunks with HasMore=true so each bundle stays under code's
// 25 MiB bundle ceiling.
func (g *GitFileStore) CommitLocal(ctx context.Context, scope SourceWorkspaceScope, opts PublishOptions) (PublishResult, error) {
	unlock := g.lockScope(scope)
	defer unlock()
	dir, err := g.CheckoutDir(scope)
	if err != nil {
		return PublishResult{}, err
	}
	if !dirExists(filepath.Join(dir, ".git")) {
		return PublishResult{}, errors.New("checkout is not initialized")
	}
	g.recoverRepoStateLocked(ctx, dir)
	_ = g.ensureGitInfoExcludeLocked(dir)
	baseSHA, _ := g.headCommitLocked(ctx, dir)
	expectedHead := strings.TrimSpace(opts.ExpectedHead)
	if expectedHead != "" {
		if err := validateCommitSHA(expectedHead); err != nil {
			return PublishResult{}, err
		}
	}
	var (
		chunkEntries []dirtyEntry
		chunkMode    bool
		chunkLimit   = maxCommitChunkBytes
		maxEntries   int
		hasMore      bool
	)
	entries, totalBytes, derr := g.dirtyEntriesLocked(ctx, dir)
	if derr == nil && totalBytes > maxCommitChunkBytes && len(entries) > 1 {
		chunkEntries = entries
		chunkMode = true
		selected, remaining := selectDirtyChunk(chunkEntries, chunkLimit, 0)
		maxEntries = len(chunkEntries) - remaining
		if err := g.stagePathsBatchedLocked(ctx, dir, selected); err != nil {
			return PublishResult{}, err
		}
		hasMore = remaining > 0
	} else {
		if _, _, err := g.runGit(ctx, dir, nil, "add", "-A"); err != nil {
			return PublishResult{}, fmt.Errorf("stage workspace changes: %w", err)
		}
	}

	authorName := strings.TrimSpace(opts.AuthorName)
	if authorName == "" {
		authorName = SnapshotCommitAuthorName
	}
	authorEmail := strings.TrimSpace(opts.AuthorEmail)
	if authorEmail == "" {
		authorEmail = SnapshotCommitAuthorEmail
	}
	message := sanitizeCommitSubject(opts.Message)
	authorIdentity := authorName + " <" + authorEmail + ">"
	isPRMode := strings.TrimSpace(opts.PublishMode) == "pullRequest"
	targetBranch := strings.TrimSpace(opts.TargetBranch)
	stamp := fmt.Sprintf("%d +0000", g.now().Unix())
	extraEnv := []string{
		"GIT_AUTHOR_NAME=" + authorName,
		"GIT_AUTHOR_EMAIL=" + authorEmail,
		"GIT_AUTHOR_DATE=" + stamp,
		"GIT_COMMITTER_NAME=" + authorName,
		"GIT_COMMITTER_EMAIL=" + authorEmail,
		"GIT_COMMITTER_DATE=" + stamp,
	}

	// Ensure a remote target base commit (for example a PR branch head after
	// replica switch/fresh clone) is fetched locally before building a snapshot.
	ensureBaseAvailable := func(base string) error {
		if base == "" {
			return nil
		}
		if _, _, err := g.runGit(ctx, dir, nil, "cat-file", "-e", base+"^{commit}"); err == nil {
			return nil
		}
		if isPRMode && opts.Credentials != nil && targetBranch != "" {
			if err := validateGitBranch(targetBranch); err != nil {
				return err
			}
			_, _, _ = g.runGit(ctx, dir, opts.Credentials, "fetch", "--no-tags", "origin", "+refs/heads/"+targetBranch+":refs/remotes/origin/"+targetBranch)
			if _, _, err := g.runGit(ctx, dir, nil, "cat-file", "-e", base+"^{commit}"); err == nil {
				return nil
			}
		}
		return nil
	}
	anchorPRRef := func(commitSHA string) {
		if !isPRMode || commitSHA == "" {
			return
		}
		if targetBranch != "" && validateGitBranch(targetBranch) == nil {
			_, _, _ = g.runGit(ctx, dir, nil, "update-ref", "refs/remotes/origin/"+targetBranch, commitSHA)
		} else {
			_, _, _ = g.runGit(ctx, dir, nil, "update-ref", "refs/railgrid/pr-head", commitSHA)
		}
	}

	staged, err := g.stagedPathsLocked(ctx, dir)
	if err != nil {
		return PublishResult{}, err
	}
	if len(staged) == 0 && !opts.AllowEmptyPush {
		head, _ := g.headCommitLocked(ctx, dir)
		if head == "" {
			return PublishResult{}, nil
		}
		tree, _ := g.revParse(ctx, dir, head+"^{tree}")
		subject := ""
		if validateCommitSHA(head) == nil {
			subject, _, _ = g.runGit(ctx, dir, nil, "log", "-1", "--format=%s", head, "--")
		}
		subject = sanitizeCommitSubject(subject)
		if expectedHead != "" && head != expectedHead {
			_ = ensureBaseAvailable(expectedHead)
			if isPRMode {
				// If the PR branch already holds this exact tree, do not emit a
				// redundant commit/bundle; return expectedHead so callers can
				// still run PR-creation recovery cleanly.
				if expectedTree, terr := g.revParse(ctx, dir, expectedHead+"^{tree}"); terr == nil && expectedTree == tree {
					anchorPRRef(expectedHead)
					return PublishResult{
						CommitSHA:     expectedHead,
						TreeSHA:       tree,
						BaseCommitSHA: expectedHead,
						Message:       subject,
					}, nil
				}
			}
			resetHead := !isPRMode || g.singleParentEqualsLocked(ctx, dir, head, expectedHead)
			canonical, cerr := g.ensureCanonicalCommitLocked(ctx, dir, head, tree, expectedHead, subject, authorIdentity, extraEnv, resetHead)
			if cerr != nil {
				return PublishResult{}, cerr
			}
			if isPRMode {
				anchorPRRef(canonical)
			}
			bundle, berr := g.createSnapshotBundleLocked(ctx, dir, expectedHead, canonical)
			if berr != nil {
				return PublishResult{}, berr
			}
			return PublishResult{
				CommitSHA:     canonical,
				TreeSHA:       tree,
				BaseCommitSHA: expectedHead,
				Message:       subject,
				Bundle:        bundle,
			}, nil
		}
		if expectedHead == "" && opts.Branch != "" {
			// Unborn remote branch with an existing local commit(s): squash to
			// a single canonical root commit and emit a prerequisite-free bundle.
			canonical, cerr := g.ensureCanonicalCommitLocked(ctx, dir, head, tree, "", subject, authorIdentity, extraEnv, true)
			if cerr != nil {
				return PublishResult{}, cerr
			}
			bundle, berr := g.createSnapshotBundleLocked(ctx, dir, "", canonical)
			if berr != nil {
				return PublishResult{}, berr
			}
			return PublishResult{
				CommitSHA:     canonical,
				TreeSHA:       tree,
				BaseCommitSHA: "",
				Message:       subject,
				Bundle:        bundle,
			}, nil
		}
		return PublishResult{CommitSHA: head, TreeSHA: tree, BaseCommitSHA: baseSHA}, nil
	}

	for {
		commitArgs := []string{"commit", "--no-verify"}
		if len(staged) == 0 && opts.AllowEmptyPush {
			commitArgs = append(commitArgs, "--allow-empty")
		}
		commitArgs = append(commitArgs, "-m", message)
		if _, _, err := g.runGitWithEnv(ctx, dir, nil, extraEnv, commitArgs...); err != nil {
			return PublishResult{}, fmt.Errorf("commit workspace changes: %w", err)
		}
		commitSHA, err := g.headCommitLocked(ctx, dir)
		if err != nil {
			return PublishResult{}, err
		}
		treeSHA, err := g.revParse(ctx, dir, commitSHA+"^{tree}")
		if err != nil {
			return PublishResult{}, err
		}

		// Determine the target base commit the remote expects this single
		// canonical snapshot commit to be parented on. For attached remotes with
		// an unborn branch (opts.Branch != "" && expectedHead == ""), keep
		// targetBase empty so multiple local edits squash to one root commit.
		targetBase := expectedHead
		if targetBase == "" && strings.TrimSpace(opts.Branch) == "" {
			targetBase = baseSHA
		}
		if targetBase == commitSHA {
			return PublishResult{CommitSHA: commitSHA, TreeSHA: treeSHA, BaseCommitSHA: targetBase, Message: message}, nil
		}
		_ = ensureBaseAvailable(targetBase)
		resetHead := !isPRMode || targetBase == "" || g.singleParentEqualsLocked(ctx, dir, commitSHA, targetBase)
		canonical, err := g.ensureCanonicalCommitLocked(ctx, dir, commitSHA, treeSHA, targetBase, message, authorIdentity, extraEnv, resetHead)
		if err != nil {
			return PublishResult{}, err
		}
		bundle, err := g.createSnapshotBundleLocked(ctx, dir, targetBase, canonical)
		if err != nil {
			return PublishResult{}, err
		}
		if chunkMode && int64(len(bundle)) > maxSnapshotBundleBytes && maxEntries > 1 {
			// Bundle exceeded code's ceiling (e.g. incompressible/delta overhead):
			// undo commit+index and retry with a smaller chunk of whole entries.
			g.resetCommitAndIndexLocked(ctx, dir, baseSHA)
			chunkLimit /= 2
			if chunkLimit < 1 {
				chunkLimit = 1
			}
			halfEntries := maxEntries / 2
			if halfEntries < 1 {
				halfEntries = 1
			}
			selected, remaining := selectDirtyChunk(chunkEntries, chunkLimit, halfEntries)
			maxEntries = len(chunkEntries) - remaining
			if err := g.stagePathsBatchedLocked(ctx, dir, selected); err != nil {
				return PublishResult{}, err
			}
			staged, err = g.stagedPathsLocked(ctx, dir)
			if err != nil {
				return PublishResult{}, err
			}
			hasMore = remaining > 0
			continue
		}
		if isPRMode {
			anchorPRRef(canonical)
		}
		if hasMore {
			if rem, rerr := g.dirtyPathsLocked(ctx, dir); rerr == nil {
				hasMore = len(rem) > 0
			}
		}
		return PublishResult{
			CommitSHA:     canonical,
			TreeSHA:       treeSHA,
			BaseCommitSHA: targetBase,
			Message:       message,
			Bundle:        bundle,
			HasMore:       hasMore,
		}, nil
	}
}

func (g *GitFileStore) singleParentEqualsLocked(ctx context.Context, dir, commitSHA, targetBase string) bool {
	parentsOut, _, err := g.runGit(ctx, dir, nil, "show", "-s", "--format=%P", commitSHA)
	if err != nil {
		return false
	}
	parents := strings.Fields(strings.TrimSpace(parentsOut))
	return len(parents) == 1 && parents[0] == targetBase
}

// isCanonicalSnapshotCommitLocked verifies raw commit headers match code's
// verifySnapshotCommit contract exactly (tree, parent count/value,
// author==committer, "<identity> <unix> +0000", and single-line message+"\n").
func (g *GitFileStore) isCanonicalSnapshotCommitLocked(ctx context.Context, dir, headSHA, treeSHA, targetBase, message, identity string) bool {
	raw, _, err := g.runGitBytes(ctx, dir, nil, "cat-file", "commit", headSHA)
	if err != nil {
		return false
	}
	headers, body, ok := strings.Cut(string(raw), "\n\n")
	if !ok || body != message+"\n" {
		return false
	}
	lines := strings.Split(headers, "\n")
	var authorIdx int
	if targetBase == "" {
		if len(lines) != 3 || lines[0] != "tree "+treeSHA {
			return false
		}
		authorIdx = 1
	} else {
		if len(lines) != 4 || lines[0] != "tree "+treeSHA || lines[1] != "parent "+targetBase {
			return false
		}
		authorIdx = 2
	}
	author, ok := strings.CutPrefix(lines[authorIdx], "author ")
	if !ok {
		return false
	}
	committer, ok := strings.CutPrefix(lines[authorIdx+1], "committer ")
	if !ok || committer != author {
		return false
	}
	stamp, ok := strings.CutPrefix(author, identity+" ")
	if !ok {
		return false
	}
	seconds, zone, ok := strings.Cut(stamp, " ")
	if !ok || zone != "+0000" {
		return false
	}
	unix, err := strconv.ParseInt(seconds, 10, 64)
	return err == nil && strconv.FormatInt(unix, 10) == seconds
}

// ensureCanonicalCommitLocked guarantees the returned commit SHA is a single
// canonical commit whose parent is exactly targetBase (or parent-less root
// when targetBase is empty), rewriting via commit-tree when headers, message,
// or parent structure do not match verifySnapshotCommit. When resetHead is
// false (used in pullRequest mode when targetBase is on a different lineage),
// local HEAD is left untouched on the base-tracking branch.
func (g *GitFileStore) ensureCanonicalCommitLocked(ctx context.Context, dir, headSHA, treeSHA, targetBase, message, identity string, extraEnv []string, resetHead bool) (string, error) {
	if g.isCanonicalSnapshotCommitLocked(ctx, dir, headSHA, treeSHA, targetBase, message, identity) {
		return headSHA, nil
	}
	args := []string{"commit-tree", treeSHA}
	if targetBase != "" {
		if _, _, err := g.runGit(ctx, dir, nil, "cat-file", "-e", targetBase+"^{commit}"); err != nil {
			return "", fmt.Errorf("target base commit %s unavailable locally: %w", targetBase, err)
		}
		args = append(args, "-p", targetBase)
	}
	args = append(args, "-m", message)
	newSHA, _, err := g.runGitWithEnv(ctx, dir, nil, extraEnv, args...)
	if err != nil {
		return "", fmt.Errorf("squash unpushed commits onto %s: %w", targetBase, err)
	}
	newSHA = strings.TrimSpace(newSHA)
	if resetHead {
		if _, _, err := g.runGit(ctx, dir, nil, "reset", "--soft", newSHA); err != nil {
			return "", fmt.Errorf("move HEAD to squashed commit %s: %w", newSHA, err)
		}
	}
	return newSHA, nil
}

// createSnapshotBundleLocked packages baseSHA..commitSHA (or the full root
// commit when baseSHA is empty) with the single head ref refs/heads/runner-result
// expected by code's VerifySnapshot.
func (g *GitFileStore) createSnapshotBundleLocked(ctx context.Context, dir, baseSHA, commitSHA string) ([]byte, error) {
	const runnerRef = "refs/heads/runner-result"
	if _, _, err := g.runGit(ctx, dir, nil, "update-ref", runnerRef, commitSHA); err != nil {
		return nil, fmt.Errorf("prepare snapshot ref: %w", err)
	}
	defer func() {
		_, _, _ = g.runGit(ctx, dir, nil, "update-ref", "-d", runnerRef)
	}()
	tmp, err := os.CreateTemp("", "sws-bundle-*.bundle")
	if err != nil {
		return nil, err
	}
	bundlePath := tmp.Name()
	_ = tmp.Close()
	defer func() { _ = os.Remove(bundlePath) }()

	args := []string{"bundle", "create", bundlePath, runnerRef}
	if baseSHA != "" {
		args = append(args, "^"+baseSHA)
	}
	if _, _, err := g.runGit(ctx, dir, nil, args...); err != nil {
		return nil, fmt.Errorf("create snapshot bundle: %w", err)
	}
	data, err := os.ReadFile(bundlePath)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// HeadCommit implements HistoryReader.
func (g *GitFileStore) HeadCommit(ctx context.Context, scope SourceWorkspaceScope) (string, error) {
	unlock := g.lockScope(scope)
	defer unlock()
	dir, err := g.CheckoutDir(scope)
	if err != nil {
		return "", err
	}
	return g.headCommitLocked(ctx, dir)
}

func (g *GitFileStore) headCommitLocked(ctx context.Context, dir string) (string, error) {
	if !dirExists(filepath.Join(dir, ".git")) {
		return "", nil
	}
	sha, err := g.revParse(ctx, dir, "HEAD")
	if err != nil {
		// Unborn branch has no HEAD commit yet.
		return "", nil
	}
	return sha, nil
}

// Log implements HistoryReader: returns path-scoped git history touching
// opts.ClosurePaths (or repo-wide history when empty).
func (g *GitFileStore) Log(ctx context.Context, scope SourceWorkspaceScope, opts LogOptions) ([]CommitSummary, error) {
	unlock := g.lockScope(scope)
	defer unlock()
	dir, err := g.CheckoutDir(scope)
	if err != nil {
		return nil, err
	}
	head, _ := g.headCommitLocked(ctx, dir)
	if head == "" {
		return nil, nil
	}
	limit := boundedPositive(opts.Limit, defaultLogLimit, maxLogLimit)
	ref := strings.TrimSpace(opts.Ref)
	if ref == "" {
		ref = "HEAD"
	} else if err := validateGitRef(ref); err != nil {
		return nil, err
	}
	const recordSep = "\x1e"
	const fieldSep = "\x1f"
	format := recordSep + "%H" + fieldSep + "%h" + fieldSep + "%s" + fieldSep + "%an" + fieldSep + "%ae" + fieldSep + "%aI" + fieldSep + "%P"
	args := []string{"log", "-n", strconv.Itoa(limit), "--format=" + format, "--name-only", ref, "--"}
	pathspecs, err := normalizePathspecs(opts.ClosurePaths)
	if err != nil {
		return nil, err
	}
	if len(pathspecs) > 0 {
		args = append(args, pathspecs...)
	}
	stdout, _, err := g.runGit(ctx, dir, nil, args...)
	if err != nil {
		return nil, fmt.Errorf("git log: %w", err)
	}
	var out []CommitSummary
	for _, chunk := range strings.Split(stdout, recordSep) {
		chunk = strings.TrimLeft(chunk, "\n")
		if strings.TrimSpace(chunk) == "" {
			continue
		}
		lines := strings.Split(chunk, "\n")
		fields := strings.Split(lines[0], fieldSep)
		if len(fields) < 7 {
			continue
		}
		summary := CommitSummary{
			SHA:      strings.TrimSpace(fields[0]),
			ShortSHA: strings.TrimSpace(fields[1]),
			Subject:  fields[2],
			Author:   fields[3],
			Email:    fields[4],
		}
		if t, err := time.Parse(time.RFC3339, strings.TrimSpace(fields[5])); err == nil {
			summary.AuthoredAt = t.UTC()
		}
		if p := strings.Fields(fields[6]); len(p) > 0 {
			summary.Parents = p
		}
		for _, line := range lines[1:] {
			p := strings.TrimSpace(line)
			if p != "" {
				summary.Paths = append(summary.Paths, p)
			}
		}
		out = append(out, summary)
	}
	return out, nil
}

// ReadAtCommit implements HistoryReader.
func (g *GitFileStore) ReadAtCommit(ctx context.Context, scope SourceWorkspaceScope, commitSHA, relPath string) ([]byte, error) {
	unlock := g.lockScope(scope)
	defer unlock()
	dir, err := g.CheckoutDir(scope)
	if err != nil {
		return nil, err
	}
	commitSHA = strings.TrimSpace(commitSHA)
	if err := validateCommitSHA(commitSHA); err != nil {
		return nil, err
	}
	clean, err := NormalizeRepoPath(relPath)
	if err != nil || clean == "." {
		return nil, fmt.Errorf("invalid file path %q", relPath)
	}
	stdout, _, err := g.runGitBytes(ctx, dir, nil, "show", commitSHA+":"+clean)
	if err != nil {
		return nil, fmt.Errorf("read %q at %s: %w", clean, commitSHA, err)
	}
	return stdout, nil
}

// ListTreeAtCommit implements HistoryReader.
func (g *GitFileStore) ListTreeAtCommit(ctx context.Context, scope SourceWorkspaceScope, commitSHA, pathPrefix string) ([]FileInfo, error) {
	unlock := g.lockScope(scope)
	defer unlock()
	dir, err := g.CheckoutDir(scope)
	if err != nil {
		return nil, err
	}
	commitSHA = strings.TrimSpace(commitSHA)
	if commitSHA == "" {
		commitSHA = "HEAD"
	} else if commitSHA != "HEAD" {
		if err := validateCommitSHA(commitSHA); err != nil {
			return nil, err
		}
	}
	prefix, err := NormalizeRepoPath(pathPrefix)
	if err != nil {
		return nil, err
	}
	args := []string{"ls-tree", "-r", "-l", "-z", commitSHA}
	if prefix != "." {
		args = append(args, "--", prefix)
	}
	stdout, _, err := g.runGit(ctx, dir, nil, args...)
	if err != nil {
		return nil, fmt.Errorf("list tree at %s: %w", commitSHA, err)
	}
	var out []FileInfo
	for _, entry := range strings.Split(stdout, "\x00") {
		if entry == "" {
			continue
		}
		meta, filePath, ok := strings.Cut(entry, "\t")
		if !ok {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) < 4 || fields[1] != "blob" {
			continue
		}
		var size int64
		if fields[3] != "-" {
			size, _ = strconv.ParseInt(fields[3], 10, 64)
		}
		out = append(out, FileInfo{Path: filePath, Size: size})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// RestoreSubpath implements HistoryReader: replaces ONLY files under ownedPath
// from commitSHA, leaving sibling apps and paths outside ownedPath untouched.
func (g *GitFileStore) RestoreSubpath(ctx context.Context, scope SourceWorkspaceScope, commitSHA, ownedPath string, preservePaths []string) (ReplaceTreeResult, error) {
	unlock := g.lockScope(scope)
	defer unlock()
	dir, err := g.CheckoutDir(scope)
	if err != nil {
		return ReplaceTreeResult{}, err
	}
	if !dirExists(filepath.Join(dir, ".git")) {
		return ReplaceTreeResult{}, errors.New("checkout is not initialized")
	}
	g.recoverRepoStateLocked(ctx, dir)
	commitSHA = strings.TrimSpace(commitSHA)
	if err := validateCommitSHA(commitSHA); err != nil {
		return ReplaceTreeResult{}, err
	}
	owned, err := NormalizeRepoPath(ownedPath)
	if err != nil {
		return ReplaceTreeResult{}, err
	}
	preserve := map[string]struct{}{}
	for _, raw := range preservePaths {
		if p, err := NormalizeRepoPath(raw); err == nil && p != "." {
			preserve[p] = struct{}{}
		}
	}

	// List ONLY regular blobs (100644/100755) at commitSHA under ownedPath;
	// never materialize symlinks (120000) or gitlinks (160000).
	lsArgs := []string{"ls-tree", "-r", "-z", commitSHA}
	if owned != "." {
		lsArgs = append(lsArgs, "--", owned)
	}
	stdout, _, err := g.runGit(ctx, dir, nil, lsArgs...)
	if err != nil {
		return ReplaceTreeResult{}, fmt.Errorf("list target commit %s: %w", commitSHA, err)
	}
	desired := map[string]os.FileMode{}
	for _, entry := range strings.Split(stdout, "\x00") {
		if entry == "" {
			continue
		}
		meta, filePath, ok := strings.Cut(entry, "\t")
		if !ok {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) < 3 || fields[1] != "blob" {
			continue
		}
		var mode os.FileMode
		switch fields[0] {
		case "100644":
			mode = 0o644
		case "100755":
			mode = 0o755
		default:
			continue
		}
		clean, cerr := cleanProjectPath(filePath)
		if cerr != nil {
			continue
		}
		desired[clean] = mode
	}

	// Walk current files ONLY under ownedPath, skipping git/node_modules/temp/snapshot dirs.
	walkRoot := dir
	if owned != "." {
		walkRoot = filepath.Join(dir, filepath.FromSlash(owned))
	}
	current := map[string]struct{}{}
	if dirExists(walkRoot) {
		if err := rejectSymlinkComponents(dir, owned, true); owned != "." && err != nil {
			return ReplaceTreeResult{}, err
		}
		if err := filepath.WalkDir(walkRoot, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				name := d.Name()
				if name == ".git" || name == "node_modules" || strings.EqualFold(name, workspaceSnapshotDirectory) || strings.HasPrefix(name, workspaceTempFilePrefix) {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() || strings.HasPrefix(d.Name(), workspaceTempFilePrefix) {
				return nil
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			current[filepath.ToSlash(rel)] = struct{}{}
			return nil
		}); err != nil {
			return ReplaceTreeResult{}, err
		}
	}

	var written, deleted []string
	// Delete obsolete files FIRST so file<->directory transitions never collide.
	for p := range current {
		clean, err := cleanProjectPath(p)
		if err != nil {
			return ReplaceTreeResult{}, err
		}
		if _, ok := desired[clean]; ok {
			continue
		}
		if _, keep := preserve[clean]; keep {
			continue
		}
		target := filepath.Join(dir, filepath.FromSlash(clean))
		if err := ensureWithin(dir, target); err != nil {
			return ReplaceTreeResult{}, err
		}
		if err := rejectSymlinkComponents(dir, clean, true); err != nil {
			return ReplaceTreeResult{}, err
		}
		if err := rejectSymlink(target, clean); err != nil {
			return ReplaceTreeResult{}, err
		}
		if err := os.Remove(target); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return ReplaceTreeResult{}, err
		}
		removeEmptyParents(dir, owned, target)
		deleted = append(deleted, clean)
	}
	// Restore/write desired files from commitSHA, preserving executable bits
	// and enforcing symlink protection on every parent component and target path.
	for p, mode := range desired {
		clean, err := cleanProjectPath(p)
		if err != nil {
			return ReplaceTreeResult{}, err
		}
		target := filepath.Join(dir, filepath.FromSlash(clean))
		if err := ensureWithin(dir, target); err != nil {
			return ReplaceTreeResult{}, err
		}
		if err := rejectSymlinkComponents(dir, clean, true); err != nil {
			return ReplaceTreeResult{}, err
		}
		if err := rejectSymlink(target, clean); err != nil {
			return ReplaceTreeResult{}, err
		}
		// If a blocking empty directory now occupies target (file<-dir transition),
		// remove it before writing the regular file.
		if info, lerr := os.Lstat(target); lerr == nil && info.IsDir() {
			if err := os.Remove(target); err != nil {
				return ReplaceTreeResult{}, fmt.Errorf("replace directory %q with file: %w", clean, err)
			}
		}
		data, _, err := g.runGitBytes(ctx, dir, nil, "show", commitSHA+":"+clean)
		if err != nil {
			return ReplaceTreeResult{}, fmt.Errorf("read %q at %s: %w", clean, commitSHA, err)
		}
		if info, lerr := os.Lstat(target); lerr == nil && info.Mode().IsRegular() {
			if existing, rerr := os.ReadFile(target); rerr == nil && bytes.Equal(existing, data) {
				if info.Mode().Perm() == mode {
					continue
				}
				if err := os.Chmod(target, mode); err != nil {
					return ReplaceTreeResult{}, err
				}
				written = append(written, clean)
				continue
			}
		}
		if err := mkdirAllForFile(dir, clean); err != nil {
			return ReplaceTreeResult{}, err
		}
		if err := rejectSymlinkComponents(dir, clean, true); err != nil {
			return ReplaceTreeResult{}, err
		}
		if err := rejectSymlink(target, clean); err != nil {
			return ReplaceTreeResult{}, err
		}
		if err := writeFileAtomically(filepath.Dir(target), target, data, mode, false); err != nil {
			return ReplaceTreeResult{}, err
		}
		written = append(written, clean)
	}
	sort.Strings(written)
	sort.Strings(deleted)
	return ReplaceTreeResult{Written: written, Deleted: deleted}, nil
}

func removeEmptyParents(root, owned, target string) {
	stop := filepath.Clean(root)
	if owned != "" && owned != "." {
		stop = filepath.Clean(filepath.Join(root, filepath.FromSlash(owned)))
	}
	cur := filepath.Clean(filepath.Dir(target))
	for cur != filepath.Clean(root) && strings.HasPrefix(cur, stop) {
		if err := os.Remove(cur); err != nil {
			return
		}
		next := filepath.Clean(filepath.Dir(cur))
		if next == cur {
			return
		}
		cur = next
	}
}

// ReadClosureSnapshot implements SnapshotReader. Returns all repo-relative
// files matching closure without the legacy 500-file / 48 MiB whole-repo cap.
func (g *GitFileStore) ReadClosureSnapshot(ctx context.Context, scope SourceWorkspaceScope, closure ClosureSpec) (ClosureSnapshot, error) {
	unlock := g.lockScope(scope)
	defer unlock()
	dir, err := g.CheckoutDir(scope)
	if err != nil {
		return ClosureSnapshot{}, err
	}
	head, _ := g.headCommitLocked(ctx, dir)
	snap := ClosureSnapshot{HeadCommitSHA: head}
	if !dirExists(dir) {
		return snap, nil
	}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || strings.HasPrefix(name, workspaceTempFilePrefix) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || strings.HasPrefix(d.Name(), workspaceTempFilePrefix) {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if !MatchesClosure(relSlash, closure) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > maxSnapshotFileCap {
			snap.Skipped = append(snap.Skipped, relSlash+" (exceeds 25 MiB per-file limit)")
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		snap.Files = append(snap.Files, File{Path: relSlash, Content: string(data)})
		snap.Paths = append(snap.Paths, relSlash)
		return nil
	})
	if err != nil {
		return ClosureSnapshot{}, err
	}
	sort.Slice(snap.Files, func(i, j int) bool { return snap.Files[i].Path < snap.Files[j].Path })
	sort.Strings(snap.Paths)
	sort.Strings(snap.Skipped)
	return snap, nil
}

// ReadClosureDelta implements SnapshotReader. Returns files added, modified,
// or deleted within closure since (sinceRevision, sinceCommitSHA). Sets
// FullRequired=true when no usable baseline commit exists locally.
func (g *GitFileStore) ReadClosureDelta(ctx context.Context, scope SourceWorkspaceScope, sinceRevision uint64, sinceCommitSHA string, closure ClosureSpec) (ClosureDelta, error) {
	unlock := g.lockScope(scope)
	defer unlock()
	dir, err := g.CheckoutDir(scope)
	if err != nil {
		return ClosureDelta{}, err
	}
	head, _ := g.headCommitLocked(ctx, dir)
	since := strings.TrimSpace(sinceCommitSHA)
	if sinceRevision == 0 || since == "" || !dirExists(filepath.Join(dir, ".git")) {
		return ClosureDelta{FullRequired: true, HeadCommitSHA: head}, nil
	}
	if err := validateCommitSHA(since); err != nil {
		return ClosureDelta{FullRequired: true, HeadCommitSHA: head}, nil
	}
	if _, _, err := g.runGit(ctx, dir, nil, "cat-file", "-e", since+"^{commit}"); err != nil {
		return ClosureDelta{FullRequired: true, HeadCommitSHA: head}, nil
	}

	changedSet := map[string]struct{}{}
	deletedSet := map[string]struct{}{}

	// Committed + staged + unstaged diff vs sinceCommitSHA.
	stdout, _, err := g.runGit(ctx, dir, nil, "diff", "--name-status", "--no-renames", "-z", since, "--")
	if err != nil {
		return ClosureDelta{FullRequired: true, HeadCommitSHA: head}, nil
	}
	tokens := strings.Split(stdout, "\x00")
	for i := 0; i+1 < len(tokens); i += 2 {
		status := strings.TrimSpace(tokens[i])
		p := tokens[i+1]
		if status == "" || p == "" {
			continue
		}
		if strings.HasPrefix(status, "D") {
			deletedSet[p] = struct{}{}
		} else {
			changedSet[p] = struct{}{}
		}
	}

	// Include untracked working-tree files.
	untracked, _, err := g.runGit(ctx, dir, nil, "ls-files", "--others", "--exclude-standard", "-z")
	if err == nil {
		for _, p := range strings.Split(untracked, "\x00") {
			if p != "" {
				changedSet[p] = struct{}{}
				delete(deletedSet, p)
			}
		}
	}

	// Incorporate ledger SourceDeletions since sinceRevision so deletions of
	// previously untracked/uncommitted files are not silently missed.
	// Project-backed ledgers (projectledger.Ledger) require ProjectName, so
	// callers attach the full Scope via ContextWithLedgerScope.
	if ledger, ok := LedgerFromContext(ctx); ok && ledger != nil {
		readScope := Scope{
			Cluster:             scope.Cluster,
			SourceWorkspaceName: scope.Name,
			SourceWorkspaceUID:  scope.UID,
		}
		if sc, hasScope := LedgerScopeFromContext(ctx); hasScope && strings.TrimSpace(sc.ProjectName) != "" {
			if sc.Cluster == "" {
				sc.Cluster = scope.Cluster
			}
			if sc.SourceWorkspaceName == "" {
				sc.SourceWorkspaceName = scope.Name
			}
			if sc.SourceWorkspaceUID == "" {
				sc.SourceWorkspaceUID = scope.UID
			}
			readScope = sc
		}
		if strings.TrimSpace(readScope.ProjectName) != "" {
			if rec, lerr := ledger.Read(ctx, readScope); lerr == nil {
				for _, del := range rec.SourceDeletions {
					if del.Revision > sinceRevision && del.Path != "" {
						if _, statErr := os.Lstat(filepath.Join(dir, filepath.FromSlash(del.Path))); errors.Is(statErr, fs.ErrNotExist) {
							deletedSet[del.Path] = struct{}{}
							delete(changedSet, del.Path)
						}
					}
				}
			}
		}
	}

	allChanged := map[string]struct{}{}
	delta := ClosureDelta{HeadCommitSHA: head}
	for p := range changedSet {
		allChanged[p] = struct{}{}
		if !MatchesClosure(p, closure) {
			continue
		}
		clean, cerr := normalizeClosureFilePath(p)
		if cerr != nil || clean == "." {
			continue
		}
		full := filepath.Join(dir, filepath.FromSlash(clean))
		if err := ensureWithin(dir, full); err != nil {
			continue
		}
		if err := rejectSymlinkComponents(dir, clean, true); err != nil {
			continue
		}
		info, err := os.Lstat(full)
		if errors.Is(err, fs.ErrNotExist) {
			deletedSet[clean] = struct{}{}
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxSnapshotFileCap {
			continue
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return ClosureDelta{}, err
		}
		delta.Changed = append(delta.Changed, File{Path: clean, Content: string(data)})
	}
	for p := range deletedSet {
		allChanged[p] = struct{}{}
		// Include deleted root workspace manifests even when RootManifests
		// was computed only from currently-present files.
		if MatchesClosure(p, closure) || (closure.Path != "." && IsRootWorkspaceManifest(p)) {
			delta.Deleted = append(delta.Deleted, p)
		}
	}
	for p := range allChanged {
		delta.ChangedPaths = append(delta.ChangedPaths, p)
	}
	sort.Slice(delta.Changed, func(i, j int) bool { return delta.Changed[i].Path < delta.Changed[j].Path })
	sort.Strings(delta.Deleted)
	sort.Strings(delta.ChangedPaths)
	return delta, nil
}

// SearchFiles implements GitWorkspace: performs a bounded substring search
// across the repo or a Project's closure.
func (g *GitFileStore) SearchFiles(ctx context.Context, scope SourceWorkspaceScope, opts SearchOptions) ([]SearchMatch, error) {
	unlock := g.lockScope(scope)
	defer unlock()
	dir, err := g.CheckoutDir(scope)
	if err != nil {
		return nil, err
	}
	query := opts.Query
	if query == "" {
		return nil, nil
	}
	if opts.CaseFold {
		query = strings.ToLower(query)
	}
	limit := boundedPositive(opts.MaxResults, defaultSearchLimit, maxSearchLimit)
	prefix, err := NormalizeRepoPath(opts.PathPrefix)
	if err != nil {
		return nil, err
	}
	walkRoot := dir
	if prefix != "." {
		walkRoot = filepath.Join(dir, filepath.FromSlash(prefix))
		if err := ensureWithin(dir, walkRoot); err != nil {
			return nil, err
		}
		if err := rejectSymlinkComponents(dir, prefix, true); err != nil {
			return nil, err
		}
	}
	if !dirExists(walkRoot) {
		return nil, nil
	}
	var matches []SearchMatch
	err = filepath.WalkDir(walkRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(matches) >= limit {
			return errStopWalk
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || strings.HasPrefix(name, workspaceTempFilePrefix) {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if err := ensureWithin(dir, p); err != nil {
			return nil
		}
		if err := rejectSymlinkComponents(dir, relSlash, true); err != nil {
			return nil
		}
		if opts.Closure != nil && !MatchesClosure(relSlash, *opts.Closure) {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > maxSearchFileBytes {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil || isBinary(data) || !utf8.Valid(data) {
			return nil
		}
		scanner := bufio.NewScanner(bytes.NewReader(data))
		scanner.Buffer(make([]byte, 0, 64*1024), maxSearchFileBytes+1)
		lineNo := 0
		for scanner.Scan() {
			lineNo++
			line := scanner.Text()
			hay := line
			if opts.CaseFold {
				hay = strings.ToLower(line)
			}
			if strings.Contains(hay, query) {
				snippet := truncateUTF8Bytes(strings.TrimSpace(line), 240)
				matches = append(matches, SearchMatch{Path: relSlash, Line: lineNo, Snippet: snippet})
				if len(matches) >= limit {
					return errStopWalk
				}
			}
		}
		if err := scanner.Err(); err != nil {
			return err
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopWalk) {
		return nil, err
	}
	return matches, nil
}

// DeleteCheckout implements GitWorkspace: removes the local git checkout
// directory and associated .sourceworkspaces-meta directory for scope.
func (g *GitFileStore) DeleteCheckout(ctx context.Context, scope SourceWorkspaceScope) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Hold the in-process ref-counted lock for the full operation. Acquire the
	// cross-process flock while removing the checkout directory, then release
	// the flock before removing the metadata/lock directory so we never unlink
	// an actively held lockfile inode.
	releaseMem := acquireInProcessScopeLock(sharedScopeKey(g.root, scope))
	defer releaseMem()
	lockFile := acquireCrossProcessFlock(g.root, scope)
	dir, err := g.CheckoutDir(scope)
	if err != nil {
		releaseCrossProcessFlock(lockFile)
		return err
	}
	removeErr := os.RemoveAll(dir)
	releaseCrossProcessFlock(lockFile)
	if removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
		return fmt.Errorf("delete source workspace checkout: %w", removeErr)
	}
	if err := deleteSourceWorkspaceMeta(g.root, scope); err != nil {
		return fmt.Errorf("delete source workspace metadata: %w", err)
	}
	// Best-effort tidy-up of the empty <swsName> parent directory.
	_ = os.Remove(filepath.Dir(dir))
	return nil
}

func (g *GitFileStore) configureAuthor(ctx context.Context, dir, name, email string) error {
	if name == "" {
		name = SnapshotCommitAuthorName
	}
	if email == "" {
		email = SnapshotCommitAuthorEmail
	}
	if _, _, err := g.runGit(ctx, dir, nil, "config", "--", "user.name", name); err != nil {
		return err
	}
	if _, _, err := g.runGit(ctx, dir, nil, "config", "--", "user.email", email); err != nil {
		return err
	}
	return nil
}

func (g *GitFileStore) validateRemoteURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("invalid remote URL: %w", err)
	}
	if u.User != nil {
		return errors.New("remote URL must not embed credentials")
	}
	switch u.Scheme {
	case "https":
		if u.Host == "" {
			return errors.New("HTTPS remote URL missing host")
		}
		return nil
	case "file":
		if !g.AllowFileProtocol {
			return errors.New("file:// remote URLs are disabled")
		}
		return nil
	default:
		if g.AllowFileProtocol && filepath.IsAbs(raw) {
			return nil
		}
		return fmt.Errorf("unsupported remote URL scheme %q", u.Scheme)
	}
}

func (g *GitFileStore) remoteURL(ctx context.Context, dir string) (string, error) {
	out, _, err := g.runGit(ctx, dir, nil, "remote", "get-url", "origin")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (g *GitFileStore) currentBranch(ctx context.Context, dir string) string {
	out, _, err := g.runGit(ctx, dir, nil, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func (g *GitFileStore) revParse(ctx context.Context, dir, rev string) (string, error) {
	out, _, err := g.runGit(ctx, dir, nil, "rev-parse", "--verify", rev)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (g *GitFileStore) dirtyPathsLocked(ctx context.Context, dir string) ([]string, error) {
	out, _, err := g.runGit(ctx, dir, nil, "status", "--porcelain=v1", "-z", "-uall")
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	tokens := strings.Split(out, "\x00")
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if len(tok) < 4 {
			continue
		}
		xy := tok[:2]
		p := tok[3:]
		if p != "" {
			seen[p] = struct{}{}
		}
		if strings.ContainsAny(xy, "RC") && i+1 < len(tokens) {
			i++
			if tokens[i] != "" {
				seen[tokens[i]] = struct{}{}
			}
		}
	}
	return sortedKeys(seen), nil
}

func (g *GitFileStore) stagedPathsLocked(ctx context.Context, dir string) ([]string, error) {
	out, _, err := g.runGit(ctx, dir, nil, "diff", "--cached", "--name-only", "-z")
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			seen[p] = struct{}{}
		}
	}
	return sortedKeys(seen), nil
}

func (g *GitFileStore) conflictPathsLocked(ctx context.Context, dir string) ([]string, error) {
	out, _, err := g.runGit(ctx, dir, nil, "diff", "--name-only", "--diff-filter=U", "-z")
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			seen[p] = struct{}{}
		}
	}
	return sortedKeys(seen), nil
}

func (g *GitFileStore) diffNameOnlyThreeDotLocked(ctx context.Context, dir string, creds *CloneCredentials, from, to string) ([]string, error) {
	if err := validateCommitSHA(from); err != nil {
		return nil, err
	}
	if err := validateCommitSHA(to); err != nil {
		return nil, err
	}
	out, _, err := g.runGit(ctx, dir, creds, "diff", "--name-only", "-z", from+"..."+to, "--")
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			seen[p] = struct{}{}
		}
	}
	return sortedKeys(seen), nil
}

func (g *GitFileStore) treePathsLocked(ctx context.Context, dir string, creds *CloneCredentials, ref string) ([]string, error) {
	out, _, err := g.runGit(ctx, dir, creds, "ls-tree", "-r", "--name-only", "-z", ref)
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	for _, p := range strings.Split(out, "\x00") {
		if p != "" {
			seen[p] = struct{}{}
		}
	}
	return sortedKeys(seen), nil
}

func (g *GitFileStore) runGit(ctx context.Context, dir string, creds *CloneCredentials, args ...string) (string, string, error) {
	out, stderr, err := g.runGitRaw(ctx, dir, creds, nil, args...)
	return string(out), stderr, err
}

func (g *GitFileStore) runGitBytes(ctx context.Context, dir string, creds *CloneCredentials, args ...string) ([]byte, string, error) {
	return g.runGitRaw(ctx, dir, creds, nil, args...)
}

func (g *GitFileStore) runGitWithEnv(ctx context.Context, dir string, creds *CloneCredentials, extraEnv []string, args ...string) (string, string, error) {
	out, stderr, err := g.runGitRaw(ctx, dir, creds, extraEnv, args...)
	return string(out), stderr, err
}

func (g *GitFileStore) runGitRaw(ctx context.Context, dir string, creds *CloneCredentials, extraEnv []string, args ...string) ([]byte, string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir

	env, authUser, token := HardenedGitEnv(creds, g.AllowFileProtocol, extraEnv)
	cmd.Env = env

	stdout := NewBoundedBuffer(maxGitOutputBytes)
	stderr := NewBoundedBuffer(1 << 20)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	cleanStderr := RedactGitToken(stderr.String(), authUser, token)
	if err != nil {
		if cleanStderr != "" {
			return nil, cleanStderr, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(cleanStderr))
		}
		return nil, cleanStderr, fmt.Errorf("git %s: %w", args[0], err)
	}
	if stdout.Overflow() {
		return nil, cleanStderr, fmt.Errorf("git %s: output exceeded %d bytes", args[0], maxGitOutputBytes)
	}
	return stdout.Bytes(), cleanStderr, nil
}

// HardenedGitEnv returns a minimal, hardened environment for invoking git with
// optional Basic auth passed via GIT_CONFIG_* rather than argv or .git/config.
// It also returns the auth username and raw token for redaction.
func HardenedGitEnv(creds *CloneCredentials, allowFileProtocol bool, extraEnv []string) (env []string, authUser, token string) {
	fileAllow := "never"
	if allowFileProtocol {
		fileAllow = "always"
	}
	configs := [][2]string{
		{"core.hooksPath", "/dev/null"},
		{"core.symlinks", "false"},
		{"core.fsmonitor", "false"},
		{"core.sshCommand", "false"},
		{"submodule.recurse", "false"},
		{"protocol.file.allow", fileAllow},
		{"protocol.ext.allow", "never"},
		{"http.followRedirects", "false"},
	}
	authUser = "x-access-token"
	if creds != nil && strings.TrimSpace(creds.Token) != "" {
		if u := strings.TrimSpace(creds.Username); u != "" {
			authUser = u
		}
		token = creds.Token
		configs = append(configs, [2]string{
			"http.extraHeader",
			"Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(authUser+":"+token)),
		})
	}
	pathVal := os.Getenv("PATH")
	if pathVal == "" {
		pathVal = "/usr/local/bin:/usr/bin:/bin"
	}
	env = make([]string, 0, 8+len(configs)*2+len(extraEnv))
	env = append(env,
		"PATH="+pathVal,
		"HOME=/nonexistent",
		"XDG_CONFIG_HOME=/nonexistent",
		"LANG=C",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_COUNT="+strconv.Itoa(len(configs)),
	)
	for i, kv := range configs {
		env = append(env,
			fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, kv[0]),
			fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, kv[1]),
		)
	}
	env = append(env, extraEnv...)
	return env, authUser, token
}

// BoundedBuffer captures up to limit bytes and tracks whether output overflowed.
type BoundedBuffer struct {
	buf      bytes.Buffer
	limit    int
	overflow bool
}

// NewBoundedBuffer returns a BoundedBuffer capped at limit bytes.
func NewBoundedBuffer(limit int) *BoundedBuffer {
	return &BoundedBuffer{limit: limit}
}

func (b *BoundedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	remaining := b.limit - b.buf.Len()
	if remaining <= 0 {
		b.overflow = true
		return n, nil
	}
	if len(p) > remaining {
		p = p[:remaining]
		b.overflow = true
	}
	_, _ = b.buf.Write(p)
	return n, nil
}

// Bytes returns the captured bytes.
func (b *BoundedBuffer) Bytes() []byte { return b.buf.Bytes() }

// String returns the captured output as a string.
func (b *BoundedBuffer) String() string { return b.buf.String() }

// Overflow reports whether any written bytes were truncated.
func (b *BoundedBuffer) Overflow() bool { return b.overflow }

// RedactGitToken removes raw, URL-escaped, and base64 Basic-auth forms of token
// from s so credentials cannot leak into errors or status fields.
func RedactGitToken(s, username, token string) string {
	if s == "" || token == "" {
		return s
	}
	s = strings.ReplaceAll(s, token, "[REDACTED]")
	if esc := url.QueryEscape(token); esc != "" {
		s = strings.ReplaceAll(s, esc, "[REDACTED]")
	}
	if username == "" {
		username = "x-access-token"
	}
	basic := base64.StdEncoding.EncodeToString([]byte(username + ":" + token))
	return strings.ReplaceAll(s, basic, "[REDACTED]")
}

func redactToken(s, username, token string) string {
	return RedactGitToken(s, username, token)
}

func sanitizeCommitSubject(msg string) string {
	msg = strings.ReplaceAll(msg, "\r\n", " ")
	msg = strings.ReplaceAll(msg, "\n", " ")
	msg = strings.ReplaceAll(msg, "\r", " ")
	msg = strings.ReplaceAll(msg, "\t", " ")
	msg = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, msg)
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return "Implementation snapshot"
	}
	return strings.TrimSpace(truncateUTF8Bytes(msg, 200))
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// ValidateGitBranch rejects unsafe or invalid git branch names.
func ValidateGitBranch(branch string) error {
	if branch == "" || strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, ".") ||
		strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".lock") ||
		strings.Contains(branch, "..") || strings.Contains(branch, "//") ||
		strings.Contains(branch, "@{") || strings.ContainsAny(branch, ":~^?*[]\\") {
		return fmt.Errorf("invalid git branch %q", branch)
	}
	for _, r := range branch {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return fmt.Errorf("invalid git branch %q", branch)
		}
	}
	return nil
}

func validateGitBranch(branch string) error {
	return ValidateGitBranch(branch)
}

func validateGitRef(ref string) error {
	if ref == "" || strings.HasPrefix(ref, "-") || strings.Contains(ref, "..") ||
		strings.Contains(ref, "@{") || strings.ContainsAny(ref, ":\\") {
		return fmt.Errorf("invalid git ref %q", ref)
	}
	for _, r := range ref {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return fmt.Errorf("invalid git ref %q", ref)
		}
	}
	return nil
}

func validateCommitSHA(sha string) error {
	if len(sha) < 7 || len(sha) > 64 {
		return fmt.Errorf("invalid commit SHA %q", sha)
	}
	for i := 0; i < len(sha); i++ {
		c := sha[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return fmt.Errorf("invalid commit SHA %q", sha)
		}
	}
	return nil
}

// recoverRepoStateLocked cleans up leftover git lock and in-progress
// rebase/merge/cherry-pick/revert state after a crashed process. Must be
// called while holding the exclusive per-scope flock.
func (g *GitFileStore) recoverRepoStateLocked(ctx context.Context, dir string) {
	gitDir := filepath.Join(dir, ".git")
	if !dirExists(gitDir) {
		return
	}
	indexLock := filepath.Join(gitDir, "index.lock")
	if _, err := os.Lstat(indexLock); err == nil {
		_ = os.Remove(indexLock)
	}
	if dirExists(filepath.Join(gitDir, "rebase-merge")) || dirExists(filepath.Join(gitDir, "rebase-apply")) {
		_, _, _ = g.runGit(ctx, dir, nil, "rebase", "--abort")
	}
	if _, err := os.Lstat(filepath.Join(gitDir, "MERGE_HEAD")); err == nil {
		_, _, _ = g.runGit(ctx, dir, nil, "merge", "--abort")
	}
	if _, err := os.Lstat(filepath.Join(gitDir, "CHERRY_PICK_HEAD")); err == nil {
		_, _, _ = g.runGit(ctx, dir, nil, "cherry-pick", "--abort")
	}
	if _, err := os.Lstat(filepath.Join(gitDir, "REVERT_HEAD")); err == nil {
		_, _, _ = g.runGit(ctx, dir, nil, "revert", "--abort")
	}
	// Restore any leftover railgrid-sync stash created before a crash between
	// stash push and stash pop during fast-forward SyncRemote.
	if stashMsg, _, err := g.runGit(ctx, dir, nil, "stash", "list", "-n", "1", "--format=%gs"); err == nil &&
		strings.Contains(stashMsg, "railgrid-sync") {
		_, _, _ = g.runGit(ctx, dir, nil, "stash", "pop")
	}
}

// ensureGitInfoExcludeLocked ensures atomic FileStore temp files
// (.workspace-write-*) are ignored by git status and git add -A.
func (g *GitFileStore) ensureGitInfoExcludeLocked(dir string) error {
	gitDir := filepath.Join(dir, ".git")
	if !dirExists(gitDir) {
		return nil
	}
	infoDir := filepath.Join(gitDir, "info")
	if err := os.MkdirAll(infoDir, 0o700); err != nil {
		return err
	}
	excludePath := filepath.Join(infoDir, "exclude")
	const pattern = workspaceTempFilePrefix + "*"
	existing, err := os.ReadFile(excludePath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, line := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(line) == pattern {
			return nil
		}
	}
	var b strings.Builder
	b.Write(existing)
	if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") {
		b.WriteByte('\n')
	}
	b.WriteString(pattern)
	b.WriteByte('\n')
	return writeFileAtomically(infoDir, excludePath, []byte(b.String()), 0o600, false)
}

func normalizePathspecs(paths []string) ([]string, error) {
	seen := map[string]struct{}{}
	for _, raw := range paths {
		p, err := NormalizeIncludeGlob(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid closure pathspec: %w", err)
		}
		if p == "" || p == "." || p == "**" {
			return nil, nil // repo-wide
		}
		// Strip trailing /** for git pathspec compatibility.
		p = strings.TrimSuffix(p, "/**")
		p = path.Clean(p)
		if p == "" || p == "." {
			return nil, nil
		}
		if strings.HasPrefix(p, ":") {
			return nil, fmt.Errorf("invalid closure pathspec %q: leading ':' not allowed", raw)
		}
		if strings.ContainsAny(p, "*?[") {
			seen[":(glob)"+p] = struct{}{}
		} else {
			seen[p] = struct{}{}
		}
	}
	return sortedKeys(seen), nil
}

func intersectSorted(a, b []string) []string {
	set := make(map[string]struct{}, len(b))
	for _, x := range b {
		set[x] = struct{}{}
	}
	out := map[string]struct{}{}
	for _, x := range a {
		if _, ok := set[x]; ok {
			out[x] = struct{}{}
		}
	}
	return sortedKeys(out)
}

func sortedKeys(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}
