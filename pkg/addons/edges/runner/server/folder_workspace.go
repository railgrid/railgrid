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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

const (
	folderWorktreesDir   = ".folder-worktrees"
	folderMetaFilename   = "meta.json"
	maxAdditionalFolders = 8
	folderGitTimeout     = 15 * time.Second
)

type folderWorkspaceMeta struct {
	WorkspaceKey    string                   `json:"workspaceKey"`
	PrimaryFolderID string                   `json:"primaryFolderId"`
	Mode            string                   `json:"mode"`
	External        bool                     `json:"external,omitempty"`
	Folders         []folderWorkspaceMetaRef `json:"folders"`
}

type folderWorkspaceMetaRef struct {
	ID           string `json:"id"`
	EnrolledPath string `json:"enrolledPath"`
	Workdir      string `json:"workdir"`
	Mode         string `json:"mode"`
	External     bool   `json:"external,omitempty"`
	Branch       string `json:"branch,omitempty"`
	BaseCommit   string `json:"baseCommit,omitempty"`
}

func (c Config) findEnrolledFolder(id string) (EnrolledFolder, bool) {
	for _, f := range c.EnrolledFolders {
		if f.ID == id {
			return f, true
		}
	}
	return EnrolledFolder{}, false
}

func validateFolderWorkspaceRequest(req *runner.FolderWorkspaceRequest) error {
	if req == nil {
		return nil
	}
	primary := strings.TrimSpace(req.PrimaryFolderID)
	if !identifierPattern.MatchString(primary) {
		return errors.New("folderWorkspace.primaryFolderId is required and must be a valid identifier")
	}
	if len(req.AdditionalFolderIDs) > maxAdditionalFolders {
		return fmt.Errorf("folderWorkspace.additionalFolderIds exceeds maximum of %d", maxAdditionalFolders)
	}
	seen := map[string]struct{}{primary: {}}
	for _, id := range req.AdditionalFolderIDs {
		id = strings.TrimSpace(id)
		if !identifierPattern.MatchString(id) {
			return fmt.Errorf("folderWorkspace additional folder ID %q is invalid", id)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("folderWorkspace repeats folder ID %q", id)
		}
		seen[id] = struct{}{}
	}
	switch req.Mode {
	case "", "worktree", "direct":
	default:
		return fmt.Errorf("folderWorkspace.mode %q is invalid (use worktree or direct)", req.Mode)
	}
	if baseRef := strings.TrimSpace(req.BaseRef); baseRef != "" {
		if !isSafeGitRef(baseRef) {
			return fmt.Errorf("folderWorkspace.baseRef %q is invalid", baseRef)
		}
	}
	for fid, ref := range req.BaseRefs {
		if _, ok := seen[fid]; !ok {
			return fmt.Errorf("folderWorkspace.baseRefs references unselected folder ID %q", fid)
		}
		if ref = strings.TrimSpace(ref); ref != "" && !isSafeGitRef(ref) {
			return fmt.Errorf("folderWorkspace.baseRefs[%q] %q is invalid", fid, ref)
		}
	}
	if key := strings.TrimSpace(req.WorkspaceKey); key != "" && !identifierPattern.MatchString(key) {
		return errors.New("folderWorkspace.workspaceKey is not a valid identifier")
	}
	if key := strings.TrimSpace(req.ReuseWorkspaceKey); key != "" && !identifierPattern.MatchString(key) {
		return errors.New("folderWorkspace.reuseWorkspaceKey is not a valid identifier")
	}
	for fid, p := range req.ExternalWorktreePaths {
		if _, ok := seen[fid]; !ok {
			return fmt.Errorf("folderWorkspace.externalWorktreePaths references unselected folder ID %q", fid)
		}
		p = strings.TrimSpace(p)
		if p == "" || !filepath.IsAbs(p) {
			return fmt.Errorf("folderWorkspace.externalWorktreePaths[%q] must be an absolute path", fid)
		}
	}
	return nil
}

func isSafeGitRef(ref string) bool {
	return ref != "" && !strings.HasPrefix(ref, "-") && !strings.ContainsAny(ref, "\r\n\t \x00") && !strings.Contains(ref, "..")
}

