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

package postgres

import (
	"context"
	"database/sql"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/sdk/presence"
)

func TestPresenceBusInterfaceAndDispatch(t *testing.T) {
	var nilStore *Store
	if nilStore.PresenceBus() != nil {
		t.Fatal("nil Store.PresenceBus() must return nil")
	}
	nilStore.PublishPresence(context.Background(), "c1", `{"ok":true}`)
	cancelNil := nilStore.SubscribePresence(func(string) {})
	cancelNil()

	s := &Store{stop: make(chan struct{}), done: make(chan struct{})}
	// Pre-seed listenOnce so unit test does not dial a non-existent Postgres.
	s.listenOnce.Do(func() {})

	var bus presence.Bus = s.PresenceBus()
	if bus == nil {
		t.Fatal("expected non-nil presence.Bus")
	}

	var gotA, gotB []string
	var countC atomic.Int32
	cancelA := bus.Subscribe(func(payload string) { gotA = append(gotA, payload) })
	cancelB := bus.Subscribe(func(payload string) { gotB = append(gotB, payload) })
	cancelC := bus.Subscribe(func(string) { countC.Add(1) })
	defer cancelB()
	defer cancelC()

	s.dispatchPresence(`{"action":"upsert"}`)
	if len(gotA) != 1 || len(gotB) != 1 || countC.Load() != 1 {
		t.Fatalf("dispatch counts = (%d,%d,%d), want (1,1,1)", len(gotA), len(gotB), countC.Load())
	}

	cancelA()
	s.dispatchPresence(`{"action":"remove"}`)
	if len(gotA) != 1 {
		t.Fatalf("unsubscribed listener received payload: %v", gotA)
	}
	if len(gotB) != 2 || gotB[1] != `{"action":"remove"}` {
		t.Fatalf("remaining listener got %v", gotB)
	}

	// Oversized payload is silently dropped even without a DB connection.
	oversized := strings.Repeat("x", maxEphemeralNotifyBytes+1)
	bus.Publish(context.Background(), "c1", oversized)
	bus.Publish(context.Background(), "c1", "")
}

func TestPublishPresenceDropsNULAndQueueFullNonBlocking(t *testing.T) {
	s := &Store{
		db:               &sql.DB{},
		stop:             make(chan struct{}),
		done:             make(chan struct{}),
		presenceNotifyCh: make(chan string, 1),
	}
	// Pre-seed once so no background worker consumes from the test queue.
	s.presenceNotifyOnce.Do(func() {})

	// Payloads containing NUL bytes are fast-dropped before enqueueing.
	s.PublishPresence(context.Background(), "c1", "bad\x00payload")
	if got := len(s.presenceNotifyCh); got != 0 {
		t.Fatalf("expected NUL payload dropped, queue len = %d", got)
	}

	// First valid payload fills the queue; second drops non-blockingly.
	s.PublishPresence(context.Background(), "c1", `{"action":"upsert","seq":1}`)
	s.PublishPresence(context.Background(), "c1", `{"action":"upsert","seq":2}`)
	if got := len(s.presenceNotifyCh); got != 1 {
		t.Fatalf("expected queue len 1 after overflow drop, got %d", got)
	}
	if first := <-s.presenceNotifyCh; first != `{"action":"upsert","seq":1}` {
		t.Fatalf("expected first payload preserved, got %q", first)
	}
}

func TestPublishPresenceWorkersStopOnClose(t *testing.T) {
	db, err := sql.Open("postgres", "postgres://127.0.0.1:1/unused?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{
		db:   db,
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	close(s.done)
	s.listenOnce.Do(func() {})
	s.presenceNotifyOnce.Do(s.startPresenceNotify)
	if s.presenceNotifyCh == nil || cap(s.presenceNotifyCh) != presenceNotifyQueueSize {
		t.Fatalf("unexpected notify queue cap: %d", cap(s.presenceNotifyCh))
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Publishing after Close must be a safe no-op.
	s.PublishPresence(context.Background(), "c1", `{"action":"upsert"}`)
}

func TestPublishPresenceSingleWorkerPreservesFIFO(t *testing.T) {
	if presenceNotifyWorkers != 1 {
		t.Fatalf("presenceNotifyWorkers = %d, want 1 for strict per-replica FIFO ordering", presenceNotifyWorkers)
	}
	s := &Store{
		db:               &sql.DB{},
		stop:             make(chan struct{}),
		done:             make(chan struct{}),
		presenceNotifyCh: make(chan string, 4),
	}
	s.presenceNotifyOnce.Do(func() {})
	s.PublishPresence(context.Background(), "c1", `{"seq":1}`)
	s.PublishPresence(context.Background(), "c1", `{"seq":2}`)
	s.PublishPresence(context.Background(), "c1", `{"seq":3}`)
	for _, want := range []string{`{"seq":1}`, `{"seq":2}`, `{"seq":3}`} {
		if got := <-s.presenceNotifyCh; got != want {
			t.Fatalf("FIFO dequeued %q, want %q", got, want)
		}
	}
}
