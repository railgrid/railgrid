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

package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

const (
	folderGitInspectTimeout = 5 * time.Second
	maxGitStatusFiles       = 500
	maxGitDiffBytes         = 512 << 10
	maxUntrackedPreview     = 128 << 10
)

func (r *Runner) serveFolderGit(w http.ResponseWriter, request *http.Request, workspaceKey, action string) {
	if !identifierPattern.MatchString(workspaceKey) {
		writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "invalid workspace key", nil))
		return
	}
	q := request.URL.Query()
	folderID := strings.TrimSpace(q.Get("folderId"))
	if !identifierPattern.MatchString(folderID) {
		writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "folderId is required and must be a valid identifier", nil))
		return
	}
	mode := strings.TrimSpace(q.Get("mode"))
	if mode == "" {
		mode = "worktree"
	}
	if mode != "worktree" && mode != "direct" {
		writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "mode must be worktree or direct", nil))
		return
	}
	targetDir, baseCommit, external, ef, err := r.resolveFolderGitDir(request.Context(), workspaceKey, folderID, mode)
	if err != nil {
		writeRunnerError(w, err)
		return
	}
	if !ef.IsGitRepo {
		writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("folder %q is not a git repository", folderID), nil))
		return
	}
	switch action {
	case "status":
		st, err := inspectFolderGitStatus(request.Context(), folderID, mode, targetDir, baseCommit)
		if err != nil {
			writeRunnerError(w, err)
			return
		}
		st.External = external
		writeJSON(w, http.StatusOK, st)
	case "diff":
		relPath := strings.TrimSpace(q.Get("path"))
		scope := strings.TrimSpace(q.Get("scope"))
		if scope == "" {
			scope = "working"
		}
		diff, err := inspectFolderGitDiff(request.Context(), folderID, mode, targetDir, baseCommit, relPath, scope)
		if err != nil {
			writeRunnerError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, diff)
	default:
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorUnavailable, false, "runner route not found", nil))
	}
}

