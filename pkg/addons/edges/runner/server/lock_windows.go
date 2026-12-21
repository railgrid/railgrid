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
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/windows"
)

// lockSentinelOffset locks a high byte offset rather than byte 0 so lockHolder
// and supervisor.ReclaimStaleHolder can still read the holder PID from byte 0
// under Windows mandatory byte-range locking.
const lockSentinelOffset = 0x40000000

type processLock struct {
	file *os.File
}

func acquireProcessLock(path string) (*processLock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open runner lock: %w", err)
	}
	var ov windows.Overlapped
	ov.Offset = lockSentinelOffset
	h := windows.Handle(f.Fd())
	if err := windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ov); err != nil {
		_ = f.Close()
		holder := ""
		if pid := lockHolder(path); pid > 0 {
			holder = fmt.Sprintf(" by pid %d", pid)
		}
		return nil, fmt.Errorf("runner state directory is already locked%s: %w", holder, err)
	}
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
	}
	return &processLock{file: f}, nil
}

func lockHolder(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

func (l *processLock) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	var ov windows.Overlapped
	ov.Offset = lockSentinelOffset
	err := windows.UnlockFileEx(windows.Handle(l.file.Fd()), 0, 1, 0, &ov)
	closeErr := l.file.Close()
	if err != nil {
		return err
	}
	return closeErr
}
