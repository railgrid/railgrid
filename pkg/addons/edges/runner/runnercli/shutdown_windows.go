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

package runnercli

import (
	"context"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

const shutdownEventEnv = "RAILGRID_SHUTDOWN_EVENT"

// withSupervisorShutdown watches the Win32 named event created by the Windows
// supervisor so a stop cancels the runner context cleanly without SIGTERM.
func withSupervisorShutdown(ctx context.Context) (context.Context, func()) {
	name := strings.TrimSpace(os.Getenv(shutdownEventEnv))
	if name == "" {
		return ctx, func() {}
	}
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return ctx, func() {}
	}
	ev, err := windows.OpenEvent(windows.SYNCHRONIZE, false, namePtr)
	if err != nil {
		return ctx, func() {}
	}
	closeEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(ev)
		return ctx, func() {}
	}
	outCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		handles := [2]windows.Handle{ev, closeEv}
		res, _ := windows.WaitForMultipleObjects(handles[:], false, windows.INFINITE)
		if res == windows.WAIT_OBJECT_0 {
			cancel()
		}
	}()
	return outCtx, func() {
		cancel()
		_ = windows.SetEvent(closeEv)
		<-done
		_ = windows.CloseHandle(closeEv)
		_ = windows.CloseHandle(ev)
	}
}
