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
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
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
	sourceWorkspacesDir = "sourceworkspaces"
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

	mu      sync.Mutex
	repoMus map[string]*sync.Mutex
}

var _ GitWorkspace = (*GitFileStore)(nil)

// NewGitFileStore creates a git-backed SourceWorkspace store rooted at root.
func NewGitFileStore(root string) *GitFileStore {
	return &GitFileStore{
		root:    strings.TrimSpace(root),
		repoMus: map[string]*sync.Mutex{},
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
	key := scope.Cluster + "\x00" + scope.Name + "\x00" + scope.UID
	g.mu.Lock()
	if g.repoMus == nil {
		g.repoMus = map[string]*sync.Mutex{}
	}
	m, ok := g.repoMus[key]
	if !ok {
		m = &sync.Mutex{}
		g.repoMus[key] = m
	}
	g.mu.Unlock()
	m.Lock()
	return m.Unlock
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
			if err := g.configureAuthor(ctx, dir, opts.DefaultAuthorName, opts.DefaultAuthorEmail); err != nil {
				return CheckoutStatus{}, err
			}
			return g.statusLocked(ctx, dir)
		}
		if err := g.cloneShallowLocked(ctx, dir, *opts.Credentials, opts.Branch); err != nil {
			return CheckoutStatus{}, err
		}
		if err := g.configureAuthor(ctx, dir, opts.DefaultAuthorName, opts.DefaultAuthorEmail); err != nil {
			return CheckoutStatus{}, err
		}
		return g.statusLocked(ctx, dir)
	}

	if hasRemoteCreds {
		currentRemote, err := g.remoteURL(ctx, dir)
		if err != nil || currentRemote == "" {
			return g.attachRemoteLocked(ctx, dir, *opts.Credentials, opts.Branch)
		}
		if currentRemote != strings.TrimSpace(opts.Credentials.RemoteURL) {
			return CheckoutStatus{}, fmt.Errorf("checkout remote %q does not match requested %q", currentRemote, opts.Credentials.RemoteURL)
		}
	}
	return g.statusLocked(ctx, dir)
}

