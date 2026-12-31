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
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// HasWorkingFiles reports whether scope's working tree directory exists on
// disk and contains at least one non-.git, non-reserved regular file.
func (s *FileStore) HasWorkingFiles(ctx context.Context, scope Scope) (bool, error) {
	if s == nil {
		return false, nil
	}
	unlock := s.lockMutation(scope)
	defer unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	dir, err := s.scopeDir(scope)
	if err != nil {
		return false, err
	}
	if !dirExists(dir) {
		return false, nil
	}
	found := false
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == workspaceSnapshotDirectory || strings.HasPrefix(name, workspaceTempFilePrefix) {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !d.Type().IsRegular() || name == workspaceTreeRevisionFile || strings.HasPrefix(name, workspaceTempFilePrefix) {
			return nil
		}
		found = true
		return errStopWalk
	})
	if err != nil && !errors.Is(err, errStopWalk) {
		return false, err
	}
	return found, nil
}

// CopyTree copies all regular non-.git working-tree files from src into dst,
// enforcing path validation and symlink protection on both sides. It returns
// the repo-relative paths written (sorted).
func (s *FileStore) CopyTree(ctx context.Context, src, dst Scope) ([]string, error) {
	if s == nil {
		return nil, errors.New("project workspace store is not configured")
	}
	srcDir, err := s.scopeDir(src)
	if err != nil {
		return nil, err
	}
	dstDir, err := s.scopeDir(dst)
	if err != nil {
		return nil, err
	}
	if filepath.Clean(srcDir) == filepath.Clean(dstDir) {
		return nil, nil
	}
	// Acquire shared SourceWorkspace scope locks in deterministic path order
	// to prevent deadlock.
	locks := make([]struct {
		dir   string
		scope SourceWorkspaceScope
	}, 0, 2)
	for _, sc := range []Scope{src, dst} {
		if swName, swUID := strings.TrimSpace(sc.SourceWorkspaceName), strings.TrimSpace(sc.SourceWorkspaceUID); swName != "" && swUID != "" {
			dir, derr := s.scopeDir(sc)
			if derr == nil {
				locks = append(locks, struct {
					dir   string
					scope SourceWorkspaceScope
				}{
					dir: dir,
					scope: SourceWorkspaceScope{
						Cluster: sc.Cluster,
						Name:    swName,
						UID:     swUID,
					},
				})
			}
		}
	}
	sort.Slice(locks, func(i, j int) bool { return locks[i].dir < locks[j].dir })
	var releases []func()
	for _, l := range locks {
		releases = append(releases, lockSourceWorkspaceScope(s.root, l.scope))
	}
	defer func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}()
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()

	if !dirExists(srcDir) {
		return nil, nil
	}
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		return nil, fmt.Errorf("create destination workspace dir: %w", err)
	}
	var copied []string
	err = filepath.WalkDir(srcDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == workspaceSnapshotDirectory || strings.HasPrefix(name, workspaceTempFilePrefix) {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !d.Type().IsRegular() || name == workspaceTreeRevisionFile || strings.HasPrefix(name, workspaceTempFilePrefix) {
			return nil
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		clean, err := cleanProjectPath(filepath.ToSlash(rel))
		if err != nil {
			return nil
		}
		if err := rejectSymlinkComponents(srcDir, clean, true); err != nil {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, filepath.FromSlash(clean))
		if err := ensureWithin(dstDir, target); err != nil {
			return err
		}
		if err := rejectSymlinkComponents(dstDir, clean, true); err != nil {
			return err
		}
		if err := rejectSymlink(target, clean); err != nil {
			return err
		}
		if existing, rerr := os.ReadFile(target); rerr == nil && bytes.Equal(existing, data) {
			return nil
		}
		if err := mkdirAllForFile(dstDir, clean); err != nil {
			return err
		}
		if err := rejectSymlinkComponents(dstDir, clean, true); err != nil {
			return err
		}
		if err := rejectSymlink(target, clean); err != nil {
			return err
		}
		if err := writeFileAtomically(filepath.Dir(target), target, data, 0o644, false); err != nil {
			return err
		}
		copied = append(copied, clean)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("migrate workspace files: %w", err)
	}
	sort.Strings(copied)
	return copied, nil
}