func folderWorkspaceBranchName(workspaceKey string) string {
	safe := strings.Map(func(r rune) rune {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			return r
		default:
			return '-'
		}
	}, workspaceKey)
	safe = strings.Trim(safe, "-_")
	if len(safe) > 20 {
		sum := sha256.Sum256([]byte(workspaceKey))
		safe = safe[:12] + "-" + hex.EncodeToString(sum[:])[:6]
	}
	if safe == "" {
		sum := sha256.Sum256([]byte(workspaceKey))
		safe = "ws-" + hex.EncodeToString(sum[:])[:8]
	}
	return "railgrid/" + safe
}

func folderWorkspaceBaseDir(stateDir, workspaceKey string) string {
	return filepath.Join(stateDir, "worktrees", folderWorktreesDir, workspaceKey)
}

func prepareFolderWorkspace(ctx context.Context, cfg Config, request runner.StartRequest) (*runner.FolderWorkspaceReceipt, error) {
	req := request.FolderWorkspace
	if req == nil {
		return nil, nil
	}
	if err := validateFolderWorkspaceRequest(req); err != nil {
		return nil, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	workspaceKey := strings.TrimSpace(req.ReuseWorkspaceKey)
	if workspaceKey == "" {
		workspaceKey = strings.TrimSpace(req.WorkspaceKey)
	}
	if workspaceKey == "" {
		workspaceKey = request.TaskID
	}
	primaryEnrolled, ok := cfg.findEnrolledFolder(strings.TrimSpace(req.PrimaryFolderID))
	if !ok {
		return nil, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("folder %q is not enrolled on this runner", req.PrimaryFolderID), nil)
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = primaryEnrolled.DefaultMode
		if mode == "" {
			mode = "worktree"
		}
	}

	// Re-verify enrolled paths resolve cleanly and match canonical enrollment (TOCTOU symlink defense).
	allEnrolled := []EnrolledFolder{primaryEnrolled}
	for _, addID := range req.AdditionalFolderIDs {
		ef, found := cfg.findEnrolledFolder(strings.TrimSpace(addID))
		if !found {
			return nil, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("additional folder %q is not enrolled on this runner", addID), nil)
		}
		allEnrolled = append(allEnrolled, ef)
	}
	for _, ef := range allEnrolled {
		resolved, err := filepath.EvalSymlinks(ef.Path)
		if err != nil {
			return nil, protocolError(runner.ErrorUnavailable, false, fmt.Sprintf("enrolled folder %q is inaccessible: %v", ef.ID, err), nil)
		}
		cleanExpected := filepath.Clean(ef.Path)
		if resolved != cleanExpected {
			return nil, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("enrolled folder %q path changed via symlink", ef.ID), nil)
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			return nil, protocolError(runner.ErrorUnavailable, false, fmt.Sprintf("enrolled folder %q is not a directory", ef.ID), nil)
		}
		if mode == "direct" && len(req.ExternalWorktreePaths) == 0 && !ef.AllowDirect {
			return nil, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("folder %q does not allow direct in-place mode (allowDirect is false)", ef.ID), nil)
		}
	}
	hasExternal := len(req.ExternalWorktreePaths) > 0
	var allowedRoots []string
	if hasExternal {
		allowedRoots = canonicalAllowedRoots(cfg.AllowedFolderRoots)
		if len(allowedRoots) == 0 {
			return nil, protocolError(runner.ErrorForbidden, false, "external git worktrees require --allowed-folder-roots to be configured on this agent", nil)
		}
		if mode == "direct" {
			mode = "worktree"
		}
	}
	if mode == "worktree" && !hasExternal && !primaryEnrolled.IsGitRepo {
		return nil, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("folder %q is not a git repository; worktree mode requires git", primaryEnrolled.ID), nil)
	}

	meta := folderWorkspaceMeta{
		WorkspaceKey:    workspaceKey,
		PrimaryFolderID: primaryEnrolled.ID,
		Mode:            mode,
		External:        hasExternal,
		Folders:         make([]folderWorkspaceMetaRef, 0, len(allEnrolled)),
	}
	receipt := &runner.FolderWorkspaceReceipt{
		PrimaryFolderID: primaryEnrolled.ID,
		Mode:            mode,
		WorkspaceKey:    workspaceKey,
		External:        hasExternal,
	}

	branchName := folderWorkspaceBranchName(workspaceKey)
	baseRef := strings.TrimSpace(req.BaseRef)
	if baseRef == "" {
		baseRef = "HEAD"
	}

	for i, ef := range allEnrolled {
		folderMode := mode
		folderExternal := false
		extPathRaw := strings.TrimSpace(req.ExternalWorktreePaths[ef.ID])

		var (
			workdir    string
			branch     string
			baseCommit string
			err        error
		)
		if extPathRaw != "" {
			if !ef.IsGitRepo {
				return nil, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("folder %q is not a git repository and cannot attach an external worktree", ef.ID), nil)
			}
			resolvedExt, rErr := filepath.EvalSymlinks(extPathRaw)
			if rErr != nil {
				return nil, protocolError(runner.ErrorUnavailable, false, fmt.Sprintf("external worktree path for %q is inaccessible: %v", ef.ID, rErr), nil)
			}
			if !isWithinAllowedRoots(resolvedExt, allowedRoots) {
				return nil, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("external worktree path for %q is outside --allowed-folder-roots", ef.ID), nil)
			}
			info, stErr := os.Stat(resolvedExt)
			if stErr != nil || !info.IsDir() {
				return nil, protocolError(runner.ErrorUnavailable, false, fmt.Sprintf("external worktree path for %q is not a directory", ef.ID), nil)
			}
			wtEntries, listErr := listGitWorktrees(ctx, ef.Path)
			if listErr != nil {
				return nil, protocolError(runner.ErrorUnavailable, false, fmt.Sprintf("could not verify external worktree for %q: %v", ef.ID, listErr), nil)
			}
			matchedWT := false
			for _, wt := range wtEntries {
				wtResolved, wErr := filepath.EvalSymlinks(wt.Path)
				if wErr == nil && wtResolved == resolvedExt {
					matchedWT = true
					break
				}
			}
			if !matchedWT {
				return nil, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("path %q is not a registered git worktree of %q", resolvedExt, ef.ID), nil)
			}
			workdir = resolvedExt
			folderExternal = true
			folderMode = "worktree"
			branch, baseCommit = currentGitHead(ctx, workdir)
		} else {
			if mode == "worktree" && !ef.IsGitRepo {
				if ef.AllowDirect {
					folderMode = "direct"
				} else {
					return nil, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("additional folder %q is not a git repository and does not allow direct mode", ef.ID), nil)
				}
			}
			if folderMode == "direct" {
				workdir = filepath.Clean(ef.Path)
				if ef.IsGitRepo {
					branch, baseCommit = currentGitHead(ctx, workdir)
				}
			} else {
				useBaseRef := strings.TrimSpace(req.BaseRefs[ef.ID])
				if useBaseRef == "" {
					useBaseRef = baseRef
					if i > 0 {
						// Sibling repos default to their own HEAD unless the primary ref exists there.
						if _, checkErr := runFolderGit(ctx, ef.Path, "rev-parse", "--verify", useBaseRef+"^{commit}"); checkErr != nil {
							useBaseRef = "HEAD"
						}
					}
				}
				workdir, branch, baseCommit, err = ensureManagedGitWorktree(ctx, cfg.StateDir, workspaceKey, ef, branchName, useBaseRef)
				if err != nil {
					return nil, err
				}
			}
		}

		meta.Folders = append(meta.Folders, folderWorkspaceMetaRef{
			ID:           ef.ID,
			EnrolledPath: filepath.Clean(ef.Path),
			Workdir:      workdir,
			Mode:         folderMode,
			External:     folderExternal,
			Branch:       branch,
			BaseCommit:   baseCommit,
		})
		if i == 0 {
			receipt.Workdir = workdir
			receipt.Branch = branch
			receipt.BaseCommit = baseCommit
			receipt.External = folderExternal
		} else {
			receipt.AdditionalFolders = append(receipt.AdditionalFolders, runner.ResolvedFolderRef{
				ID:         ef.ID,
				Path:       workdir,
				Branch:     branch,
				BaseCommit: baseCommit,
				Mode:       folderMode,
				External:   folderExternal,
			})
		}
	}

	if mode == "worktree" {
		if err := writeFolderWorkspaceMeta(cfg.StateDir, workspaceKey, meta); err != nil {
			return nil, protocolError(runner.ErrorUnavailable, true, "persist folder workspace metadata: "+err.Error(), nil)
		}
	}
	return receipt, nil
}

