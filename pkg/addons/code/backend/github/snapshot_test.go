// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

package github

import (
	"context"
	"errors"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/code/backend"
)

// snapshotDate is when the fixture runner took its snapshot: now, as a real
// runner stamps it.
var snapshotDate = time.Now().UTC().Format(time.RFC3339)

func snapshotCommand(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	command := exec.Command("git", args...)
	command.Dir = dir
	command.Stdin = strings.NewReader(stdin)
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Railgrid Runner", "GIT_AUTHOR_EMAIL=runner@localhost", "GIT_AUTHOR_DATE=" + snapshotDate, "GIT_COMMITTER_NAME=Railgrid Runner", "GIT_COMMITTER_EMAIL=runner@localhost", "GIT_COMMITTER_DATE=" + snapshotDate}
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

// rawCommit writes a commit object verbatim, for shapes git's porcelain would
// never produce, and bundles it as the runner would.
func rawCommit(t *testing.T, source, object string) (string, []byte) {
	t.Helper()
	commit := snapshotCommand(t, source, object, "hash-object", "-t", "commit", "-w", "--stdin")
	snapshotCommand(t, source, "", "update-ref", "refs/heads/runner-result", commit)
	path := filepath.Join(source, commit+".bundle")
	parent := strings.TrimPrefix(strings.Split(object, "\n")[1], "parent ")
	snapshotCommand(t, source, "", "bundle", "create", "--version=2", path, "refs/heads/runner-result", "^"+parent)
	bundle, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return commit, bundle
}

func TestSnapshotVerifiesActualGitBundleAndCanonicalMetadata(t *testing.T) {
	source := t.TempDir()
	snapshotCommand(t, source, "", "init", "--bare", ".")
	tree := snapshotCommand(t, source, "", "mktree")
	base := snapshotCommand(t, source, "base\n", "commit-tree", tree)
	commit := snapshotCommand(t, source, "Implementation snapshot\n", "commit-tree", tree, "-p", base)
	snapshotCommand(t, source, "", "update-ref", "refs/heads/runner-result", commit)
	bundlePath := filepath.Join(source, "result.bundle")
	snapshotCommand(t, source, "", "bundle", "create", "--version=2", bundlePath, "refs/heads/runner-result", "^"+base)
	bundle, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	identity := func(unix int64) string {
		return "Railgrid Runner <runner@localhost> " + strconv.FormatInt(unix, 10) + " +0000"
	}
	canonical := func(author, committer string) string {
		return "tree " + tree + "\nparent " + base + "\nauthor " + author + "\ncommitter " + committer + "\n\nImplementation snapshot\n"
	}
	now := time.Now().Unix()
	for _, kind := range []string{"valid", "coordinator subject", "subject not the one named", "canonical commit under a named subject", "wrong tree", "wrong base", "wrong commit", "private metadata", "truncated bundle", "epoch date", "future date", "author and committer differ", "extra header"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			snapshotCommand(t, dir, "", "init", "--bare", ".")
			snapshotCommand(t, dir, "", "fetch", source, base)
			input := backend.Snapshot{BaseCommit: base, Commit: commit, Tree: tree, Bundle: bundle}
			switch kind {
			case "coordinator subject", "subject not the one named":
				// The subject the coordinator named is what the commit must
				// say; the same commit under a different named subject is
				// private metadata, exactly as a model-written message is.
				input.Commit, input.Bundle = rawCommit(t, source, "tree "+tree+"\nparent "+base+"\nauthor "+identity(now)+"\ncommitter "+identity(now)+"\n\nENG-4: test\n")
				input.Message = "ENG-4: test"
				if kind == "subject not the one named" {
					input.Message = "ENG-5: something else"
				}
			case "canonical commit under a named subject":
				input.Message = "ENG-4: test"
			case "wrong tree":
				input.Tree = strings.Repeat("1", 40)
			case "wrong base":
				input.BaseCommit = strings.Repeat("1", 40)
			case "wrong commit":
				input.Commit = strings.Repeat("1", 40)
			case "truncated bundle":
				input.Bundle = bundle[:len(bundle)/2]
			case "private metadata":
				input.Commit = snapshotCommand(t, source, "private implementation notes\n", "commit-tree", tree, "-p", base)
				snapshotCommand(t, source, "", "update-ref", "refs/heads/runner-result", input.Commit)
				other := filepath.Join(source, "private.bundle")
				snapshotCommand(t, source, "", "bundle", "create", "--version=2", other, "refs/heads/runner-result", "^"+base)
				input.Bundle, err = os.ReadFile(other)
				if err != nil {
					t.Fatal(err)
				}
			case "epoch date":
				// The pre-2026 fixed stamp: a commit "from 2000" is a fabrication now.
				input.Commit, input.Bundle = rawCommit(t, source, canonical(identity(946684800), identity(946684800)))
			case "future date":
				input.Commit, input.Bundle = rawCommit(t, source, canonical(identity(now+2*int64(snapshotClockSkew/time.Second)), identity(now+2*int64(snapshotClockSkew/time.Second))))
			case "author and committer differ":
				input.Commit, input.Bundle = rawCommit(t, source, canonical(identity(now), identity(now-60)))
			case "extra header":
				object := "tree " + tree + "\nparent " + base + "\nauthor " + identity(now) + "\ncommitter " + identity(now) + "\nencoding utf-8\n\nImplementation snapshot\n"
				input.Commit, input.Bundle = rawCommit(t, source, object)
			}
			err := (&snapshotGit{dir: dir}).verify(context.Background(), input)
			if (kind == "valid" || kind == "coordinator subject") && err != nil {
				t.Fatal(err)
			}
			if kind != "valid" && kind != "coordinator subject" && err == nil {
				t.Fatalf("accepted %s", kind)
			}
		})
	}
}
func TestBranchValidationRejectsRefAndOptionInjection(t *testing.T) {
	for _, branch := range []string{"", "--all", "refs/../main", "main.lock", ".hidden/main", "head@{1}", "main\nother", "a//b", "main:other"} {
		if validBranch(branch) {
			t.Errorf("accepted %q", branch)
		}
	}
	for _, branch := range []string{"main", "feature/example", "factory/attempt-1"} {
		if !validBranch(branch) {
			t.Errorf("rejected %q", branch)
		}
	}
}

