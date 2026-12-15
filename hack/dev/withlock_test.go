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

// Package dev holds tests of the dev loop's scripts.
package dev

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func withLock(t *testing.T, lock string, script string) *exec.Cmd {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not found")
	}
	return exec.Command("./with-lock.sh", lock, "bash", "-c", script) //nolint:gosec // test-controlled script
}

func assertSerializedRuns(t *testing.T, dir, lock string) {
	t.Helper()
	log := filepath.Join(dir, "log")
	script := `echo "start $1" >>"` + log + `"; sleep 0.3; echo "end $1" >>"` + log + `"`

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, name := range []string{"init", "serve"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := withLock(t, lock, script)
			cmd.Args = append(cmd.Args, "_", name)
			out, err := cmd.CombinedOutput()
			if err != nil {
				errs[i] = errors.New(err.Error() + ": " + string(out))
			}
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Fields(strings.ReplaceAll(string(data), "\n", " "))
	// Each run's "start X end X" must be contiguous.
	if len(lines) != 8 || lines[0] != "start" || lines[2] != "end" || lines[1] != lines[3] || lines[4] != "start" || lines[6] != "end" || lines[5] != lines[7] {
		t.Fatalf("runs overlapped:\n%s", data)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatalf("lock left behind: %v", err)
	}
}

// Two builds of one repository add-on (its Tilt init and its server) must
// not overlap: the second waits for the first.
func TestWithLockSerializesRuns(t *testing.T) {
	dir := t.TempDir()
	assertSerializedRuns(t, dir, filepath.Join(dir, "bin", ".build.lock"))
}

// A lock whose holder died is taken over, and the command's failure is the
// script's failure (a failing init stays red in Tilt).
func TestWithLockTakesOverStaleLockAndKeepsExitStatus(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, ".build.lock")
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, []byte(strconv.Itoa(dead.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := withLock(t, lock, "exit 7").Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("want exit status 7, got %v", err)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatalf("lock left behind: %v", err)
	}
}

// Two waiters racing to take over a dead holder's lock must still serialize.
func TestWithLockConcurrentStaleTakeoverDoesNotOverlap(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, "bin", ".build.lock")
	if err := os.MkdirAll(filepath.Dir(lock), 0o755); err != nil {
		t.Fatal(err)
	}
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, []byte(strconv.Itoa(dead.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertSerializedRuns(t, dir, lock)
}

// An empty takeover guard left by a waiter killed between O_CREAT and writing
// its pid must clear after the empty-poll threshold instead of blocking forever.
func TestWithLockRecoversFromEmptyTakeoverGuard(t *testing.T) {
	dir := t.TempDir()
	lock := filepath.Join(dir, ".build.lock")
	takeover := lock + ".takeover"
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, []byte(strconv.Itoa(dead.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(takeover, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if out, err := withLock(t, lock, "exit 0").CombinedOutput(); err != nil {
		t.Fatalf("withLock failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatalf("lock left behind: %v", err)
	}
	if _, err := os.Stat(takeover); !os.IsNotExist(err) {
		t.Fatalf("takeover guard left behind: %v", err)
	}
}