func ensureManagedGitWorktree(ctx context.Context, stateDir, workspaceKey string, ef EnrolledFolder, branchName, baseRef string) (workdir, branch, baseCommit string, err error) {
	wtBase := folderWorkspaceBaseDir(stateDir, workspaceKey)
	if err := os.MkdirAll(wtBase, 0o700); err != nil {
		return "", "", "", fmt.Errorf("create folder worktree base: %w", err)
	}
	wtDir := filepath.Join(wtBase, ef.ID)
	if err := verifyTaskPath(stateDir, wtDir); err != nil {
		return "", "", "", err
	}

	// Reuse existing worktree for this session if it already belongs to the enrolled repo.
	if info, statErr := os.Lstat(wtDir); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", "", "", fmt.Errorf("worktree path %s is not a directory", wtDir)
		}
		repoCommon, err1 := runFolderGit(ctx, ef.Path, "rev-parse", "--path-format=absolute", "--git-common-dir")
		wtCommon, err2 := runFolderGit(ctx, wtDir, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err1 == nil && err2 == nil && strings.TrimSpace(repoCommon) == strings.TrimSpace(wtCommon) {
			curBranch, headSHA := currentGitHead(ctx, wtDir)
			// Preserve recorded base commit if present.
			baseCommit = headSHA
			if meta, mErr := readFolderWorkspaceMeta(stateDir, workspaceKey); mErr == nil {
				for _, f := range meta.Folders {
					if f.ID == ef.ID && f.BaseCommit != "" {
						baseCommit = f.BaseCommit
						break
					}
				}
			}
			return wtDir, curBranch, baseCommit, nil
		}
		return "", "", "", fmt.Errorf("existing directory at %s does not belong to enrolled repository %q", wtDir, ef.ID)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", "", "", fmt.Errorf("inspect worktree path: %w", statErr)
	}

	// Prune stale registrations before creating.
	_, _ = runFolderGit(ctx, ef.Path, "worktree", "prune")

	resolvedCommit, err := runFolderGit(ctx, ef.Path, "rev-parse", "--verify", baseRef+"^{commit}")
	if err != nil {
		return "", "", "", fmt.Errorf("resolve base ref %q in %q: %w", baseRef, ef.ID, err)
	}
	baseCommit = strings.TrimSpace(resolvedCommit)

	// Check if branch already exists in the repo.
	_, branchErr := runFolderGit(ctx, ef.Path, "show-ref", "--verify", "--quiet", "refs/heads/"+branchName)
	var addOut string
	if branchErr != nil {
		addOut, err = runFolderGit(ctx, ef.Path, "worktree", "add", "-b", branchName, wtDir, baseCommit)
	} else {
		addOut, err = runFolderGit(ctx, ef.Path, "worktree", "add", wtDir, branchName)
	}
	if err != nil {
		return "", "", "", fmt.Errorf("git worktree add failed for %q (branch %s): %w: %s", ef.ID, branchName, err, strings.TrimSpace(addOut))
	}
	if err := verifyTaskPath(stateDir, wtDir); err != nil {
		return "", "", "", err
	}
	curBranch, _ := currentGitHead(ctx, wtDir)
	if curBranch == "" {
		curBranch = branchName
	}
	return wtDir, curBranch, baseCommit, nil
}