func (r *Runner) resolveFolderGitDir(ctx context.Context, workspaceKey, folderID, mode string) (targetDir, baseCommit string, external bool, ef EnrolledFolder, err error) {
	r.mu.Lock()
	cfg := r.cfg
	r.mu.Unlock()

	ef, ok := cfg.findEnrolledFolder(folderID)
	if !ok {
		return "", "", false, EnrolledFolder{}, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("folder %q is not enrolled", folderID), nil)
	}

	if mode == "direct" {
		if !ef.AllowDirect {
			return "", "", false, ef, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("folder %q does not allow direct in-place mode", folderID), nil)
		}
		resolved, err := filepath.EvalSymlinks(ef.Path)
		if err != nil || resolved != filepath.Clean(ef.Path) {
			return "", "", false, ef, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("enrolled folder %q path changed or is unreadable", folderID), nil)
		}
		return resolved, "", false, ef, nil
	}

	if meta, mErr := readFolderWorkspaceMeta(cfg.StateDir, workspaceKey); mErr == nil {
		for _, f := range meta.Folders {
			if f.ID == folderID {
				if bc := strings.ToLower(strings.TrimSpace(f.BaseCommit)); commitPattern.MatchString(bc) {
					baseCommit = bc
				}
				if f.Mode == "direct" {
					if !ef.AllowDirect {
						return "", "", false, ef, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("folder %q does not allow direct in-place mode", folderID), nil)
					}
					resolved, rErr := filepath.EvalSymlinks(ef.Path)
					if rErr != nil || resolved != filepath.Clean(ef.Path) {
						return "", "", false, ef, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("enrolled folder %q path changed or is unreadable", folderID), nil)
					}
					return resolved, "", false, ef, nil
				}
				if f.External {
					if !ef.IsGitRepo {
						return "", "", true, ef, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("folder %q is not a git repository", folderID), nil)
					}
					efResolved, efErr := filepath.EvalSymlinks(ef.Path)
					if efErr != nil || efResolved != filepath.Clean(ef.Path) {
						return "", "", true, ef, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("enrolled folder %q path changed or is unreadable", folderID), nil)
					}
					if !isEnrolledGitRepoTopLevel(ctx, efResolved) {
						return "", "", true, ef, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("enrolled folder %q is not a git repository top-level", folderID), nil)
					}
					managedRoot := folderManagedWorktreesRoot(cfg.StateDir)
					resolved, rErr := filepath.EvalSymlinks(f.Workdir)
					if rErr != nil || IsBlockedHostPath(resolved) || resolved == efResolved || isPathWithinOrEqual(resolved, managedRoot) {
						return "", "", true, ef, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("external worktree for folder %q is inaccessible or blocked", folderID), nil)
					}
					wtEntries, lErr := listGitWorktrees(ctx, efResolved)
					if lErr != nil {
						return "", "", true, ef, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("external worktree for folder %q could not be verified", folderID), nil)
					}
					matched := false
					for _, wt := range wtEntries {
						wtResolved, wErr := filepath.EvalSymlinks(wt.Path)
						if wErr == nil && wtResolved == resolved && wtResolved != efResolved && !isPathWithinOrEqual(wtResolved, managedRoot) {
							matched = true
							break
						}
					}
					if !matched {
						return "", "", true, ef, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("external worktree for folder %q is no longer registered", folderID), nil)
					}
					return resolved, baseCommit, true, ef, nil
				}
				break
			}
		}
	}

	// Worktree mode: resolve strictly inside <stateDir>/worktrees/.folder-worktrees/<workspaceKey>/<folderID>.
	wtDir := filepath.Join(folderWorkspaceBaseDir(cfg.StateDir, workspaceKey), folderID)
	if err := verifyTaskPath(cfg.StateDir, wtDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", false, ef, protocolError(runner.ErrorNotFound, false, fmt.Sprintf("worktree for folder %q was not found", folderID), nil)
		}
		return "", "", false, ef, protocolError(runner.ErrorForbidden, false, "worktree path escaped runner state directory", nil)
	}
	info, statErr := os.Lstat(wtDir)
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return "", "", false, ef, protocolError(runner.ErrorNotFound, false, fmt.Sprintf("worktree for folder %q was not found", folderID), nil)
		}
		return "", "", false, ef, protocolError(runner.ErrorUnavailable, false, fmt.Sprintf("worktree for folder %q is not available", folderID), nil)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", "", false, ef, protocolError(runner.ErrorUnavailable, false, fmt.Sprintf("worktree for folder %q is not available", folderID), nil)
	}
	return wtDir, baseCommit, false, ef, nil
}

func validateSafeRelPath(rel string) error {
	if rel == "" {
		return nil
	}
	if strings.ContainsRune(rel, 0) || strings.HasPrefix(rel, "-") || filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") {
		return errors.New("path must be a safe relative path")
	}
	clean := filepath.ToSlash(filepath.Clean(rel))
	if clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") {
		return errors.New("path must not escape the repository")
	}
	return nil
}

func runGitReadOnly(ctx context.Context, dir string, limit int, args ...string) ([]byte, bool, error) {
	gCtx, cancel := context.WithTimeout(ctx, folderGitTimeout)
	defer cancel()
	cmdArgs := append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "core.quotePath=false", "-C", dir}, args...)
	cmd := exec.CommandContext(gCtx, "git", cmdArgs...) //nolint:gosec // fixed git binary, validated dir
	cmd.Env = cleanGitEnv("GIT_LITERAL_PATHSPECS=1", "GIT_CEILING_DIRECTORIES="+filepath.Dir(filepath.Clean(dir)))
	stdout := limitedBuffer{limit: limit}
	stderr := limitedBuffer{limit: maxFolderGitStderrBytes}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stderr.buf.Bytes(), false, err
	}
	return stdout.buf.Bytes(), stdout.truncated, nil
}

