//go:build !unix && !windows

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

package supervisor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

var errUnsupported = errors.New("supervised harness runners are only supported on Linux, macOS, and Windows hosts")

type childHandle struct{}

func (h *childHandle) Close() {}

func configureChild(_ *exec.Cmd, uid, gid int) error {
	if uid >= 0 || gid >= 0 {
		return fmt.Errorf("dropping privileges for a runner child: %w", errUnsupported)
	}
	return errUnsupported
}

func prepareChildShutdown(_ *exec.Cmd) (*childHandle, error) {
	return &childHandle{}, nil
}

func attachChild(_ *exec.Cmd, h *childHandle) (*childHandle, error) {
	return h, nil
}

func stopChild(_ *childHandle, proc *os.Process, waited <-chan error, _ time.Duration) {
	if proc != nil {
		_ = proc.Kill()
	}
	<-waited
}
