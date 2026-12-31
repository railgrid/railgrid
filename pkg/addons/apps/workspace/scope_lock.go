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

package workspace

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

const (
	sourceWorkspacesDir = "sourceworkspaces"
	scopeLockFileName   = "lock"
)

// sharedScopeEntry is a reference-counted in-process mutex coordinating
// FileStore and GitFileStore access to one SourceWorkspace checkout directory.
type sharedScopeEntry struct {
	mu   sync.Mutex
	refs int
}

var (
	sharedScopeMu      sync.Mutex
	sharedScopeEntries = map[string]*sharedScopeEntry{}
)

func sourceWorkspaceMetaDir(root string, scope SourceWorkspaceScope) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", fmt.Errorf("workspace root is not configured")
	}
	for _, seg := range []string{scope.Cluster, scope.Name, scope.UID} {
		if err := validateScopeSegment(seg); err != nil {
			return "", fmt.Errorf("source workspace scope: %w", err)
		}
	}
	return filepath.Join(filepath.Clean(root), sourceWorkspacesMetaDir, scope.Cluster, scope.Name, scope.UID), nil
}

func sharedScopeKey(root string, scope SourceWorkspaceScope) string {
	return filepath.Clean(strings.TrimSpace(root)) + "\x00" + scope.Cluster + "\x00" + scope.Name + "\x00" + scope.UID
}

func acquireInProcessScopeLock(key string) func() {
	sharedScopeMu.Lock()
	entry, ok := sharedScopeEntries[key]
	if !ok {
		entry = &sharedScopeEntry{}
		sharedScopeEntries[key] = entry
	}
	entry.refs++
	sharedScopeMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		sharedScopeMu.Lock()
		entry.refs--
		if entry.refs == 0 && sharedScopeEntries[key] == entry {
			delete(sharedScopeEntries, key)
		}
		sharedScopeMu.Unlock()
	}
}

// lockSourceWorkspaceScope acquires both the shared in-process mutex (shared
// between FileStore and GitFileStore) and a cross-process advisory flock at
// <root>/.sourceworkspaces-meta/<cluster>/<name>/<uid>/lock.
func lockSourceWorkspaceScope(root string, scope SourceWorkspaceScope) func() {
	if strings.TrimSpace(root) == "" ||
		strings.TrimSpace(scope.Cluster) == "" ||
		strings.TrimSpace(scope.Name) == "" ||
		strings.TrimSpace(scope.UID) == "" {
		return func() {}
	}
	key := sharedScopeKey(root, scope)
	releaseMem := acquireInProcessScopeLock(key)
	lockFile := acquireCrossProcessFlock(root, scope)
	return func() {
		releaseCrossProcessFlock(lockFile)
		releaseMem()
	}
}

// acquireCrossProcessFlock opens the scope lockfile, retries syscall.Flock on
// EINTR, and verifies os.SameFile(fd, lockPath) so a concurrent delete/recreate
// cannot leave a caller holding an unlinked inode.
func acquireCrossProcessFlock(root string, scope SourceWorkspaceScope) *os.File {
	metaDir, err := sourceWorkspaceMetaDir(root, scope)
	if err != nil {
		return nil
	}
	lockPath := filepath.Join(metaDir, scopeLockFileName)
	for range 8 {
		if err := os.MkdirAll(metaDir, 0o700); err != nil {
			return nil
		}
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil
		}
		for {
			err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
			if !errors.Is(err, syscall.EINTR) {
				break
			}
		}
		if err != nil {
			_ = f.Close()
			return nil
		}
		fdInfo, fErr := f.Stat()
		pathInfo, pErr := os.Stat(lockPath)
		if fErr == nil && pErr == nil && os.SameFile(fdInfo, pathInfo) {
			return f
		}
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}
	return nil
}

func releaseCrossProcessFlock(lockFile *os.File) {
	if lockFile != nil {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
	}
}

// lockMutation acquires the shared SourceWorkspace lock (when scope refers to
// a SourceWorkspace) before FileStore.mutationMu so FileStore and GitFileStore
// never mutate or inspect the same checkout concurrently.
func (s *FileStore) lockMutation(scope Scope) func() {
	if s == nil {
		return func() {}
	}
	swName := strings.TrimSpace(scope.SourceWorkspaceName)
	swUID := strings.TrimSpace(scope.SourceWorkspaceUID)
	if swName == "" || swUID == "" {
		s.mutationMu.Lock()
		return s.mutationMu.Unlock
	}
	releaseScope := lockSourceWorkspaceScope(s.root, SourceWorkspaceScope{
		Cluster: scope.Cluster,
		Name:    swName,
		UID:     swUID,
	})
	s.mutationMu.Lock()
	return func() {
		s.mutationMu.Unlock()
		releaseScope()
	}
}

// deleteSourceWorkspaceMeta removes .sourceworkspaces-meta/<cluster>/<name>/<uid>
// while holding the in-process scope lock (with the flock released so unlinking
// the lockfile doesn't race with another holder).
func deleteSourceWorkspaceMeta(root string, scope SourceWorkspaceScope) error {
	if strings.TrimSpace(root) == "" {
		return nil
	}
	metaDir, err := sourceWorkspaceMetaDir(root, scope)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(metaDir); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// IsRootWorkspaceManifest reports whether p is a known workspace manifest or
// lockfile sitting directly at the repo root (no directory separator).
func IsRootWorkspaceManifest(p string) bool {
	clean := path.Clean(strings.TrimSpace(strings.ReplaceAll(p, "\\", "/")))
	if strings.Contains(clean, "/") {
		return false
	}
	switch clean {
	case "pnpm-workspace.yaml", "pnpm-lock.yaml",
		"package.json", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "bun.lockb", "bun.lock",
		"go.mod", "go.sum", "go.work", "go.work.sum",
		"pyproject.toml", "uv.lock", "poetry.lock", "requirements.txt", "Pipfile", "Pipfile.lock",
		"Cargo.toml", "Cargo.lock",
		"Gemfile", "Gemfile.lock":
		return true
	default:
		return false
	}
}
