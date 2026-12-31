// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0.

package presence

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

type testBus struct {
	mu     sync.RWMutex
	nextID int
	subs   map[int]func(string)
}

func newTestBus() *testBus {
	return &testBus{subs: map[int]func(string){}}
}

func (b *testBus) Publish(_ context.Context, _, payload string) {
	b.mu.RLock()
	fns := make([]func(string), 0, len(b.subs))
	for _, fn := range b.subs {
		fns = append(fns, fn)
	}
	b.mu.RUnlock()
	for _, fn := range fns {
		fn(payload)
	}
}

func (b *testBus) Subscribe(fn func(string)) func() {
	b.mu.Lock()
	b.nextID++
	id := b.nextID
	b.subs[id] = fn
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		delete(b.subs, id)
		b.mu.Unlock()
	}
}

func TestHubSetTouchRemoveAndExpiry(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	hub := NewHubWithTiming(nil, 60*time.Second, time.Hour, nowFn)
	defer hub.Close()

	ch, cancel := hub.Subscribe("ws-1", "workbook", "wb-1")
	defer cancel()

	if ok := hub.Set(ctx, "ws-1", "workbook", "wb-1", Peer{
		PeerID:      "peer-alice-1",
		Actor:       "alice@example.com",
		DisplayName: "Alice",
		Color:       "#2563eb",
		Focus:       json.RawMessage(`{"sheetId":"sheet-1","range":"B4"}`),
	}); !ok {
		t.Fatal("expected initial Set to succeed")
	}

	// Actor hijack with same peerID and different actor must be rejected.
	if ok := hub.Set(ctx, "ws-1", "workbook", "wb-1", Peer{
		PeerID: "peer-alice-1",
		Actor:  "mallory@example.com",
	}); ok {
		t.Fatal("expected cross-actor hijack to be rejected")
	}

	// Advance 45s and Touch: keeps peer alive past 60s without emitting duplicate local events.
	advance(45 * time.Second)
	if !hub.Touch(ctx, "ws-1", "workbook", "wb-1", "peer-alice-1", "alice@example.com") {
		t.Fatal("expected Touch to succeed for active peer")
	}
	advance(30 * time.Second) // 75s since Set, 30s since Touch (< 60s TTL)
	hub.SweepExpired()
	if snap := hub.Snapshot("ws-1", "workbook", "wb-1"); len(snap) != 1 || snap[0].PeerID != "peer-alice-1" {
		t.Fatalf("expected Touch to keep idle foreground peer alive past initial TTL, got %+v", snap)
	}

	// Drain initial upsert event.
	select {
	case ev := <-ch:
		if ev.Action != ActionUpsert || ev.PeerID != "peer-alice-1" {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for upsert event")
	}

	// Expire past 60s and SweepExpired: must remove peer AND broadcast ActionRemove locally.
	advance(61 * time.Second)
	hub.SweepExpired()
	if snap := hub.Snapshot("ws-1", "workbook", "wb-1"); len(snap) != 0 {
		t.Fatalf("expected expired peer pruned, got %+v", snap)
	}
	select {
	case ev := <-ch:
		if ev.Action != ActionRemove || ev.PeerID != "peer-alice-1" {
			t.Fatalf("expected ActionRemove on expiry, got %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for expiry remove broadcast")
	}

	// Removed peer must NOT be resurrected by Touch.
	if hub.Touch(ctx, "ws-1", "workbook", "wb-1", "peer-alice-1", "alice@example.com") {
		t.Fatal("Touch must not resurrect a removed/expired peer")
	}
}

func TestHubTabsAndResourceCapsAndCrossReplicaBus(t *testing.T) {
	ctx := context.Background()
	bus := newTestBus()
	hubA := NewHub(bus)
	defer hubA.Close()
	hubB := NewHub(bus)
	defer hubB.Close()

	chB, cancelB := hubB.Subscribe("ws-1", "deck", "deck-1")
	defer cancelB()

	// Cross-replica Set from hubA reaches hubB snapshot + subscribers.
	for i := range MaxTabsPerActor + 1 {
		hubA.Set(ctx, "ws-1", "deck", "deck-1", Peer{
			PeerID:      fmt.Sprintf("tab-%d", i),
			Actor:       "alice",
			DisplayName: "Alice",
		})
	}
	snapB := hubB.Snapshot("ws-1", "deck", "deck-1")
	if len(snapB) != MaxTabsPerActor {
		t.Fatalf("expected at most %d tabs per actor, got %d", MaxTabsPerActor, len(snapB))
	}
	for _, p := range snapB {
		if p.PeerID == "tab-0" {
			t.Fatal("oldest tab-0 should have been evicted")
		}
	}

	// Cross-replica Touch keeps peer alive on sibling replica without flooding chB.
	if !hubA.Touch(ctx, "ws-1", "deck", "deck-1", "tab-1", "alice") {
		t.Fatal("Touch on hubA failed")
	}
	sawRemove := false
	for {
		select {
		case ev := <-chB:
			if ev.Action == ActionRemove && ev.PeerID == "tab-0" {
				sawRemove = true
			}
			if ev.Action == actionTouch {
				t.Fatal("touch keepalive must not leak to SSE subscribers")
			}
		default:
			if !sawRemove {
				t.Fatal("expected evicted tab-0 remove on hubB")
			}
			return
		}
	}
}

func TestHubMaxPeersPerResourceCap(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(time.Millisecond)
		return now
	}
	hub := NewHubWithTiming(nil, time.Minute, time.Hour, nowFn)
	defer hub.Close()

	for i := range MaxPeersPerResource + 1 {
		if !hub.Set(ctx, "ws-1", "channel", "chan-1", Peer{
			PeerID: fmt.Sprintf("peer-%d", i),
			Actor:  fmt.Sprintf("user-%d", i),
		}) {
			t.Fatalf("Set peer-%d failed", i)
		}
	}
	snap := hub.Snapshot("ws-1", "channel", "chan-1")
	if len(snap) != MaxPeersPerResource {
		t.Fatalf("expected %d peers, got %d", MaxPeersPerResource, len(snap))
	}
	for _, p := range snap {
		if p.PeerID == "peer-0" {
			t.Fatal("oldest peer-0 should have been evicted")
		}
	}
}

func TestHubClearFocusLocalAndCrossReplica(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	bus := newTestBus()
	hubA := NewHubWithTiming(bus, 60*time.Second, time.Hour, nowFn)
	defer hubA.Close()
	hubB := NewHubWithTiming(bus, 60*time.Second, time.Hour, nowFn)
	defer hubB.Close()

	typing := json.RawMessage(`{"typing":true}`)
	if !hubA.SetStream(ctx, "ws-1", "session", "sess-1", Peer{
		PeerID: "alice-tab-1", Actor: "alice", DisplayName: "Alice", Focus: typing,
	}, "stream-a1") {
		t.Fatal("SetStream alice-tab-1 failed")
	}
	if !hubA.SetStream(ctx, "ws-1", "session", "sess-1", Peer{
		PeerID: "alice-tab-2", Actor: "alice", DisplayName: "Alice", Focus: typing,
	}, "stream-a2") {
		t.Fatal("SetStream alice-tab-2 failed")
	}
	// Tab with no focus should not be counted or republished.
	if !hubA.Set(ctx, "ws-1", "session", "sess-1", Peer{
		PeerID: "alice-tab-idle", Actor: "alice", DisplayName: "Alice",
	}) {
		t.Fatal("Set alice-tab-idle failed")
	}
	// Another actor's typing tab must stay untouched.
	if !hubA.Set(ctx, "ws-1", "session", "sess-1", Peer{
		PeerID: "bob-tab-1", Actor: "bob", DisplayName: "Bob", Focus: typing,
	}) {
		t.Fatal("Set bob-tab-1 failed")
	}
	// An expired alice tab must be pruned rather than cleared.
	if !hubA.Set(ctx, "ws-1", "session", "sess-1", Peer{
		PeerID: "alice-tab-old", Actor: "alice", DisplayName: "Alice", Focus: typing,
	}) {
		t.Fatal("Set alice-tab-old failed")
	}
	advance(40 * time.Second)
	for _, id := range []string{"alice-tab-1", "alice-tab-2", "alice-tab-idle"} {
		hubA.Touch(ctx, "ws-1", "session", "sess-1", id, "alice")
	}
	hubA.Touch(ctx, "ws-1", "session", "sess-1", "bob-tab-1", "bob")
	advance(25 * time.Second) // alice-tab-old is 65s old (expired)

	chA, cancelA := hubA.Subscribe("ws-1", "session", "sess-1")
	defer cancelA()
	chB, cancelB := hubB.Subscribe("ws-1", "session", "sess-1")
	defer cancelB()

	cleared := hubA.ClearFocus(ctx, "ws-1", "session", "sess-1", "alice")
	if cleared != 2 {
		t.Fatalf("ClearFocus returned %d, want 2", cleared)
	}
	if n := hubA.ClearFocus(ctx, "ws-1", "session", "sess-1", ""); n != 0 {
		t.Fatalf("ClearFocus with empty actor returned %d, want 0", n)
	}
	if n := hubA.ClearFocus(ctx, "ws-1", "session", "sess-1", "alice"); n != 0 {
		t.Fatalf("second ClearFocus returned %d, want 0", n)
	}

	// Verify local events on hubA: remove for expired tab, upserts for alice-tab-1 & alice-tab-2.
	var sawExpiredRemove bool
	var clearedIDs []string
	for {
		select {
		case ev := <-chA:
			switch ev.Action {
			case ActionRemove:
				if ev.PeerID == "alice-tab-old" {
					sawExpiredRemove = true
				}
			case ActionUpsert:
				if ev.Peer == nil || len(ev.Peer.Focus) != 0 {
					t.Fatalf("expected cleared focus in upsert event, got %+v", ev)
				}
				clearedIDs = append(clearedIDs, ev.PeerID)
			}
		default:
			goto doneA
		}
	}
doneA:
	if !sawExpiredRemove {
		t.Fatal("expected ActionRemove for expired alice-tab-old")
	}
	if len(clearedIDs) != 2 || clearedIDs[0] != "alice-tab-1" || clearedIDs[1] != "alice-tab-2" {
		t.Fatalf("unexpected clearedIDs on hubA: %v", clearedIDs)
	}

	// Verify hubB received both focus clears and preserved bob's focus.
	sawB := map[string]bool{}
	for {
		select {
		case ev := <-chB:
			if ev.Action == ActionUpsert && ev.Peer != nil && len(ev.Peer.Focus) == 0 {
				sawB[ev.PeerID] = true
			}
		default:
			goto doneB
		}
	}
doneB:
	if !sawB["alice-tab-1"] || !sawB["alice-tab-2"] {
		t.Fatalf("expected hubB to receive cleared focus for both alice tabs, got %v", sawB)
	}

	for _, h := range []*Hub{hubA, hubB} {
		for _, p := range h.Snapshot("ws-1", "session", "sess-1") {
			if p.Actor == "alice" && len(p.Focus) != 0 {
				t.Fatalf("expected alice peer %s focus cleared, got %s", p.PeerID, string(p.Focus))
			}
			if p.PeerID == "bob-tab-1" && string(p.Focus) != string(typing) {
				t.Fatalf("expected bob focus preserved, got %s", string(p.Focus))
			}
		}
	}

	// Stream ownership must still be intact after ClearFocus.
	if hubA.RemoveStream(ctx, "ws-1", "session", "sess-1", "alice-tab-1", "alice", "stale-stream") {
		t.Fatal("stale stream must not remove alice-tab-1 after ClearFocus")
	}
	if !hubB.RemoveStream(ctx, "ws-1", "session", "sess-1", "alice-tab-1", "alice", "stream-a1") {
		t.Fatal("matching stream-a1 must remove alice-tab-1 after ClearFocus")
	}
}

func TestTrimMaxPreservesValidUTF8Runes(t *testing.T) {
	input := ""
	for range MaxNameLen + 10 {
		input += "é"
	}
	got := trimMax(input, MaxNameLen)
	if !utf8.ValidString(got) || utf8.RuneCountInString(got) != MaxNameLen {
		t.Fatalf("trimMax broke UTF-8 or rune count: valid=%v runes=%d", utf8.ValidString(got), utf8.RuneCountInString(got))
	}
}

func TestSanitizeColorAndCrossReplicaSpoofedRemove(t *testing.T) {
	if got := sanitizeColor("red; background:url(x)"); got != "" {
		t.Fatalf("expected non-hex color rejected, got %q", got)
	}
	if got := sanitizeColor(" #2563EB "); got != "#2563EB" {
		t.Fatalf("expected valid 6-digit hex color kept, got %q", got)
	}

	bus := newTestBus()
	hubA := NewHub(bus)
	defer hubA.Close()
	hubB := NewHub(bus)
	defer hubB.Close()

	ctx := context.Background()
	hubB.Set(ctx, "ws-1", "workbook", "wb-1", Peer{PeerID: "alice-tab", Actor: "alice@example.com", Color: "javascript:alert(1)"})
	if snap := hubB.Snapshot("ws-1", "workbook", "wb-1"); len(snap) != 1 || snap[0].Color != "" {
		t.Fatalf("expected sanitized empty color on peer, got %+v", snap)
	}

	chB, cancelB := hubB.Subscribe("ws-1", "workbook", "wb-1")
	defer cancelB()

	// Cross-replica spoofed/non-existent remove from mallory must neither remove alice-tab nor emit ActionRemove.
	payload, _ := json.Marshal(Event{
		OriginID:    "remote-spoof",
		Cluster:     "ws-1",
		Kind:        "workbook",
		ResourceUID: "wb-1",
		Action:      ActionRemove,
		PeerID:      "alice-tab",
		Actor:       "mallory@example.com",
	})
	hubB.handleBusPayload(string(payload))
	select {
	case ev := <-chB:
		t.Fatalf("unexpected local broadcast for unowned/spoofed cross-replica remove: %+v", ev)
	default:
	}
	if snap := hubB.Snapshot("ws-1", "workbook", "wb-1"); len(snap) != 1 {
		t.Fatalf("expected alice-tab preserved, got %+v", snap)
	}
}

func TestStreamOwnershipPreventsReconnectRaceLocallyAndCrossReplica(t *testing.T) {
	ctx := context.Background()
	bus := newTestBus()
	hubA := NewHub(bus)
	defer hubA.Close()
	hubB := NewHub(bus)
	defer hubB.Close()

	// Stream 1 opens on hubA.
	if !hubA.SetStream(ctx, "ws-1", "workbook", "wb-1", Peer{
		PeerID:      "tab-1",
		Actor:       "alice@example.com",
		DisplayName: "Alice",
	}, "stream-1") {
		t.Fatal("expected stream-1 registration to succeed")
	}

	// Stream 2 reconnects with the same peerId on hubB, superseding stream-1.
	if !hubB.SetStream(ctx, "ws-1", "workbook", "wb-1", Peer{
		PeerID:      "tab-1",
		Actor:       "alice@example.com",
		DisplayName: "Alice",
	}, "stream-2") {
		t.Fatal("expected stream-2 reconnect to succeed")
	}

	// Stateless Set (focus update) must preserve stream-2 ownership.
	if !hubA.Set(ctx, "ws-1", "workbook", "wb-1", Peer{
		PeerID:      "tab-1",
		Actor:       "alice@example.com",
		DisplayName: "Alice",
		Focus:       json.RawMessage(`{"sheetId":"s1","range":"B2"}`),
	}) {
		t.Fatal("expected focus Set to succeed")
	}

	chB, cancelB := hubB.Subscribe("ws-1", "workbook", "wb-1")
	defer cancelB()

	// Old stream-1 exiting must NOT evict stream-2 locally on hubA or cross-replica on hubB.
	if hubA.RemoveStream(ctx, "ws-1", "workbook", "wb-1", "tab-1", "alice@example.com", "stream-1") {
		t.Fatal("expected stale stream-1 RemoveStream to be a no-op")
	}
	if snapA := hubA.Snapshot("ws-1", "workbook", "wb-1"); len(snapA) != 1 {
		t.Fatalf("expected peer preserved on hubA after stale stream-1 close, got %+v", snapA)
	}
	if snapB := hubB.Snapshot("ws-1", "workbook", "wb-1"); len(snapB) != 1 {
		t.Fatalf("expected peer preserved on hubB after stale stream-1 close, got %+v", snapB)
	}
	select {
	case ev := <-chB:
		t.Fatalf("unexpected remove event from stale stream-1: %+v", ev)
	default:
	}

	// Active stream-2 exiting removes the peer cleanly on both replicas.
	if !hubB.RemoveStream(ctx, "ws-1", "workbook", "wb-1", "tab-1", "alice@example.com", "stream-2") {
		t.Fatal("expected active stream-2 RemoveStream to succeed")
	}
	if snapA := hubA.Snapshot("ws-1", "workbook", "wb-1"); len(snapA) != 0 {
		t.Fatalf("expected peer removed on hubA after stream-2 close, got %+v", snapA)
	}
	if snapB := hubB.Snapshot("ws-1", "workbook", "wb-1"); len(snapB) != 0 {
		t.Fatalf("expected peer removed on hubB after stream-2 close, got %+v", snapB)
	}
}

func TestRejectedSetStillBroadcastsPrunedExpiredPeers(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	hub := NewHubWithTiming(nil, 60*time.Second, time.Hour, nowFn)
	defer hub.Close()

	hub.Set(ctx, "ws-1", "workbook", "wb-1", Peer{PeerID: "peer-expired", Actor: "alice@example.com"})
	hub.Set(ctx, "ws-1", "workbook", "wb-1", Peer{PeerID: "peer-active", Actor: "alice@example.com"})

	advance(40 * time.Second)
	if !hub.Touch(ctx, "ws-1", "workbook", "wb-1", "peer-active", "alice@example.com") {
		t.Fatal("expected Touch on peer-active to succeed")
	}

	advance(25 * time.Second) // peer-expired is 65s old (expired); peer-active is 25s old (active)
	ch, cancel := hub.Subscribe("ws-1", "workbook", "wb-1")
	defer cancel()

	// Rejected cross-actor overwrite of peer-active must still emit removal for pruned peer-expired.
	if hub.Set(ctx, "ws-1", "workbook", "wb-1", Peer{PeerID: "peer-active", Actor: "mallory@example.com"}) {
		t.Fatal("expected cross-actor Set to be rejected")
	}

	select {
	case ev := <-ch:
		if ev.Action != ActionRemove || ev.PeerID != "peer-expired" {
			t.Fatalf("expected ActionRemove for peer-expired, got %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for expired peer removal event")
	}
	select {
	case extra := <-ch:
		t.Fatalf("unexpected extra event after rejected Set: %+v", extra)
	default:
	}

	snap := hub.Snapshot("ws-1", "workbook", "wb-1")
	if len(snap) != 1 || snap[0].PeerID != "peer-active" {
		t.Fatalf("expected only peer-active remaining, got %+v", snap)
	}
}

func TestCrossReplicaTouchResyncsLateJoiningReplica(t *testing.T) {
	ctx := context.Background()
	bus := newTestBus()
	hubA := NewHub(bus)
	defer hubA.Close()

	focus := json.RawMessage(`{"slideId":"slide-2","objectId":"obj-1","editing":true}`)
	if !hubA.SetStream(ctx, "ws-1", "deck", "deck-1", Peer{
		PeerID:      "peer-alice",
		Actor:       "alice@example.com",
		DisplayName: "Alice",
		Color:       "#2563eb",
		Focus:       focus,
	}, "stream-1") {
		t.Fatal("expected SetStream on hubA to succeed")
	}

	// Simulate hubB starting after hubA's initial SetStream NOTIFY fired.
	hubB := NewHub(bus)
	defer hubB.Close()

	if snap := hubB.Snapshot("ws-1", "deck", "deck-1"); len(snap) != 0 {
		t.Fatalf("expected late-joining hubB snapshot to start empty, got %+v", snap)
	}

	chB, cancelB := hubB.Subscribe("ws-1", "deck", "deck-1")
	defer cancelB()

	// Next Touch heartbeat from hubA heals hubB and emits ActionUpsert to hubB subscribers.
	if !hubA.Touch(ctx, "ws-1", "deck", "deck-1", "peer-alice", "alice@example.com") {
		t.Fatal("expected Touch on hubA to succeed")
	}

	select {
	case ev := <-chB:
		if ev.Action != ActionUpsert || ev.PeerID != "peer-alice" || ev.Peer == nil {
			t.Fatalf("expected ActionUpsert resync event on hubB, got %+v", ev)
		}
		if ev.Peer.DisplayName != "Alice" || ev.Peer.Color != "#2563eb" || string(ev.Peer.Focus) != string(focus) {
			t.Fatalf("unexpected resynced peer payload: %+v", ev.Peer)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for resync upsert on hubB")
	}

	snapB := hubB.Snapshot("ws-1", "deck", "deck-1")
	if len(snapB) != 1 || snapB[0].PeerID != "peer-alice" {
		t.Fatalf("expected peer-alice in hubB snapshot after Touch, got %+v", snapB)
	}

	// Subsequent Touch heartbeats on an already-synced peer must remain silent on hubB.
	if !hubA.Touch(ctx, "ws-1", "deck", "deck-1", "peer-alice", "alice@example.com") {
		t.Fatal("expected second Touch on hubA to succeed")
	}
	select {
	case extra := <-chB:
		t.Fatalf("unexpected duplicate event on second Touch: %+v", extra)
	default:
	}

	// Stream ownership was also synced via Touch: mismatched stream cannot evict, matching stream can.
	if hubA.RemoveStream(ctx, "ws-1", "deck", "deck-1", "peer-alice", "alice@example.com", "wrong-stream") {
		t.Fatal("expected RemoveStream with wrong-stream to be a no-op")
	}
	if len(hubB.Snapshot("ws-1", "deck", "deck-1")) != 1 {
		t.Fatal("expected peer-alice preserved on hubB after mismatched RemoveStream")
	}
	if !hubA.RemoveStream(ctx, "ws-1", "deck", "deck-1", "peer-alice", "alice@example.com", "stream-1") {
		t.Fatal("expected RemoveStream with matching stream-1 to succeed")
	}
	if len(hubA.Snapshot("ws-1", "deck", "deck-1")) != 0 || len(hubB.Snapshot("ws-1", "deck", "deck-1")) != 0 {
		t.Fatal("expected peer-alice removed on both hubs after matching RemoveStream")
	}
}

func TestHubSubscribeKindAndClose(t *testing.T) {
	ctx := context.Background()
	hub := NewHub(nil)

	var mu sync.Mutex
	var events []Event
	unsub := hub.SubscribeKind("document", func(ev Event) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})

	ch, cancel := hub.Subscribe("ws-1", "document", "doc-1")
	defer cancel()

	hub.Set(ctx, "ws-1", "document", "doc-1", Peer{PeerID: "p1", Actor: "alice"})
	hub.Set(ctx, "ws-1", "other", "o-1", Peer{PeerID: "p2", Actor: "alice"})
	unsub()
	hub.Remove(ctx, "ws-1", "document", "doc-1", "p1", "alice")

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 1 || events[0].Kind != "document" || events[0].PeerID != "p1" {
		t.Fatalf("unexpected kind subscriber events: %+v", events)
	}

	hub.Close()
	// Drain buffered events and confirm channel is closed.
	for range ch {
	}
	if hub.Set(ctx, "ws-1", "document", "doc-1", Peer{PeerID: "p3", Actor: "alice"}) {
		t.Fatal("expected Set after Close to return false")
	}
}

func TestDecodeUpdateInput(t *testing.T) {
	in, err := DecodeUpdateInput(json.RawMessage(`{"peerId":"p-1","sessionId":" sess-9 ","color":"#2563eb","focus":{"typing":true},"extraField":"ignored"}`))
	if err != nil {
		t.Fatalf("DecodeUpdateInput returned unexpected error: %v", err)
	}
	if in.PeerID != "p-1" || in.SessionID != "sess-9" || in.Color != "#2563eb" || string(in.Focus) != `{"typing":true}` {
		t.Fatalf("unexpected UpdateInput: %+v", in)
	}

	for _, bad := range []string{"", "null", `{}`, `{"peerId":"  "}`, `{not-json`} {
		if _, err := DecodeUpdateInput(json.RawMessage(bad)); err == nil {
			t.Fatalf("expected error for input %q", bad)
		}
	}
}

func TestCrossReplicaTouchReconcilesStaleFocusAndDisplayName(t *testing.T) {
	ctx := context.Background()
	bus := newTestBus()
	hubA := NewHub(bus)
	defer hubA.Close()
	hubB := NewHub(bus)
	defer hubB.Close()

	// Both replicas initially see alice typing:true on stream-1.
	if !hubA.SetStream(ctx, "ws-1", "channel", "ch-1", Peer{
		PeerID:      "alice",
		Actor:       "alice",
		DisplayName: "Alice Old",
		Color:       "#2563eb",
		Focus:       json.RawMessage(`{"typing":true}`),
	}, "stream-1") {
		t.Fatal("SetStream on hubA failed")
	}

	// Simulate missed upsert on hubB: mutate hubA locally without broadcasting to bus.
	hubA.mu.Lock()
	p := hubA.peers[resourceKey{cluster: "ws-1", kind: "channel", uid: "ch-1"}]["alice"]
	p.DisplayName = "Alice New"
	p.Color = "#059669"
	p.Focus = nil
	p.version++
	hubA.peers[resourceKey{cluster: "ws-1", kind: "channel", uid: "ch-1"}]["alice"] = p
	hubA.mu.Unlock()

	chB, cancelB := hubB.Subscribe("ws-1", "channel", "ch-1")
	defer cancelB()

	// Heartbeat Touch from hubA must reconcile hubB and emit local ActionUpsert.
	if !hubA.Touch(ctx, "ws-1", "channel", "ch-1", "alice", "alice") {
		t.Fatal("Touch on hubA failed")
	}
	select {
	case ev := <-chB:
		if ev.Action != ActionUpsert || ev.PeerID != "alice" || ev.Peer == nil {
			t.Fatalf("expected ActionUpsert reconciliation on hubB, got %+v", ev)
		}
		if ev.Peer.DisplayName != "Alice New" || ev.Peer.Color != "#059669" || len(ev.Peer.Focus) != 0 {
			t.Fatalf("unexpected reconciled peer: %+v", ev.Peer)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for reconciled upsert on hubB")
	}

	// Stream ownership must be preserved after Touch reconciliation.
	if hubB.RemoveStream(ctx, "ws-1", "channel", "ch-1", "alice", "alice", "wrong-stream") {
		t.Fatal("mismatched stream must not remove reconciled peer")
	}
	if !hubB.RemoveStream(ctx, "ws-1", "channel", "ch-1", "alice", "alice", "stream-1") {
		t.Fatal("matching stream-1 must remove reconciled peer")
	}
}

func TestSetDoesNotCrossReplicaEvictLocallyExpiredPeers(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	nowA := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	nowB := nowA
	nowFnA := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return nowA
	}
	nowFnB := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return nowB
	}

	bus := newTestBus()
	hubA := NewHubWithTiming(bus, 60*time.Second, time.Hour, nowFnA)
	defer hubA.Close()
	hubB := NewHubWithTiming(bus, 60*time.Second, time.Hour, nowFnB)
	defer hubB.Close()

	if !hubB.SetStream(ctx, "ws-1", "session", "s-1", Peer{PeerID: "bob-tab", Actor: "bob"}, "bob-stream") {
		t.Fatal("SetStream bob failed")
	}

	// Advance only Replica A's clock past TTL (simulating clock skew / missed Touch on A).
	mu.Lock()
	nowA = nowA.Add(65 * time.Second)
	mu.Unlock()

	chA, cancelA := hubA.Subscribe("ws-1", "session", "s-1")
	defer cancelA()
	chB, cancelB := hubB.Subscribe("ws-1", "session", "s-1")
	defer cancelB()

	if !hubA.SetStream(ctx, "ws-1", "session", "s-1", Peer{PeerID: "alice-tab", Actor: "alice"}, "alice-stream") {
		t.Fatal("SetStream alice failed")
	}

	// hubA prunes bob locally.
	sawLocalRemoveA := false
	for {
		select {
		case ev := <-chA:
			if ev.Action == ActionRemove && ev.PeerID == "bob-tab" {
				sawLocalRemoveA = true
			}
		default:
			goto doneA
		}
	}
doneA:
	if !sawLocalRemoveA {
		t.Fatal("expected hubA to dispatch local remove for expired bob-tab")
	}

	// hubB must NOT receive a cross-replica remove for live bob-tab.
	for {
		select {
		case ev := <-chB:
			if ev.Action == ActionRemove && ev.PeerID == "bob-tab" {
				t.Fatalf("hubA must not cross-replica evict locally-expired bob-tab: %+v", ev)
			}
		default:
			goto doneB
		}
	}
doneB:
	foundBob := false
	for _, p := range hubB.Snapshot("ws-1", "session", "s-1") {
		if p.PeerID == "bob-tab" {
			foundBob = true
		}
	}
	if !foundBob {
		t.Fatal("expected live bob-tab to remain on hubB")
	}

	// Cap-evicted peers MUST be published cross-replica WITH StreamID so a
	// delayed eviction cannot kill a newer reconnect stream on hubB.
	for i := range MaxTabsPerActor {
		mu.Lock()
		nowA = nowA.Add(time.Second)
		nowB = nowB.Add(time.Second)
		mu.Unlock()
		hubA.SetStream(ctx, "ws-1", "session", "s-2", Peer{
			PeerID: fmt.Sprintf("c-tab-%d", i),
			Actor:  "carol",
		}, fmt.Sprintf("old-stream-%d", i))
	}
	// Simulate carol reconnecting c-tab-0 on hubB with a newer stream & timestamp before hubA evicts it.
	mu.Lock()
	nowB = nowB.Add(time.Second)
	reconnectAt := nowB
	mu.Unlock()
	hubB.mu.Lock()
	p0 := hubB.peers[resourceKey{cluster: "ws-1", kind: "session", uid: "s-2"}]["c-tab-0"]
	p0.streamID = "new-stream-0"
	p0.UpdatedAt = reconnectAt
	p0.lastSeenAt = reconnectAt
	hubB.peers[resourceKey{cluster: "ws-1", kind: "session", uid: "s-2"}]["c-tab-0"] = p0
	hubB.mu.Unlock()

	mu.Lock()
	nowA = nowA.Add(time.Second)
	mu.Unlock()
	hubA.SetStream(ctx, "ws-1", "session", "s-2", Peer{
		PeerID: "c-tab-new",
		Actor:  "carol",
	}, "new-stream-tab")

	foundC0 := false
	for _, p := range hubB.Snapshot("ws-1", "session", "s-2") {
		if p.PeerID == "c-tab-0" {
			foundC0 = true
		}
	}
	if !foundC0 {
		t.Fatal("cap-eviction with old StreamID must not evict newer reconnect stream on hubB")
	}
}

func TestCrossReplicaClearFocusWhenHandlingReplicaLacksFocus(t *testing.T) {
	ctx := context.Background()
	bus := newTestBus()
	hubA := NewHub(bus)
	defer hubA.Close()

	typing := json.RawMessage(`{"typing":true}`)
	if !hubA.SetStream(ctx, "ws-1", "session", "sess-remote", Peer{
		PeerID: "alice-tab-1", Actor: "alice", DisplayName: "Alice", Focus: typing,
	}, "stream-a1") {
		t.Fatal("SetStream alice failed")
	}

	// Simulate Replica B starting late with NO local peer/focus for alice.
	hubB := NewHub(bus)
	defer hubB.Close()
	if snap := hubB.Snapshot("ws-1", "session", "sess-remote"); len(snap) != 0 {
		t.Fatalf("expected hubB empty initially, got %+v", snap)
	}

	chA, cancelA := hubA.Subscribe("ws-1", "session", "sess-remote")
	defer cancelA()

	// ClearFocus on hubB returns 0 locally but MUST still clear alice on hubA.
	if n := hubB.ClearFocus(ctx, "ws-1", "session", "sess-remote", "alice"); n != 0 {
		t.Fatalf("expected hubB ClearFocus local count 0, got %d", n)
	}

	select {
	case ev := <-chA:
		if ev.Action != ActionUpsert || ev.PeerID != "alice-tab-1" || ev.Peer == nil || len(ev.Peer.Focus) != 0 {
			t.Fatalf("expected cleared focus upsert on hubA, got %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for cross-replica ClearFocus on hubA")
	}

	if snapA := hubA.Snapshot("ws-1", "session", "sess-remote"); len(snapA) != 1 || len(snapA[0].Focus) != 0 {
		t.Fatalf("expected alice focus cleared on hubA snapshot, got %+v", snapA)
	}
	// Stream ownership must still be intact.
	if hubA.RemoveStream(ctx, "ws-1", "session", "sess-remote", "alice-tab-1", "alice", "wrong-stream") {
		t.Fatal("stale stream must not remove alice-tab-1 after cross-replica ClearFocus")
	}
	if !hubA.RemoveStream(ctx, "ws-1", "session", "sess-remote", "alice-tab-1", "alice", "stream-a1") {
		t.Fatal("matching stream-a1 must remove alice-tab-1 after cross-replica ClearFocus")
	}
}

func TestActionUpsertRejectsWhitespacePeerIDAfterSanitize(t *testing.T) {
	hub := NewHub(nil)
	defer hub.Close()

	payload, _ := json.Marshal(Event{
		OriginID:    "remote-origin",
		Cluster:     "ws-1",
		Kind:        "session",
		ResourceUID: "sess-1",
		Action:      ActionUpsert,
		PeerID:      "   ",
		Peer: &Peer{
			PeerID: "   ",
			Actor:  "alice",
		},
	})
	hub.handleBusPayload(string(payload))
	if snap := hub.Snapshot("ws-1", "session", "sess-1"); len(snap) != 0 {
		t.Fatalf("expected whitespace PeerID upsert rejected, got %+v", snap)
	}
}

func TestCrossReplicaSetAndRemovePreserveStreamID(t *testing.T) {
	ctx := context.Background()
	bus := newTestBus()
	hubA := NewHub(bus)
	defer hubA.Close()

	// Alice opens stream-2 on hubA before hubB starts.
	if !hubA.SetStream(ctx, "ws-1", "session", "sess-stream", Peer{PeerID: "alice-1", Actor: "alice", DisplayName: "Alice"}, "stream-2") {
		t.Fatal("SetStream failed")
	}

	// Late-joining hubB misses stream-2 SetStream, then receives stateless Set() from hubA.
	hubB := NewHub(bus)
	defer hubB.Close()
	if !hubA.Set(ctx, "ws-1", "session", "sess-stream", Peer{PeerID: "alice-1", Actor: "alice", DisplayName: "Alice", Focus: json.RawMessage(`{"typing":true}`)}) {
		t.Fatal("Set failed")
	}
	if snapB := hubB.Snapshot("ws-1", "session", "sess-stream"); len(snapB) != 1 || snapB[0].streamID != "stream-2" {
		t.Fatalf("expected hubB to learn preserved stream-2 from Set(), got %+v", snapB)
	}
	// Closing superseded stream-1 must NOT evict live stream-2 on hubB.
	staleRemove, _ := json.Marshal(Event{
		OriginID: "other", Cluster: "ws-1", Kind: "session", ResourceUID: "sess-stream",
		Action: ActionRemove, PeerID: "alice-1", Actor: "alice", StreamID: "stream-1",
	})
	hubB.handleBusPayload(string(staleRemove))
	if snapB := hubB.Snapshot("ws-1", "session", "sess-stream"); len(snapB) != 1 {
		t.Fatalf("stale stream-1 remove evicted live stream-2 on hubB: %+v", snapB)
	}

	// Now test Remove() preserving existing.streamID: hubB reconnects as stream-3 before
	// hubA's stateless Remove() (for stream-2) arrives.
	var capturedRemove Event
	captureBus := &interceptBus{
		inner: bus,
		onPublish: func(payload string) {
			var ev Event
			if json.Unmarshal([]byte(payload), &ev) == nil && ev.Action == ActionRemove && ev.PeerID == "alice-1" {
				capturedRemove = ev
			}
		},
	}
	hubC := NewHub(captureBus)
	defer hubC.Close()
	hubC.SetStream(ctx, "ws-1", "session", "sess-r2", Peer{PeerID: "alice-1", Actor: "alice"}, "stream-old")
	hubC.Remove(ctx, "ws-1", "session", "sess-r2", "alice-1", "alice")
	if capturedRemove.StreamID != "stream-old" {
		t.Fatalf("expected Remove() to publish preserved stream-old, got %+v", capturedRemove)
	}
	hubB.SetStream(ctx, "ws-1", "session", "sess-r2", Peer{PeerID: "alice-1", Actor: "alice"}, "stream-new")
	remPayload, _ := json.Marshal(capturedRemove)
	hubB.handleBusPayload(string(remPayload))
	if snapB := hubB.Snapshot("ws-1", "session", "sess-r2"); len(snapB) != 1 || snapB[0].streamID != "stream-new" {
		t.Fatalf("old stateless Remove() evicted live stream-new on hubB: %+v", snapB)
	}
}

type interceptBus struct {
	inner     *testBus
	onPublish func(string)
}

func (b *interceptBus) Publish(_ context.Context, _ string, payload string) {
	if b.onPublish != nil {
		b.onPublish(payload)
	}
}

func (b *interceptBus) Subscribe(fn func(string)) func() {
	return func() {}
}

func TestCrossReplicaTouchDoesNotClobberNewerFocusAndTouchStreamChecksID(t *testing.T) {
	ctx := context.Background()
	bus := newTestBus()
	hubA := NewHub(bus)
	defer hubA.Close()
	hubB := NewHub(bus)
	defer hubB.Close()

	typing := json.RawMessage(`{"typing":true}`)
	if !hubA.SetStream(ctx, "ws-1", "session", "sess-v", Peer{
		PeerID: "alice-1", Actor: "alice", DisplayName: "Alice", Focus: typing,
	}, "stream-1") {
		t.Fatal("SetStream failed")
	}
	// TouchStream rejects mismatched streamID.
	if hubA.TouchStream(ctx, "ws-1", "session", "sess-v", "alice-1", "alice", "stream-wrong") {
		t.Fatal("expected TouchStream to reject mismatched streamID")
	}
	if !hubA.TouchStream(ctx, "ws-1", "session", "sess-v", "alice-1", "alice", "stream-1") {
		t.Fatal("expected TouchStream to accept matching streamID")
	}

	// Simulate ClearFocus landing on hubB while hubA still has older version typing:true.
	hubB.mu.Lock()
	pB := hubB.peers[resourceKey{cluster: "ws-1", kind: "session", uid: "sess-v"}]["alice-1"]
	baseVer := pB.version
	pB.Focus = nil
	pB.version = baseVer + 1
	hubB.peers[resourceKey{cluster: "ws-1", kind: "session", uid: "sess-v"}]["alice-1"] = pB
	hubB.mu.Unlock()

	staleTouch, _ := json.Marshal(Event{
		OriginID:    hubA.replicaID,
		Cluster:     "ws-1",
		Kind:        "session",
		ResourceUID: "sess-v",
		Action:      actionTouch,
		PeerID:      "alice-1",
		Actor:       "alice",
		StreamID:    "stream-1",
		Version:     baseVer,
		Peer:        &Peer{PeerID: "alice-1", Actor: "alice", DisplayName: "Alice", Focus: typing},
	})
	hubB.handleBusPayload(string(staleTouch))
	if snapB := hubB.Snapshot("ws-1", "session", "sess-v"); len(snapB) != 1 || len(snapB[0].Focus) != 0 {
		t.Fatalf("stale actionTouch clobbered newer ClearFocus on hubB: %+v", snapB)
	}

	// Newer actionTouch MUST heal hubB.
	newerTouch, _ := json.Marshal(Event{
		OriginID:    hubA.replicaID,
		Cluster:     "ws-1",
		Kind:        "session",
		ResourceUID: "sess-v",
		Action:      actionTouch,
		PeerID:      "alice-1",
		Actor:       "alice",
		StreamID:    "stream-1",
		Version:     baseVer + 2,
		Peer:        &Peer{PeerID: "alice-1", Actor: "alice", DisplayName: "Alice New", Focus: typing},
	})
	hubB.handleBusPayload(string(newerTouch))
	if snapB := hubB.Snapshot("ws-1", "session", "sess-v"); len(snapB) != 1 || snapB[0].DisplayName != "Alice New" || string(snapB[0].Focus) != `{"typing":true}` {
		t.Fatalf("newer actionTouch failed to heal hubB: %+v", snapB)
	}

	// sanitizePeer normalizes JSON null focus to nil and compacts whitespace.
	sanitized := sanitizePeer(Peer{PeerID: "p-null", Focus: json.RawMessage(" null ")}, time.Now().UTC())
	if sanitized.Focus != nil {
		t.Fatalf("expected null focus normalized to nil, got %q", sanitized.Focus)
	}
	compacted := sanitizePeer(Peer{PeerID: "p-ws", Focus: json.RawMessage(`{ "typing" : true }`)}, time.Now().UTC())
	if string(compacted.Focus) != `{"typing":true}` {
		t.Fatalf("expected compacted focus, got %q", compacted.Focus)
	}
}

func TestStaleRemoteUpsertWatermarkTouchUpdatedAtAndStatelessRemove(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 30, 21, 0, 0, 0, time.UTC)
	now := t0
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	var published []Event
	var pubMu sync.Mutex
	recBus := &interceptBus{
		onPublish: func(payload string) {
			var ev Event
			if json.Unmarshal([]byte(payload), &ev) == nil {
				pubMu.Lock()
				published = append(published, ev)
				pubMu.Unlock()
			}
		},
	}
	hub := NewHubWithTiming(recBus, time.Minute, time.Hour, clock)
	defer hub.Close()

	// Empty Actor must be rejected by Hub.Set.
	if hub.Set(ctx, "ws-1", "session", "s-1", Peer{PeerID: "anon", Actor: "   "}) {
		t.Fatal("expected Hub.Set to reject empty Actor")
	}

	// Touch must NOT mutate exported UpdatedAt (while still keeping peer alive via lastSeenAt).
	typing := json.RawMessage(`{"typing":true}`)
	if !hub.SetStream(ctx, "ws-1", "session", "s-1", Peer{PeerID: "a1", Actor: "alice", Focus: typing}, "s-live") {
		t.Fatal("SetStream failed")
	}
	mu.Lock()
	now = now.Add(45 * time.Second)
	mu.Unlock()
	if !hub.TouchStream(ctx, "ws-1", "session", "s-1", "a1", "alice", "s-live") {
		t.Fatal("TouchStream failed")
	}
	mu.Lock()
	now = now.Add(20 * time.Second) // 65s after SetStream, 20s after TouchStream
	mu.Unlock()
	snap := hub.Snapshot("ws-1", "session", "s-1")
	if len(snap) != 1 {
		t.Fatalf("expected peer kept alive by lastSeenAt, got %+v", snap)
	}
	if !snap[0].UpdatedAt.Equal(t0) {
		t.Fatalf("TouchStream mutated exported UpdatedAt: got %v, want %v", snap[0].UpdatedAt, t0)
	}

	// Stale remote ActionUpsert must be rejected without clobbering Focus or hijacking streamID.
	currentVer := hub.peerVersion("ws-1", "session", "s-1", "a1")
	staleUpsert, _ := json.Marshal(Event{
		OriginID: "z-other", Cluster: "ws-1", Kind: "session", ResourceUID: "s-1",
		Action: ActionUpsert, PeerID: "a1", Actor: "alice", StreamID: "s-old", Version: currentVer - 10,
		Peer: &Peer{PeerID: "a1", Actor: "alice", DisplayName: "Stale", Focus: nil},
	})
	hub.handleBusPayload(string(staleUpsert))
	snap = hub.Snapshot("ws-1", "session", "s-1")
	if snap[0].DisplayName == "Stale" || snap[0].streamID != "s-live" || string(snap[0].Focus) != `{"typing":true}` {
		t.Fatalf("stale remote upsert clobbered peer: %+v", snap[0])
	}

	// Equal-version tie breaks deterministically via OriginID.
	tieWin, _ := json.Marshal(Event{
		OriginID: "zzz-win", Cluster: "ws-1", Kind: "session", ResourceUID: "s-1",
		Action: ActionUpsert, PeerID: "a1", Actor: "alice", StreamID: "s-live", Version: currentVer,
		Peer: &Peer{PeerID: "a1", Actor: "alice", DisplayName: "Winner", Focus: typing},
	})
	hub.handleBusPayload(string(tieWin))
	if got := hub.Snapshot("ws-1", "session", "s-1")[0].DisplayName; got != "Winner" {
		t.Fatalf("expected equal-version tie broken by higher OriginID, got %q", got)
	}

	// ClearFocus watermark strips Focus on delayed pre-clear remote ActionUpsert.
	hub.ClearFocus(ctx, "ws-1", "session", "s-1", "alice")
	wmVer := hub.peerVersion("ws-1", "session", "s-1", "a1")
	lateTyping, _ := json.Marshal(Event{
		OriginID: "000-old", Cluster: "ws-1", Kind: "session", ResourceUID: "s-1",
		Action: ActionUpsert, PeerID: "a2", Actor: "alice", StreamID: "s-2", Version: wmVer - 1,
		Peer: &Peer{PeerID: "a2", Actor: "alice", DisplayName: "Alice Tab 2", Focus: typing},
	})
	hub.handleBusPayload(string(lateTyping))
	for _, p := range hub.Snapshot("ws-1", "session", "s-1") {
		if p.PeerID == "a2" && len(p.Focus) != 0 {
			t.Fatalf("ClearFocus watermark failed to strip pre-clear Focus on a2: %+v", p)
		}
	}

	// Stateless Remove on absent peer still publishes ActionRemove cross-replica.
	pubMu.Lock()
	before := len(published)
	pubMu.Unlock()
	if hub.Remove(ctx, "ws-1", "session", "s-1", "remote-absent", "alice") {
		t.Fatal("expected Remove on absent peer to return false locally")
	}
	pubMu.Lock()
	var sawAbsentRemove bool
	for _, ev := range published[before:] {
		if ev.Action == ActionRemove && ev.PeerID == "remote-absent" && ev.Actor == "alice" {
			sawAbsentRemove = true
		}
	}
	pubMu.Unlock()
	if !sawAbsentRemove {
		t.Fatal("expected stateless Remove on absent peer to publish cross-replica ActionRemove")
	}
}

func TestStaleClearFocusDoesNotWipeNewerFocus(t *testing.T) {
	ctx := context.Background()
	bus := newTestBus()
	hubA := NewHub(bus)
	defer hubA.Close()
	hubB := NewHub(bus)
	defer hubB.Close()

	typing := json.RawMessage(`{"typing":true}`)
	if !hubB.SetStream(ctx, "ws-1", "session", "s-cf", Peer{
		PeerID: "alice-1", Actor: "alice", DisplayName: "Alice", Focus: typing,
	}, "stream-b1") {
		t.Fatal("SetStream failed")
	}
	curVer := hubB.peerVersion("ws-1", "session", "s-cf", "alice-1")

	chB, cancelB := hubB.Subscribe("ws-1", "session", "s-cf")
	defer cancelB()

	// Stale remote actionClearFocus (version < current) must NOT clear newer Focus.
	staleClear, _ := json.Marshal(Event{
		OriginID:    hubA.replicaID,
		Cluster:     "ws-1",
		Kind:        "session",
		ResourceUID: "s-cf",
		Action:      actionClearFocus,
		Actor:       "alice",
		Version:     curVer - 10,
	})
	hubB.handleBusPayload(string(staleClear))

	snap := hubB.Snapshot("ws-1", "session", "s-cf")
	if len(snap) != 1 || string(snap[0].Focus) != `{"typing":true}` {
		t.Fatalf("stale actionClearFocus wiped newer focus: %+v", snap)
	}
	select {
	case ev := <-chB:
		t.Fatalf("expected no local event from stale actionClearFocus, got %+v", ev)
	default:
	}
}

func TestLocalNewPeerFloorsVersionOnClearWatermark(t *testing.T) {
	ctx := context.Background()
	tA := time.Date(2026, 12, 30, 21, 0, 1, 0, time.UTC)
	tB := tA.Add(10 * time.Second) // Replica B leads Replica A by 10s
	bus := newTestBus()
	hubA := NewHubWithTiming(bus, time.Minute, time.Hour, func() time.Time { return tA })
	defer hubA.Close()
	hubB := NewHubWithTiming(bus, time.Minute, time.Hour, func() time.Time { return tB })
	defer hubB.Close()

	// ClearFocus on Replica B advances clearWatermark on both replicas to T_B (+10s).
	hubB.ClearFocus(ctx, "ws-1", "session", "s-skew", "alice")

	// New tab on Replica A (whose local clock is 10s behind) must still floor its
	// version above clearWatermark so typing is NOT stripped on Replica B.
	typing := json.RawMessage(`{"typing":true}`)
	if !hubA.SetStream(ctx, "ws-1", "session", "s-skew", Peer{
		PeerID: "alice-tab-2", Actor: "alice", DisplayName: "Alice", Focus: typing,
	}, "stream-a2") {
		t.Fatal("SetStream failed")
	}

	snapB := hubB.Snapshot("ws-1", "session", "s-skew")
	if len(snapB) != 1 || string(snapB[0].Focus) != `{"typing":true}` {
		t.Fatalf("expected post-clear typing on new tab preserved on skewed Replica B, got %+v", snapB)
	}
}

func TestStatelessCapEvictionDoesNotCloseOtherActorSubscriber(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 30, 21, 0, 0, 0, time.UTC)
	now := t0
	var mu sync.Mutex
	hub := NewHubWithTiming(nil, time.Minute, time.Hour, func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})
	defer hub.Close()

	// Alice fills MaxTabsPerActor stateless tabs (oldest peerID = "shared-peer").
	for i := range MaxTabsPerActor {
		mu.Lock()
		now = now.Add(time.Second)
		mu.Unlock()
		id := fmt.Sprintf("a-tab-%d", i)
		if i == 0 {
			id = "shared-peer"
		}
		if !hub.Set(ctx, "ws-1", "session", "s-cap", Peer{PeerID: id, Actor: "alice"}) {
			t.Fatalf("Set %s failed", id)
		}
	}

	// Bob opens a subscriber mid-handshake for the same peerId before SetStream.
	bobCh, cancelBob := hub.SubscribeStream("ws-1", "session", "s-cap", "bob", "shared-peer", "bob-stream")
	defer cancelBob()

	// Alice opens one more tab, evicting her oldest stateless tab "shared-peer".
	mu.Lock()
	now = now.Add(time.Second)
	mu.Unlock()
	if !hub.Set(ctx, "ws-1", "session", "s-cap", Peer{PeerID: "a-tab-new", Actor: "alice"}) {
		t.Fatal("Set a-tab-new failed")
	}

	// Bob's subscriber channel must NOT be closed by Alice's eviction.
	select {
	case _, ok := <-bobCh:
		if !ok {
			t.Fatal("Alice's stateless cap eviction closed Bob's racing subscriber")
		}
	default:
	}
}

