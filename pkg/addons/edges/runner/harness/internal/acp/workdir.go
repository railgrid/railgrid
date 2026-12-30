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

package acp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// AllowedWorkdirs stores host-validated enrolled folder workdirs that can be
// updated safely at runtime without restarting a harness adapter. Embed it in
// an Adapter to satisfy harness.AllowedWorkdirsUpdater.
type AllowedWorkdirs struct {
	mu   sync.RWMutex
	set  bool
	dirs []string
}

// SetAllowedWorkdirs replaces the active allowed workdir list with a copied,
// trimmed snapshot of non-empty entries. Passing nil or an empty slice clears
// the list rather than reverting to the startup fallback.
func (w *AllowedWorkdirs) SetAllowedWorkdirs(dirs []string) {
	copied := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if trimmed := strings.TrimSpace(dir); trimmed != "" {
			copied = append(copied, trimmed)
		}
	}
	w.mu.Lock()
	w.dirs = copied
	w.set = true
	w.mu.Unlock()
}

// EffectiveAllowedWorkdirs returns the latest dynamically configured workdirs
// after SetAllowedWorkdirs has been called, or fallback beforehand.
func (w *AllowedWorkdirs) EffectiveAllowedWorkdirs(fallback []string) []string {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.set {
		return w.dirs
	}
	return fallback
}

// MatchAllowedWorkdir returns the matching canonical root from allowedWorkdirs
// when dir resolves to that directory or lies strictly inside it, or when dir
// is a registered external git worktree of one of the allowedWorkdirs entries.
func MatchAllowedWorkdir(dir string, allowedWorkdirs []string) (string, bool) {
	if len(allowedWorkdirs) == 0 || strings.TrimSpace(dir) == "" || !filepath.IsAbs(dir) {
		return "", false
	}
	cleanDir := filepath.Clean(dir)
	if cleanDir != dir {
		return "", false
	}
	resolvedDir, err := filepath.EvalSymlinks(cleanDir)
	if err != nil {
		return "", false
	}
	info, err := os.Stat(resolvedDir)
	if err != nil || !info.IsDir() {
		return "", false
	}
	for _, root := range allowedWorkdirs {
		root = strings.TrimSpace(root)
		if root == "" || !filepath.IsAbs(root) {
			continue
		}
		resolvedRoot, err := filepath.EvalSymlinks(filepath.Clean(root))
		if err != nil || resolvedRoot == string(filepath.Separator) {
			continue
		}
		rel, err := filepath.Rel(resolvedRoot, resolvedDir)
		if err != nil {
			continue
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)) {
			return resolvedRoot, true
		}
	}
	// Also accept registered external git worktrees of any allowedWorkdirs entry.
	for _, root := range allowedWorkdirs {
		root = strings.TrimSpace(root)
		if root == "" || !filepath.IsAbs(root) {
			continue
		}
		resolvedRoot, err := filepath.EvalSymlinks(filepath.Clean(root))
		if err != nil || resolvedRoot == string(filepath.Separator) {
			continue
		}
		if isRegisteredGitWorktreeOf(resolvedRoot, resolvedDir) {
			return resolvedDir, true
		}
	}
	return "", false
}

func isRegisteredGitWorktreeOf(repoRoot, candidateResolved string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	wts, err := harness.ListGitWorktrees(ctx, repoRoot)
	if err != nil {
		return false
	}
	for _, wt := range wts {
		wtResolved, err := filepath.EvalSymlinks(wt.Path)
		if err == nil && wtResolved == candidateResolved {
			return true
		}
	}
	return false
}
