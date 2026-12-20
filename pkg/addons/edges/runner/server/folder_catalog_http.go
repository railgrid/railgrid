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
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

const (
	maxBrowseEntries = 200
	maxBranchEntries = 100
)

func canonicalAllowedRoots(roots []string) []string {
	var out []string
	seen := make(map[string]bool, len(roots))
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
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
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			continue
		}
		if !seen[resolved] {
			seen[resolved] = true
			out = append(out, resolved)
		}
	}
	return out
}

func isWithinAllowedRoots(resolved string, roots []string) bool {
	clean := filepath.Clean(resolved)
	sep := string(os.PathSeparator)
	for _, root := range roots {
		if clean == root || strings.HasPrefix(clean, root+sep) {
			return true
		}
	}
	return false
}

func (r *Runner) isWorkspaceBusyLocked(workspaceKey string) bool {
	for _, attempt := range r.state.Attempts {
		if attempt.Receipt.Phase.IsTerminal() {
			continue
		}
		if fw := attempt.Receipt.FolderWorkspace; fw != nil && fw.WorkspaceKey == workspaceKey {
			return true
		}
		if fw := attempt.Start.FolderWorkspace; fw != nil {
			key := strings.TrimSpace(fw.ReuseWorkspaceKey)
			if key == "" {
				key = strings.TrimSpace(fw.WorkspaceKey)
			}
			if key == "" {
				key = attempt.Start.TaskID
			}
			if key == workspaceKey {
				return true
			}
		}
	}
	return false
}

func (r *Runner) serveFolderBrowse(w http.ResponseWriter, request *http.Request) {
	r.mu.Lock()
	rawRoots := append([]string(nil), r.cfg.AllowedFolderRoots...)
	r.mu.Unlock()

	roots := canonicalAllowedRoots(rawRoots)
	if len(roots) == 0 {
		writeHTTPError(w, http.StatusForbidden, protocolError(runner.ErrorForbidden, false, "local folders are disabled; start railgrid-agent with --allowed-folder-roots", nil))
		return
	}

	requested := strings.TrimSpace(request.URL.Query().Get("path"))
	if requested == "" && len(roots) > 1 {
		entries := make([]runner.BrowseEntry, 0, len(roots))
		for _, root := range roots {
			_, gitErr := os.Stat(filepath.Join(root, ".git"))
			entries = append(entries, runner.BrowseEntry{
				Name:      filepath.Base(root),
				Path:      root,
				IsGitRepo: gitErr == nil,
			})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
		writeJSON(w, http.StatusOK, runner.FolderBrowseResponse{
			Roots:   roots,
			Path:    "",
			Parent:  "",
			Entries: entries,
		})
		return
	}

	target := requested
	if target == "" {
		target = roots[0]
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "invalid path", nil))
		return
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorUnavailable, false, fmt.Sprintf("path %q is inaccessible", requested), nil))
		return
	}
	if !isWithinAllowedRoots(resolved, roots) {
		writeHTTPError(w, http.StatusForbidden, protocolError(runner.ErrorForbidden, false, "path is outside configured --allowed-folder-roots", nil))
		return
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "path is not a directory", nil))
		return
	}

	dirEntries, err := os.ReadDir(resolved)
	if err != nil {
		writeHTTPError(w, http.StatusInternalServerError, protocolError(runner.ErrorUnavailable, false, "failed to read directory", nil))
		return
	}
	entries := make([]runner.BrowseEntry, 0, len(dirEntries))
	for _, de := range dirEntries {
		name := de.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(resolved, name)
		childResolved, rErr := filepath.EvalSymlinks(full)
		if rErr != nil || !isWithinAllowedRoots(childResolved, roots) {
			continue
		}
		childInfo, sErr := os.Stat(childResolved)
		if sErr != nil || !childInfo.IsDir() {
			continue
		}
		_, gitErr := os.Stat(filepath.Join(childResolved, ".git"))
		entries = append(entries, runner.BrowseEntry{
			Name:      name,
			Path:      childResolved,
			IsGitRepo: gitErr == nil,
		})
		if len(entries) >= maxBrowseEntries {
			break
		}
	}
	sort.Slice(entries, func(i, j int) bool { return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name) })

	parent := ""
	atRoot := false
	for _, root := range roots {
		if resolved == root {
			atRoot = true
			break
		}
	}
	if !atRoot {
		cand := filepath.Dir(resolved)
		if cand != resolved && isWithinAllowedRoots(cand, roots) {
			parent = cand
		}
	} else if len(roots) > 1 {
		parent = ""
	}

	writeJSON(w, http.StatusOK, runner.FolderBrowseResponse{
		Roots:   roots,
		Path:    resolved,
		Parent:  parent,
		Entries: entries,
	})
}

