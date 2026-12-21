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
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/railgrid/railgrid/pkg/addons/edges/utils/winproc"
)

func TestReclaimStaleHolderTerminatesAnOrphanedRunnerWindows(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, "runner.lock")

	if pid, err := ReclaimStaleHolder(lockPath, time.Second); pid != 0 || err != nil {
		t.Fatalf("missing lock file: pid=%d err=%v", pid, err)
	}

	orphan := exec.Command("cmd.exe", "/C", "ping -n 60 127.0.0.1 >nul")
	if err := orphan.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan *os.ProcessState, 1)
	go func() { state, _ := orphan.Process.Wait(); exited <- state }()
	t.Cleanup(func() { _ = orphan.Process.Kill() })

	held, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close() //nolint:errcheck
	if _, err := held.WriteString(strconv.Itoa(orphan.Process.Pid) + "\n"); err != nil {
		t.Fatal(err)
	}
	var ov windows.Overlapped
	ov.Offset = winproc.LockSentinelOffset
	if err := windows.LockFileEx(windows.Handle(held.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ov); err != nil {
		t.Fatal(err)
	}

	pid, err := ReclaimStaleHolder(lockPath, 2*time.Second)
	if err != nil || pid != orphan.Process.Pid {
		t.Fatalf("reclaim = pid %d, %v; want %d", pid, err, orphan.Process.Pid)
	}
	select {
	case state := <-exited:
		if state == nil || state.Success() {
			t.Fatalf("orphan was not terminated: %v", state)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("orphan did not exit")
	}

	if pid, err := ReclaimStaleHolder(lockPath, time.Second); pid != 0 || err != nil {
		t.Fatalf("dead holder: pid=%d err=%v", pid, err)
	}
	if err := windows.UnlockFileEx(windows.Handle(held.Fd()), 0, 1, 0, &ov); err != nil {
		t.Fatal(err)
	}
	if _, err := held.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0); err != nil {
		t.Fatal(err)
	}
	if pid, err := ReclaimStaleHolder(lockPath, time.Second); pid != 0 || err != nil {
		t.Fatalf("free lock: pid=%d err=%v", pid, err)
	}
}