func TestOlderActionTouchDoesNotRefreshLastSeenWhileSameStampDoes(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 30, 21, 0, 0, 0, time.UTC)
	now := t0
	var mu sync.Mutex
	hub := NewHubWithTiming(nil, time.Minute, time.Hour, func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})
	defer hub.Close()

	typing := json.RawMessage(`{"typing":true}`)
	if !hub.SetStream(ctx, "ws-1", "channel", "ch-1", Peer{
		PeerID: "alice", Actor: "alice", Focus: typing,
	}, "") {
		t.Fatal("SetStream failed")
	}
	curVer := hub.peerVersion("ws-1", "channel", "ch-1", "alice")

	// Advance 45s and deliver a strictly older actionTouch -> must NOT refresh lastSeenAt.
	mu.Lock()
	now = now.Add(45 * time.Second)
	mu.Unlock()
	olderTouch, _ := json.Marshal(Event{
		OriginID: "replica-old", Cluster: "ws-1", Kind: "channel", ResourceUID: "ch-1",
		Action: actionTouch, PeerID: "alice", Actor: "alice", Version: curVer - 10,
		Peer: &Peer{PeerID: "alice", Actor: "alice", Focus: nil},
	})
	hub.handleBusPayload(string(olderTouch))
	if got := hub.Snapshot("ws-1", "channel", "ch-1")[0].LastSeen(); !got.Equal(t0) {
		t.Fatalf("older actionTouch refreshed lastSeenAt: got %v, want %v", got, t0)
	}

	// Same (version, originID) heartbeat touch MUST refresh lastSeenAt.
	sameStampTouch, _ := json.Marshal(Event{
		OriginID: hub.replicaID, Cluster: "ws-1", Kind: "channel", ResourceUID: "ch-1",
		Action: actionTouch, PeerID: "alice", Actor: "alice", Version: curVer,
		Peer: &Peer{PeerID: "alice", Actor: "alice", Focus: typing},
	})
	// Simulate arrival from a sibling replica carrying matching (version, originID).
	hub.mu.Lock()
	p := hub.peers[resourceKey{cluster: "ws-1", kind: "channel", uid: "ch-1"}]["alice"]
	p.originID = "replica-owner"
	hub.peers[resourceKey{cluster: "ws-1", kind: "channel", uid: "ch-1"}]["alice"] = p
	hub.mu.Unlock()
	var ev Event
	_ = json.Unmarshal(sameStampTouch, &ev)
	ev.OriginID = "replica-owner"
	raw, _ := json.Marshal(ev)
	hub.handleBusPayload(string(raw))
	if got := hub.Snapshot("ws-1", "channel", "ch-1")[0].LastSeen(); !got.Equal(now) {
		t.Fatalf("same-stamp actionTouch failed to refresh lastSeenAt: got %v, want %v", got, now)
	}
}

