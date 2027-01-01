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
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// ErrSyncConflict reports that upstream diverged on paths that also have local
// modifications, so auto-publish paused instead of force-pushing or
// overwriting remote changes.
var ErrSyncConflict = errors.New("source workspace sync conflict")

// SourceWorkspaceScope identifies a shared git-backed SourceWorkspace checkout.
// Name is the SourceWorkspace CR name; UID pins the incarnation so a recreated
// CR never inherits a deleted checkout directory.
type SourceWorkspaceScope struct {
	Cluster string
	Name    string
	UID     string
}

// ClosureSpec defines the subset of a SourceWorkspace visible to or watched by
// a single Project.
type ClosureSpec struct {
	// Path is the normalized repo-relative owned root (default ".").
	Path string
	// IncludePaths lists shared paths/globs included in the closure.
	IncludePaths []string
	// WorkflowFile is the optional repo-relative CI workflow path.
	WorkflowFile string
	// RootManifests lists extra root manifest paths (e.g. pnpm-workspace.yaml,
	// package.json, go.mod) included in dev-sandbox closures.
	RootManifests []string
}

// OwnershipKind classifies a repo-relative path relative to one Project.
type OwnershipKind string

const (
	OwnershipOwned     OwnershipKind = "owned"
	OwnershipShared    OwnershipKind = "shared"
	OwnershipSibling   OwnershipKind = "sibling"
	OwnershipWorkspace OwnershipKind = "workspace"
)

// CommitSummary is one commit returned by path-scoped git log.
type CommitSummary struct {
	SHA        string    `json:"sha"`
	ShortSHA   string    `json:"shortSHA"`
	Subject    string    `json:"subject"`
	Body       string    `json:"body,omitempty"`
	Author     string    `json:"author,omitempty"`
	Email      string    `json:"email,omitempty"`
	AuthoredAt time.Time `json:"authoredAt,omitempty"`
	Parents    []string  `json:"parents,omitempty"`
	// Paths lists changed paths within this commit (bounded, optional).
	Paths []string `json:"paths,omitempty"`
}

// LogOptions configures path-scoped commit history queries.
type LogOptions struct {
	// ClosurePaths restricts history to commits touching any of these
	// repo-relative paths/globs (typically Path + IncludePaths + WorkflowFile).
	// Empty returns repo-wide history.
	ClosurePaths []string
	// Limit bounds the number of commits returned (default 50, max 200).
	Limit int
	// Ref is an optional starting revision (default HEAD).
	Ref string
}

// HistoryReader is the git-backed history/restore interface consumed by
// apps-workflows (commit history, discovery, subpath restore).
type HistoryReader interface {
	// HeadCommit returns the local git HEAD commit SHA (empty if unborn).
	HeadCommit(ctx context.Context, scope SourceWorkspaceScope) (string, error)
	// Log returns commits touching opts.ClosurePaths in reverse topological order.
	Log(ctx context.Context, scope SourceWorkspaceScope, opts LogOptions) ([]CommitSummary, error)
	// ReadAtCommit returns the raw bytes of relPath at commitSHA.
	ReadAtCommit(ctx context.Context, scope SourceWorkspaceScope, commitSHA, relPath string) ([]byte, error)
	// ListTreeAtCommit returns repo-relative file entries at commitSHA,
	// optionally restricted to pathPrefix ("." or "" for full repo).
	ListTreeAtCommit(ctx context.Context, scope SourceWorkspaceScope, commitSHA, pathPrefix string) ([]FileInfo, error)
	// RestoreSubpath replaces ONLY files under ownedPath from commitSHA,
	// leaving sibling apps and paths outside ownedPath untouched.
	// preservePaths lists paths inside ownedPath that should not be removed.
	RestoreSubpath(ctx context.Context, scope SourceWorkspaceScope, commitSHA, ownedPath string, preservePaths []string) (ReplaceTreeResult, error)
}

// ClosureSnapshot is a repo-relative snapshot of files matching a Project's
// ClosureSpec, consumed by dev-infra for full sandbox syncs.
type ClosureSnapshot struct {
	Revision      uint64
	HeadCommitSHA string
	Files         []File
	Paths         []string
	// Skipped lists paths omitted due to size or safety checks.
	Skipped []string
}

