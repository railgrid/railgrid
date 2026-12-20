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

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/server"
)

const (
	// FolderModeWorktree creates an isolated per-session git worktree.
	FolderModeWorktree = "worktree"
	// FolderModeDirect edits the enrolled directory directly in place.
	FolderModeDirect = "direct"

	gitProbeTimeout = 2 * time.Second
)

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

// EvaluateFolders validates each requested folder against allowedRoots (the
// host-side fail-closed ceiling) and probes git metadata for admitted folders.
// Only folders with Ready==true are returned in the enrolled slice handed to
// runner.json.
func EvaluateFolders(ctx context.Context, allowedRoots []string, account RunAsAccount, specs []FolderSpec) ([]FolderStatus, []server.EnrolledFolder) {
	if len(specs) == 0 {
		return nil, nil
	}
	checkUID, checkGID := account.chown()
	if account.Inherited() {
		checkUID, checkGID = os.Geteuid(), os.Getegid()
	}

	// Canonicalize allowed roots once.
	canonicalRoots := make([]string, 0, len(allowedRoots))
	for _, root := range allowedRoots {
		if root = strings.TrimSpace(root); root == "" {
			continue
		}
		abs, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		resolved, err := filepath.EvalSymlinks(abs)
		if err != nil || resolved == string(filepath.Separator) {
			continue
		}
		canonicalRoots = append(canonicalRoots, resolved)
	}

	statuses := make([]FolderStatus, 0, len(specs))
	enrolled := make([]server.EnrolledFolder, 0, len(specs))
	seenIDs := make(map[string]bool, len(specs))

	for _, spec := range specs {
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
			statuses = append(statuses, st)
			continue
		}
		if seenIDs[st.ID] {
			st.Reason = fmt.Sprintf("duplicate folder id %q", st.ID)
			statuses = append(statuses, st)
			continue
		}
		seenIDs[st.ID] = true

		if defaultMode != FolderModeWorktree && defaultMode != FolderModeDirect {
			st.Reason = fmt.Sprintf("unsupported defaultMode %q (use worktree or direct)", defaultMode)
			statuses = append(statuses, st)
			continue
		}
		if defaultMode == FolderModeDirect && !spec.AllowDirect {
			st.Reason = "defaultMode direct requires allowDirect: true"
			statuses = append(statuses, st)
			continue
		}
		if len(canonicalRoots) == 0 {
			st.Reason = "local folders disabled on this edge: start railgrid-agent with --allowed-folder-roots"
			statuses = append(statuses, st)
			continue
		}
		if st.Path == "" || !filepath.IsAbs(st.Path) || strings.ContainsRune(st.Path, 0) {
			st.Reason = "folder path must be an absolute path"
			statuses = append(statuses, st)
			continue
		}
		resolved, err := filepath.EvalSymlinks(st.Path)
		if err != nil {
			st.Reason = fmt.Sprintf("cannot resolve folder path: %v", err)
			statuses = append(statuses, st)
			continue
		}
		if !withinAnyRoot(resolved, canonicalRoots) {
			st.Reason = "path is outside the edge agent's --allowed-folder-roots"
			statuses = append(statuses, st)
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil {
			st.Reason = fmt.Sprintf("cannot inspect folder: %v", err)
			statuses = append(statuses, st)
			continue
		}
		if !info.IsDir() {
			st.Reason = "path is not a directory"
			statuses = append(statuses, st)
			continue
		}
		if !accessibleBy(resolved, checkUID, checkGID) {
			st.Reason = fmt.Sprintf("runner account (uid %d, gid %d) cannot access this directory", checkUID, checkGID)
			statuses = append(statuses, st)
			continue
		}
		st.Path = resolved

		isGit, currentBranch, defaultBranch := probeGitMetadata(ctx, resolved)
		st.IsGitRepo = isGit
		st.CurrentBranch = currentBranch
		st.DefaultBranch = defaultBranch

		if !isGit && defaultMode == FolderModeWorktree {
			st.Reason = "worktree mode requires a git repository; set allowDirect: true and defaultMode: direct for non-git folders"
			statuses = append(statuses, st)
			continue
		}

		st.Ready = true
		statuses = append(statuses, st)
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

// withinAnyRoot reports whether canonical target equals or lies strictly under
// at least one canonical root without prefix-matching siblings (/repo vs /repo2).
func withinAnyRoot(target string, roots []string) bool {
	cleanTarget := filepath.Clean(target)
	for _, root := range roots {
		cleanRoot := filepath.Clean(root)
		rel, err := filepath.Rel(cleanRoot, cleanTarget)
		if err != nil {
			continue
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)) {
			return true
		}
	}
	return false
}

func probeGitMetadata(ctx context.Context, dir string) (isGit bool, currentBranch, defaultBranch string) {
	pCtx, cancel := context.WithTimeout(ctx, gitProbeTimeout)
	defer cancel()

	out, err := gitReadOnly(pCtx, dir, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(out) != "true" {
		return false, "", ""
	}
	isGit = true

	if b, err := gitReadOnly(pCtx, dir, "symbolic-ref", "--short", "HEAD"); err == nil && strings.TrimSpace(b) != "" {
		currentBranch = strings.TrimSpace(b)
	} else if sha, err := gitReadOnly(pCtx, dir, "rev-parse", "--short", "HEAD"); err == nil && strings.TrimSpace(sha) != "" {
		currentBranch = strings.TrimSpace(sha)
	}

	if ref, err := gitReadOnly(pCtx, dir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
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

func gitReadOnly(ctx context.Context, dir string, args ...string) (string, error) {
	cmdArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", cmdArgs...) //nolint:gosec // fixed git binary, validated dir, fixed args
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = nil
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return stdout.String(), nil
}