func writeFolderWorkspaceMeta(stateDir, workspaceKey string, meta folderWorkspaceMeta) error {
	dir := folderWorkspaceBaseDir(stateDir, workspaceKey)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, folderMetaFilename), data, 0o600)
}

func readFolderWorkspaceMeta(stateDir, workspaceKey string) (folderWorkspaceMeta, error) {
	path := filepath.Join(folderWorkspaceBaseDir(stateDir, workspaceKey), folderMetaFilename)
	data, err := os.ReadFile(path) //nolint:gosec // managed state directory
	if err != nil {
		return folderWorkspaceMeta{}, err
	}
	var meta folderWorkspaceMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return folderWorkspaceMeta{}, err
	}
	return meta, nil
}

func currentGitHead(ctx context.Context, dir string) (branch, sha string) {
	if b, err := runFolderGit(ctx, dir, "symbolic-ref", "--short", "HEAD"); err == nil {
		branch = strings.TrimSpace(b)
	}
	if h, err := runFolderGit(ctx, dir, "rev-parse", "HEAD"); err == nil {
		sha = strings.TrimSpace(h)
	}
	if branch == "" && len(sha) >= 12 {
		branch = sha[:12]
	}
	return branch, sha
}

func runFolderGit(ctx context.Context, dir string, args ...string) (string, error) {
	gCtx, cancel := context.WithTimeout(ctx, folderGitTimeout)
	defer cancel()
	cmdArgs := append([]string{"-C", dir}, args...)
	cmd := exec.CommandContext(gCtx, "git", cmdArgs...) //nolint:gosec // fixed git binary, validated dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stderr.String(), err
	}
	return stdout.String(), nil
}