// ClosureDelta is an incremental diff of files matching a Project's
// ClosureSpec since a previous revision/commit, consumed by dev-infra for
// delta sandbox syncs.
type ClosureDelta struct {
	// FullRequired is true when the baseline is unknown/unavailable or too far
	// behind, signaling the caller to fall back to ReadClosureSnapshot.
	FullRequired  bool
	Revision      uint64
	HeadCommitSHA string
	// Changed holds complete bytes for added/modified files in the closure.
	Changed []File
	// Deleted lists repo-relative paths removed from the closure.
	Deleted []string
	// ChangedPaths lists all changed repo-relative paths observed in the delta
	// (including deletions), useful for triggering cross-project reload rules.
	ChangedPaths []string
}

// SnapshotReader is the scoped closure snapshot and delta interface consumed by
// dev-infra for Tier 2 dev sandbox syncs.
type SnapshotReader interface {
	// ReadClosureSnapshot returns all files in the SourceWorkspace matching closure.
	ReadClosureSnapshot(ctx context.Context, scope SourceWorkspaceScope, closure ClosureSpec) (ClosureSnapshot, error)
	// ReadClosureDelta returns files added, modified, or deleted within closure
	// since (sinceRevision, sinceCommitSHA). Sets FullRequired=true when the
	// baseline cannot be diffed incrementally.
	ReadClosureDelta(ctx context.Context, scope SourceWorkspaceScope, sinceRevision uint64, sinceCommitSHA string, closure ClosureSpec) (ClosureDelta, error)
}

// CloneCredentials holds short-lived HTTPS git credentials obtained from the
// code add-on's mint-clone-token action.
type CloneCredentials struct {
	RemoteURL string
	Username  string
	Token     string
	ExpiresAt time.Time
	Scoped    bool
}

// CheckoutOptions configures EnsureCheckout.
type CheckoutOptions struct {
	// Branch is the target branch; empty uses remote default branch (or "main"
	// for unattached git-init directories).
	Branch string
	// Credentials, when non-nil and RemoteURL is non-empty, clones or attaches
	// the remote using shallow partial clone (--depth=1 --filter=blob:none).
	// When nil, EnsureCheckout initializes an unattached local git repo.
	Credentials *CloneCredentials
	// DefaultAuthorName / DefaultAuthorEmail configure local git commits.
	DefaultAuthorName  string
	DefaultAuthorEmail string
}

// CheckoutStatus reports the state of a local git checkout after EnsureCheckout.
type CheckoutStatus struct {
	Attached          bool
	Branch            string
	HeadCommitSHA     string
	UpstreamCommitSHA string
	DirtyPaths        []string
}

// GitStatus summarizes the working tree and index of a SourceWorkspace checkout.
type GitStatus struct {
	Attached          bool
	Branch            string
	HeadCommitSHA     string
	UpstreamCommitSHA string
	DirtyPaths        []string
	StagedPaths       []string
	ConflictPaths     []string
}

// SyncResult reports the outcome of fetching and auto-rebasing upstream changes.
type SyncResult struct {
	Updated           bool
	HeadCommitSHA     string
	UpstreamCommitSHA string
	ChangedPaths      []string
	Conflict          bool
	ConflictPaths     []string
}

// PublishOptions configures creating a local commit and publishing it upstream.
type PublishOptions struct {
	Message        string
	AuthorName     string
	AuthorEmail    string
	Branch         string
	TargetBranch   string // remote PR branch (e.g. "railgrid/<sws>") when PublishMode is "pullRequest"
	ExpectedHead   string
	PublishMode    string // "direct" | "pullRequest"
	BaseBranch     string
	Credentials    *CloneCredentials
	AllowEmptyPush bool
}

// PublishResult reports the outcome of a commit/publish operation.
type PublishResult struct {
	CommitSHA         string
	TreeSHA           string
	BaseCommitSHA     string
	Message           string
	Bundle            []byte // git bundle containing CommitSHA (for code stage-snapshot / publish-snapshot)
	HasMore           bool   // true when additional dirty chunks remain to be committed/published
	Pushed            bool
	Conflict          bool
	ConflictPaths     []string
	UpstreamCommitSHA string
}