func TestCrossReplicaTouchKeepsLivePeerAcrossAsymmetricReplicaIDsAndBlocksOlderStreamHijack(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 30, 22, 0, 0, 0, time.UTC)
	now := t0
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	bus := newTestBus()
	hubA := NewHubWithTiming(bus, time.Minute, time.Hour, clock)
	defer hubA.Close()
	hubB := NewHubWithTiming(bus, time.Minute, time.Hour, clock)
	defer hubB.Close()
	// Force hubA.replicaID < hubB.replicaID (the failing 50% case before the fix).
	hubA.replicaID = "0000-a"
	hubB.replicaID = "ffff-b"

	if !hubA.SetStream(ctx, "ws-1", "session", "s-asym", Peer{PeerID: "alice-1", Actor: "alice", DisplayName: "Alice"}, "S1") {
		t.Fatal("SetStream on hubA failed")
	}
	// Mutation on higher-replicaID hubB sets existing.originID = "ffff-b".
	if !hubB.Set(ctx, "ws-1", "session", "s-asym", Peer{PeerID: "alice-1", Actor: "alice", DisplayName: "Alice", Focus: json.RawMessage(`{"typing":true}`)}) {
		t.Fatal("Set on hubB failed")
	}

	// Advance 45s and send TouchStream from hubA (publishes with ev.OriginID = "0000-a", same version).
	mu.Lock()
	now = now.Add(45 * time.Second)
	mu.Unlock()
	if !hubA.TouchStream(ctx, "ws-1", "session", "s-asym", "alice-1", "alice", "S1") {
		t.Fatal("TouchStream on hubA failed")
	}
	// Advance another 25s (70s > 60s TTL): hubB must still retain Alice.
	mu.Lock()
	now = now.Add(25 * time.Second)
	mu.Unlock()
	if snap := hubB.Snapshot("ws-1", "session", "s-asym"); len(snap) != 1 || snap[0].PeerID != "alice-1" {
		t.Fatalf("expected live alice-1 kept alive on higher-replicaID hubB, got %+v", snap)
	}

	// Strictly older actionTouch must neither refresh lastSeenAt nor overwrite empty streamID.
	if !hubA.Set(ctx, "ws-1", "session", "s-no-hijack", Peer{PeerID: "bob-1", Actor: "bob"}) {
		t.Fatal("Set bob failed")
	}
	bobStart := hubA.Snapshot("ws-1", "session", "s-no-hijack")[0].LastSeen()
	bobVer := hubA.peerVersion("ws-1", "session", "s-no-hijack", "bob-1")
	mu.Lock()
	now = now.Add(30 * time.Second)
	mu.Unlock()
	staleTouch, _ := json.Marshal(Event{
		OriginID: "zzzz-old", Cluster: "ws-1", Kind: "session", ResourceUID: "s-no-hijack",
		Action: actionTouch, PeerID: "bob-1", Actor: "bob", StreamID: "old-stream", Version: bobVer - 5,
		Peer: &Peer{PeerID: "bob-1", Actor: "bob"},
	})
	hubA.handleBusPayload(string(staleTouch))
	bobSnap := hubA.Snapshot("ws-1", "session", "s-no-hijack")[0]
	if !bobSnap.LastSeen().Equal(bobStart) || bobSnap.streamID != "" {
		t.Fatalf("strictly older actionTouch refreshed lastSeenAt or hijacked streamID: %+v (lastSeen=%v want=%v)", bobSnap, bobSnap.LastSeen(), bobStart)
	}
}

