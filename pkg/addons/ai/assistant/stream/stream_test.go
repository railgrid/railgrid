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

package stream

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
)

func TestServe(t *testing.T) {
	ctx := context.Background()
	s := memory.New()
	scope := assistant.Scope{Cluster: "c", OwnerKind: "Agent", Owner: "a", OwnerUID: "u"}
	sess, err := s.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	appendEvent := func(typ assistant.EventType) {
		if _, err := s.AppendEvent(ctx, assistant.Event{Cluster: "c", SessionID: sess.ID, Type: typ}); err != nil {
			t.Error(err)
		}
	}
	appendEvent(assistant.EventSessionCreated)
	appendEvent(assistant.EventTurnStarted)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Serve(w, r, s, "c", sess.ID, AfterSequence(r), Options{
			Keepalive: 10 * time.Millisecond,
			Until:     func(e assistant.Event) bool { return e.Type == assistant.EventTurnCompleted },
		})
	}))
	defer srv.Close()

	go func() {
		time.Sleep(50 * time.Millisecond)
		appendEvent(assistant.EventTurnCompleted)
	}()
	resp, err := http.Get(srv.URL + "?afterSequence=1")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	if strings.Contains(got, "event: session.created") || !strings.Contains(got, "id: 2\nevent: turn.started\n") ||
		!strings.Contains(got, "id: 3\nevent: turn.completed\n") || !strings.Contains(got, ": keepalive\n\n") {
		t.Fatalf("stream:\n%s", got)
	}

	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Last-Event-ID", "7")
	if AfterSequence(r) != 7 {
		t.Fatal("Last-Event-ID is not the resume point")
	}
}

type countingEphemeralSource struct {
	*memory.Store
	listCalls atomic.Int32
	watched   chan struct{}
	listed    chan struct{}
}

func (c *countingEphemeralSource) WatchEphemeral(ctx context.Context, cluster, sessionID string) (<-chan assistant.Event, func(), error) {
	ch, cancel, err := c.Store.WatchEphemeral(ctx, cluster, sessionID)
	if err == nil && c.watched != nil {
		select {
		case c.watched <- struct{}{}:
		default:
		}
	}
	return ch, cancel, err
}

func (c *countingEphemeralSource) ListEvents(ctx context.Context, cluster, sessionID string, after int64, limit int) ([]assistant.Event, error) {
	n := c.listCalls.Add(1)
	if n == 1 && c.listed != nil {
		select {
		case c.listed <- struct{}{}:
		default:
		}
	}
	return c.Store.ListEvents(ctx, cluster, sessionID, after, limit)
}

func TestServeEphemeralOmitsIDAndSkipsListEvents(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	src := &countingEphemeralSource{
		Store:   base,
		watched: make(chan struct{}, 1),
		listed:  make(chan struct{}, 1),
	}
	scope := assistant.Scope{Cluster: "c", OwnerKind: "Agent", Owner: "a", OwnerUID: "u"}
	sess, err := base.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.AppendEvent(ctx, assistant.Event{Cluster: "c", SessionID: sess.ID, Type: assistant.EventTurnStarted}); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Serve(w, r, src, "c", sess.ID, AfterSequence(r), Options{
			Keepalive: time.Hour,
			Until:     func(e assistant.Event) bool { return e.Type == assistant.EventTurnCompleted },
		})
	}))
	defer srv.Close()

	go func() {
		<-src.watched
		<-src.listed
		for _, delta := range []string{"a", "b"} {
			_ = base.PublishEphemeral(ctx, assistant.Event{
				Cluster:   "c",
				SessionID: sess.ID,
				Seq:       99, // Serve must still force Seq 0 on ephemeral frames.
				TurnID:    "t1",
				ItemID:    "r1",
				Type:      assistant.EventItemDelta,
				Data:      json.RawMessage(`{"delta":"` + delta + `","type":"reasoning"}`),
			})
		}
		_, _ = base.AppendEvent(ctx, assistant.Event{Cluster: "c", SessionID: sess.ID, Type: assistant.EventTurnCompleted})
	}()

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	if !strings.Contains(got, "id: 1\nevent: turn.started\n") {
		t.Fatalf("missing durable turn.started with id:\n%s", got)
	}
	if strings.Contains(got, "id: 0\n") || strings.Contains(got, "id: 99\n") || !strings.Contains(got, "\n\nevent: item.delta\ndata: ") {
		t.Fatalf("ephemeral item.delta should omit id: line:\n%s", got)
	}
	if !strings.Contains(got, "id: 2\nevent: turn.completed\n") {
		t.Fatalf("durable seq should continue at 2 after ephemeral events:\n%s", got)
	}
	// Initial list (1) + durable turn.completed wake (1) = 2; ephemeral deltas trigger 0.
	if calls := src.listCalls.Load(); calls != 2 {
		t.Fatalf("ListEvents called %d times, want 2 (ephemeral deltas must not trigger ListEvents)", calls)
	}
}

