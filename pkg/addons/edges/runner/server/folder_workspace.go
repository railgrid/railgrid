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
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const (
	folderWorktreesDir    = ".folder-worktrees"
	folderMetaDir         = "folder-workspaces"
	maxAdditionalFolders  = 8
	folderGitTimeout      = 15 * time.Second
	folderGitFetchTimeout = 5 * time.Second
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
	sum := sha256.Sum256([]byte(workspaceKey))
	hash := hex.EncodeToString(sum[:])[:10]
	if len(safe) > 16 {
		safe = strings.TrimRight(safe[:16], "-_")
	}
	if safe == "" {
		return "railgrid/ws-" + hash
	}
	return "railgrid/" + safe + "-" + hash
}

func folderWorkspaceBaseDir(stateDir, workspaceKey string) string {
	return filepath.Join(stateDir, "worktrees", folderWorktreesDir, workspaceKey)
}

func folderManagedWorktreesRoot(stateDir string) string {
	wtRoot := filepath.Join(stateDir, "worktrees", folderWorktreesDir)
	if resolved, err := filepath.EvalSymlinks(wtRoot); err == nil {
		return resolved
	}
	return filepath.Clean(wtRoot)
}

func folderWorkspaceMetaDir(stateDir string) string {
	return filepath.Join(stateDir, folderMetaDir)
}

func folderWorkspaceMetaPath(stateDir, workspaceKey string) string {
	return filepath.Join(folderWorkspaceMetaDir(stateDir), workspaceKey+".json")
}

func cleanGitEnv(extra ...string) []string {
	return harness.CleanGitEnv(append([]string{"GIT_OPTIONAL_LOCKS=0"}, extra...)...)
}

func folderWorkspaceKey(req *runner.FolderWorkspaceRequest, taskID string) string {
	if req == nil {
		return ""
	}
	if key := strings.TrimSpace(req.ReuseWorkspaceKey); key != "" {
		return key
	}
	if key := strings.TrimSpace(req.WorkspaceKey); key != "" {
		return key
	}
	return strings.TrimSpace(taskID)
}

func isEnrolledGitRepoTopLevel(ctx context.Context, dir string) bool {
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	top, err := harness.GitRepoTopLevel(ctx, resolvedDir)
	return err == nil && top == resolvedDir
}

func isPathWithinOrEqual(path, root string) bool {
	if path == "" || root == "" {
		return false
	}
	cleanPath := filepath.Clean(path)
	cleanRoot := filepath.Clean(root)
	return cleanPath == cleanRoot || strings.HasPrefix(cleanPath, cleanRoot+string(filepath.Separator))
}

func prepareFolderWorkspace(ctx context.Context, cfg Config, request runner.StartRequest) (*runner.FolderWorkspaceReceipt, error) {
	receipt, _, err := prepareFolderWorkspaceWithRollback(ctx, cfg, request, nil)
	return receipt, err
}

