//go:build unix

package acpinstall

import (
	"os"
	"os/exec"
	"syscall"
)

func lockInstallDir(dir string, uid, gid int) (func(), error) {
	path := dir + "/.install.lock"
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // runner-state lockfile
	if err != nil {
		return nil, err
	}
	if os.Geteuid() == 0 && (uid > 0 || gid > 0) {
		_ = os.Chown(path, uid, gid)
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
	if os.Geteuid() == 0 && (uid > 0 || gid > 0) {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{
				Uid: uint32(uid), //nolint:gosec // validated OS uid
				Gid: uint32(gid), //nolint:gosec // validated OS gid
			},
		}
	}
}