func TestSnapshotPushUsesAtomicAbsentAndExpectedHeadLeases(t *testing.T) {
	root := t.TempDir()
	remoteDir := filepath.Join(root, "remote.git")
	if err := os.Mkdir(remoteDir, 0700); err != nil {
		t.Fatal(err)
	}
	snapshotCommand(t, remoteDir, "", "init", "--bare", ".")
	snapshotCommand(t, remoteDir, "", "config", "http.receivepack", "true")
	executable, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(&cgi.Handler{Path: executable, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}})
	defer server.Close()
	dir := t.TempDir()
	snapshotCommand(t, dir, "", "init", "--bare", ".")
	tree := snapshotCommand(t, dir, "", "mktree")
	first := snapshotCommand(t, dir, "first\n", "commit-tree", tree)
	second := snapshotCommand(t, dir, "second\n", "commit-tree", tree, "-p", first)
	third := snapshotCommand(t, dir, "third\n", "commit-tree", tree, "-p", first)
	g := &snapshotGit{dir: dir}
	remote := server.URL + "/remote.git"
	ctx := context.Background()
	if err := g.advance(ctx, remote, first, "feature", ""); err != nil {
		t.Fatal(err)
	}
	if err := g.advance(ctx, remote, second, "feature", ""); err == nil {
		t.Fatal("absent lease overwrote existing branch")
	}
	if err := g.advance(ctx, remote, second, "feature", first); err != nil {
		t.Fatal(err)
	}
	if err := g.advance(ctx, remote, third, "feature", first); err == nil {
		t.Fatal("stale lease overwrote concurrent branch update")
	}
	if got := snapshotCommand(t, remoteDir, "", "rev-parse", "refs/heads/feature"); got != second {
		t.Fatalf("unexpected remote head %s", got)
	}
}