func prepareFolderWorkspaceWithRollback(ctx context.Context, cfg Config, request runner.StartRequest, lockRepo func(string) func()) (*runner.FolderWorkspaceReceipt, func(), error) {
	req := request.FolderWorkspace
	if req == nil {
		return nil, nil, nil
	}
	if err := validateFolderWorkspaceRequest(req); err != nil {
		return nil, nil, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	workspaceKey := folderWorkspaceKey(req, request.TaskID)
	primaryEnrolled, ok := cfg.findEnrolledFolder(strings.TrimSpace(req.PrimaryFolderID))
	if !ok {
		return nil, nil, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("folder %q is not enrolled on this runner", req.PrimaryFolderID), nil)
	}
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = primaryEnrolled.DefaultMode
		if mode == "" {
			mode = "worktree"
		}
	}

	hasExternal := len(req.ExternalWorktreePaths) > 0
	if mode == "direct" && hasExternal {
		return nil, nil, protocolError(runner.ErrorInvalidRequest, false, "mode direct cannot be combined with externalWorktreePaths", nil)
	}

	// Re-verify enrolled paths resolve cleanly and match canonical enrollment (TOCTOU symlink defense).
	allEnrolled := []EnrolledFolder{primaryEnrolled}
	selectedIDs := map[string]struct{}{primaryEnrolled.ID: {}}
	for _, addID := range req.AdditionalFolderIDs {
		ef, found := cfg.findEnrolledFolder(strings.TrimSpace(addID))
		if !found {
			return nil, nil, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("additional folder %q is not enrolled on this runner", addID), nil)
		}
		allEnrolled = append(allEnrolled, ef)
		selectedIDs[ef.ID] = struct{}{}
	}
	for fid := range req.ExternalWorktreePaths {
		if _, ok := selectedIDs[fid]; !ok {
			return nil, nil, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("externalWorktreePaths references unselected folder %q", fid), nil)
		}
	}
	for _, ef := range allEnrolled {
		resolved, err := filepath.EvalSymlinks(ef.Path)
		if err != nil {
			return nil, nil, protocolError(runner.ErrorUnavailable, false, fmt.Sprintf("enrolled folder %q is inaccessible: %v", ef.ID, err), nil)
		}
		cleanExpected := filepath.Clean(ef.Path)
		if resolved != cleanExpected {
			return nil, nil, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("enrolled folder %q path changed via symlink", ef.ID), nil)
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			return nil, nil, protocolError(runner.ErrorUnavailable, false, fmt.Sprintf("enrolled folder %q is not a directory", ef.ID), nil)
		}
		extPathRaw := strings.TrimSpace(req.ExternalWorktreePaths[ef.ID])
		if mode == "direct" && extPathRaw == "" && !ef.AllowDirect {
			return nil, nil, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("folder %q does not allow direct in-place mode (allowDirect is false)", ef.ID), nil)
		}
		if ef.IsGitRepo && (extPathRaw != "" || mode == "worktree") && !isEnrolledGitRepoTopLevel(ctx, resolved) {
			return nil, nil, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("folder %q is not a git repository top-level", ef.ID), nil)
		}
	}
	if mode == "worktree" && strings.TrimSpace(req.ExternalWorktreePaths[primaryEnrolled.ID]) == "" && !primaryEnrolled.IsGitRepo {
		return nil, nil, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("folder %q is not a git repository; worktree mode requires git", primaryEnrolled.ID), nil)
	}

	meta := folderWorkspaceMeta{
		WorkspaceKey:    workspaceKey,
		PrimaryFolderID: primaryEnrolled.ID,
		Mode:            mode,
		Folders:         make([]folderWorkspaceMetaRef, 0, len(allEnrolled)),
	}
	receipt := &runner.FolderWorkspaceReceipt{
		PrimaryFolderID: primaryEnrolled.ID,
		Mode:            mode,
		WorkspaceKey:    workspaceKey,
	}

	branchName := folderWorkspaceBranchName(workspaceKey)
	reqBaseRef := strings.TrimSpace(req.BaseRef)
	managedRoot := folderManagedWorktreesRoot(cfg.StateDir)
	allExternal := true
	reusing := strings.TrimSpace(req.ReuseWorkspaceKey) != ""
	var createdWorktrees []struct {
		ef            EnrolledFolder
		wtDir         string
		branch        string
		fresh         bool
		branchCreated bool
	}
	rollbackCreated := func() {
		rbCtx := context.WithoutCancel(ctx)
		for _, c := range createdWorktrees {
			if !c.fresh {
				continue
			}
			var unlock func()
			if lockRepo != nil {
				unlock = lockRepo(c.ef.Path)
			}
			_, _ = runFolderGit(rbCtx, c.ef.Path, "worktree", "remove", "--force", c.wtDir)
			_, _ = runFolderGit(rbCtx, c.ef.Path, "worktree", "prune")
			if c.branchCreated && c.branch != "" && c.branch == branchName {
				_, _ = runFolderGit(rbCtx, c.ef.Path, "branch", "-D", c.branch)
			}
			if unlock != nil {
				unlock()
			}
		}
		if len(createdWorktrees) > 0 {
			_ = os.Remove(folderWorkspaceBaseDir(cfg.StateDir, workspaceKey))
		}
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
				rollbackCreated()
				return nil, nil, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("folder %q is not a git repository and cannot attach an external worktree", ef.ID), nil)
			}
			resolvedExt, rErr := filepath.EvalSymlinks(extPathRaw)
			if rErr != nil {
				rollbackCreated()
				return nil, nil, protocolError(runner.ErrorUnavailable, false, fmt.Sprintf("external worktree path for %q is inaccessible: %v", ef.ID, rErr), nil)
			}
			if IsBlockedHostPath(resolvedExt) {
				rollbackCreated()
				return nil, nil, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("external worktree path for %q is a system or sensitive directory", ef.ID), nil)
			}
			if resolvedExt == filepath.Clean(ef.Path) {
				rollbackCreated()
				return nil, nil, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("external worktree path for %q cannot be the main repository checkout", ef.ID), nil)
			}
			if isPathWithinOrEqual(resolvedExt, managedRoot) {
				rollbackCreated()
				return nil, nil, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("external worktree path for %q cannot reference a runner-managed worktree", ef.ID), nil)
			}
			info, stErr := os.Stat(resolvedExt)
			if stErr != nil || !info.IsDir() {
				rollbackCreated()
				return nil, nil, protocolError(runner.ErrorUnavailable, false, fmt.Sprintf("external worktree path for %q is not a directory", ef.ID), nil)
			}
			wtEntries, listErr := listGitWorktrees(ctx, ef.Path)
			if listErr != nil {
				rollbackCreated()
				return nil, nil, protocolError(runner.ErrorUnavailable, false, fmt.Sprintf("could not verify external worktree for %q: %v", ef.ID, listErr), nil)
			}
			matchedWT := false
			for _, wt := range wtEntries {
				wtResolved, wErr := filepath.EvalSymlinks(wt.Path)
				if wErr != nil || wtResolved == filepath.Clean(ef.Path) || isPathWithinOrEqual(wtResolved, managedRoot) {
					continue
				}
				if wtResolved == resolvedExt {
					matchedWT = true
					break
				}
			}
			if !matchedWT {
				rollbackCreated()
				return nil, nil, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("path %q is not a registered external git worktree of %q", resolvedExt, ef.ID), nil)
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
					rollbackCreated()
					return nil, nil, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("additional folder %q is not a git repository and does not allow direct mode", ef.ID), nil)
				}
			}
			if folderMode == "direct" {
				if !ef.AllowDirect {
					rollbackCreated()
					return nil, nil, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("folder %q does not allow direct in-place mode (allowDirect is false)", ef.ID), nil)
				}
				workdir = filepath.Clean(ef.Path)
				if ef.IsGitRepo {
					branch, baseCommit = currentGitHead(ctx, workdir)
				}
			} else {
				useBaseRef := strings.TrimSpace(req.BaseRefs[ef.ID])
				if useBaseRef == "" && reqBaseRef != "" {
					if i == 0 {
						useBaseRef = reqBaseRef
					} else if _, checkErr := runFolderGit(ctx, ef.Path, "rev-parse", "--verify", reqBaseRef+"^{commit}"); checkErr == nil {
						// Sibling repos reuse primary's explicit baseRef when it exists there;
						// otherwise leave empty so each repo resolves its own default independently.
						useBaseRef = reqBaseRef
					}
				}
				var fresh, branchCreated bool
				workdir, branch, baseCommit, fresh, branchCreated, err = ensureManagedGitWorktree(ctx, cfg.StateDir, workspaceKey, ef, branchName, useBaseRef, reusing, lockRepo)
				if err != nil {
					rollbackCreated()
					return nil, nil, err
				}
				createdWorktrees = append(createdWorktrees, struct {
					ef            EnrolledFolder
					wtDir         string
					branch        string
					fresh         bool
					branchCreated bool
				}{ef: ef, wtDir: workdir, branch: branch, fresh: fresh, branchCreated: branchCreated})
			}
		}
		if !folderExternal {
			allExternal = false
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
	meta.External = allExternal
	receipt.External = allExternal

	metaPath := folderWorkspaceMetaPath(cfg.StateDir, workspaceKey)
	_, metaStatErr := os.Stat(metaPath)
	metaExisted := metaStatErr == nil
	anyFresh := false
	for _, c := range createdWorktrees {
		if c.fresh {
			anyFresh = true
			break
		}
	}
	if mode == "worktree" {
		if err := writeFolderWorkspaceMeta(cfg.StateDir, workspaceKey, meta); err != nil {
			rollbackCreated()
			return nil, nil, protocolError(runner.ErrorUnavailable, true, "persist folder workspace metadata: "+err.Error(), nil)
		}
	}
	rollbackAll := func() {
		rollbackCreated()
		if !reusing && mode == "worktree" && !metaExisted && anyFresh {
			_ = os.Remove(metaPath)
		}
	}
	return receipt, rollbackAll, nil
}

