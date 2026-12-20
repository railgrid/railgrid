//go:build !unix

package acpinstall

import "os/exec"

func lockInstallDir(string, int, int) (func(), error) {
	return func() {}, nil
}

func configureInstallCmd(*exec.Cmd, int, int) {}
