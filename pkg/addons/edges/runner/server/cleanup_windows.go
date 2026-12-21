//go:build windows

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

package server

import (
	"os/exec"
	"sync"
	"syscall"

	"golang.org/x/sys/windows"

	"github.com/railgrid/railgrid/pkg/addons/edges/utils/winproc"
)

var cleanupJobs sync.Map // map[*exec.Cmd]windows.Handle

func configureCleanupProcess(cmd *exec.Cmd) error {
	attr := cmd.SysProcAttr
	if attr == nil {
		attr = &syscall.SysProcAttr{}
	}
	attr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW
	cmd.SysProcAttr = attr
	cmd.Cancel = func() error {
		if raw, ok := cleanupJobs.Load(cmd); ok {
			if handle, ok := raw.(windows.Handle); ok && handle != 0 {
				if err := windows.TerminateJobObject(handle, 1); err == nil {
					return nil
				}
			}
		}
		if cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	return nil
}

func trackCleanupProcess(cmd *exec.Cmd) func() {
	if cmd == nil || cmd.Process == nil {
		return func() {}
	}
	job, err := winproc.NewKillOnCloseJob(cmd.Process.Pid)
	if err != nil {
		return func() {}
	}
	cleanupJobs.Store(cmd, job)
	return func() {
		if raw, ok := cleanupJobs.LoadAndDelete(cmd); ok {
			if handle, ok := raw.(windows.Handle); ok && handle != 0 {
				_ = windows.CloseHandle(handle)
			}
		}
	}
}
