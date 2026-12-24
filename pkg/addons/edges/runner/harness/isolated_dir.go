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

package harness

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// EnsureIsolatedDir creates a 0700 directory for BYO-credential runs or an
// explicitly configured Home override. Native host homes are never inspected
// or restricted.
func EnsureIsolatedDir(label, dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return fmt.Errorf("%s isolated directory is required", label)
	}
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("%s isolated directory must be absolute: %q", label, dir)
	}
	if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s isolated directory must not be a symlink: %q", label, dir)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect %s isolated directory: %w", label, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s isolated directory: %w", label, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("protecting %s isolated directory: %w", label, err)
	}
	return nil
}

// BYOHome resolves an isolated 0700 directory for a BYO-credential launch.
// It prefers credentialStateDir/<suffix>, then <homeOverride>.<suffix>, and
// otherwise creates a temporary directory with a cleanup function.
func BYOHome(label, credentialStateDir, homeOverride, suffix string) (string, func() error, error) {
	if base := strings.TrimSpace(credentialStateDir); base != "" {
		dir := filepath.Join(base, suffix)
		if err := EnsureIsolatedDir(label, dir); err != nil {
			return "", nil, err
		}
		return dir, nil, nil
	}
	if base := strings.TrimSpace(homeOverride); base != "" {
		dir := filepath.Clean(base) + "." + suffix
		if err := EnsureIsolatedDir(label, dir); err != nil {
			return "", nil, err
		}
		return dir, nil, nil
	}
	dir, err := os.MkdirTemp("", "railgrid-"+label+"-"+suffix+"-*")
	if err != nil {
		return "", nil, fmt.Errorf("creating %s %s directory: %w", label, suffix, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, fmt.Errorf("protecting %s %s directory: %w", label, suffix, err)
	}
	return dir, func() error { return os.RemoveAll(dir) }, nil
}
