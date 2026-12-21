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

package proc

import (
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var activeJobs sync.Map // map[*exec.Cmd]windows.Handle

// Configure isolates the harness child in its own Windows process group with no
// inherited console window.
func Configure(cmd *exec.Cmd) {
	attr := cmd.SysProcAttr
	if attr == nil {
		attr = &syscall.SysProcAttr{}
	}
	attr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW
	cmd.SysProcAttr = attr
}

// Track assigns cmd's started process to a KILL_ON_JOB_CLOSE Win32 Job Object
// so KillGroup or process exit cleans up the entire descendant tree.
func Track(cmd *exec.Cmd) func() {
	if cmd == nil || cmd.Process == nil {
		return func() {}
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return func() {}
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return func() {}
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return func() {}
	}
	assignErr := windows.AssignProcessToJobObject(job, proc)
	_ = windows.CloseHandle(proc)
	if assignErr != nil {
		_ = windows.CloseHandle(job)
		return func() {}
	}
	activeJobs.Store(cmd, job)
	return func() {
		if raw, ok := activeJobs.LoadAndDelete(cmd); ok {
			if handle, ok := raw.(windows.Handle); ok && handle != 0 {
				_ = windows.CloseHandle(handle)
			}
		}
	}
}

// KillGroup terminates the Job Object associated with cmd (killing all
// descendants), falling back to killing the direct process if untracked.
func KillGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	if raw, ok := activeJobs.Load(cmd); ok {
		if handle, ok := raw.(windows.Handle); ok && handle != 0 {
			if err := windows.TerminateJobObject(handle, 1); err == nil {
				return nil
			}
		}
	}
	if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
		return nil
	}
	return cmd.Process.Kill()
}