func (g *GitFileStore) cloneShallowLocked(ctx context.Context, dir string, creds CloneCredentials, branch string) error {
	remote := strings.TrimSpace(creds.RemoteURL)
	if err := g.validateRemoteURL(remote); err != nil {
		return err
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

	cloneArgs := func(partial bool) []string {
		args := []string{"clone", "--depth=1", "--single-branch"}
		if partial {
			args = append(args, "--filter=blob:none")
		}
		if br := strings.TrimSpace(branch); br != "" {
			args = append(args, "--branch", br)
		}
		args = append(args, remote, tmpDir)
		return args
	}

	// Prefer shallow partial clone (--depth=1 --filter=blob:none). Fall back
	// to --depth=1 if the remote does not support blob:none filtering.
	if _, _, err := g.runGit(ctx, filepath.Dir(dir), &creds, cloneArgs(true)...); err != nil {
		_ = os.RemoveAll(tmpDir)
		if err := os.MkdirAll(tmpDir, 0o700); err != nil {
			return err
		}
		if _, _, err2 := g.runGit(ctx, filepath.Dir(dir), &creds, cloneArgs(false)...); err2 != nil {
			return fmt.Errorf("clone repository: %w", err2)
		}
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
	// Best-effort fetch if remote branch already exists; empty newly-created
	// remotes succeed without upstream commits.
	if _, _, err := g.runGit(ctx, dir, &creds, "fetch", "--depth=1", "--no-tags", "origin", "+refs/heads/"+br+":refs/remotes/origin/"+br); err == nil {
		head, _ := g.headCommitLocked(ctx, dir)
		if head == "" {
			// Local repo has no commits yet; check out branch tracking origin
			// while preserving untracked local files.
			_, _, _ = g.runGit(ctx, dir, &creds, "symbolic-ref", "HEAD", "refs/heads/"+br)
			_, _, _ = g.runGit(ctx, dir, &creds, "reset", "--mixed", "refs/remotes/origin/"+br)
		}
		_, _, _ = g.runGit(ctx, dir, &creds, "branch", "--set-upstream-to=origin/"+br, br)
	}
	return g.statusLocked(ctx, dir)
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
	br := strings.TrimSpace(branch)
	if br == "" {
		br = g.currentBranch(ctx, dir)
	}
	if br == "" {
		br = DefaultSourceBranch
	}
	oldHead, _ := g.headCommitLocked(ctx, dir)
	if err := g.validateRemoteURL(strings.TrimSpace(creds.RemoteURL)); err != nil {
		return SyncResult{}, err
	}
	if existing, _ := g.remoteURL(ctx, dir); existing == "" {
		if _, _, err := g.runGit(ctx, dir, nil, "remote", "add", "origin", strings.TrimSpace(creds.RemoteURL)); err != nil {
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
		// No local commits yet; move HEAD to remote only if no dirty conflicts.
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
		return SyncResult{HeadCommitSHA: oldHead, UpstreamCommitSHA: upstream}, nil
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
	upstreamChanged, _ := g.diffNameOnlyLocked(ctx, dir, &creds, oldHead, upstream)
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
		// Pass &creds on every command that may materialize lazy promisor blobs
		// from a private partial clone (--filter=blob:none).
		stashed := false
		if len(dirty) > 0 {
			if _, _, err := g.runGit(ctx, dir, &creds, "stash", "push", "--include-untracked", "-m", "railgrid-sync"); err == nil {
				stashed = true
			}
		}
		_, mergeErrStderr, mergeErr := g.runGit(ctx, dir, &creds, "merge", "--ff-only", upstream)
		if stashed {
			if _, _, popErr := g.runGit(ctx, dir, &creds, "stash", "pop"); popErr != nil {
				conflicts, _ := g.conflictPathsLocked(ctx, dir)
				if len(conflicts) == 0 {
					conflicts = intersectSorted(dirty, upstreamChanged)
				}
				// Roll HEAD back to oldHead before restoring the stashed local edits.
				_, _, _ = g.runGit(ctx, dir, &creds, "reset", "--hard", oldHead)
				_, _, _ = g.runGit(ctx, dir, &creds, "stash", "apply", "--index")
				return SyncResult{
					HeadCommitSHA:     oldHead,
					UpstreamCommitSHA: upstream,
					Conflict:          true,
					ConflictPaths:     conflicts,
				}, nil
			}
		}
		if mergeErr != nil {
			return SyncResult{}, fmt.Errorf("fast-forward %s: %w (%s)", br, mergeErr, strings.TrimSpace(mergeErrStderr))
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
			localChanged, _ := g.diffNameOnlyLocked(ctx, dir, &creds, upstream, oldHead)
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
	changed, _ := g.diffNameOnlyLocked(ctx, dir, &creds, oldHead, newHead)
	return SyncResult{
		Updated:           newHead != oldHead,
		HeadCommitSHA:     newHead,
		UpstreamCommitSHA: upstream,
		ChangedPaths:      changed,
	}, nil
}

// CommitLocal stages the requested paths (or all dirty paths when empty),
// commits with canonical Railgrid Runner metadata (single parent, UTC +0000),
// and when a base commit exists produces a git bundle suitable for code's
// stage-snapshot and publish-snapshot verbs.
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
	baseSHA, _ := g.headCommitLocked(ctx, dir)
	if len(opts.CommitPaths) > 0 {
		cleanPaths := make([]string, 0, len(opts.CommitPaths))
		for _, raw := range opts.CommitPaths {
			cp, err := NormalizeRepoPath(raw)
			if err != nil {
				return PublishResult{}, err
			}
			cleanPaths = append(cleanPaths, cp)
		}
		args := append([]string{"add", "-A", "--"}, cleanPaths...)
		if _, _, err := g.runGit(ctx, dir, nil, args...); err != nil {
			return PublishResult{}, fmt.Errorf("stage paths: %w", err)
		}
	} else {
		if _, _, err := g.runGit(ctx, dir, nil, "add", "-A"); err != nil {
			return PublishResult{}, fmt.Errorf("stage workspace changes: %w", err)
		}
	}

	staged, err := g.stagedPathsLocked(ctx, dir)
	if err != nil {
		return PublishResult{}, err
	}
	if len(staged) == 0 && !opts.AllowEmptyPush {
		head, _ := g.headCommitLocked(ctx, dir)
		tree, _ := g.revParse(ctx, dir, head+"^{tree}")
		expectedHead := strings.TrimSpace(opts.ExpectedHead)
		if head != "" && expectedHead != "" && head != expectedHead {
			bundle, berr := g.createSnapshotBundleLocked(ctx, dir, expectedHead, head)
			if berr != nil {
				return PublishResult{}, berr
			}
			subject, _, _ := g.runGit(ctx, dir, nil, "log", "-1", "--format=%s", head)
			return PublishResult{
				CommitSHA:     head,
				TreeSHA:       tree,
				BaseCommitSHA: expectedHead,
				Message:       strings.TrimSpace(subject),
				Bundle:        bundle,
			}, nil
		}
		return PublishResult{CommitSHA: head, TreeSHA: tree, BaseCommitSHA: baseSHA}, nil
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
	stamp := fmt.Sprintf("%d +0000", g.now().Unix())

	extraEnv := []string{
		"GIT_AUTHOR_NAME=" + authorName,
		"GIT_AUTHOR_EMAIL=" + authorEmail,
		"GIT_AUTHOR_DATE=" + stamp,
		"GIT_COMMITTER_NAME=" + authorName,
		"GIT_COMMITTER_EMAIL=" + authorEmail,
		"GIT_COMMITTER_DATE=" + stamp,
	}
	if _, _, err := g.runGitWithEnv(ctx, dir, nil, extraEnv, "commit", "--no-verify", "-m", message); err != nil {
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

	var bundle []byte
	if baseSHA != "" && baseSHA != commitSHA {
		bundle, err = g.createSnapshotBundleLocked(ctx, dir, baseSHA, commitSHA)
		if err != nil {
			return PublishResult{}, err
		}
	}
	return PublishResult{
		CommitSHA:     commitSHA,
		TreeSHA:       treeSHA,
		BaseCommitSHA: baseSHA,
		Message:       message,
		Bundle:        bundle,
	}, nil
}

// createSnapshotBundleLocked packages baseSHA..commitSHA with the single head
// ref refs/heads/runner-result expected by code's VerifySnapshot.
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

	if _, _, err := g.runGit(ctx, dir, nil, "bundle", "create", bundlePath, runnerRef, "^"+baseSHA); err != nil {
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
	}
	const recordSep = "\x1e"
	const fieldSep = "\x1f"
	format := recordSep + "%H" + fieldSep + "%h" + fieldSep + "%s" + fieldSep + "%an" + fieldSep + "%ae" + fieldSep + "%aI" + fieldSep + "%P"
	args := []string{"log", "-n", strconv.Itoa(limit), "--format=" + format, "--name-only", ref}
	pathspecs := normalizePathspecs(opts.ClosurePaths)
	if len(pathspecs) > 0 {
		args = append(args, "--")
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
	if commitSHA == "" {
		return nil, errors.New("commit SHA is required")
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
	commitSHA = strings.TrimSpace(commitSHA)
	if commitSHA == "" {
		return ReplaceTreeResult{}, errors.New("commit SHA is required")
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

	// List files at commitSHA under ownedPath.
	lsArgs := []string{"ls-tree", "-r", "--name-only", "-z", commitSHA}
	if owned != "." {
		lsArgs = append(lsArgs, "--", owned)
	}
	stdout, _, err := g.runGit(ctx, dir, nil, lsArgs...)
	if err != nil {
		return ReplaceTreeResult{}, fmt.Errorf("list target commit %s: %w", commitSHA, err)
	}
	desired := map[string]struct{}{}
	for _, p := range strings.Split(stdout, "\x00") {
		if p != "" {
			desired[p] = struct{}{}
		}
	}

	// Walk current files ONLY under ownedPath.
	walkRoot := dir
	if owned != "." {
		walkRoot = filepath.Join(dir, filepath.FromSlash(owned))
	}
	current := map[string]struct{}{}
	if dirExists(walkRoot) {
		if err := filepath.WalkDir(walkRoot, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				name := d.Name()
				if name == ".git" || name == "node_modules" {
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
			current[filepath.ToSlash(rel)] = struct{}{}
			return nil
		}); err != nil {
			return ReplaceTreeResult{}, err
		}
	}

	var written, deleted []string
	// Restore/write desired files from commitSHA.
	for p := range desired {
		data, _, err := g.runGitBytes(ctx, dir, nil, "show", commitSHA+":"+p)
		if err != nil {
			return ReplaceTreeResult{}, fmt.Errorf("read %q at %s: %w", p, commitSHA, err)
		}
		target := filepath.Join(dir, filepath.FromSlash(p))
		if err := ensureWithin(dir, target); err != nil {
			return ReplaceTreeResult{}, err
		}
		if existing, err := os.ReadFile(target); err == nil && bytes.Equal(existing, data) {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return ReplaceTreeResult{}, err
		}
		if err := writeFileAtomically(filepath.Dir(target), target, data, 0o644, false); err != nil {
			return ReplaceTreeResult{}, err
		}
		written = append(written, p)
	}
	// Delete files under ownedPath that do not exist at commitSHA (unless preserved).
	for p := range current {
		if _, ok := desired[p]; ok {
			continue
		}
		if _, keep := preserve[p]; keep {
			continue
		}
		target := filepath.Join(dir, filepath.FromSlash(p))
		if err := ensureWithin(dir, target); err != nil {
			return ReplaceTreeResult{}, err
		}
		if err := os.Remove(target); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return ReplaceTreeResult{}, err
		}
		deleted = append(deleted, p)
	}
	sort.Strings(written)
	sort.Strings(deleted)
	return ReplaceTreeResult{Written: written, Deleted: deleted}, nil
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
	if _, _, err := g.runGit(ctx, dir, nil, "cat-file", "-e", since+"^{commit}"); err != nil {
		return ClosureDelta{FullRequired: true, HeadCommitSHA: head}, nil
	}

	changedSet := map[string]struct{}{}
	deletedSet := map[string]struct{}{}

	// Committed + staged + unstaged diff vs sinceCommitSHA.
	stdout, _, err := g.runGit(ctx, dir, nil, "diff", "--name-status", "--no-renames", "-z", since)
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

	allChanged := map[string]struct{}{}
	delta := ClosureDelta{HeadCommitSHA: head}
	for p := range changedSet {
		allChanged[p] = struct{}{}
		if !MatchesClosure(p, closure) {
			continue
		}
		full := filepath.Join(dir, filepath.FromSlash(p))
		info, err := os.Lstat(full)
		if errors.Is(err, fs.ErrNotExist) {
			deletedSet[p] = struct{}{}
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxSnapshotFileCap {
			continue
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return ClosureDelta{}, err
		}
		delta.Changed = append(delta.Changed, File{Path: p, Content: string(data)})
	}
	for p := range deletedSet {
		allChanged[p] = struct{}{}
		if MatchesClosure(p, closure) {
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
		lineNo := 0
		for scanner.Scan() {
			lineNo++
			line := scanner.Text()
			hay := line
			if opts.CaseFold {
				hay = strings.ToLower(line)
			}
			if strings.Contains(hay, query) {
				snippet := strings.TrimSpace(line)
				if len(snippet) > 240 {
					snippet = snippet[:240]
				}
				matches = append(matches, SearchMatch{Path: relSlash, Line: lineNo, Snippet: snippet})
				if len(matches) >= limit {
					return errStopWalk
				}
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errStopWalk) {
		return nil, err
	}
	return matches, nil
}

// DeleteCheckout implements GitWorkspace: removes the local git checkout
// directory for scope.
func (g *GitFileStore) DeleteCheckout(ctx context.Context, scope SourceWorkspaceScope) error {
	unlock := g.lockScope(scope)
	defer unlock()
	dir, err := g.CheckoutDir(scope)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("delete source workspace checkout: %w", err)
	}
	return nil
}

func (g *GitFileStore) configureAuthor(ctx context.Context, dir, name, email string) error {
	if name == "" {
		name = SnapshotCommitAuthorName
	}
	if email == "" {
		email = SnapshotCommitAuthorEmail
	}
	if _, _, err := g.runGit(ctx, dir, nil, "config", "user.name", name); err != nil {
		return err
	}
	if _, _, err := g.runGit(ctx, dir, nil, "config", "user.email", email); err != nil {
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

func (g *GitFileStore) diffNameOnlyLocked(ctx context.Context, dir string, creds *CloneCredentials, from, to string) ([]string, error) {
	out, _, err := g.runGit(ctx, dir, creds, "diff", "--name-only", "-z", from, to)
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

	fileAllow := "never"
	if g.AllowFileProtocol {
		fileAllow = "always"
	}
	configs := [][2]string{
		{"core.hooksPath", "/dev/null"},
		{"protocol.file.allow", fileAllow},
		{"protocol.ext.allow", "never"},
		{"http.followRedirects", "false"},
	}
	token := ""
	authUser := "x-access-token"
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
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + dir,
		"LANG=C",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_COUNT=" + strconv.Itoa(len(configs)),
	}
	for i, kv := range configs {
		env = append(env,
			fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, kv[0]),
			fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, kv[1]),
		)
	}
	env = append(env, extraEnv...)
	cmd.Env = env

	stdout := &boundedBuffer{limit: maxGitOutputBytes}
	stderr := &boundedBuffer{limit: 1 << 20}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	cleanStderr := redactToken(stderr.String(), authUser, token)
	if err != nil {
		if cleanStderr != "" {
			return nil, cleanStderr, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(cleanStderr))
		}
		return nil, cleanStderr, fmt.Errorf("git %s: %w", args[0], err)
	}
	if stdout.overflow {
		return nil, cleanStderr, fmt.Errorf("git %s: output exceeded %d bytes", args[0], maxGitOutputBytes)
	}
	return stdout.Bytes(), cleanStderr, nil
}

type boundedBuffer struct {
	bytes.Buffer
	limit    int
	overflow bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	remaining := b.limit - b.Len()
	if remaining <= 0 {
		b.overflow = true
		return n, nil
	}
	if len(p) > remaining {
		p = p[:remaining]
		b.overflow = true
	}
	_, _ = b.Buffer.Write(p)
	return n, nil
}

func redactToken(s, username, token string) string {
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
	basic := base64.StdEncoding.EncodeToString([]byte(username+":"+token))
	return strings.ReplaceAll(s, basic, "[REDACTED]")
}

func sanitizeCommitSubject(msg string) string {
	msg = strings.ReplaceAll(msg, "\r\n", " ")
	msg = strings.ReplaceAll(msg, "\n", " ")
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return "Implementation snapshot"
	}
	if len(msg) > 200 {
		msg = strings.TrimSpace(msg[:200])
	}
	return msg
}

func normalizePathspecs(paths []string) []string {
	seen := map[string]struct{}{}
	for _, raw := range paths {
		p := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
		p = strings.TrimPrefix(p, "./")
		p = strings.TrimSuffix(p, "/")
		if p == "" || p == "." || p == "**" {
			return nil // repo-wide
		}
		// Strip trailing /** for git pathspec compatibility.
		p = strings.TrimSuffix(p, "/**")
		p = path.Clean(p)
		if p == "" || p == "." {
			return nil
		}
		if strings.ContainsAny(p, "*?[") {
			seen[":(glob)"+p] = struct{}{}
		} else {
			seen[p] = struct{}{}
		}
	}
	return sortedKeys(seen)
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

// Keep unused imports guard satisfied.
var _ = io.EOF