type silentWatchSource struct {
	Source
}

func (s silentWatchSource) Watch(_ context.Context, _, _ string) (<-chan struct{}, func(), error) {
	return make(chan struct{}), func() {}, nil
}

func TestServePollsWhenWatchNeverWakes(t *testing.T) {
	ctx := context.Background()
	s := memory.New()
	scope := assistant.Scope{Cluster: "c", OwnerKind: "Agent", Owner: "a", OwnerUID: "u"}
	sess, err := s.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	appendEvent := func(typ assistant.EventType) {
		if _, err := s.AppendEvent(ctx, assistant.Event{Cluster: "c", SessionID: sess.ID, Type: typ}); err != nil {
			t.Error(err)
		}
	}
	appendEvent(assistant.EventTurnStarted)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Serve(w, r, silentWatchSource{Source: s}, "c", sess.ID, AfterSequence(r), Options{
			Poll:      15 * time.Millisecond,
			Keepalive: time.Hour,
			Until:     func(e assistant.Event) bool { return e.Type == assistant.EventTurnCompleted },
		})
	}))
	defer srv.Close()

	go func() {
		time.Sleep(30 * time.Millisecond)
		appendEvent(assistant.EventTurnCompleted)
	}()
	start := time.Now()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("stream waited %v for polled event", elapsed)
	}
	got := string(body)
	if !strings.Contains(got, "event: turn.completed\n") {
		t.Fatalf("stream missing turn.completed:\n%s", got)
	}
	if strings.Contains(got, ": keepalive") {
		t.Fatalf("poll emitted unexpected keepalive:\n%s", got)
	}
}

func TestServePollBacksOffWhenQuiet(t *testing.T) {
	ctx := context.Background()
	base := memory.New()
	src := &countingEphemeralSource{Store: base}
	scope := assistant.Scope{Cluster: "c", OwnerKind: "Agent", Owner: "a", OwnerUID: "u"}
	sess, err := base.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := base.AppendEvent(ctx, assistant.Event{Cluster: "c", SessionID: sess.ID, Type: assistant.EventTurnStarted}); err != nil {
		t.Fatal(err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, 260*time.Millisecond)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Serve(w, r, silentWatchSource{Source: src}, "c", sess.ID, AfterSequence(r), Options{
			Poll:      15 * time.Millisecond,
			Keepalive: 200 * time.Millisecond,
		})
	}))
	defer srv.Close()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
	}
	// With exponential backoff (15 -> 30 -> 60 -> 120 -> 200ms) over 260ms,
	// we expect initial list (1) + ~4 polls + 1 keepalive = ~6 calls, well below
	// the ~18 calls a flat 15ms poll would issue.
	calls := src.listCalls.Load()
	if calls >= 10 {
		t.Fatalf("ListEvents called %d times in 260ms; expected exponential backoff (< 10)", calls)
	}
}