func ensureManagedGitWorktree(ctx context.Context, stateDir, workspaceKey string, ef EnrolledFolder, branchName, baseRef string, reusing bool, lockRepo func(string) func()) (workdir, branch, baseCommit string, fresh, branchCreated bool, err error) {
	wtBase := folderWorkspaceBaseDir(stateDir, workspaceKey)
	if err := os.MkdirAll(wtBase, 0o700); err != nil {
		return "", "", "", false, false, fmt.Errorf("create folder worktree base: %w", err)
	}
	wtDir := filepath.Join(wtBase, ef.ID)
	if err := verifyTaskPath(stateDir, wtDir); err != nil {
		return "", "", "", false, false, err
	}

	// Reuse existing worktree for this session if it already belongs to the enrolled repo.
	if info, statErr := os.Lstat(wtDir); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", "", "", false, false, fmt.Errorf("worktree path %s is not a directory", wtDir)
		}
		repoCommon, err1 := runFolderGit(ctx, ef.Path, "rev-parse", "--path-format=absolute", "--git-common-dir")
		wtCommon, err2 := runFolderGit(ctx, wtDir, "rev-parse", "--path-format=absolute", "--git-common-dir")
		if err1 == nil && err2 == nil && strings.TrimSpace(repoCommon) == strings.TrimSpace(wtCommon) {
			curBranch, headSHA := currentGitHead(ctx, wtDir)
			// Preserve recorded base commit if present.
			baseCommit = headSHA
			if meta, mErr := readFolderWorkspaceMeta(stateDir, workspaceKey); mErr == nil {
				for _, f := range meta.Folders {
					if f.ID == ef.ID && commitPattern.MatchString(strings.ToLower(strings.TrimSpace(f.BaseCommit))) {
						baseCommit = strings.ToLower(strings.TrimSpace(f.BaseCommit))
						break
					}
				}
			}
			return wtDir, curBranch, baseCommit, false, false, nil
		}
		return "", "", "", false, false, fmt.Errorf("existing directory at %s does not belong to enrolled repository %q", wtDir, ef.ID)
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return "", "", "", false, false, fmt.Errorf("inspect worktree path: %w", statErr)
	}

	// Serialize git worktree admin operations per enrolled repository.
	if lockRepo != nil {
		unlock := lockRepo(ef.Path)
		defer unlock()
	}

	// Prune stale registrations before creating.
	_, _ = runFolderGit(ctx, ef.Path, "worktree", "prune")

	if baseRef == "" {
		baseRef = defaultWorktreeBaseRef(ctx, ef.Path)
		if baseRef == "" {
			baseRef = "HEAD"
		}
	}

	// Check if branch already exists in the repo.
	_, branchErr := runFolderGit(ctx, ef.Path, "show-ref", "--verify", "--quiet", "refs/heads/"+branchName)
	if branchErr != nil || !reusing {
		bestEffortFetchOriginRef(ctx, workspaceKey, ef.ID, ef.Path, baseRef)
	}

	resolvedCommit, err := runFolderGit(ctx, ef.Path, "rev-parse", "--verify", baseRef+"^{commit}")
	if err != nil {
		return "", "", "", false, false, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("base ref %q not found in %q", baseRef, ef.ID), nil)
	}
	baseCommit = strings.TrimSpace(resolvedCommit)

	var addOut string
	if branchErr != nil {
		branchCreated = true
		addOut, err = runFolderGit(ctx, ef.Path, "worktree", "add", "-b", branchName, wtDir, baseCommit)
	} else if !reusing {
		// Reset stale branch ref from a previously deleted workspace with the same key.
		branchCreated = true
		addOut, err = runFolderGit(ctx, ef.Path, "worktree", "add", "-B", branchName, wtDir, baseCommit)
	} else {
		branchCreated = false
		addOut, err = runFolderGit(ctx, ef.Path, "worktree", "add", wtDir, branchName)
	}
	if err != nil {
		return "", "", "", false, false, fmt.Errorf("git worktree add failed for %q (branch %s): %w: %s", ef.ID, branchName, err, strings.TrimSpace(addOut))
	}
	if err := verifyTaskPath(stateDir, wtDir); err != nil {
		_, _ = runFolderGit(context.WithoutCancel(ctx), ef.Path, "worktree", "remove", "--force", wtDir)
		return "", "", "", false, false, err
	}
	curBranch, _ := currentGitHead(ctx, wtDir)
	if curBranch == "" {
		curBranch = branchName
	}
	return wtDir, curBranch, baseCommit, true, branchCreated, nil
}

