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
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

const (
	maxWorkspaceDirEntries       = 500
	maxWorkspaceFileReadBytes    = 512 << 10
	workspaceBinaryProbeBytes    = 8 << 10
	maxWorkspaceResolvePaths     = 128
	maxWorkspaceResolveBodyBytes = 256 << 10
	maxWorkspaceResolvePathLen   = 4096
)

var errWorkspacePathNotFound = errors.New("workspace path not found")

func (r *Runner) serveFolderFiles(w http.ResponseWriter, request *http.Request, workspaceKey, action string) {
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
	targetDir, _, _, _, err := r.resolveFolderGitDir(request.Context(), workspaceKey, folderID, mode)
	if err != nil {
		writeRunnerError(w, err)
		return
	}
	relPath := strings.TrimSpace(q.Get("path"))
	switch action {
	case "list":
		if request.Method != http.MethodGet {
			writeHTTPError(w, http.StatusMethodNotAllowed, protocolError(runner.ErrorInvalidRequest, false, "method not allowed", nil))
			return
		}
		res, err := inspectFolderFilesList(folderID, targetDir, relPath)
		if err != nil {
			writeFolderFilesError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	case "read":
		if request.Method != http.MethodGet {
			writeHTTPError(w, http.StatusMethodNotAllowed, protocolError(runner.ErrorInvalidRequest, false, "method not allowed", nil))
			return
		}
		if relPath == "" {
			writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "path is required", nil))
			return
		}
		res, err := inspectFolderFileRead(folderID, targetDir, relPath)
		if err != nil {
			writeFolderFilesError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	case "resolve":
		if request.Method != http.MethodPost {
			writeHTTPError(w, http.StatusMethodNotAllowed, protocolError(runner.ErrorInvalidRequest, false, "method not allowed", nil))
			return
		}
		var req runner.WorkspaceFileResolveRequest
		dec := json.NewDecoder(io.LimitReader(request.Body, maxWorkspaceResolveBodyBytes))
		if err := dec.Decode(&req); err != nil {
			writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "invalid resolve request JSON", nil))
			return
		}
		res, err := inspectFolderFilesResolve(folderID, targetDir, req.Paths)
		if err != nil {
			writeFolderFilesError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	default:
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorUnavailable, false, "runner route not found", nil))
	}
}

func writeFolderFilesError(w http.ResponseWriter, err error) {
	if errors.Is(err, errWorkspacePathNotFound) {
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorNotFound, false, "path not found in workspace", nil))
		return
	}
	writeRunnerError(w, err)
}

func isGitInternalRelPath(cleanRel string) bool {
	lower := strings.ToLower(cleanRel)
	return lower == ".git" || strings.HasPrefix(lower, ".git/") || strings.Contains(lower, "/.git/") || strings.HasSuffix(lower, "/.git")
}

func resolveConfinedWorkspacePath(targetDir, relPath string) (rootReal, resolved, cleanRel string, err error) {
	if err := validateSafeRelPath(relPath); err != nil {
		return "", "", "", protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	if relPath != "" {
		cleanRel = filepath.ToSlash(filepath.Clean(relPath))
		if cleanRel == "." {
			cleanRel = ""
		}
	}
	if isGitInternalRelPath(cleanRel) {
		return "", "", "", protocolError(runner.ErrorForbidden, false, ".git directory cannot be accessed", nil)
	}
	rootReal, err = filepath.EvalSymlinks(targetDir)
	if err != nil {
		return "", "", "", protocolError(runner.ErrorUnavailable, false, "workspace directory is unavailable", nil)
	}
	candidate := rootReal
	if cleanRel != "" {
		candidate = filepath.Join(rootReal, filepath.FromSlash(cleanRel))
	}
	resolved, err = filepath.EvalSymlinks(candidate)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", "", errWorkspacePathNotFound
		}
		return "", "", "", protocolError(runner.ErrorForbidden, false, "workspace path could not be resolved", nil)
	}
	sep := string(filepath.Separator)
	if resolved != rootReal && !strings.HasPrefix(resolved, rootReal+sep) {
		return "", "", "", protocolError(runner.ErrorForbidden, false, "path escapes workspace directory", nil)
	}
	if IsBlockedHostPath(resolved) {
		return "", "", "", protocolError(runner.ErrorForbidden, false, "blocked host path", nil)
	}
	if resolvedRel, relErr := filepath.Rel(rootReal, resolved); relErr == nil {
		if isGitInternalRelPath(filepath.ToSlash(resolvedRel)) {
			return "", "", "", protocolError(runner.ErrorForbidden, false, ".git directory cannot be accessed", nil)
		}
	}
	return rootReal, resolved, cleanRel, nil
}