func inspectFolderGitStatus(ctx context.Context, folderID, mode, dir, baseCommit string) (runner.WorkspaceGitStatus, error) {
	out := runner.WorkspaceGitStatus{
		FolderID:   folderID,
		Path:       dir,
		Mode:       mode,
		BaseCommit: baseCommit,
		Clean:      true,
	}
	raw, truncated, err := runGitReadOnly(ctx, dir, maxGitDiffBytes, "status", "--porcelain=v2", "--branch", "-uall")
	if err != nil {
		return out, protocolError(runner.ErrorUnavailable, false, "git status failed: "+strings.TrimSpace(string(raw)), nil)
	}
	if truncated {
		out.Truncated = true
		if idx := bytes.LastIndexByte(raw, '\n'); idx >= 0 {
			raw = raw[:idx]
		}
	}
	if headRaw, _, hErr := runGitReadOnly(ctx, dir, 128, "rev-parse", "HEAD"); hErr == nil {
		out.HeadCommit = strings.TrimSpace(string(headRaw))
	}

	// Collect numstat for working tree and staged changes.
	type stat struct {
		add, del int
		binary   bool
	}
	stats := map[string]stat{}
	mergeNumstat := func(args ...string) {
		b, _, nErr := runGitReadOnly(ctx, dir, maxGitDiffBytes, args...)
		if nErr != nil {
			return
		}
		for _, line := range strings.Split(string(b), "\n") {
			parts := strings.SplitN(line, "\t", 3)
			if len(parts) != 3 {
				continue
			}
			cur := stats[parts[2]]
			if parts[0] == "-" || parts[1] == "-" {
				cur.binary = true
			} else {
				a, _ := strconv.Atoi(parts[0])
				d, _ := strconv.Atoi(parts[1])
				cur.add += a
				cur.del += d
			}
			stats[parts[2]] = cur
		}
	}
	mergeNumstat("diff", "--numstat", "--no-ext-diff", "--no-textconv")
	mergeNumstat("diff", "--cached", "--numstat", "--no-ext-diff", "--no-textconv")

	for _, line := range strings.Split(string(raw), "\n") {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "# branch.head ") {
			out.Branch = strings.TrimPrefix(line, "# branch.head ")
			continue
		}
		if strings.HasPrefix(line, "# branch.ab ") {
			parts := strings.Fields(strings.TrimPrefix(line, "# branch.ab "))
			if len(parts) == 2 {
				out.Ahead, _ = strconv.Atoi(strings.TrimPrefix(parts[0], "+"))
				out.Behind, _ = strconv.Atoi(strings.TrimPrefix(parts[1], "-"))
			}
			continue
		}
		if strings.HasPrefix(line, "# ") {
			continue
		}
		if len(out.Files) >= maxGitStatusFiles {
			out.Truncated = true
			break
		}
		var f runner.WorkspaceGitFile
		switch {
		case strings.HasPrefix(line, "? "):
			f.Path = strings.TrimPrefix(line, "? ")
			f.Status = "??"
		case strings.HasPrefix(line, "1 "):
			fields := strings.SplitN(line, " ", 9)
			if len(fields) < 9 {
				continue
			}
			xy := fields[1]
			f.Path = fields[8]
			f.Staged = xy[0] != '.'
			f.Status = statusCodeFromXY(xy)
		case strings.HasPrefix(line, "2 "):
			fields := strings.SplitN(line, " ", 10)
			if len(fields) < 10 {
				continue
			}
			xy := fields[1]
			paths := strings.SplitN(fields[9], "\t", 2)
			f.Path = paths[0]
			f.Staged = xy[0] != '.'
			f.Status = "R"
		case strings.HasPrefix(line, "u "):
			fields := strings.SplitN(line, " ", 11)
			if len(fields) < 11 {
				continue
			}
			f.Path = fields[10]
			f.Status = "U"
		default:
			continue
		}
		if st, ok := stats[f.Path]; ok {
			f.Additions = st.add
			f.Deletions = st.del
			f.Binary = st.binary
		}
		out.Files = append(out.Files, f)
	}
	out.Clean = len(out.Files) == 0
	return out, nil
}

func statusCodeFromXY(xy string) string {
	if len(xy) < 2 {
		return "M"
	}
	x, y := xy[0], xy[1]
	for _, ch := range []byte{y, x} {
		if ch != '.' && ch != ' ' {
			return string(ch)
		}
	}
	return "M"
}