func writeFolderWorkspaceMeta(stateDir, workspaceKey string, meta folderWorkspaceMeta) error {
	dir := folderWorkspaceMetaDir(stateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	target := folderWorkspaceMetaPath(stateDir, workspaceKey)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

func readFolderWorkspaceMeta(stateDir, workspaceKey string) (folderWorkspaceMeta, error) {
	path := folderWorkspaceMetaPath(stateDir, workspaceKey)
	data, err := os.ReadFile(path) //nolint:gosec // managed state directory outside worktrees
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

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	if b.limit <= 0 {
		_, _ = b.buf.Write(p)
		return origLen, nil
	}
	rem := b.limit - b.buf.Len()
	if rem <= 0 {
		b.truncated = true
		return origLen, nil
	}
	if len(p) > rem {
		_, _ = b.buf.Write(p[:rem])
		b.truncated = true
		return origLen, nil
	}
	_, _ = b.buf.Write(p)
	return origLen, nil
}

const (
	maxFolderGitStdoutBytes = 2 << 20
	maxFolderGitStderrBytes = 64 << 10
)

func runFolderGit(ctx context.Context, dir string, args ...string) (string, error) {
	return runFolderGitWithTimeout(ctx, folderGitTimeout, dir, args...)
}

func runFolderGitWithTimeout(ctx context.Context, timeout time.Duration, dir string, args ...string) (string, error) {
	gCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmdArgs := append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-C", dir}, args...)
	cmd := exec.CommandContext(gCtx, "git", cmdArgs...) //nolint:gosec // fixed git binary, validated dir
	cmd.Env = cleanGitEnv()
	stdout := limitedBuffer{limit: maxFolderGitStdoutBytes}
	stderr := limitedBuffer{limit: maxFolderGitStderrBytes}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return stderr.buf.String(), err
	}
	return stdout.buf.String(), nil
}

// defaultWorktreeBaseRef resolves the remote default branch for an enrolled git
// repository (e.g. "origin/main" or "origin/master"). Returns "" when no origin
// remote or matching remote-tracking ref exists so callers can fall back to HEAD.
func defaultWorktreeBaseRef(ctx context.Context, dir string) string {
	baseRef, _ := resolveOriginDefaultRef(ctx, dir)
	return baseRef
}

// resolveOriginDefaultRef resolves origin's default remote-tracking base ref
// (e.g. "origin/main") and the symbolic-ref short default branch name (e.g. "main")
// in a single lookup so callers do not invoke symbolic-ref twice.
func resolveOriginDefaultRef(ctx context.Context, dir string) (baseRef, defaultBranch string) {
	if _, err := runFolderGit(ctx, dir, "remote", "get-url", "origin"); err != nil {
		return "", ""
	}
	if sym, err := runFolderGit(ctx, dir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		sym = strings.TrimSpace(sym)
		defaultBranch = strings.TrimPrefix(sym, "origin/")
		if strings.HasPrefix(sym, "origin/") && defaultBranch != "" && isSafeGitRef(sym) && isSafeGitRef(defaultBranch) {
			if _, err := runFolderGit(ctx, dir, "rev-parse", "--verify", "refs/remotes/origin/"+defaultBranch+"^{commit}"); err == nil {
				return sym, defaultBranch
			}
		}
	}
	for _, branch := range []string{"main", "master"} {
		if _, err := runFolderGit(ctx, dir, "rev-parse", "--verify", "refs/remotes/origin/"+branch+"^{commit}"); err == nil {
			return "origin/" + branch, defaultBranch
		}
	}
	return "", defaultBranch
}

// bestEffortFetchOriginRef refreshes refs/remotes/origin/<branch> from origin
// with a short timeout before branching a new managed worktree. It never mutates
// local refs/heads/* or .git/FETCH_HEAD and logs-and-continues on network/auth/timeout failures.
func bestEffortFetchOriginRef(ctx context.Context, workspaceKey, folderID, dir, baseRef string) {
	if !strings.HasPrefix(baseRef, "origin/") {
		return
	}
	branch := strings.TrimPrefix(baseRef, "origin/")
	if branch == "" || !isSafeGitRef(branch) {
		return
	}
	if _, err := runFolderGit(ctx, dir, "remote", "get-url", "origin"); err != nil {
		return
	}
	refspec := "+refs/heads/" + branch + ":refs/remotes/origin/" + branch
	out, err := runFolderGitWithTimeout(ctx, folderGitFetchTimeout, dir, "fetch", "--no-tags", "--no-write-fetch-head", "--quiet", "origin", refspec)
	if err != nil {
		detail := logLine(out)
		if detail != "" {
			log.Printf("folder workspace %s (%s): best-effort fetch of %s failed (using cached ref): %v: %s", workspaceKey, folderID, baseRef, err, detail)
		} else {
			log.Printf("folder workspace %s (%s): best-effort fetch of %s failed (using cached ref): %v", workspaceKey, folderID, baseRef, err)
		}
	}
}

// DeleteFolderWorkspace removes managed git worktrees for workspaceKey and prunes
// git metadata. Direct enrolled folders are never modified or deleted.
func (r *Runner) DeleteFolderWorkspace(ctx context.Context, workspaceKey string) error {
	if !identifierPattern.MatchString(workspaceKey) {
		return protocolError(runner.ErrorInvalidRequest, false, "invalid workspace key", nil)
	}
	r.syncEnrolledFolders()
	r.mu.Lock()
	if r.isWorkspaceBusyLocked(workspaceKey) {
		r.mu.Unlock()
		return protocolError(runner.ErrorBusy, true, fmt.Sprintf("an attempt is still active in workspace %q; cancel it first", workspaceKey), nil)
	}
	if _, preparing := r.preparingWorkspaces[workspaceKey]; preparing {
		r.mu.Unlock()
		return protocolError(runner.ErrorBusy, true, fmt.Sprintf("workspace %q is currently being prepared", workspaceKey), nil)
	}
	if r.deletingWorkspaces == nil {
		r.deletingWorkspaces = map[string]struct{}{}
	}
	if _, deleting := r.deletingWorkspaces[workspaceKey]; deleting {
		r.mu.Unlock()
		return protocolError(runner.ErrorBusy, true, fmt.Sprintf("workspace %q is already being deleted", workspaceKey), nil)
	}
	r.deletingWorkspaces[workspaceKey] = struct{}{}
	cfg := r.configWithFoldersLocked()
	stateDir := cfg.StateDir
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.deletingWorkspaces, workspaceKey)
		r.mu.Unlock()
	}()

	baseDir := folderWorkspaceBaseDir(stateDir, workspaceKey)
	metaPath := folderWorkspaceMetaPath(stateDir, workspaceKey)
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
	hasManaged := false
	for _, f := range meta.Folders {
		if f.Mode == "worktree" && !f.External {
			hasManaged = true
			break
		}
	}
	if !hasManaged {
		return protocolError(runner.ErrorInvalidRequest, false, "cannot delete a workspace with no runner-managed git worktrees", nil)
	}
	expectedBranch := folderWorkspaceBranchName(workspaceKey)
	var errs []error
	for _, f := range meta.Folders {
		if f.Mode != "worktree" || f.External {
			continue
		}
		if !identifierPattern.MatchString(f.ID) {
			errs = append(errs, fmt.Errorf("refusing to remove worktree with invalid folder id %q", f.ID))
			continue
		}
		expectedDir := filepath.Join(baseDir, f.ID)
		if filepath.Clean(f.Workdir) != filepath.Clean(expectedDir) {
			errs = append(errs, fmt.Errorf("refusing to remove unexpected worktree path for %s", f.ID))
			continue
		}
		if err := verifyTaskPath(stateDir, expectedDir); err != nil {
			errs = append(errs, err)
			continue
		}
		if evictor, ok := r.adapter.(harness.WorkdirEvictor); ok {
			if err := evictor.EvictWorkdir(expectedDir); err != nil {
				errs = append(errs, fmt.Errorf("evict pooled sessions for %s: %w", f.ID, err))
				continue
			}
		}
		if ef, ok := cfg.findEnrolledFolder(f.ID); ok && ef.Path != "" {
			if resolved, rErr := filepath.EvalSymlinks(ef.Path); rErr == nil && resolved == filepath.Clean(ef.Path) {
				unlock := r.lockFolderRepo(resolved)
				if out, err := runFolderGit(ctx, resolved, "worktree", "remove", "--force", expectedDir); err != nil {
					// If directory is already gone, prune cleans the git registration.
					if _, statErr := os.Lstat(expectedDir); !errors.Is(statErr, os.ErrNotExist) {
						errs = append(errs, fmt.Errorf("remove worktree %s: %w: %s", f.ID, err, strings.TrimSpace(out)))
					}
				}
				_, _ = runFolderGit(ctx, resolved, "worktree", "prune")
				if f.Branch != "" && f.Branch == expectedBranch && isSafeGitRef(f.Branch) {
					_, _ = runFolderGit(ctx, resolved, "branch", "-D", f.Branch)
				}
				unlock()
			}
		}
	}
	if len(errs) == 0 {
		if err := verifyTaskPath(stateDir, baseDir); err != nil {
			errs = append(errs, err)
		} else if err := os.RemoveAll(baseDir); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) == 0 {
		if err := os.Remove(metaPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return protocolError(runner.ErrorUnavailable, false, err.Error(), nil)
	}
	r.mu.Lock()
	removed := map[string]*sessionRecord{}
	for sid, rec := range r.state.Sessions {
		if rec == nil {
			continue
		}
		if rec.Info.FolderWorkspace != nil && rec.Info.FolderWorkspace.WorkspaceKey == workspaceKey {
			removed[sid] = rec
			delete(r.state.Sessions, sid)
		}
	}
	if len(removed) > 0 {
		if err := r.persistLocked(); err != nil {
			for sid, rec := range removed {
				r.state.Sessions[sid] = rec
			}
			r.mu.Unlock()
			return protocolError(runner.ErrorUnavailable, true, "persist session cleanup: "+err.Error(), nil)
		}
	}
	r.mu.Unlock()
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
	if len(parts) == 3 && parts[0] != "" && parts[1] == "files" && (request.Method == http.MethodGet || (parts[2] == "resolve" && request.Method == http.MethodPost)) {
		r.serveFolderFiles(w, request, parts[0], parts[2])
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
