//go:build unix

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

package acpinstall

import (
	"os"
	"os/exec"
	"syscall"
)

func lockInstallDir(dir string, _, _ int) (func(), error) {
	path := dir + "/.install.lock"
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // runner-state lockfile opened without following symlinks
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

func configureInstallCmd(cmd *exec.Cmd, uid, gid int) {
	if os.Geteuid() == 0 && uid > 0 && gid > 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{
				Uid:    uint32(uid),           //nolint:gosec // validated OS uid
				Gid:    uint32(gid),           //nolint:gosec // validated OS gid
				Groups: []uint32{uint32(gid)}, //nolint:gosec // drop root supplementary groups
			},
		}
	}
}

func openRootDir(root *os.Root, name string) (*os.File, error) {
	if name == "." {
		return root.OpenFile(".", os.O_RDONLY|syscall.O_DIRECTORY, 0)
	}
	return root.OpenFile(name, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
}

func openRootRegular(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