func inspectFolderGitDiff(ctx context.Context, folderID, mode, dir, baseCommit, relPath, scope string) (runner.WorkspaceGitDiff, error) {
	if err := validateSafeRelPath(relPath); err != nil {
		return runner.WorkspaceGitDiff{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	switch scope {
	case "working", "staged", "branch":
	default:
		return runner.WorkspaceGitDiff{}, protocolError(runner.ErrorInvalidRequest, false, "scope must be working, staged, or branch", nil)
	}
	out := runner.WorkspaceGitDiff{
		FolderID: folderID,
		Path:     relPath,
		Scope:    scope,
	}

	// Untracked file synthetic unified diff when requested specifically.
	if relPath != "" && scope == "working" {
		if statusOut, _, sErr := runGitReadOnly(ctx, dir, 4096, "status", "--porcelain=v1", "--", relPath); sErr == nil {
			line := strings.TrimRight(string(statusOut), "\r\n")
			if strings.HasPrefix(line, "?? ") && !strings.HasSuffix(line, "/") {
				return untrackedFileDiff(dir, relPath, out)
			}
		}
	}

	var args []string
	switch scope {
	case "staged":
		args = []string{"diff", "--cached", "--no-ext-diff", "--no-textconv"}
	case "branch":
		base := strings.ToLower(strings.TrimSpace(baseCommit))
		if base == "" {
			base = "HEAD"
		} else if !commitPattern.MatchString(base) {
			return out, protocolError(runner.ErrorInvalidRequest, false, "invalid base commit", nil)
		}
		args = []string{"diff", "--no-ext-diff", "--no-textconv", base + "...HEAD"}
	default:
		args = []string{"diff", "--no-ext-diff", "--no-textconv", "HEAD"}
	}
	if relPath != "" {
		args = append(args, "--", relPath)
	}
	raw, truncated, err := runGitReadOnly(ctx, dir, maxGitDiffBytes, args...)
	if err != nil {
		// Handle unborn HEAD edge case cleanly by falling back to working-tree diff.
		if scope == "working" {
			fbArgs := []string{"diff", "--no-ext-diff", "--no-textconv"}
			if relPath != "" {
				fbArgs = append(fbArgs, "--", relPath)
			}
			raw, truncated, err = runGitReadOnly(ctx, dir, maxGitDiffBytes, fbArgs...)
		}
		if err != nil {
			return out, protocolError(runner.ErrorUnavailable, false, "git diff failed: "+strings.TrimSpace(string(raw)), nil)
		}
	}
	out.UnifiedDiff = string(raw)
	out.Truncated = truncated
	if bytes.Contains(raw, []byte("Binary files ")) {
		out.Binary = true
	}
	return out, nil
}

func untrackedFileDiff(dir, relPath string, out runner.WorkspaceGitDiff) (runner.WorkspaceGitDiff, error) {
	rootReal, resolved, _, err := resolveConfinedWorkspacePath(dir, relPath)
	if err != nil {
		return out, err
	}
	f, info, err := openConfinedRegularFile(rootReal, resolved)
	if err != nil {
		return out, err
	}
	defer func() { _ = f.Close() }()
	_ = info
	data, err := io.ReadAll(io.LimitReader(f, maxUntrackedPreview+1))
	if err != nil {
		return out, protocolError(runner.ErrorUnavailable, false, "read untracked file: "+err.Error(), nil)
	}
	truncated := len(data) > maxUntrackedPreview
	if truncated {
		data = data[:maxUntrackedPreview]
		out.Truncated = true
	}
	if isBinaryContent(data, truncated) {
		out.Binary = true
		out.UnifiedDiff = fmt.Sprintf("diff --git a/%s b/%s\nnew file\nBinary file\n", relPath, relPath)
		return out, nil
	}
	data = trimTrailingPartialUTF8(data, truncated)
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\nnew file mode 100644\n--- /dev/null\n+++ b/%s\n@@ -0,0 +1,%d @@\n", relPath, relPath, relPath, len(lines))
	for _, line := range lines {
		b.WriteByte('+')
		b.WriteString(line)
		b.WriteByte('\n')
	}
	out.UnifiedDiff = b.String()
	return out, nil
}
