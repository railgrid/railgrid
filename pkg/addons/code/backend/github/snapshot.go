// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	api "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
)

const MaxSnapshotBundleBytes = 25 << 20

var _ backend.SnapshotPublisher = (*Backend)(nil)

func (b *Backend) VerifySnapshot(ctx context.Context, conn *api.Connection, cred backend.Credential, repo *api.Repository, input backend.Snapshot) error {
	return b.withSnapshot(ctx, conn, cred, repo, input, nil)
}
func (b *Backend) PublishSnapshot(ctx context.Context, conn *api.Connection, cred backend.Credential, repo *api.Repository, input backend.Snapshot, branch, expected string) error {
	if !validBranch(branch) || expected != "" && !objectID.MatchString(expected) {
		return errors.New("invalid branch lease")
	}
	return b.withSnapshot(ctx, conn, cred, repo, input, func(ctx context.Context, g *snapshotGit, remote string) error {
		return g.advance(ctx, remote, input.Commit, branch, expected)
	})
}
func (b *Backend) withSnapshot(ctx context.Context, conn *api.Connection, cred backend.Credential, repo *api.Repository, input backend.Snapshot, apply func(context.Context, *snapshotGit, string) error) error {
	if (input.BaseCommit != "" && !objectID.MatchString(input.BaseCommit)) || !objectID.MatchString(input.Commit) || !objectID.MatchString(input.Tree) || input.BaseCommit == input.Commit || len(input.Bundle) == 0 || len(input.Bundle) > MaxSnapshotBundleBytes || !validSnapshotMessage(input.Message) {
		return errors.New("invalid bounded Git snapshot")
	}
	if _, err := b.collaborationClient(ctx, conn, cred, repo); err != nil {
		return err
	}
	base := "https://github.com"
	if conn.Spec.BaseURL != "" {
		u, err := url.Parse(conn.Spec.BaseURL)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("invalid Git host")
		}
		// The Git transport uses the GHES origin, not the REST /api/v3 prefix.
		base = u.Scheme + "://" + u.Host
	}
	repoSlug := owner(conn, repo) + "/" + repo.Spec.Name
	remote := base + "/" + url.PathEscape(owner(conn, repo)) + "/" + url.PathEscape(repo.Spec.Name) + ".git"
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "code-snapshot-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	g := &snapshotGit{dir: dir, token: cred.Token, repoSlug: repoSlug}
	if _, err = g.run(ctx, "init", "--bare", "."); err != nil {
		return err
	}
	if input.BaseCommit != "" {
		if _, stderr, err := g.runWithStderr(ctx, "fetch", "--no-tags", "--depth=1", "--filter=blob:none", remote, input.BaseCommit); err != nil {
			if isForbiddenGitStderr(sanitizeGitStderr(stderr, g.token)) {
				return fmt.Errorf("%w: connection credential cannot access %s (verify token repository permissions)", backend.ErrPushForbidden, g.repoSlug)
			}
			return errors.New("snapshot base commit unavailable")
		}
	}
	if err := g.verify(ctx, input); err != nil {
		return err
	}
	if apply != nil {
		return apply(ctx, g, remote)
	}
	return nil
}

func (g *snapshotGit) verify(ctx context.Context, input backend.Snapshot) error {
	bundlePath := filepath.Join(g.dir, "snapshot.bundle")
	if err := os.WriteFile(bundlePath, input.Bundle, 0600); err != nil {
		return err
	}
	if _, err := g.run(ctx, "bundle", "verify", bundlePath); err != nil {
		return errors.New("snapshot bundle prerequisites invalid")
	}
	heads, err := g.run(ctx, "bundle", "list-heads", bundlePath)
	if err != nil || strings.TrimSpace(heads) != input.Commit+" refs/heads/runner-result" {
		return errors.New("snapshot bundle must expose only the exact result commit")
	}
	if _, err = g.run(ctx, "bundle", "unbundle", bundlePath); err != nil {
		return errors.New("snapshot bundle import failed")
	}
	raw, err := g.run(ctx, "cat-file", "commit", input.Commit)
	if err != nil {
		return errors.New("snapshot commit unavailable")
	}
	if err := verifySnapshotCommit(raw, input.Tree, input.BaseCommit, input.Message, time.Now()); err != nil {
		return err
	}
	tree, err := g.run(ctx, "rev-parse", input.Commit+"^{tree}")
	if err != nil || strings.TrimSpace(tree) != input.Tree {
		return errors.New("snapshot tree mismatch")
	}
	return nil
}

