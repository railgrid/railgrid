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

package agent

import (
	"fmt"
	"os/exec"
	"syscall"

	"github.com/railgrid/railgrid/pkg/addons/edges/agent/harnessplane"
)

func configureLoginCommand(cmd *exec.Cmd, account harnessplane.RunAsAccount) error {
	if account.Inherited() {
		return nil
	}
	if account.UID <= 0 || account.GID <= 0 {
		return fmt.Errorf("refusing to run antigravity login as uid %d gid %d", account.UID, account.GID)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{
			Uid:    uint32(account.UID),
			Gid:    uint32(account.GID),
			Groups: []uint32{uint32(account.GID)},
		},
	}
	return nil
}
