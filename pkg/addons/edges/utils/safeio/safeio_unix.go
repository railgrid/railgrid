//go:build !windows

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

package safeio

import (
	"os"
)

func isSymlinkOrReparse(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink != 0
}

func stampPath(path string, mode os.FileMode, uid, gid int) error {
	if err := os.Chmod(path, mode); err != nil {
		return err
	}
	if uid != 0 || gid != 0 {
		if err := os.Chown(path, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

func stampFile(f *os.File, mode os.FileMode, uid, gid int) error {
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if uid != 0 || gid != 0 {
		if err := f.Chown(uid, gid); err != nil {
			return err
		}
	}
	return nil
}

func replaceFile(tmpPath, destPath string) error {
	return os.Rename(tmpPath, destPath)
}

// RestrictOwnerOnly sets owner-only POSIX permissions on path (0700 for
// directories, 0600 for regular files).
func RestrictOwnerOnly(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	if info.IsDir() {
		mode = 0o700
	}
	return os.Chmod(path, mode)
}