// DeleteFolderWorkspace removes managed git worktrees for workspaceKey and prunes
// git metadata. Direct enrolled folders are never modified or deleted.
func (r *Runner) DeleteFolderWorkspace(ctx context.Context, workspaceKey string) error {
	if !identifierPattern.MatchString(workspaceKey) {
		return protocolError(runner.ErrorInvalidRequest, false, "invalid workspace key", nil)
	}
	r.mu.Lock()
	if r.isWorkspaceBusyLocked(workspaceKey) {
		r.mu.Unlock()
		return protocolError(runner.ErrorBusy, true, fmt.Sprintf("an attempt is still active in workspace %q; cancel it first", workspaceKey), nil)
	}
	stateDir := r.cfg.StateDir
	r.mu.Unlock()

	baseDir := folderWorkspaceBaseDir(stateDir, workspaceKey)
	meta, err := readFolderWorkspaceMeta(stateDir, workspaceKey)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if _, statErr := os.Lstat(baseDir); errors.Is(statErr, os.ErrNotExist) {
				return nil
			}
		}
		return protocolError(runner.ErrorUnavailable, false, "read folder workspace metadata: "+err.Error(), nil)
	}
	if meta.Mode == "direct" {
		return protocolError(runner.ErrorInvalidRequest, false, "cannot delete a direct folder workspace", nil)
	}
	if meta.External {
		return protocolError(runner.ErrorInvalidRequest, false, "cannot delete an external git worktree", nil)
	}
	var errs []error
	for _, f := range meta.Folders {
		if f.Mode != "worktree" || f.External {
			continue
		}
		if err := verifyTaskPath(stateDir, f.Workdir); err != nil {
			errs = append(errs, err)
			continue
		}
		if f.EnrolledPath != "" {
			if out, err := runFolderGit(ctx, f.EnrolledPath, "worktree", "remove", "--force", f.Workdir); err != nil {
				// If directory is already gone, prune cleans the git registration.
				if _, statErr := os.Lstat(f.Workdir); !errors.Is(statErr, os.ErrNotExist) {
					errs = append(errs, fmt.Errorf("remove worktree %s: %w: %s", f.ID, err, strings.TrimSpace(out)))
				}
			}
			_, _ = runFolderGit(ctx, f.EnrolledPath, "worktree", "prune")
		}
	}
	if err := os.RemoveAll(baseDir); err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return protocolError(runner.ErrorUnavailable, false, err.Error(), nil)
	}
	return nil
}

func (r *Runner) serveFolderWorkspace(w http.ResponseWriter, request *http.Request, path string) {
	rest := strings.TrimPrefix(path, "/runner/v1/folder-workspaces/")
	parts := strings.Split(rest, "/")
	if len(parts) == 1 && parts[0] != "" && request.Method == http.MethodDelete {
		if err := r.DeleteFolderWorkspace(request.Context(), parts[0]); err != nil {
			writeRunnerError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if len(parts) == 3 && parts[0] != "" && parts[1] == "git" && request.Method == http.MethodGet {
		r.serveFolderGit(w, request, parts[0], parts[2])
		return
	}
	writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorUnavailable, false, "runner route not found", nil))
}

func additionalDirsOf(fw *runner.FolderWorkspaceReceipt) []string {
	if fw == nil || len(fw.AdditionalFolders) == 0 {
		return nil
	}
	out := make([]string, 0, len(fw.AdditionalFolders))
	for _, f := range fw.AdditionalFolders {
		if f.Path != "" {
			out = append(out, f.Path)
		}
	}
	return out
}
