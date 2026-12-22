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

package harness

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// GitWorktree represents one entry from `git worktree list --porcelain`.
type GitWorktree struct {
	Path   string
	Branch string
}

// CleanGitEnv returns the current process environment with all GIT_* variables
// removed, GIT_TERMINAL_PROMPT=0 set, and any extra entries appended.
func CleanGitEnv(extra ...string) []string {
	environ := os.Environ()
	env := make([]string, 0, len(environ)+len(extra)+1)
	for _, entry := range environ {
		key, _, ok := strings.Cut(entry, "=")
		if ok && strings.HasPrefix(key, "GIT_") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "GIT_TERMINAL_PROMPT=0")
	return append(env, extra...)
}

// ParseGitWorktreePorcelain parses `git worktree list --porcelain` output into
// structured worktree entries.
func ParseGitWorktreePorcelain(out string) []GitWorktree {
	var entries []GitWorktree
	var cur GitWorktree
	flush := func() {
		if cur.Path != "" {
			entries = append(entries, cur)
			cur = GitWorktree{}
		}
	}
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			flush()
			continue
		}
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur.Path = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
		case strings.HasPrefix(line, "branch "):
			b := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			cur.Branch = strings.TrimPrefix(b, "refs/heads/")
		}
	}
	flush()
	return entries
}

// ListGitWorktrees runs `git worktree list --porcelain` on repoDir with a
// sanitized environment and hooks/fsmonitor disabled.
func ListGitWorktrees(ctx context.Context, repoDir string) ([]GitWorktree, error) {
	cmd := exec.CommandContext(ctx, "git", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-C", repoDir, "worktree", "list", "--porcelain") //nolint:gosec // fixed git binary, validated dir
	cmd.Env = CleanGitEnv("GIT_OPTIONAL_LOCKS=0")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return ParseGitWorktreePorcelain(stdout.String()), nil
}

// GitRepoTopLevel returns the symlink-resolved top-level directory of the git
// working tree containing dir.
func GitRepoTopLevel(ctx context.Context, dir string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-C", dir, "rev-parse", "--show-toplevel") //nolint:gosec // fixed git binary, validated dir
	cmd.Env = CleanGitEnv("GIT_OPTIONAL_LOCKS=0")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(strings.TrimSpace(stdout.String()))
}
