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

package harnessplane

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/agent/supervisor"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/server"
)

const (
	// FolderModeWorktree creates an isolated per-session git worktree.
	FolderModeWorktree = "worktree"
	// FolderModeDirect edits the enrolled directory directly in place.
	FolderModeDirect = "direct"

	gitProbeTimeout    = 2 * time.Second
	maxFolderStatuses  = 32
	maxFolderPathLen   = 1024
	maxFolderReasonLen = 1024
	maxFolderBranchLen = 255
)

func clampFolderStatus(st FolderStatus) FolderStatus {
	st.Path = truncateTo(st.Path, maxFolderPathLen)
	st.Reason = truncateTo(st.Reason, maxFolderReasonLen)
	st.CurrentBranch = truncateTo(st.CurrentBranch, maxFolderBranchLen)
	st.DefaultBranch = truncateTo(st.DefaultBranch, maxFolderBranchLen)
	if st.DefaultMode != FolderModeWorktree && st.DefaultMode != FolderModeDirect {
		st.DefaultMode = ""
	}
	return st
}

// FolderSpec mirrors v1alpha1.EdgeFolderSpec.
type FolderSpec struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName,omitempty"`
	Path        string `json:"path"`
	DefaultMode string `json:"defaultMode,omitempty"`
	AllowDirect bool   `json:"allowDirect,omitempty"`
	Description string `json:"description,omitempty"`
}

