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

package postgres_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/postgres"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/postgres/pgtest"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/storetest"
)

func TestConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T) store.Store { return pgtest.New(t, postgres.Options{}) })
}

// TestWatchAcrossReplicas checks the LISTEN/NOTIFY path: an append through
// one store wakes a watcher of another store on the same database, the way
// one replica wakes another.
func TestWatchAcrossReplicas(t *testing.T) {
	dsn := pgtest.DSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	writer, err := postgres.Open(ctx, dsn, postgres.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	reader, err := postgres.Open(ctx, dsn, postgres.Options{PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()

	scope := assistant.Scope{Cluster: "c1", OwnerKind: "Project", Owner: "p", OwnerUID: "uid"}
	sess, err := writer.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	wake, release, err := reader.Watch(ctx, scope.Cluster, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// The listener connects asynchronously; keep appending until the reader
	// hears one. The poll is set to an hour, so only a notification can wake
	// it.
	deadline := time.After(20 * time.Second)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := writer.AppendEvent(ctx, assistant.Event{Cluster: scope.Cluster, SessionID: sess.ID, Type: assistant.EventUsage}); err != nil {
			t.Fatal(err)
		}
		select {
		case <-wake:
			return
		case <-deadline:
			t.Fatal("the other replica was never notified")
		case <-tick.C:
		}
	}
}

// TestWatchSurvivesListenerLoss kills the listening connection and expects
// the watcher to be woken without any append: by the poll while the
// connection is down, or by the reconnect, which wakes everyone because
// whatever was announced meanwhile is lost.
func TestWatchSurvivesListenerLoss(t *testing.T) {
	dsn := pgtest.DSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := postgres.Open(ctx, dsn, postgres.Options{PollInterval: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admin.Close() }()

	wake, release, err := s.Watch(ctx, "c1", "s1")
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// Wait for the listener to be connected. Until then the poll may have
	// woken the watcher; once connected it stays quiet, so drain that.
	const listeners = `FROM pg_stat_activity WHERE datname = current_database() AND query ILIKE 'listen %'`
	deadline := time.Now().Add(20 * time.Second)
	for {
		var n int
		if err := admin.QueryRowContext(ctx, `SELECT count(*) `+listeners).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the listener never connected")
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	select {
	case <-wake:
	default:
	}
	select {
	case <-wake:
		t.Fatal("watcher woken while the listener is connected and nothing was appended")
	case <-time.After(300 * time.Millisecond):
	}

	if _, err := admin.ExecContext(ctx, `SELECT pg_terminate_backend(pid) `+listeners); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
	case <-time.After(20 * time.Second):
		t.Fatal("watcher was not woken after the listener was lost")
	}
}

// TestEphemeralAcrossReplicas verifies live-only events fan out across
// Postgres stores via LISTEN/NOTIFY without duplicating on the publisher,
// without writing rows to assistant_events, and enforce the payload size cap.
func TestEphemeralAcrossReplicas(t *testing.T) {
	dsn := pgtest.DSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	writer, err := postgres.Open(ctx, dsn, postgres.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	reader, err := postgres.Open(ctx, dsn, postgres.Options{PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()

	scope := assistant.Scope{Cluster: "c1", OwnerKind: "Project", Owner: "p", OwnerUID: "uid"}
	sess, err := writer.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice"})
	if err != nil {
		t.Fatal(err)
	}

	writerSub, releaseWriter, err := writer.WatchEphemeral(ctx, scope.Cluster, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseWriter()
	readerSub, releaseReader, err := reader.WatchEphemeral(ctx, scope.Cluster, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseReader()

	oversized := json.RawMessage(`{"delta":"` + strings.Repeat("a", 8000) + `"}`)
	if err := writer.PublishEphemeral(ctx, assistant.Event{
		Cluster: scope.Cluster, SessionID: sess.ID, TurnID: "t1", ItemID: "r1",
		Type: assistant.EventItemDelta, Data: oversized,
	}); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("oversized PublishEphemeral err = %v, want store.ErrInvalid", err)
	}

	// Retry until reader's listener connects asynchronously.
	deadline := time.After(20 * time.Second)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	sent := 0
	var gotReader assistant.Event
waitReader:
	for {
		sent++
		if err := writer.PublishEphemeral(ctx, assistant.Event{
			Cluster: scope.Cluster, SessionID: sess.ID, TurnID: "t1", ItemID: "r1",
			Type: assistant.EventItemDelta, Data: json.RawMessage(`{"delta":"hi"}`),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case gotReader = <-readerSub:
			break waitReader
		case <-deadline:
			t.Fatal("reader replica never received ephemeral event")
		case <-tick.C:
		}
	}
	if gotReader.Seq != 0 || string(gotReader.Data) != `{"delta":"hi"}` {
		t.Fatalf("reader got unexpected event: %+v", gotReader)
	}

	// Give NOTIFY echo time to arrive, then ensure publisher saw each event once.
	time.Sleep(200 * time.Millisecond)
	writerCount := 0
	for {
		select {
		case ev := <-writerSub:
			if ev.Seq != 0 {
				t.Fatalf("writer ephemeral event had non-zero seq: %+v", ev)
			}
			writerCount++
		default:
			goto counted
		}
	}
counted:
	if writerCount != sent {
		t.Fatalf("writer received %d ephemeral events for %d publishes (want no self-echo duplicate)", writerCount, sent)
	}

	events, err := writer.ListEvents(ctx, scope.Cluster, sess.ID, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatalf("durable assistant_events len = %d, want 0", len(events))
	}
}

// TestPresenceBusAcrossReplicas verifies PresenceBus LISTEN/NOTIFY delivery
// between two Postgres-backed stores on PresenceNotifyChannel.
func TestPresenceBusAcrossReplicas(t *testing.T) {
	dsn := pgtest.DSN(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	writer, err := postgres.Open(ctx, dsn, postgres.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	reader, err := postgres.Open(ctx, dsn, postgres.Options{PollInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()

	got := make(chan string, 4)
	unsub := reader.PresenceBus().Subscribe(func(payload string) {
		select {
		case got <- payload:
		default:
		}
	})
	defer unsub()

	const want = `{"originId":"r1","kind":"session","resourceUid":"a/s","action":"upsert","peerId":"p1"}`
	deadline := time.After(20 * time.Second)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		writer.PresenceBus().Publish(ctx, "c1", want)
		select {
		case payload := <-got:
			if payload != want {
				t.Fatalf("reader got %q, want %q", payload, want)
			}
			return
		case <-deadline:
			t.Fatal("reader replica never received presence notification")
		case <-tick.C:
		}
	}
}
