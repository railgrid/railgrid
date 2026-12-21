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
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

// lockSentinelOffset matches runner/server/lock_windows.go so byte 0 (where the
// holder PID is written) remains readable while the lock is held.
const lockSentinelOffset = 0x40000000

// ReclaimStaleHolder terminates the process that holds lockPath when that lock
// belongs to a child of an agent that no longer exists.
func ReclaimStaleHolder(lockPath string, grace time.Duration) (int, error) {
	f, err := os.OpenFile(lockPath, os.O_RDONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("open %s: %w", lockPath, err)
	}
	defer f.Close() //nolint:errcheck

	var ov windows.Overlapped
	ov.Offset = lockSentinelOffset
	h := windows.Handle(f.Fd())
	if err := windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ov); err == nil {
		_ = windows.UnlockFileEx(h, 0, 1, 0, &ov)
		return 0, nil
	}

	data, err := os.ReadFile(lockPath)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", lockPath, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0, fmt.Errorf("%s is held but records no holder pid", lockPath)
	}
	if pid == os.Getpid() || !processAlive(pid) {
		return 0, nil
	}
	if grace <= 0 {
		grace = DefaultStopGrace
	}
	proc, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		if !processAlive(pid) {
			return 0, nil
		}
		return 0, fmt.Errorf("open stale runner pid %d: %w", pid, err)
	}
	defer windows.CloseHandle(proc) //nolint:errcheck

	if err := windows.TerminateProcess(proc, 1); err != nil && processAlive(pid) {
		return 0, fmt.Errorf("terminate stale runner pid %d: %w", pid, err)
	}
	ms := uint32(grace / time.Millisecond)
	if ms == 0 {
		ms = 1000
	}
	event, waitErr := windows.WaitForSingleObject(proc, ms)
	if waitErr != nil || event != windows.WAIT_OBJECT_0 {
		if processAlive(pid) {
			return pid, fmt.Errorf("pid %d holding %s did not exit", pid, lockPath)
		}
	}
	return pid, nil
}
