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
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsChildShutdownEventIsSignaled(t *testing.T) {
	cmd := exec.Command("cmd.exe", "/C", "echo ok")
	handle, err := prepareChildShutdown(cmd)
	if err != nil {
		t.Fatalf("prepareChildShutdown: %v", err)
	}
	defer handle.Close()
	if handle.event == 0 {
		t.Fatal("expected a non-zero shutdown event handle")
	}
	waited := make(chan error, 1)
	waited <- nil
	stopChild(handle, nil, waited, 100*time.Millisecond)
	res, err := windows.WaitForSingleObject(handle.event, 0)
	if err != nil || res != windows.WAIT_OBJECT_0 {
		t.Fatalf("WaitForSingleObject = %d, err = %v; want WAIT_OBJECT_0", res, err)
	}
}