// The public Railgrid Runner snapshot format. A snapshot commit is verified
// header by header: exactly one parent (the approved base), the tree the
// runner reported, a fixed public identity, no other headers (nothing signed,
// merged or re-encoded can ride along) and a message that is exactly the one
// the coordinator named — the canonical one when it named none. The one
// value the runner chooses is the time it took the snapshot, which must be
// the same for author and committer and fall in a window that rules out a
// fabricated past or future without failing an honest clock.
const (
	snapshotIdentity = "Railgrid Runner <runner@localhost>"
	snapshotMessage  = "Implementation snapshot\n"
	// maxSnapshotMessageBytes bounds a coordinator's subject line.
	maxSnapshotMessageBytes = 200
	// snapshotClockSkew is how far ahead of this host a worker's clock may be.
	snapshotClockSkew = time.Hour
)

// snapshotNotBefore is the earliest a snapshot can honestly have been taken.
var snapshotNotBefore = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

// validSnapshotMessage admits an empty subject (canonical) or one printable
// line within the bound.
func validSnapshotMessage(message string) bool {
	if message == "" {
		return true
	}
	if len(message) > maxSnapshotMessageBytes || strings.TrimSpace(message) != message {
		return false
	}
	for _, r := range message {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func verifySnapshotCommit(raw, tree, base, subject string, now time.Time) error {
	invalid := errors.New("snapshot must contain one parent and canonical public metadata")
	expected := snapshotMessage
	if subject != "" {
		expected = subject + "\n"
	}
	headers, message, ok := strings.Cut(raw, "\n\n")
	if !ok || message != expected {
		return invalid
	}
	lines := strings.Split(headers, "\n")
	var authorIdx int
	if base == "" {
		// Unborn/initial root commit has no parent header.
		if len(lines) != 3 || lines[0] != "tree "+tree {
			return invalid
		}
		authorIdx = 1
	} else {
		if len(lines) != 4 || lines[0] != "tree "+tree || lines[1] != "parent "+base {
			return invalid
		}
		authorIdx = 2
	}
	author, ok := strings.CutPrefix(lines[authorIdx], "author ")
	if !ok {
		return invalid
	}
	committer, ok := strings.CutPrefix(lines[authorIdx+1], "committer ")
	if !ok || committer != author {
		return invalid
	}
	stamp, ok := strings.CutPrefix(author, snapshotIdentity+" ")
	if !ok {
		return invalid
	}
	seconds, zone, ok := strings.Cut(stamp, " ")
	if !ok || zone != "+0000" {
		return invalid
	}
	unix, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil || strconv.FormatInt(unix, 10) != seconds {
		return invalid
	}
	taken := time.Unix(unix, 0).UTC()
	if taken.Before(snapshotNotBefore) || taken.After(now.Add(snapshotClockSkew)) {
		return errors.New("snapshot time is outside the accepted window")
	}
	return nil
}

type snapshotGit struct{ dir, token, repoSlug string }
type boundedGitOutput struct {
	bytes.Buffer
	overflow bool
}

func (w *boundedGitOutput) Write(p []byte) (int, error) {
	n := len(p)
	remaining := (1 << 20) - w.Len()
	if len(p) > remaining {
		p = p[:remaining]
		w.overflow = true
	}
	_, _ = w.Buffer.Write(p)
	return n, nil
}
func (g *snapshotGit) run(ctx context.Context, args ...string) (string, error) {
	stdout, _, err := g.runWithStderr(ctx, args...)
	return stdout, err
}

func (g *snapshotGit) runWithStderr(ctx context.Context, args ...string) (string, string, error) {
	command := exec.CommandContext(ctx, "git", args...)
	command.Dir = g.dir
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + g.dir, "LANG=C", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_COUNT=5", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+g.token)), "GIT_CONFIG_KEY_1=core.hooksPath", "GIT_CONFIG_VALUE_1=/dev/null", "GIT_CONFIG_KEY_2=protocol.file.allow", "GIT_CONFIG_VALUE_2=never", "GIT_CONFIG_KEY_3=protocol.ext.allow", "GIT_CONFIG_VALUE_3=never", "GIT_CONFIG_KEY_4=http.followRedirects", "GIT_CONFIG_VALUE_4=false"}
	var output boundedGitOutput
	var stderr boundedGitOutput
	command.Stdout = &output
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		return "", stderr.String(), errors.New("git snapshot command failed")
	}
	if output.overflow {
		return "", stderr.String(), errors.New("git snapshot command output exceeds limit")
	}
	return output.String(), stderr.String(), nil
}

// advance is the single receive-pack dispatch; failure never triggers a fallback push.
func (g *snapshotGit) advance(ctx context.Context, remote, commit, branch, expected string) error {
	if !validBranch(branch) || !objectID.MatchString(commit) || expected != "" && !objectID.MatchString(expected) {
		return errors.New("invalid branch lease")
	}
	_, stderr, err := g.runWithStderr(ctx, "push", "--porcelain", "--force-with-lease=refs/heads/"+branch+":"+expected, remote, commit+":refs/heads/"+branch)
	if err != nil {
		return classifyPushFailure(g.repoSlug, branch, stderr, g.token)
	}
	return nil
}

func sanitizeGitStderr(raw, token string) string {
	s := raw
	if token != "" {
		s = strings.ReplaceAll(s, token, "[REDACTED]")
		s = strings.ReplaceAll(s, url.QueryEscape(token), "[REDACTED]")
		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
		s = strings.ReplaceAll(s, basic, "[REDACTED]")
	}
	return strings.TrimSpace(s)
}

func isForbiddenGitStderr(scrubbed string) bool {
	lower := strings.ToLower(scrubbed)
	for _, transient := range []string{
		"rate limit",
		"abuse detection",
		"secondary rate limit",
		"too many requests",
		"temporarily unavailable",
	} {
		if strings.Contains(lower, transient) {
			return false
		}
	}
	for _, marker := range []string{
		"permission to ",
		"write access to repository not granted",
		"resource not accessible by personal access token",
		"resource not accessible by integration",
		"returned error: 403",
		"returned error: 401",
		"authentication failed",
		"could not read username",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func isDeterministicPushRejectedStderr(scrubbed string) bool {
	lower := strings.ToLower(scrubbed)
	for _, marker := range []string{
		"gh006",
		"gh013",
		"protected branch",
		"repository rule violations",
		"pre-receive hook declined",
		"cannot force-push to this branch",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func stripControlChars(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

func extractRemoteRejectionDetail(scrubbed string) string {
	var parts []string
	for _, line := range strings.Split(scrubbed, "\n") {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if !strings.HasPrefix(strings.ToLower(trimmed), "remote:") {
			continue
		}
		msg := strings.TrimSpace(stripControlChars(trimmed[len("remote:"):]))
		if msg == "" {
			continue
		}
		lower := strings.ToLower(msg)
		if strings.HasPrefix(lower, "http://") ||
			strings.HasPrefix(lower, "https://") ||
			strings.HasPrefix(lower, "total ") ||
			strings.HasPrefix(lower, "counting objects") ||
			strings.HasPrefix(lower, "compressing objects") ||
			strings.HasPrefix(lower, "writing objects") ||
			strings.HasPrefix(lower, "resolving deltas") {
			continue
		}
		parts = append(parts, msg)
	}
	out := strings.Join(parts, "; ")
	if utf8.RuneCountInString(out) > 200 {
		out = strings.TrimSpace(string([]rune(out)[:197])) + "..."
	}
	return out
}

func classifyPushFailure(repoSlug, branch, stderr, token string) error {
	scrubbed := sanitizeGitStderr(stderr, token)
	if isForbiddenGitStderr(scrubbed) {
		if repoSlug != "" {
			return fmt.Errorf("%w: connection credential cannot push to %s (verify the token has Contents: Read and write permission)", backend.ErrPushForbidden, repoSlug)
		}
		return fmt.Errorf("%w: connection credential cannot push to remote repository (verify the token has Contents: Read and write permission)", backend.ErrPushForbidden)
	}
	if isDeterministicPushRejectedStderr(scrubbed) {
		if detail := extractRemoteRejectionDetail(scrubbed); detail != "" {
			return fmt.Errorf("%w: %s", backend.ErrPushRejected, detail)
		}
		return fmt.Errorf("%w: remote rejected push to branch %s", backend.ErrPushRejected, branch)
	}
	return errors.New("git branch publication failed; inspect the exact branch head before retrying")
}