// SearchOptions configures repo-wide or closure-scoped text search.
type SearchOptions struct {
	Query      string
	PathPrefix string // "." or "" searches full workspace
	Closure    *ClosureSpec
	MaxResults int
	CaseFold   bool
}

// SearchMatch is one matching line returned by SearchFiles.
type SearchMatch struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Snippet string `json:"snippet"`
}

// GitWorkspace is the unified interface implemented by the git-backed
// SourceWorkspace engine.
type GitWorkspace interface {
	HistoryReader
	SnapshotReader

	EnsureCheckout(ctx context.Context, scope SourceWorkspaceScope, opts CheckoutOptions) (CheckoutStatus, error)
	AttachRemote(ctx context.Context, scope SourceWorkspaceScope, creds CloneCredentials, branch string) (CheckoutStatus, error)
	Status(ctx context.Context, scope SourceWorkspaceScope) (GitStatus, error)
	SyncRemote(ctx context.Context, scope SourceWorkspaceScope, creds CloneCredentials, branch string) (SyncResult, error)
	CommitLocal(ctx context.Context, scope SourceWorkspaceScope, opts PublishOptions) (PublishResult, error)
	SearchFiles(ctx context.Context, scope SourceWorkspaceScope, opts SearchOptions) ([]SearchMatch, error)
	DeleteCheckout(ctx context.Context, scope SourceWorkspaceScope) error
}

// NormalizeRepoPath returns the canonical repo-relative directory path for a
// Project binding. Empty or "." returns ".". Rejects control characters,
// whitespace, GitHub Actions expression syntax ("${{"), absolute paths, "..",
// and ".git".
func NormalizeRepoPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if trimmed == "" || trimmed == "." || trimmed == "./" {
		return ".", nil
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return "", fmt.Errorf("repository path %q cannot contain control characters or whitespace", raw)
		}
	}
	if strings.Contains(trimmed, "${{") {
		return "", fmt.Errorf("repository path %q cannot contain workflow expression syntax", raw)
	}
	if strings.HasPrefix(trimmed, "/") || path.IsAbs(trimmed) {
		return "", fmt.Errorf("repository path %q must be relative", raw)
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", fmt.Errorf("repository path %q cannot contain %q", raw, "..")
		}
		if strings.EqualFold(seg, ".git") {
			return "", fmt.Errorf("repository path %q cannot reference .git", raw)
		}
	}
	clean := path.Clean(trimmed)
	if clean == "." || clean == "" {
		return ".", nil
	}
	clean = strings.TrimPrefix(clean, "./")
	clean = strings.TrimSuffix(clean, "/")
	if clean == "" {
		return ".", nil
	}
	return clean, nil
}

// PathsOverlap reports whether two repository-relative Project owned paths
// overlap (equal, either is ".", or one is a directory prefix of the other).
func PathsOverlap(a, b string) (bool, error) {
	na, err := NormalizeRepoPath(a)
	if err != nil {
		return false, err
	}
	nb, err := NormalizeRepoPath(b)
	if err != nil {
		return false, err
	}
	if na == "." || nb == "." || na == nb {
		return true, nil
	}
	if strings.HasPrefix(na, nb+"/") || strings.HasPrefix(nb, na+"/") {
		return true, nil
	}
	return false, nil
}

// normalizeClosureFilePath validates a concrete repo-relative file path for
// closure and ownership checks. Unlike NormalizeRepoPath (which forbids
// whitespace for spec.repository.path), file paths may contain spaces (e.g.
// "apps/web/public/My Logo.png") while still rejecting control characters,
// "${{", absolute paths, "..", and ".git".
func normalizeClosureFilePath(raw string) (string, error) {
	normalized := strings.ReplaceAll(raw, "\\", "/")
	if strings.TrimSpace(normalized) == "" || strings.TrimSpace(normalized) == "." || strings.TrimSpace(normalized) == "./" {
		return ".", nil
	}
	for _, r := range normalized {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("file path %q cannot contain control characters", raw)
		}
	}
	if strings.Contains(normalized, "${{") {
		return "", fmt.Errorf("file path %q cannot contain workflow expression syntax", raw)
	}
	if strings.HasPrefix(normalized, "/") || path.IsAbs(normalized) {
		return "", fmt.Errorf("file path %q must be relative", raw)
	}
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." {
			return "", fmt.Errorf("file path %q cannot contain %q", raw, "..")
		}
		if strings.EqualFold(seg, ".git") {
			return "", fmt.Errorf("file path %q cannot reference .git", raw)
		}
	}
	clean := path.Clean(normalized)
	if clean == "." || clean == "" {
		return ".", nil
	}
	clean = strings.TrimPrefix(clean, "./")
	clean = strings.TrimSuffix(clean, "/")
	if clean == "" {
		return ".", nil
	}
	return clean, nil
}

