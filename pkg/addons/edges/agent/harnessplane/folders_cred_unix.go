//go:build unix

package harnessplane

import (
	"os"
	"os/exec"
	"syscall"
)

func configureGitProbeCmd(cmd *exec.Cmd, account RunAsAccount) {
	if account.Inherited() || os.Geteuid() != 0 {
		return
	}
	uid, gid := account.chown()
	if uid > 0 && gid > 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{
				Uid:    uint32(uid),           //nolint:gosec // validated OS uid
				Gid:    uint32(gid),           //nolint:gosec // validated OS gid
				Groups: []uint32{uint32(gid)}, //nolint:gosec // drop root supplementary groups
			},
		}
	}
}