func TestActionRemoveVersionGuardAndStatelessRemoveAdvancesVersion(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 30, 22, 0, 0, 0, time.UTC)
	now := t0
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	bus := newTestBus()
	hubA := NewHubWithTiming(bus, time.Minute, time.Hour, clock)
	defer hubA.Close()
	hubB := NewHubWithTiming(bus, time.Minute, time.Hour, clock)
	defer hubB.Close()

	// Stream S2 is active on hubA at newer version.
	if !hubA.SetStream(ctx, "ws-1", "session", "s-rem", Peer{PeerID: "tab-1", Actor: "alice"}, "S2") {
		t.Fatal("SetStream S2 failed")
	}
	s2Ver := hubA.peerVersion("ws-1", "session", "s-rem", "tab-1")

	// Delayed stateless ActionRemove with older version must NOT delete S2.
	staleRem, _ := json.Marshal(Event{
		OriginID: "other", Cluster: "ws-1", Kind: "session", ResourceUID: "s-rem",
		Action: ActionRemove, PeerID: "tab-1", Actor: "alice", StreamID: "", Version: s2Ver - 10,
	})
	hubA.handleBusPayload(string(staleRem))
	if snap := hubA.Snapshot("ws-1", "session", "s-rem"); len(snap) != 1 || snap[0].streamID != "S2" {
		t.Fatalf("stale stateless ActionRemove deleted newer stream S2: %+v", snap)
	}

	// Simulate lagging hubB still holding older stateless entry for tab-1.
	hubB.mu.Lock()
	hubB.peers[resourceKey{cluster: "ws-1", kind: "session", uid: "s-rem"}] = map[string]Peer{
		"tab-1": {PeerID: "tab-1", Actor: "alice", version: s2Ver - 5, lastSeenAt: t0, UpdatedAt: t0},
	}
	hubB.mu.Unlock()
	mu.Lock()
	now = now.Add(time.Second) // explicit Remove advances past s2Ver
	mu.Unlock()

	chA, cancelA := hubA.Subscribe("ws-1", "session", "s-rem")
	defer cancelA()
	if !hubB.Remove(ctx, "ws-1", "session", "s-rem", "tab-1", "alice") {
		t.Fatal("expected hubB.Remove to remove local lagging entry")
	}
	if snap := hubA.Snapshot("ws-1", "session", "s-rem"); len(snap) != 0 {
		t.Fatalf("explicit Remove from lagging replica failed to delete S2: %+v", snap)
	}
	select {
	case ev := <-chA:
		if ev.Action != ActionRemove || ev.Version < s2Ver {
			t.Fatalf("expected dispatched ActionRemove with version >= %d, got %+v", s2Ver, ev)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for dispatched ActionRemove on hubA")
	}
}
