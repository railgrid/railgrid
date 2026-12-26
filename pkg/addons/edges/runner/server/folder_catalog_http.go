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
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const (
	maxBrowseEntries = 200
	maxBranchEntries = 100
)

var blockedSystemDirs = []string{ //nolint:gochecknoglobals // immutable host-path policy
	"/etc",
	"/proc",
	"/sys",
	"/dev",
	"/boot",
	"/sbin",
	"/usr/sbin",
	"/private/etc",
}

var blockedSensitiveComponents = map[string]bool{ //nolint:gochecknoglobals // immutable host-path policy
	".ssh":   true,
	".aws":   true,
	".gnupg": true,
	".kube":  true,
}

// IsBlockedHostPath reports whether a canonical host directory path is the
// filesystem root, a system directory, or inside a sensitive credential
// directory (.ssh, .aws, .gnupg, .kube).
func IsBlockedHostPath(resolved string) bool {
	return isBlockedHostPathForOS(runtime.GOOS, resolved, os.LookupEnv)
}

func normalizeWindowsPath(raw string) string {
	p := strings.TrimSpace(strings.ReplaceAll(raw, "/", `\`))
	if p == "" {
		return ""
	}
	isUNC := strings.HasPrefix(p, `\\`)
	body := p
	if isUNC {
		body = strings.TrimLeft(p, `\`)
	}
	var b strings.Builder
	if isUNC {
		b.WriteString(`\\`)
	}
	prevSep := false
	for _, r := range body {
		if r == '\\' {
			if prevSep {
				continue
			}
			prevSep = true
		} else {
			prevSep = false
		}
		b.WriteRune(r)
	}
	clean := b.String()
	// Keep drive roots (C:\) and bare root (\) intact; trim trailing separators elsewhere.
	for len(clean) > 1 && strings.HasSuffix(clean, `\`) {
		if len(clean) == 3 && clean[1] == ':' && isASCIIAlpha(clean[0]) {
			break
		}
		if isUNC && clean == `\\` {
			break
		}
		clean = strings.TrimSuffix(clean, `\`)
	}
	return clean
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isWindowsVolumeOrUNCRoot(clean string) bool {
	if clean == `\` || clean == `\\` {
		return true
	}
	// Drive root or bare drive specifier: C:\ or C:
	if (len(clean) == 2 || (len(clean) == 3 && clean[2] == '\\')) && clean[1] == ':' && isASCIIAlpha(clean[0]) {
		return true
	}
	// UNC root: \\server or \\server\share
	if strings.HasPrefix(clean, `\\`) {
		rest := strings.TrimPrefix(clean, `\\`)
		parts := strings.Split(rest, `\`)
		return len(parts) <= 2
	}
	return false
}

func windowsBlockedSystemDirs(lookupEnv func(string) (string, bool)) []string {
	defaults := []struct {
		env string
		def string
	}{
		{env: "SystemRoot", def: `C:\Windows`},
		{env: "ProgramFiles", def: `C:\Program Files`},
		{env: "ProgramFiles(x86)", def: `C:\Program Files (x86)`},
		{env: "ProgramData", def: `C:\ProgramData`},
	}
	out := make([]string, 0, len(defaults))
	for _, entry := range defaults {
		val := entry.def
		if lookupEnv != nil {
			if envVal, ok := lookupEnv(entry.env); ok && strings.TrimSpace(envVal) != "" {
				val = envVal
			}
		}
		if norm := normalizeWindowsPath(val); norm != "" {
			out = append(out, strings.ToLower(norm))
		}
	}
	return out
}

func isBlockedHostPathForOS(goos, resolved string, lookupEnv func(string) (string, bool)) bool {
	if goos == "windows" {
		clean := normalizeWindowsPath(resolved)
		if clean == "" || clean == "." || isWindowsVolumeOrUNCRoot(clean) {
			return true
		}
		lowerClean := strings.ToLower(clean)
		for _, sysLow := range windowsBlockedSystemDirs(lookupEnv) {
			if lowerClean == sysLow || strings.HasPrefix(lowerClean, sysLow+`\`) {
				return true
			}
		}
		for _, part := range strings.Split(lowerClean, `\`) {
			if blockedSensitiveComponents[part] {
				return true
			}
		}
		return false
	}
	clean := filepath.Clean(resolved)
	sep := string(os.PathSeparator)
	if clean == sep || clean == "." {
		return true
	}
	lowerClean := strings.ToLower(clean)
	for _, sys := range blockedSystemDirs {
		sysLow := strings.ToLower(sys)
		if lowerClean == sysLow || strings.HasPrefix(lowerClean, sysLow+sep) {
			return true
		}
	}
	for _, part := range strings.Split(lowerClean, sep) {
		if blockedSensitiveComponents[part] {
			return true
		}
	}
	return false
}

func isHiddenBrowseDir(name string) bool {
	low := strings.ToLower(name)
	return low == ".git" || blockedSensitiveComponents[low]
}

func (r *Runner) defaultBrowseRoot() string {
	candidates := []string{}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		candidates = append(candidates, home)
	}
	if strings.TrimSpace(r.cfg.StateDir) != "" {
		candidates = append(candidates, r.cfg.StateDir)
	}
	for _, cand := range candidates {
		abs, err := filepath.Abs(cand)
		if err != nil {
			continue
		}
		resolved, err := filepath.EvalSymlinks(abs)
		if err != nil || IsBlockedHostPath(resolved) {
			continue
		}
		if info, sErr := os.Stat(resolved); sErr == nil && info.IsDir() {
			return resolved
		}
	}
	return ""
}

func (r *Runner) busyWorkspaceKeysLocked() map[string]bool {
	busy := make(map[string]bool)
	for _, attempt := range r.state.Attempts {
		if attempt == nil || attempt.Receipt.Phase.IsTerminal() {
			continue
		}
		if fw := attempt.Receipt.FolderWorkspace; fw != nil {
			if key := strings.TrimSpace(fw.WorkspaceKey); key != "" {
				busy[key] = true
			}
		}
		if key := folderWorkspaceKey(attempt.Start.FolderWorkspace, attempt.Start.TaskID); key != "" {
			busy[key] = true
		}
	}
	return busy
}

func (r *Runner) isWorkspaceBusyLocked(workspaceKey string) bool {
	if workspaceKey == "" {
		return false
	}
	return r.busyWorkspaceKeysLocked()[workspaceKey]
}

func (r *Runner) serveFolderBrowse(w http.ResponseWriter, request *http.Request) {
	defaultRoot := r.defaultBrowseRoot()
	requested := strings.TrimSpace(request.URL.Query().Get("path"))
	target := requested
	if target == "" {
		target = defaultRoot
	}
	if target == "" {
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorNotFound, false, "could not determine default home directory to browse", nil))
		return
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "invalid path", nil))
		return
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorNotFound, false, fmt.Sprintf("path %q is inaccessible", requested), nil))
		return
	}
	if IsBlockedHostPath(resolved) {
		writeHTTPError(w, http.StatusForbidden, protocolError(runner.ErrorForbidden, false, "system and sensitive credential directories cannot be browsed", nil))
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
		if isHiddenBrowseDir(name) {
			continue
		}
		full := filepath.Join(resolved, name)
		childResolved, rErr := filepath.EvalSymlinks(full)
		if rErr != nil || IsBlockedHostPath(childResolved) {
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
	cand := filepath.Dir(resolved)
	if cand != resolved && !IsBlockedHostPath(cand) {
		parent = cand
	}

	var roots []string
	if defaultRoot != "" {
		roots = []string{defaultRoot}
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
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorNotFound, false, fmt.Sprintf("folder %q is not enrolled", folderID), nil))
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
	resolvedDefaultBaseRef := defaultWorktreeBaseRef(request.Context(), resolved)
	defaultBaseRef := resolvedDefaultBaseRef
	if defaultBaseRef == "" {
		defaultBaseRef = currentBranch
		if defaultBaseRef == "" {
			defaultBaseRef = "HEAD"
		}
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
		var short string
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

	if resolvedDefaultBaseRef != "" && !seen[resolvedDefaultBaseRef] {
		entry := runner.FolderBranch{
			Name:   resolvedDefaultBaseRef,
			Remote: true,
		}
		if len(branches) < maxBranchEntries {
			branches = append(branches, entry)
		} else {
			replaced := false
			for i := len(branches) - 1; i >= 0; i-- {
				if !branches[i].Current {
					branches[i] = entry
					replaced = true
					break
				}
			}
			if !replaced {
				branches = append(branches, entry)
			}
		}
		seen[resolvedDefaultBaseRef] = true
	}

	writeJSON(w, http.StatusOK, runner.FolderBranchesResponse{
		FolderID:       folderID,
		CurrentBranch:  currentBranch,
		DefaultBranch:  defaultBranch,
		DefaultBaseRef: defaultBaseRef,
		Branches:       branches,
	})
}

func listGitWorktrees(ctx context.Context, repoDir string) ([]harness.GitWorktree, error) {
	return harness.ListGitWorktrees(ctx, repoDir)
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
			if len(additionalIDs) > maxAdditionalFolders {
				writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("additionalFolderIds exceeds maximum of %d", maxAdditionalFolders), nil))
				return
			}
		}
	}

	r.mu.Lock()
	cfg := r.cfg
	// Snapshot busy keys from in-memory attempts under lock (no filesystem I/O under r.mu).
	busyKeys := r.busyWorkspaceKeysLocked()
	r.mu.Unlock()

	primaryEnrolled, ok := cfg.findEnrolledFolder(primaryID)
	if !ok {
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorNotFound, false, fmt.Sprintf("folder %q is not enrolled", primaryID), nil))
		return
	}

	metaDir := folderWorkspaceMetaDir(cfg.StateDir)
	var managed []runner.WorktreeSummary
	if dirEntries, err := os.ReadDir(metaDir); err == nil {
		for _, de := range dirEntries {
			if de.IsDir() || !strings.HasSuffix(de.Name(), ".json") {
				continue
			}
			wsKey := strings.TrimSuffix(de.Name(), ".json")
			if !identifierPattern.MatchString(wsKey) {
				continue
			}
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
			if primaryRef == nil || primaryRef.External {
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
	if primaryEnrolled.IsGitRepo {
		primaryClean, pErr := filepath.EvalSymlinks(primaryEnrolled.Path)
		if pErr != nil || primaryClean != filepath.Clean(primaryEnrolled.Path) {
			writeHTTPError(w, http.StatusForbidden, protocolError(runner.ErrorForbidden, false, fmt.Sprintf("enrolled folder %q path changed or is unreadable", primaryID), nil))
			return
		}
		managedRootClean := folderManagedWorktreesRoot(cfg.StateDir)

		// Pre-fetch sibling external worktrees for multi-folder matching.
		siblingWorktrees := make(map[string][]harness.GitWorktree)
		for _, sid := range additionalIDs {
			sef, found := cfg.findEnrolledFolder(sid)
			if !found || !sef.IsGitRepo {
				continue
			}
			sClean, sErr := filepath.EvalSymlinks(sef.Path)
			if sErr != nil || sClean != filepath.Clean(sef.Path) {
				continue
			}
			wts, err := listGitWorktrees(request.Context(), sClean)
			if err != nil {
				continue
			}
			for _, wt := range wts {
				wtResolved, rErr := filepath.EvalSymlinks(wt.Path)
				if rErr != nil || wtResolved == sClean || IsBlockedHostPath(wtResolved) {
					continue
				}
				if strings.HasPrefix(wtResolved, managedRootClean+string(os.PathSeparator)) {
					continue
				}
				siblingWorktrees[sid] = append(siblingWorktrees[sid], harness.GitWorktree{Path: wtResolved, Branch: wt.Branch})
			}
		}

		if primaryWTs, err := listGitWorktrees(request.Context(), primaryEnrolled.Path); err == nil {
			for _, wt := range primaryWTs {
				wtResolved, rErr := filepath.EvalSymlinks(wt.Path)
				if rErr != nil || wtResolved == primaryClean || IsBlockedHostPath(wtResolved) {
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