// FolderStatus mirrors v1alpha1.EdgeFolderStatus.
type FolderStatus struct {
	ID            string `json:"id"`
	Path          string `json:"path,omitempty"`
	Ready         bool   `json:"ready"`
	IsGitRepo     bool   `json:"isGitRepo,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
	CurrentBranch string `json:"currentBranch,omitempty"`
	AllowDirect   bool   `json:"allowDirect,omitempty"`
	DefaultMode   string `json:"defaultMode,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

// EvaluateFolders validates each requested folder (rejecting filesystem roots,
// system directories, and sensitive credential directories) and probes git
// metadata for admitted folders. Only folders with Ready==true are returned in
// the enrolled slice handed to runner.json.
func EvaluateFolders(ctx context.Context, account RunAsAccount, specs []FolderSpec) ([]FolderStatus, []server.EnrolledFolder) {
	if len(specs) == 0 {
		return nil, nil
	}
	checkUID, checkGID := account.chown()
	if account.Inherited() {
		checkUID, checkGID = os.Geteuid(), os.Getegid()
	}

	statuses := make([]FolderStatus, 0, len(specs))
	enrolled := make([]server.EnrolledFolder, 0, len(specs))
	seenIDs := make(map[string]bool, len(specs))

	for _, spec := range specs {
		if len(statuses) >= maxFolderStatuses {
			break
		}
		defaultMode := spec.DefaultMode
		if defaultMode == "" {
			defaultMode = FolderModeWorktree
		}
		st := FolderStatus{
			ID:          strings.TrimSpace(spec.ID),
			Path:        strings.TrimSpace(spec.Path),
			AllowDirect: spec.AllowDirect,
			DefaultMode: defaultMode,
		}
		if !identifierPattern.MatchString(st.ID) {
			st.Reason = fmt.Sprintf("invalid folder id %q", st.ID)
			statuses = append(statuses, clampFolderStatus(st))
			continue
		}
		if seenIDs[st.ID] {
			st.Reason = fmt.Sprintf("duplicate folder id %q", st.ID)
			statuses = append(statuses, clampFolderStatus(st))
			continue
		}
		seenIDs[st.ID] = true

		if defaultMode != FolderModeWorktree && defaultMode != FolderModeDirect {
			st.Reason = fmt.Sprintf("unsupported defaultMode %q (use worktree or direct)", defaultMode)
			statuses = append(statuses, clampFolderStatus(st))
			continue
		}
		if defaultMode == FolderModeDirect && !spec.AllowDirect {
			st.Reason = "defaultMode direct requires allowDirect: true"
			statuses = append(statuses, clampFolderStatus(st))
			continue
		}
		if st.Path == "" || !filepath.IsAbs(st.Path) || strings.ContainsRune(st.Path, 0) {
			st.Reason = "folder path must be an absolute path"
			statuses = append(statuses, clampFolderStatus(st))
			continue
		}
		resolved, err := filepath.EvalSymlinks(st.Path)
		if err != nil {
			st.Reason = fmt.Sprintf("cannot resolve folder path: %v", err)
			statuses = append(statuses, clampFolderStatus(st))
			continue
		}
		if server.IsBlockedHostPath(resolved) {
			st.Reason = "path is a system or sensitive credential directory and cannot be enrolled"
			statuses = append(statuses, clampFolderStatus(st))
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil {
			st.Reason = fmt.Sprintf("cannot inspect folder: %v", err)
			statuses = append(statuses, clampFolderStatus(st))
			continue
		}
		if !info.IsDir() {
			st.Reason = "path is not a directory"
			statuses = append(statuses, clampFolderStatus(st))
			continue
		}
		if !accessibleBy(resolved, checkUID, checkGID) {
			st.Reason = fmt.Sprintf("runner account (uid %d, gid %d) cannot access this directory", checkUID, checkGID)
			statuses = append(statuses, clampFolderStatus(st))
			continue
		}
		st.Path = resolved

		isGit, currentBranch, defaultBranch := probeGitMetadata(ctx, account, resolved)
		st.IsGitRepo = isGit
		st.CurrentBranch = currentBranch
		st.DefaultBranch = defaultBranch

		if !isGit && defaultMode == FolderModeWorktree {
			st.Reason = "worktree mode requires a git repository; set allowDirect: true and defaultMode: direct for non-git folders"
			statuses = append(statuses, clampFolderStatus(st))
			continue
		}

		st.Ready = true
		statuses = append(statuses, clampFolderStatus(st))
		enrolled = append(enrolled, server.EnrolledFolder{
			ID:          st.ID,
			Path:        resolved,
			AllowDirect: st.AllowDirect,
			DefaultMode: st.DefaultMode,
			IsGitRepo:   st.IsGitRepo,
		})
	}
	return statuses, enrolled
}

func probeGitMetadata(ctx context.Context, account RunAsAccount, dir string) (isGit bool, currentBranch, defaultBranch string) {
	pCtx, cancel := context.WithTimeout(ctx, gitProbeTimeout)
	defer cancel()

	topOut, err := gitReadOnly(pCtx, account, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return false, "", ""
	}
	topResolved, err := filepath.EvalSymlinks(strings.TrimSpace(topOut))
	if err != nil {
		return false, "", ""
	}
	dirResolved, err := filepath.EvalSymlinks(dir)
	if err != nil || topResolved != dirResolved {
		return false, "", ""
	}
	isGit = true

	if b, err := gitReadOnly(pCtx, account, dir, "symbolic-ref", "--short", "HEAD"); err == nil && strings.TrimSpace(b) != "" {
		currentBranch = strings.TrimSpace(b)
	} else if sha, err := gitReadOnly(pCtx, account, dir, "rev-parse", "--short", "HEAD"); err == nil && strings.TrimSpace(sha) != "" {
		currentBranch = strings.TrimSpace(sha)
	}

	if ref, err := gitReadOnly(pCtx, account, dir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		trimmed := strings.TrimSpace(ref)
		trimmed = strings.TrimPrefix(trimmed, "origin/")
		if trimmed != "" {
			defaultBranch = trimmed
		}
	}
	if defaultBranch == "" {
		defaultBranch = currentBranch
	}
	return isGit, currentBranch, defaultBranch
}

func gitReadOnly(ctx context.Context, account RunAsAccount, dir string, args ...string) (string, error) {
	cmdArgs := append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", cmdArgs...) //nolint:gosec // fixed git binary, validated dir, fixed args
	env := supervisor.ChildEnv(account.Home, "")
	env = append(env, "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	cmd.Env = env
	configureGitProbeCmd(cmd, account)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = nil
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return stdout.String(), nil
}