func openConfinedRegularFile(rootReal, resolved string) (*os.File, os.FileInfo, error) {
	rel, err := filepath.Rel(rootReal, resolved)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, nil, protocolError(runner.ErrorForbidden, false, "path escapes workspace directory", nil)
	}
	root, err := os.OpenRoot(rootReal)
	if err != nil {
		return nil, nil, protocolError(runner.ErrorUnavailable, false, "failed to open workspace root", nil)
	}
	f, err := root.OpenFile(rel, openConfinedFileFlags, 0)
	closeErr := root.Close()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, errWorkspacePathNotFound
		}
		return nil, nil, protocolError(runner.ErrorForbidden, false, "failed to open workspace file safely", nil)
	}
	if closeErr != nil {
		_ = f.Close()
		return nil, nil, protocolError(runner.ErrorUnavailable, false, "failed to close workspace root", nil)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, protocolError(runner.ErrorUnavailable, false, "failed to stat workspace file", nil)
	}
	if info.IsDir() {
		_ = f.Close()
		return nil, nil, protocolError(runner.ErrorInvalidRequest, false, "path is a directory", nil)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, protocolError(runner.ErrorInvalidRequest, false, "path is not a regular file", nil)
	}
	return f, info, nil
}

func inspectFolderFilesList(folderID, targetDir, relPath string) (runner.WorkspaceFileList, error) {
	rootReal, resolved, cleanRel, err := resolveConfinedWorkspacePath(targetDir, relPath)
	if err != nil {
		return runner.WorkspaceFileList{}, err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return runner.WorkspaceFileList{}, errWorkspacePathNotFound
		}
		return runner.WorkspaceFileList{}, protocolError(runner.ErrorUnavailable, false, "failed to stat workspace directory", nil)
	}
	if !info.IsDir() {
		return runner.WorkspaceFileList{}, protocolError(runner.ErrorInvalidRequest, false, "path is not a directory", nil)
	}
	rawEntries, err := os.ReadDir(resolved)
	if err != nil {
		return runner.WorkspaceFileList{}, protocolError(runner.ErrorUnavailable, false, "failed to read workspace directory", nil)
	}
	sep := string(filepath.Separator)
	entries := make([]runner.WorkspaceFileEntry, 0, len(rawEntries))
	for _, entry := range rawEntries {
		name := entry.Name()
		if name == ".git" {
			continue
		}
		entryRel := name
		if cleanRel != "" {
			entryRel = cleanRel + "/" + name
		}
		isDir := entry.IsDir()
		var size int64
		if entry.Type()&os.ModeSymlink != 0 {
			target, sErr := filepath.EvalSymlinks(filepath.Join(resolved, name))
			if sErr != nil {
				continue
			}
			if target != rootReal && !strings.HasPrefix(target, rootReal+sep) {
				continue
			}
			if IsBlockedHostPath(target) {
				continue
			}
			if targetRel, relErr := filepath.Rel(rootReal, target); relErr == nil && isGitInternalRelPath(filepath.ToSlash(targetRel)) {
				continue
			}
			tInfo, tErr := os.Stat(target)
			if tErr != nil {
				continue
			}
			isDir = tInfo.IsDir()
			if !isDir && tInfo.Mode().IsRegular() {
				size = tInfo.Size()
			}
		} else if !isDir {
			if eInfo, eErr := entry.Info(); eErr == nil && eInfo.Mode().IsRegular() {
				size = eInfo.Size()
			}
		}
		entries = append(entries, runner.WorkspaceFileEntry{
			Name: name,
			Path: entryRel,
			Dir:  isDir,
			Size: size,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Dir != entries[j].Dir {
			return entries[i].Dir
		}
		li := strings.ToLower(entries[i].Name)
		lj := strings.ToLower(entries[j].Name)
		if li != lj {
			return li < lj
		}
		return entries[i].Name < entries[j].Name
	})
	truncated := false
	if len(entries) > maxWorkspaceDirEntries {
		entries = entries[:maxWorkspaceDirEntries]
		truncated = true
	}
	return runner.WorkspaceFileList{
		FolderID:  folderID,
		Path:      cleanRel,
		Entries:   entries,
		Truncated: truncated,
	}, nil
}

func trimTrailingPartialUTF8(raw []byte, truncated bool) []byte {
	if !truncated || len(raw) == 0 {
		return raw
	}
	end := len(raw)
	for i := 1; i <= 3 && i <= len(raw); i++ {
		b := raw[len(raw)-i]
		if utf8.RuneStart(b) {
			r, size := utf8.DecodeRune(raw[len(raw)-i:])
			if r == utf8.RuneError && size == 1 && i < 4 {
				end = len(raw) - i
			}
			break
		}
	}
	return raw[:end]
}

func isBinaryContent(raw []byte, truncated bool) bool {
	if bytes.IndexByte(raw, 0) >= 0 {
		return true
	}
	return !utf8.Valid(trimTrailingPartialUTF8(raw, truncated))
}

