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

package supervisor

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ShutdownEventEnv is the Win32 named event name passed to a supervised Windows
// runner so Stop can request a graceful drain without POSIX SIGTERM.
const ShutdownEventEnv = "RAILGRID_SHUTDOWN_EVENT"

type childHandle struct {
	job   windows.Handle
	event windows.Handle
}

func (h *childHandle) Close() {
	if h == nil {
		return
	}
	if h.job != 0 {
		_ = windows.CloseHandle(h.job)
		h.job = 0
	}
	if h.event != 0 {
		_ = windows.CloseHandle(h.event)
		h.event = 0
	}
}

func configureChild(cmd *exec.Cmd, uid, gid int) error {
	if uid >= 0 || gid >= 0 {
		return errors.New("dropping POSIX uid/gid privileges for a runner child is unsupported on Windows")
	}
	attr := cmd.SysProcAttr
	if attr == nil {
		attr = &syscall.SysProcAttr{}
	}
	attr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW
	cmd.SysProcAttr = attr
	return nil
}

func prepareChildShutdown(cmd *exec.Cmd) (*childHandle, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, fmt.Errorf("generating shutdown event name: %w", err)
	}
	name := fmt.Sprintf(`Local\railgrid-stop-%d-%s`, os.Getpid(), hex.EncodeToString(raw[:]))
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	event, err := windows.CreateEvent(nil, 1, 0, namePtr)
	if err != nil {
		return nil, fmt.Errorf("creating shutdown event: %w", err)
	}
	cmd.Env = append(cmd.Env, ShutdownEventEnv+"="+name)
	return &childHandle{event: event}, nil
}

func attachChild(cmd *exec.Cmd, h *childHandle) (*childHandle, error) {
	if h == nil {
		h = &childHandle{}
	}
	if cmd.Process == nil {
		return h, nil
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return h, fmt.Errorf("creating job object: %w", err)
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
		return h, fmt.Errorf("configuring job object: %w", err)
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return h, fmt.Errorf("opening child process %d for job assignment: %w", cmd.Process.Pid, err)
	}
	assignErr := windows.AssignProcessToJobObject(job, proc)
	_ = windows.CloseHandle(proc)
	if assignErr != nil {
		_ = windows.CloseHandle(job)
		return h, fmt.Errorf("assigning child process %d to job object: %w", cmd.Process.Pid, assignErr)
	}
	h.job = job
	return h, nil
}

func stopChild(h *childHandle, proc *os.Process, waited <-chan error, grace time.Duration) {
	if h != nil && h.event != 0 {
		_ = windows.SetEvent(h.event)
	}
	select {
	case <-waited:
		return
	case <-time.After(grace):
	}
	if h != nil && h.job != 0 {
		if err := windows.TerminateJobObject(h.job, 1); err == nil {
			<-waited
			return
		}
	}
	if proc != nil {
		_ = proc.Kill()
	}
	<-waited
}
