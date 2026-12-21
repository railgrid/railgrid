//go:build !unix

package harnessplane

import "os/exec"

func configureGitProbeCmd(_ *exec.Cmd, _ RunAsAccount) {}