func inspectFolderFileRead(folderID, targetDir, relPath string) (runner.WorkspaceFileContent, error) {
	rootReal, resolved, cleanRel, err := resolveConfinedWorkspacePath(targetDir, relPath)
	if err != nil {
		return runner.WorkspaceFileContent{}, err
	}
	if cleanRel == "" {
		return runner.WorkspaceFileContent{}, protocolError(runner.ErrorInvalidRequest, false, "path must reference a file", nil)
	}
	f, info, err := openConfinedRegularFile(rootReal, resolved)
	if err != nil {
		return runner.WorkspaceFileContent{}, err
	}
	defer func() { _ = f.Close() }()

	raw, err := io.ReadAll(io.LimitReader(f, maxWorkspaceFileReadBytes+1))
	if err != nil {
		return runner.WorkspaceFileContent{}, protocolError(runner.ErrorUnavailable, false, "failed to read workspace file", nil)
	}
	truncated := len(raw) > maxWorkspaceFileReadBytes
	if truncated {
		raw = raw[:maxWorkspaceFileReadBytes]
	}
	if isBinaryContent(raw, truncated) {
		return runner.WorkspaceFileContent{
			FolderID: folderID,
			Path:     cleanRel,
			Size:     info.Size(),
			Binary:   true,
		}, nil
	}
	raw = trimTrailingPartialUTF8(raw, truncated)
	return runner.WorkspaceFileContent{
		FolderID:  folderID,
		Path:      cleanRel,
		Content:   string(raw),
		Size:      info.Size(),
		Truncated: truncated,
	}, nil
}

func normalizeResolveCandidatePath(raw string) (string, bool) {
	p := strings.TrimSpace(raw)
	if p == "" || len(p) > maxWorkspaceResolvePathLen {
		return "", false
	}
	if strings.HasPrefix(strings.ToLower(p), "file://") {
		u, err := url.Parse(p)
		if err != nil {
			return "", false
		}
		if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
			return "", false
		}
		p = u.Path
		if p == "" {
			return "", false
		}
	}
	if strings.ContainsRune(p, 0) {
		return "", false
	}
	return p, true
}

func relativeToRoot(root, candidate string) (string, bool) {
	sep := string(filepath.Separator)
	cleanRoot := filepath.Clean(root)
	cleanCand := filepath.Clean(candidate)
	if cleanCand == cleanRoot || !strings.HasPrefix(cleanCand, cleanRoot+sep) {
		return "", false
	}
	rel, err := filepath.Rel(cleanRoot, cleanCand)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+sep) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

func inspectFolderFilesResolve(folderID, targetDir string, paths []string) (runner.WorkspaceFileResolveResponse, error) {
	if len(paths) == 0 {
		return runner.WorkspaceFileResolveResponse{Matches: []runner.WorkspaceFileResolveMatch{}}, nil
	}
	rootReal, err := filepath.EvalSymlinks(targetDir)
	if err != nil {
		return runner.WorkspaceFileResolveResponse{}, protocolError(runner.ErrorUnavailable, false, "workspace directory is unavailable", nil)
	}
	targetClean := filepath.Clean(targetDir)

	matches := make([]runner.WorkspaceFileResolveMatch, 0)
	seen := make(map[string]struct{}, len(paths))
	count := 0
	for _, raw := range paths {
		if count >= maxWorkspaceResolvePaths {
			break
		}
		if strings.TrimSpace(raw) == "" || len(raw) > maxWorkspaceResolvePathLen {
			continue
		}
		if _, dup := seen[raw]; dup {
			continue
		}
		seen[raw] = struct{}{}
		count++

		normalized, ok := normalizeResolveCandidatePath(raw)
		if !ok {
			continue
		}
		var probes []string
		if filepath.IsAbs(normalized) {
			if rel, ok := relativeToRoot(rootReal, normalized); ok {
				probes = append(probes, rel)
			} else if rel, ok := relativeToRoot(targetClean, normalized); ok {
				probes = append(probes, rel)
			} else if evalCand, eErr := filepath.EvalSymlinks(normalized); eErr == nil {
				if rel, ok := relativeToRoot(rootReal, evalCand); ok {
					probes = append(probes, rel)
				} else {
					continue
				}
			} else {
				continue
			}
		} else {
			rel := filepath.ToSlash(normalized)
			for strings.HasPrefix(rel, "./") {
				rel = strings.TrimPrefix(rel, "./")
			}
			if rel == "" {
				continue
			}
			probes = append(probes, rel)
			if folderPrefix := folderID + "/"; strings.HasPrefix(rel, folderPrefix) {
				trimmed := strings.TrimPrefix(rel, folderPrefix)
				if trimmed != "" {
					probes = append(probes, trimmed)
				}
			}
		}

		for _, probe := range probes {
			_, resolved, cleanRel, rErr := resolveConfinedWorkspacePath(targetDir, probe)
			if rErr != nil || cleanRel == "" {
				continue
			}
			info, sErr := os.Stat(resolved)
			if sErr != nil || !info.Mode().IsRegular() {
				continue
			}
			matches = append(matches, runner.WorkspaceFileResolveMatch{
				Input:    raw,
				FolderID: folderID,
				Path:     cleanRel,
				HostPath: resolved,
			})
			break
		}
	}
	return runner.WorkspaceFileResolveResponse{Matches: matches}, nil
}