func (r *Runner) serveFolderBranches(w http.ResponseWriter, request *http.Request, path string) {
	rest := strings.TrimPrefix(path, "/runner/v1/folders/")
	folderID := strings.TrimSuffix(rest, "/branches")
	folderID = strings.Trim(folderID, "/")
	if !identifierPattern.MatchString(folderID) {
		writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "invalid folder ID", nil))
		return
	}

	r.mu.Lock()
	cfg := r.cfg
	r.mu.Unlock()

	ef, ok := cfg.findEnrolledFolder(folderID)
	if !ok {
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorUnavailable, false, fmt.Sprintf("folder %q is not enrolled", folderID), nil))
		return
	}
	if !ef.IsGitRepo {
		writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("folder %q is not a git repository", folderID), nil))
		return
	}
	resolved, err := filepath.EvalSymlinks(ef.Path)
	if err != nil || resolved != filepath.Clean(ef.Path) {
		writeHTTPError(w, http.StatusForbidden, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("enrolled folder %q path changed or is unreadable", folderID), nil))
		return
	}

	currentBranch, _ := currentGitHead(request.Context(), resolved)
	defaultBranch := ""
	if sym, err := runFolderGit(request.Context(), resolved, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		defaultBranch = strings.TrimPrefix(strings.TrimSpace(sym), "origin/")
	}

	raw, err := runFolderGit(request.Context(), resolved,
		"for-each-ref",
		"--sort=-committerdate",
		"--format=%(refname)\t%(HEAD)",
		"refs/heads", "refs/remotes",
	)
	if err != nil {
		writeHTTPError(w, http.StatusInternalServerError, protocolError(runner.ErrorUnavailable, false, "failed to list branches: "+strings.TrimSpace(raw), nil))
		return
	}

	branches := make([]runner.FolderBranch, 0)
	seen := make(map[string]bool)
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		refName := parts[0]
		isHead := len(parts) > 1 && strings.TrimSpace(parts[1]) == "*"
		remote := false
		short := refName
		if strings.HasPrefix(refName, "refs/heads/") {
			short = strings.TrimPrefix(refName, "refs/heads/")
		} else if strings.HasPrefix(refName, "refs/remotes/") {
			short = strings.TrimPrefix(refName, "refs/remotes/")
			remote = true
			if strings.HasSuffix(short, "/HEAD") {
				continue
			}
		} else {
			continue
		}
		if seen[short] {
			continue
		}
		seen[short] = true
		branches = append(branches, runner.FolderBranch{
			Name:    short,
			Current: isHead || (short == currentBranch && !remote),
			Remote:  remote,
		})
		if len(branches) >= maxBranchEntries {
			break
		}
	}

	writeJSON(w, http.StatusOK, runner.FolderBranchesResponse{
		FolderID:      folderID,
		CurrentBranch: currentBranch,
		DefaultBranch: defaultBranch,
		Branches:      branches,
	})
}

type gitWorktreeEntry struct {
	Path   string
	Branch string
}

