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

package codex

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/acp"
)

var errWorkdirRejected = errors.New("codex launch workdir is not a managed task checkout")

func normalizeWorktreeRoot(worktreeRoot string) (string, error) {
	if strings.TrimSpace(worktreeRoot) == "" || !filepath.IsAbs(worktreeRoot) {
		return "", errWorkdirRejected
	}
	root := filepath.Clean(worktreeRoot)
	info, err := os.Lstat(root)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", errWorkdirRejected
	}
	return root, nil
}

func validateManagedWorkdirPath(root, workdir string) error {
	if !filepath.IsAbs(workdir) || filepath.Clean(workdir) != workdir {
		return errWorkdirRejected
	}
	rel, err := filepath.Rel(root, workdir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errWorkdirRejected
	}
	parts := splitPath(rel)
	// Warm checkouts add a reserved namespace and a SHA-256 environment key.
	// Do not allow launching in the namespace or environment container itself.
	if len(parts) > 0 && parts[0] == ".environments" {
		if len(parts) != 3 || !validWarmEnvironmentKey(parts[1]) {
			return errWorkdirRejected
		}
	} else if len(parts) > 0 && parts[0] == ".folder-worktrees" {
		if len(parts) != 3 {
			return errWorkdirRejected
		}
	} else if len(parts) != 2 {
		return errWorkdirRejected
	}
	return validateNoSymlinkComponents(root, workdir)
}

// validWarmEnvironmentKey matches hex.EncodeToString(sha256(EnvironmentID))
// in the runner's warm checkout path producer (server/environment.go).
func validWarmEnvironmentKey(key string) bool {
	if len(key) != hex.EncodedLen(sha256.Size) {
		return false
	}
	for _, c := range key {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validateManagedWorktree(root, workdir string) error {
	if err := validateManagedWorkdirPath(root, workdir); err != nil {
		return err
	}
	info, err := os.Lstat(workdir)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errWorkdirRejected
	}
	return nil
}

func validateNoSymlinkComponents(root, candidate string) error {
	rootInfo, err := os.Lstat(root)
	if err != nil || rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return errWorkdirRejected
	}
	rel, err := filepath.Rel(root, candidate)
	if err != nil {
		return errWorkdirRejected
	}
	current := root
	for _, part := range splitPath(rel) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errWorkdirRejected
		}
	}
	return nil
}

func splitPath(path string) []string {
	return strings.FieldsFunc(path, func(r rune) bool { return r == rune(filepath.Separator) })
}

func (a *Adapter) validateWorkdir(workdir string) error {
	allowed := a.EffectiveAllowedWorkdirs(a.cfg.AllowedWorkdirs)
	if strings.TrimSpace(a.cfg.WorktreeRoot) == "" && len(allowed) == 0 {
		return nil
	}
	if _, ok := acp.MatchAllowedWorkdir(workdir, allowed); ok {
		return nil
	}
	if strings.TrimSpace(a.cfg.WorktreeRoot) == "" {
		return errWorkdirRejected
	}
	root, err := normalizeWorktreeRoot(a.cfg.WorktreeRoot)
	if err != nil {
		return errWorkdirRejected
	}
	return validateManagedWorktree(root, workdir)
}