func TestClassifyPushFailureDistinguishesForbiddenRejectedAndLeaseRaces(t *testing.T) {
	token := "ghp_superSecretTokenValue123"
	cases := []struct {
		name         string
		stderr       string
		wantSentinel error
		wantContain  []string
		notContain   []string
	}{
		{
			name: "fine-grained PAT missing write access",
			stderr: "remote: Write access to repository not granted.\n" +
				"fatal: unable to access 'https://x-access-token:" + token + "@github.com/railgrid/website.git/': The requested URL returned error: 403",
			wantSentinel: backend.ErrPushForbidden,
			wantContain:  []string{"railgrid/website", "Contents: Read and write"},
			notContain:   []string{token},
		},
		{
			name:         "classic permission denied",
			stderr:       "remote: Permission to railgrid/website.git denied to alice.\nfatal: unable to access 'https://github.com/railgrid/website.git/': The requested URL returned error: 403",
			wantSentinel: backend.ErrPushForbidden,
			wantContain:  []string{"railgrid/website"},
		},
		{
			name: "ruleset GH013 rejection",
			stderr: "remote: error: GH013: Repository rule violations found for refs/heads/agents/run-1.\n" +
				"remote: - Changes must be made through a pull request.\n" +
				"To https://github.com/railgrid/website.git\n ! [remote rejected] abc -> refs/heads/agents/run-1 (push declined due to repository rule violations)",
			wantSentinel: backend.ErrPushRejected,
			wantContain:  []string{"GH013", "Repository rule violations found"},
		},
		{
			name:         "lease race stays transient",
			stderr:       "To https://github.com/railgrid/website.git\n ! [rejected] abc -> refs/heads/agents/run-1 (stale info)\nerror: failed to push some refs",
			wantSentinel: nil,
			wantContain:  []string{"git branch publication failed"},
		},
		{
			name: "403 rate limit stays transient",
			stderr: "remote: You have exceeded a secondary rate limit. Please wait a few minutes before you try again.\n" +
				"fatal: unable to access 'https://github.com/railgrid/website.git/': The requested URL returned error: 403",
			wantSentinel: nil,
			wantContain:  []string{"git branch publication failed"},
		},
		{
			name:         "non-ASCII ruleset message truncates on rune boundary",
			stderr:       "remote: error: GH013: Repository rule violations — " + strings.Repeat("é", 220),
			wantSentinel: backend.ErrPushRejected,
			wantContain:  []string{"GH013", "..."},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := classifyPushFailure("railgrid/website", "agents/run-1", tc.stderr, token)
			if tc.wantSentinel != nil && !errors.Is(err, tc.wantSentinel) {
				t.Fatalf("classifyPushFailure = %v, want %v", err, tc.wantSentinel)
			}
			if tc.wantSentinel == nil && (errors.Is(err, backend.ErrPushForbidden) || errors.Is(err, backend.ErrPushRejected)) {
				t.Fatalf("lease race misclassified as permanent: %v", err)
			}
			msg := err.Error()
			if !utf8.ValidString(msg) {
				t.Fatalf("error is invalid UTF-8: %q", msg)
			}
			for _, sub := range tc.wantContain {
				if !strings.Contains(msg, sub) {
					t.Fatalf("error %q missing %q", msg, sub)
				}
			}
			for _, forbidden := range tc.notContain {
				if strings.Contains(msg, forbidden) {
					t.Fatalf("error leaked secret %q: %q", forbidden, msg)
				}
			}
		})
	}
	if scrubbed := sanitizeGitStderr("https://x-access-token:"+token+"@github.com", token); strings.Contains(scrubbed, token) || !strings.Contains(scrubbed, "[REDACTED]") {
		t.Fatalf("token not scrubbed: %q", scrubbed)
	}
}

func TestVerifySnapshotRootCommitForUnbornBranch(t *testing.T) {
	source := t.TempDir()
	snapshotCommand(t, source, "", "init", "--bare", ".")
	tree := snapshotCommand(t, source, "", "mktree")
	rootCommit := snapshotCommand(t, source, "Implementation snapshot\n", "commit-tree", tree)
	snapshotCommand(t, source, "", "update-ref", "refs/heads/runner-result", rootCommit)
	bundlePath := filepath.Join(source, "root.bundle")
	snapshotCommand(t, source, "", "bundle", "create", "--version=2", bundlePath, "refs/heads/runner-result")
	bundle, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	snapshotCommand(t, dest, "", "init", "--bare", ".")
	input := backend.Snapshot{BaseCommit: "", Commit: rootCommit, Tree: tree, Bundle: bundle}
	if err := (&snapshotGit{dir: dest}).verify(context.Background(), input); err != nil {
		t.Fatalf("expected root commit bundle to verify for unborn branch (P0 #7): %v", err)
	}
}