func listGitWorktrees(ctx context.Context, repoDir string) ([]gitWorktreeEntry, error) {
	out, err := runFolderGit(ctx, repoDir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var entries []gitWorktreeEntry
	var cur gitWorktreeEntry
	flush := func() {
		if cur.Path != "" {
			entries = append(entries, cur)
			cur = gitWorktreeEntry{}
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
	return entries, nil
}

func (r *Runner) serveListFolderWorkspaces(w http.ResponseWriter, request *http.Request) {
	q := request.URL.Query()
	primaryID := strings.TrimSpace(q.Get("primaryFolderId"))
	if !identifierPattern.MatchString(primaryID) {
		writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "primaryFolderId is required and must be a valid identifier", nil))
		return
	}
	var additionalIDs []string
	if rawAdd := strings.TrimSpace(q.Get("additionalFolderIds")); rawAdd != "" {
		for _, part := range strings.Split(rawAdd, ",") {
			part = strings.TrimSpace(part)
			if part == "" || part == primaryID {
				continue
			}
			if !identifierPattern.MatchString(part) {
				writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("invalid additional folder ID %q", part), nil))
				return
			}
			additionalIDs = append(additionalIDs, part)
		}
	}

	r.mu.Lock()
	cfg := r.cfg
	busyCheck := func(wsKey string) bool { return r.isWorkspaceBusyLocked(wsKey) }
	// Snapshot busy keys under lock so we don't hold r.mu during filesystem/git I/O.
	busyKeys := make(map[string]bool)
	wtRoot := filepath.Join(cfg.StateDir, "worktrees", folderWorktreesDir)
	if entries, err := os.ReadDir(wtRoot); err == nil {
		for _, e := range entries {
			if e.IsDir() && busyCheck(e.Name()) {
				busyKeys[e.Name()] = true
			}
		}
	}
	r.mu.Unlock()

	primaryEnrolled, ok := cfg.findEnrolledFolder(primaryID)
	if !ok {
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorUnavailable, false, fmt.Sprintf("folder %q is not enrolled", primaryID), nil))
		return
	}

	var managed []runner.WorktreeSummary
	if dirEntries, err := os.ReadDir(wtRoot); err == nil {
		for _, de := range dirEntries {
			if !de.IsDir() {
				continue
			}
			wsKey := de.Name()
			meta, mErr := readFolderWorkspaceMeta(cfg.StateDir, wsKey)
			if mErr != nil || meta.External || meta.Mode != "worktree" || meta.PrimaryFolderID != primaryID {
				continue
			}
			var primaryRef *folderWorkspaceMetaRef
			for i := range meta.Folders {
				if meta.Folders[i].ID == primaryID {
					primaryRef = &meta.Folders[i]
					break
				}
			}
			if primaryRef == nil {
				continue
			}
			if _, statErr := os.Lstat(primaryRef.Workdir); statErr != nil {
				continue
			}
			updatedAt := ""
			if info, iErr := de.Info(); iErr == nil {
				updatedAt = info.ModTime().UTC().Format(time.RFC3339)
			}
			label := primaryRef.Branch
			if label == "" {
				label = wsKey
			}
			managed = append(managed, runner.WorktreeSummary{
				Name:         label,
				Branch:       primaryRef.Branch,
				Path:         primaryRef.Workdir,
				Managed:      true,
				External:     false,
				Busy:         busyKeys[wsKey],
				WorkspaceKey: wsKey,
				UpdatedAt:    updatedAt,
			})
		}
	}
	sort.Slice(managed, func(i, j int) bool { return managed[i].UpdatedAt > managed[j].UpdatedAt })

	var external []runner.WorktreeSummary
	allowedRoots := canonicalAllowedRoots(cfg.AllowedFolderRoots)
	if primaryEnrolled.IsGitRepo && len(allowedRoots) > 0 {
		primaryClean, _ := filepath.EvalSymlinks(primaryEnrolled.Path)
		managedRootClean, _ := filepath.EvalSymlinks(wtRoot)
		if managedRootClean == "" {
			managedRootClean = filepath.Clean(wtRoot)
		}

		// Pre-fetch sibling external worktrees inside allowed roots for multi-folder matching.
		siblingWorktrees := make(map[string][]gitWorktreeEntry)
		for _, sid := range additionalIDs {
			sef, found := cfg.findEnrolledFolder(sid)
			if !found || !sef.IsGitRepo {
				continue
			}
			sClean, _ := filepath.EvalSymlinks(sef.Path)
			wts, err := listGitWorktrees(request.Context(), sef.Path)
			if err != nil {
				continue
			}
			for _, wt := range wts {
				wtResolved, rErr := filepath.EvalSymlinks(wt.Path)
				if rErr != nil || wtResolved == sClean || !isWithinAllowedRoots(wtResolved, allowedRoots) {
					continue
				}
				if strings.HasPrefix(wtResolved, managedRootClean+string(os.PathSeparator)) {
					continue
				}
				siblingWorktrees[sid] = append(siblingWorktrees[sid], gitWorktreeEntry{Path: wtResolved, Branch: wt.Branch})
			}
		}

		if primaryWTs, err := listGitWorktrees(request.Context(), primaryEnrolled.Path); err == nil {
			for _, wt := range primaryWTs {
				wtResolved, rErr := filepath.EvalSymlinks(wt.Path)
				if rErr != nil || wtResolved == primaryClean || !isWithinAllowedRoots(wtResolved, allowedRoots) {
					continue
				}
				if strings.HasPrefix(wtResolved, managedRootClean+string(os.PathSeparator)) {
					continue
				}
				baseName := filepath.Base(wtResolved)
				extPaths := map[string]string{primaryID: wtResolved}
				for sid, list := range siblingWorktrees {
					for _, sw := range list {
						if filepath.Base(sw.Path) == baseName || (wt.Branch != "" && sw.Branch == wt.Branch) {
							extPaths[sid] = sw.Path
							break
						}
					}
				}
				updatedAt := ""
				if info, iErr := os.Stat(wtResolved); iErr == nil {
					updatedAt = info.ModTime().UTC().Format(time.RFC3339)
				}
				external = append(external, runner.WorktreeSummary{
					Name:          baseName,
					Branch:        wt.Branch,
					Path:          wtResolved,
					Managed:       false,
					External:      true,
					ExternalPaths: extPaths,
					UpdatedAt:     updatedAt,
				})
			}
		}
	}
	sort.Slice(external, func(i, j int) bool { return external[i].UpdatedAt > external[j].UpdatedAt })

	out := make([]runner.WorktreeSummary, 0, len(managed)+len(external))
	out = append(out, managed...)
	out = append(out, external...)
	writeJSON(w, http.StatusOK, runner.FolderWorktreesResponse{Worktrees: out})
}