// MatchesClosure reports whether relPath falls inside the given Project closure.
func MatchesClosure(relPath string, closure ClosureSpec) bool {
	p, err := normalizeClosureFilePath(relPath)
	if err != nil || p == "." {
		return false
	}
	owned, err := NormalizeRepoPath(closure.Path)
	if err != nil {
		return false
	}
	if owned == "." || p == owned || strings.HasPrefix(p, owned+"/") {
		return true
	}
	if wf := strings.TrimSpace(strings.ReplaceAll(closure.WorkflowFile, "\\", "/")); wf != "" {
		if nwf, err := NormalizeRepoPath(wf); err == nil && p == nwf {
			return true
		}
	}
	for _, inc := range closure.IncludePaths {
		if MatchRepoGlob(inc, p) {
			return true
		}
	}
	for _, rm := range closure.RootManifests {
		if MatchRepoGlob(rm, p) {
			return true
		}
	}
	return false
}

// NormalizeIncludeGlob validates and normalizes a repo-relative include/watch
// glob pattern, rejecting absolute paths, "..", ".git", control chars,
// whitespace, leading ":" (Git pathspec magic), and "${{". Consecutive "**"
// segments are collapsed to prevent backtracking blowups.
func NormalizeIncludeGlob(raw string) (string, error) {
	trimmed := strings.TrimSpace(strings.ReplaceAll(raw, "\\", "/"))
	if trimmed == "" {
		return "", errors.New("include path cannot be empty")
	}
	if strings.HasPrefix(trimmed, ":") {
		return "", fmt.Errorf("include path %q cannot start with %q", raw, ":")
	}
	if len([]byte(trimmed)) > MaxProjectPathBytes {
		return "", fmt.Errorf("include path %q is too long", raw)
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return "", fmt.Errorf("include path %q cannot contain control characters or whitespace", raw)
		}
	}
	if strings.Contains(trimmed, "${{") {
		return "", fmt.Errorf("include path %q cannot contain workflow expression syntax", raw)
	}
	if strings.HasPrefix(trimmed, "/") || path.IsAbs(trimmed) {
		return "", fmt.Errorf("include path %q must be relative", raw)
	}
	trimmed = strings.TrimPrefix(trimmed, "./")
	trimmed = strings.TrimSuffix(trimmed, "/")
	var out []string
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return "", fmt.Errorf("include path %q cannot contain %q", raw, "..")
		}
		if strings.EqualFold(seg, ".git") {
			return "", fmt.Errorf("include path %q cannot reference .git", raw)
		}
		if seg == "**" && len(out) > 0 && out[len(out)-1] == "**" {
			continue
		}
		out = append(out, seg)
	}
	if len(out) == 0 {
		return ".", nil
	}
	return strings.Join(out, "/"), nil
}

var validWorkflowFilenameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.(ya?ml)$`)

// ValidateWorkflowFile checks that raw names a safe direct YAML file under
// .github/workflows/ and returns its canonical ".github/workflows/<name>" path.
func ValidateWorkflowFile(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsRune(trimmed, '\\') {
		return "", fmt.Errorf("workflowFile %q must use forward slashes", raw)
	}
	if strings.Contains(trimmed, "${{") {
		return "", fmt.Errorf("workflowFile %q must not contain GitHub Actions expressions", raw)
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\t' {
			return "", fmt.Errorf("workflowFile %q must not contain whitespace or control characters", raw)
		}
	}
	norm, err := NormalizeRepoPath(trimmed)
	if err != nil {
		return "", fmt.Errorf("workflowFile: %w", err)
	}
	if norm == "." || norm == "" {
		return "", fmt.Errorf("workflowFile %q must name a YAML file under .github/workflows/", raw)
	}
	name := norm
	if strings.Contains(norm, "/") {
		const prefix = ".github/workflows/"
		if !strings.HasPrefix(norm, prefix) {
			return "", fmt.Errorf("workflowFile %q must be inside .github/workflows/", raw)
		}
		name = strings.TrimPrefix(norm, prefix)
		if name == "" || strings.Contains(name, "/") {
			return "", fmt.Errorf("workflowFile %q must be a direct YAML file under .github/workflows/", raw)
		}
	}
	if strings.Contains(name, "..") || !validWorkflowFilenameRE.MatchString(name) {
		return "", fmt.Errorf("workflowFile %q must match <name>.yml or <name>.yaml", raw)
	}
	return ".github/workflows/" + name, nil
}

// ValidateIncludePaths validates every entry in an includePaths or watchPaths
// slice using NormalizeIncludeGlob.
func ValidateIncludePaths(paths []string) error {
	for _, raw := range paths {
		if _, err := NormalizeIncludeGlob(raw); err != nil {
			return err
		}
	}
	return nil
}

// ClassifyPathOwnership classifies relPath relative to a Project's owned path,
// sibling Projects' owned paths, and shared includePaths/workflowFile.
// Precedence is strictly: sibling -> owned -> workflowFile/includePaths -> workspace,
// so neither a broad includePaths glob (like "**" or "apps/**") nor a direct CR
// patch overlapping a sibling (like path: ".") can shadow a sibling Project's
// owned path or bypass the write boundary.
func ClassifyPathOwnership(relPath, ownedPath string, includePaths []string, workflowFile string, siblingPaths []string) OwnershipKind {
	p, err := normalizeClosureFilePath(relPath)
	if err != nil || p == "." {
		return OwnershipWorkspace
	}
	for _, sib := range siblingPaths {
		ns, err := NormalizeRepoPath(sib)
		if err != nil {
			continue
		}
		if ns == "." || p == ns || strings.HasPrefix(p, ns+"/") {
			return OwnershipSibling
		}
	}
	owned, err := NormalizeRepoPath(ownedPath)
	if err != nil {
		return OwnershipWorkspace
	}
	if owned == "." || p == owned || strings.HasPrefix(p, owned+"/") {
		return OwnershipOwned
	}
	if wf := strings.TrimSpace(strings.ReplaceAll(workflowFile, "\\", "/")); wf != "" {
		if nwf, err := NormalizeRepoPath(wf); err == nil && p == nwf {
			return OwnershipShared
		}
	}
	for _, inc := range includePaths {
		if MatchRepoGlob(inc, p) {
			return OwnershipShared
		}
	}
	return OwnershipWorkspace
}

// MatchRepoGlob matches a repo-relative glob pattern (supporting "*", "?",
// character classes, and "**" recursive segments) against a normalized
// repo-relative file path. A bare directory prefix without wildcards matches
// both the exact path and descendants under it.
func MatchRepoGlob(pattern, relPath string) bool {
	pat, err := NormalizeIncludeGlob(pattern)
	if err != nil || pat == "" {
		return false
	}
	if pat == "." || pat == "**" {
		return true
	}
	if !strings.ContainsAny(pat, "*?[") {
		return relPath == pat || strings.HasPrefix(relPath, pat+"/")
	}
	return matchSegments(collapseDoubleStars(strings.Split(pat, "/")), strings.Split(relPath, "/"))
}

func collapseDoubleStars(segs []string) []string {
	out := make([]string, 0, len(segs))
	for _, s := range segs {
		if s == "**" && len(out) > 0 && out[len(out)-1] == "**" {
			continue
		}
		out = append(out, s)
	}
	return out
}

func matchSegments(patSegs, pathSegs []string) bool {
	pi, si := 0, 0
	starPI, starSI := -1, -1
	for si < len(pathSegs) {
		if pi < len(patSegs) && patSegs[pi] == "**" {
			starPI = pi
			starSI = si
			pi++
			continue
		}
		if pi < len(patSegs) {
			if ok, err := path.Match(patSegs[pi], pathSegs[si]); err == nil && ok {
				pi++
				si++
				continue
			}
		}
		if starPI >= 0 {
			pi = starPI + 1
			starSI++
			si = starSI
			continue
		}
		return false
	}
	for pi < len(patSegs) && patSegs[pi] == "**" {
		pi++
	}
	return pi == len(patSegs)
}
