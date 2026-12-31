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

package kcp

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCachedKeySingleflightAndCanceledCallerDoesNotPoisonWaiters(t *testing.T) {
	var c cachedKey
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	want := bytes.Repeat([]byte{0xab}, 32)

	load := func(ctx context.Context) ([]byte, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return want, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	// Start the leading call with a cancellable context.
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderErrCh := make(chan error, 1)
	go func() {
		_, err := c.get(leaderCtx, time.Minute, load)
		leaderErrCh <- err
	}()
	<-started

	// Launch 20 concurrent waiters that coalesce onto the in-flight load.
	const waiters = 20
	var readyWG, doneWG sync.WaitGroup
	errs := make([]error, waiters)
	vals := make([][]byte, waiters)
	readyWG.Add(waiters)
	doneWG.Add(waiters)
	for i := range waiters {
		go func(idx int) {
			defer doneWG.Done()
			readyWG.Done()
			vals[idx], errs[idx] = c.get(context.Background(), time.Minute, load)
		}(i)
	}
	readyWG.Wait()
	// Give waiters a moment to enter singleflight before cancelling the leader.
	time.Sleep(10 * time.Millisecond)

	cancelLeader()
	if err := <-leaderErrCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v, want context.Canceled", err)
	}

	close(release)
	doneWG.Wait()

	for i := range waiters {
		if errs[i] != nil {
			t.Fatalf("waiter %d err = %v, want nil", i, errs[i])
		}
		if !bytes.Equal(vals[i], want) {
			t.Fatalf("waiter %d got unexpected key", i)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("load calls = %d, want 1", got)
	}

	// A follow-up call within the TTL hits the cache without reloading.
	got, err := c.get(context.Background(), time.Minute, load)
	if err != nil {
		t.Fatalf("cached get err = %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("cached get returned unexpected key")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("load calls after cache hit = %d, want 1", got)
	}
}

func TestCachedKeyRetriesAfterLoadError(t *testing.T) {
	var c cachedKey
	var calls atomic.Int32
	boom := errors.New("transient secret store error")
	want := bytes.Repeat([]byte{0xcd}, 32)

	load := func(context.Context) ([]byte, error) {
		if calls.Add(1) == 1 {
			return nil, boom
		}
		return want, nil
	}

	if _, err := c.get(context.Background(), time.Minute, load); !errors.Is(err, boom) {
		t.Fatalf("first get err = %v, want %v", err, boom)
	}
	got, err := c.get(context.Background(), time.Minute, load)
	if err != nil {
		t.Fatalf("second get err = %v, want nil", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("second get returned unexpected key")
	}
	// Third call within TTL must hit the cached value.
	if _, err := c.get(context.Background(), time.Minute, load); err != nil {
		t.Fatalf("third get err = %v, want nil", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("load calls = %d, want 2", got)
	}
}

func TestCachedKeyRefreshesAfterTTLExpires(t *testing.T) {
	var c cachedKey
	var calls atomic.Int32
	first := bytes.Repeat([]byte{0x01}, 32)
	second := bytes.Repeat([]byte{0x02}, 32)

	load := func(context.Context) ([]byte, error) {
		if calls.Add(1) == 1 {
			return first, nil
		}
		return second, nil
	}

	got, err := c.get(context.Background(), 15*time.Millisecond, load)
	if err != nil || !bytes.Equal(got, first) {
		t.Fatalf("initial get = (%x, %v), want first key", got, err)
	}

	time.Sleep(30 * time.Millisecond)

	got, err = c.get(context.Background(), 15*time.Millisecond, load)
	if err != nil || !bytes.Equal(got, second) {
		t.Fatalf("post-TTL get = (%x, %v), want second key", got, err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("load calls = %d, want 2", got)
	}
}
