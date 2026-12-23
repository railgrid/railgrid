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

package acp

import (
	"context"
	"errors"
	"testing"
)

func TestHomeLocksPrunesEntriesOnReleaseAndCancel(t *testing.T) {
	var locks HomeLocks
	rel1, err := locks.Acquire(context.Background(), "/tmp/home-a")
	if err != nil {
		t.Fatalf("Acquire home-a: %v", err)
	}
	rel2, err := locks.Acquire(context.Background(), "/tmp/home-b")
	if err != nil {
		t.Fatalf("Acquire home-b: %v", err)
	}
	locks.mu.Lock()
	if got := len(locks.locks); got != 2 {
		locks.mu.Unlock()
		t.Fatalf("active lock entries = %d, want 2", got)
	}
	locks.mu.Unlock()

	// Waiting acquisition that is canceled must not leak a ref or block pruning.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := locks.Acquire(ctx, "/tmp/home-a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Acquire error = %v, want context.Canceled", err)
	}
	// Pre-canceled fails before refcount; also test in-flight cancel while held.
	ctxWait, cancelWait := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, waitErr := locks.Acquire(ctxWait, "/tmp/home-a")
		done <- waitErr
	}()
	cancelWait()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("in-flight canceled Acquire error = %v, want context.Canceled", err)
	}

	// Releasing twice must be idempotent and prune each entry once refs reach 0.
	rel1()
	rel1()
	rel2()
	locks.mu.Lock()
	remaining := len(locks.locks)
	locks.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("lock entries after release = %d, want 0", remaining)
	}
}

func TestHomeLocksTryAcquire(t *testing.T) {
	var locks HomeLocks
	rel, ok := locks.TryAcquire("/tmp/home-try")
	if !ok {
		t.Fatal("TryAcquire on free home returned false")
	}
	if _, ok := locks.TryAcquire("/tmp/home-try"); ok {
		t.Fatal("TryAcquire on held home returned true")
	}

	acquired := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		relWait, err := locks.Acquire(context.Background(), "/tmp/home-try")
		if err == nil {
			close(acquired)
			relWait()
		}
		done <- err
	}()

	select {
	case <-acquired:
		t.Fatal("Acquire proceeded while TryAcquire held the lock")
	default:
	}

	// Idempotent release must unblock Acquire and prune once both complete.
	rel()
	rel()
	if err := <-done; err != nil {
		t.Fatalf("waiting Acquire failed: %v", err)
	}
	locks.mu.Lock()
	remaining := len(locks.locks)
	locks.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("lock entries after release = %d, want 0", remaining)
	}
}
