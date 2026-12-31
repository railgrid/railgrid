// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0.

package presence

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	user "k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

func TestStreamHandlerSnapshotLiveEventsTouchAndDisconnect(t *testing.T) {
	var reauthCalls atomic.Int32
	hub := NewHubWithTiming(nil, 150*time.Millisecond, 50*time.Millisecond, nil)
	defer hub.Close()

	var authDenied atomic.Bool
	handler := NewStreamHandler(StreamConfig{
		Hub:               hub,
		Kind:              "workbook",
		Resource:          "workbooks",
		HeartbeatInterval: 40 * time.Millisecond,
		Resolve: func(_ context.Context, _ virtualworkspace.Request, _ user.Info) (ResolveResult, error) {
			return ResolveResult{UID: "wb-uid-1", DisplayName: "Alice Example"}, nil
		},
		Reauthorize: func(_ context.Context, _ virtualworkspace.Request, _ user.Info) error {
			reauthCalls.Add(1)
			if authDenied.Load() {
				return errors.New("revoked")
			}
			return nil
		},
	})

	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(withTestIdentity(r.Context(), "cluster-1", "workbooks", "budget", &user.DefaultInfo{Name: "alice@example.com"})))
	}))
	defer srv.Close()

	httpReq, _ := http.NewRequestWithContext(reqCtx, http.MethodPost, srv.URL, strings.NewReader(`{"input":{"peerId":"peer-alice","color":"#2563eb","focus":{"sheetId":"sheet-1","range":"A1"}}}`))
	resp, err := srv.Client().Do(httpReq)
	if err != nil {
		t.Fatalf("open presence-stream: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected response status=%d ct=%s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	lines := make(chan string, 32)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()

	waitForLine := func(substr string) string {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					t.Fatalf("stream closed before receiving %q", substr)
				}
				if strings.Contains(line, substr) {
					return line
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %q", substr)
			}
		}
	}

	snapLine := waitForLine(`"peers":`)
	if !strings.Contains(snapLine, `"peerId":"peer-alice"`) || !strings.Contains(snapLine, `"displayName":"Alice Example"`) || !strings.Contains(snapLine, `"serverTime":"`) {
		t.Fatalf("unexpected snapshot payload: %s", snapLine)
	}

	// Initial self-registration upsert must NOT be echoed redundantly after snapshot.
	select {
	case extra := <-lines:
		if strings.Contains(extra, `"peer-alice"`) {
			t.Fatalf("unexpected duplicate initial self-upsert after snapshot: %s", extra)
		}
	case <-time.After(60 * time.Millisecond):
	}

	// Keepalive pings keep peer alive past 150ms TTL.
	time.Sleep(160 * time.Millisecond)
	if snap := hub.Snapshot("cluster-1", "workbook", "wb-uid-1"); len(snap) != 1 {
		t.Fatalf("expected connected idle peer to stay alive past TTL via heartbeat Touch, got %+v", snap)
	}
	if reauthCalls.Load() < 1 {
		t.Fatalf("expected periodic Reauthorize call on heartbeat, got %d", reauthCalls.Load())
	}

	if got := CallerDisplayName(&user.DefaultInfo{Name: "railgrid:bob@example.com"}); got != "bob@example.com" {
		t.Fatalf("CallerDisplayName(railgrid:bob@example.com) = %q, want bob@example.com", got)
	}
	if got := CallerDisplayName(&user.DefaultInfo{
		Name:  "railgrid:alice@example.com",
		Extra: map[string][]string{virtualworkspace.ExtraDisplayName: {"Alice Canonical"}, "name": {"Legacy Name"}},
	}); got != "Alice Canonical" {
		t.Fatalf("CallerDisplayName(canonical extra) = %q, want Alice Canonical", got)
	}

	// Remote collaborator joins -> streamed as presence event.
	hub.Set(context.Background(), "cluster-1", "workbook", "wb-uid-1", Peer{
		PeerID:      "peer-bob",
		Actor:       "bob@example.com",
		DisplayName: "Bob",
		Color:       "#7c3aed",
		Focus:       json.RawMessage(`{"sheetId":"sheet-2","range":"C3"}`),
	})
	evLine := waitForLine(`"peerId":"peer-bob"`)
	if !strings.Contains(evLine, `"action":"upsert"`) {
		t.Fatalf("unexpected presence upsert line: %s", evLine)
	}

	// Conflict check: another caller attempting to open presence-stream with an already-owned peerId gets 409 without evicting alice.
	conflictReq, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(`{"input":{"peerId":"peer-alice","color":"#dc2626"}}`))
	conflictHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(withTestIdentity(r.Context(), "cluster-1", "workbooks", "budget", &user.DefaultInfo{Name: "mallory@example.com"})))
	})
	conflictRec := httptest.NewRecorder()
	conflictHandler.ServeHTTP(conflictRec, conflictReq)
	if conflictRec.Code != http.StatusConflict || !strings.Contains(conflictRec.Body.String(), `"peer_id_conflict"`) {
		t.Fatalf("expected 409 peer_id_conflict for hijacked peerId, got status=%d body=%s", conflictRec.Code, conflictRec.Body.String())
	}

	// Disconnecting the client removes peer-alice via defer.
	cancelReq()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap := hub.Snapshot("cluster-1", "workbook", "wb-uid-1")
		foundAlice := false
		for _, p := range snap {
			if p.PeerID == "peer-alice" {
				foundAlice = true
			}
		}
		if !foundAlice {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("peer-alice was not removed on stream disconnect")
}

func withTestIdentity(ctx context.Context, cluster, resource, name string, caller user.Info) context.Context {
	ctx = genericapirequest.WithUser(ctx, caller)
	ctx = virtualworkspace.WithRequest(ctx, virtualworkspace.Request{
		Cluster:  cluster,
		Resource: resource,
		Name:     name,
		Verb:     "presence-stream",
	})
	return ctx
}

func TestStreamHandlerReconnectRaceAndLongPeerIDSuppression(t *testing.T) {
	hub := NewHubWithTiming(nil, time.Minute, time.Minute, nil)
	defer hub.Close()

	handler := NewStreamHandler(StreamConfig{
		Hub:               hub,
		Kind:              "workbook",
		Resource:          "workbooks",
		HeartbeatInterval: time.Hour,
		Resolve: func(_ context.Context, _ virtualworkspace.Request, _ user.Info) (ResolveResult, error) {
			return ResolveResult{UID: "wb-uid-2", DisplayName: "Alice"}, nil
		},
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(withTestIdentity(r.Context(), "cluster-1", "workbooks", "budget", &user.DefaultInfo{Name: "alice@example.com"})))
	}))
	defer srv.Close()

	longPeerID := strings.Repeat("p", MaxPeerIDLen+16)
	normalizedPeerID := longPeerID[:MaxPeerIDLen]

	ctx1, cancel1 := context.WithCancel(context.Background())
	req1, _ := http.NewRequestWithContext(ctx1, http.MethodPost, srv.URL, strings.NewReader(`{"input":{"peerId":"`+longPeerID+`"}}`))
	resp1, err := srv.Client().Do(req1)
	if err != nil {
		t.Fatalf("open stream 1: %v", err)
	}
	defer func() { _ = resp1.Body.Close() }()

	lines1 := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(resp1.Body)
		for sc.Scan() {
			lines1 <- sc.Text()
		}
		close(lines1)
	}()

	var snap1 string
	for line := range lines1 {
		if strings.Contains(line, `"peers":`) {
			snap1 = line
			break
		}
	}
	if !strings.Contains(snap1, `"peerId":"`+normalizedPeerID+`"`) {
		t.Fatalf("expected truncated peerId in snapshot, got %s", snap1)
	}
	// Long peerID normalization must still suppress the duplicate initial self-upsert.
	select {
	case extra := <-lines1:
		if strings.Contains(extra, normalizedPeerID) {
			t.Fatalf("unexpected self-upsert echo for >MaxPeerIDLen peerId: %s", extra)
		}
	case <-time.After(50 * time.Millisecond):
	}

	// Open overlapping reconnect stream 2 with the same peerId before stream 1 cancels.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	req2, _ := http.NewRequestWithContext(ctx2, http.MethodPost, srv.URL, strings.NewReader(`{"input":{"peerId":"`+longPeerID+`"}}`))
	resp2, err := srv.Client().Do(req2)
	if err != nil {
		t.Fatalf("open stream 2: %v", err)
	}
	defer func() { _ = resp2.Body.Close() }()

	sc2 := bufio.NewScanner(resp2.Body)
	for sc2.Scan() {
		if strings.Contains(sc2.Text(), `"peers":`) {
			break
		}
	}

	// Closing stream 1 must NOT evict stream 2's peer.
	cancel1()
	time.Sleep(80 * time.Millisecond)
	snap := hub.Snapshot("cluster-1", "workbook", "wb-uid-2")
	if len(snap) != 1 || snap[0].PeerID != normalizedPeerID {
		t.Fatalf("expected stream 2 peer preserved when superseded stream 1 closed, got %+v", snap)
	}

	// Closing stream 2 removes the peer.
	cancel2()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(hub.Snapshot("cluster-1", "workbook", "wb-uid-2")) == 0 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("expected peer removed once stream 2 closed")
}

func TestStreamHandlerReauthorizeClosesStream(t *testing.T) {
	hub := NewHubWithTiming(nil, time.Minute, time.Minute, nil)
	defer hub.Close()

	handler := NewStreamHandler(StreamConfig{
		Hub:               hub,
		Kind:              "session",
		Resource:          "agents",
		HeartbeatInterval: 20 * time.Millisecond,
		Resolve: func(_ context.Context, _ virtualworkspace.Request, _ user.Info) (ResolveResult, error) {
			return ResolveResult{UID: "sess-revoked", DisplayName: "Alice"}, nil
		},
		Reauthorize: func(_ context.Context, _ virtualworkspace.Request, _ user.Info) error {
			return errors.New("access revoked")
		},
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(withTestIdentity(r.Context(), "cluster-1", "agents", "helper", &user.DefaultInfo{Name: "alice"})))
	}))
	defer srv.Close()

	resp, err := srv.Client().Post(srv.URL, "application/json", strings.NewReader(`{"peerId":"p-1"}`))
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	done := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
		}
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("expected stream to close when Reauthorize fails")
	}
	if snap := hub.Snapshot("cluster-1", "session", "sess-revoked"); len(snap) != 0 {
		t.Fatalf("expected peer removed after Reauthorize close, got %+v", snap)
	}
}

func TestStreamHandlerOpenRequestAndSessionID(t *testing.T) {
	hub := NewHubWithTiming(nil, time.Minute, time.Minute, nil)
	defer hub.Close()

	var (
		gotResolveSession string
		gotReauthSession  string
	)
	handler := NewStreamHandler(StreamConfig{
		Hub:               hub,
		Kind:              "session",
		Resource:          "agents",
		HeartbeatInterval: 20 * time.Millisecond,
		Resolve: func(ctx context.Context, _ virtualworkspace.Request, _ user.Info) (ResolveResult, error) {
			open, ok := OpenRequestFrom(ctx)
			if !ok {
				return ResolveResult{Status: http.StatusInternalServerError, Code: "ctx_missing", Message: "OpenRequestFrom missing"}, errors.New("missing")
			}
			gotResolveSession = open.SessionID
			if open.SessionID == "" {
				return ResolveResult{Status: http.StatusBadRequest, Code: "invalid_request", Message: "sessionId is required"}, errors.New("missing sessionId")
			}
			return ResolveResult{UID: "uid-" + open.SessionID, DisplayName: "Alice"}, nil
		},
		Reauthorize: func(ctx context.Context, _ virtualworkspace.Request, _ user.Info) error {
			if open, ok := OpenRequestFrom(ctx); ok {
				gotReauthSession = open.SessionID
			}
			return errors.New("stop")
		},
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(withTestIdentity(r.Context(), "cluster-1", "agents", "helper", &user.DefaultInfo{Name: "alice"})))
	}))
	defer srv.Close()

	// Case 1: enveloped JSON body carrying sessionId.
	resp, err := srv.Client().Post(srv.URL, "application/json", strings.NewReader(`{"input":{"peerId":"p-1","sessionId":"sess-body"}}`))
	if err != nil {
		t.Fatalf("open stream (body): %v", err)
	}
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
	}
	_ = resp.Body.Close()
	if gotResolveSession != "sess-body" || gotReauthSession != "sess-body" {
		t.Fatalf("body case mismatch: resolve=%q reauth=%q", gotResolveSession, gotReauthSession)
	}

	// Case 2: query param fallback (?sessionId=) when omitted from body.
	gotResolveSession, gotReauthSession = "", ""
	resp2, err := srv.Client().Post(srv.URL+"?sessionId=sess-query", "application/json", strings.NewReader(`{"peerId":"p-2"}`))
	if err != nil {
		t.Fatalf("open stream (query): %v", err)
	}
	sc2 := bufio.NewScanner(resp2.Body)
	for sc2.Scan() {
	}
	_ = resp2.Body.Close()
	if gotResolveSession != "sess-query" || gotReauthSession != "sess-query" {
		t.Fatalf("query fallback mismatch: resolve=%q reauth=%q", gotResolveSession, gotReauthSession)
	}

	// Case 3: query param fallback (?sessionID=) casing.
	gotResolveSession, gotReauthSession = "", ""
	resp3, err := srv.Client().Post(srv.URL+"?sessionID=sess-upper", "application/json", strings.NewReader(`{"peerId":"p-3"}`))
	if err != nil {
		t.Fatalf("open stream (query upper): %v", err)
	}
	sc3 := bufio.NewScanner(resp3.Body)
	for sc3.Scan() {
	}
	_ = resp3.Body.Close()
	if gotResolveSession != "sess-upper" || gotReauthSession != "sess-upper" {
		t.Fatalf("query upper fallback mismatch: resolve=%q reauth=%q", gotResolveSession, gotReauthSession)
	}

	// DecodeUpdateInput unwraps {"input": ...} envelopes directly.
	in, err := DecodeUpdateInput(json.RawMessage(`{"input":{"peerId":"p-env","sessionID":"sess-env"}}`))
	if err != nil || in.PeerID != "p-env" || in.SessionID != "sess-env" {
		t.Fatalf("DecodeUpdateInput(envelope) = (%+v, %v), want p-env/sess-env", in, err)
	}
}

func TestStreamHandlerReauthorizeRunsBeforePingAndTouchWithTimeout(t *testing.T) {
	hub := NewHubWithTiming(nil, time.Minute, time.Minute, nil)
	defer hub.Close()

	var (
		hasDeadline  atomic.Bool
		shutdownSeen atomic.Bool
		reauthHit    = make(chan struct{}, 1)
	)
	shutdownCtx, cancelShutdown := context.WithCancel(context.Background())
	defer cancelShutdown()

	handler := NewStreamHandler(StreamConfig{
		Hub:               hub,
		Kind:              "session",
		Resource:          "agents",
		HeartbeatInterval: 20 * time.Millisecond,
		ShutdownCtx:       shutdownCtx,
		Resolve: func(_ context.Context, _ virtualworkspace.Request, _ user.Info) (ResolveResult, error) {
			return ResolveResult{UID: "sess-reauth-order", DisplayName: "Alice"}, nil
		},
		Reauthorize: func(ctx context.Context, _ virtualworkspace.Request, _ user.Info) error {
			if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= streamReauthTimeout+time.Second {
				hasDeadline.Store(true)
			}
			select {
			case reauthHit <- struct{}{}:
			default:
			}
			// Wait briefly for shutdown cancellation to verify ShutdownCtx propagates into Reauthorize.
			select {
			case <-ctx.Done():
				shutdownSeen.Store(true)
				return ctx.Err()
			case <-time.After(time.Second):
				return errors.New("shutdown context did not cancel reauthorize")
			}
		},
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(withTestIdentity(r.Context(), "cluster-1", "agents", "helper", &user.DefaultInfo{Name: "alice"})))
	}))
	defer srv.Close()

	resp, err := srv.Client().Post(srv.URL, "application/json", strings.NewReader(`{"peerId":"p-order"}`))
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	pingCount := atomic.Int32{}
	var updatedBeforeThird time.Time
	done := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			line := sc.Text()
			if line == ": ping" {
				n := pingCount.Add(1)
				if n == streamAuthCheckEvery-1 {
					if snap := hub.Snapshot("cluster-1", "session", "sess-reauth-order"); len(snap) == 1 {
						updatedBeforeThird = snap[0].UpdatedAt
					}
				}
			}
		}
		close(done)
	}()

	select {
	case <-reauthHit:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Reauthorize tick")
	}
	// Cancel ShutdownCtx while Reauthorize is blocked.
	cancelShutdown()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stream did not exit after Reauthorize cancellation")
	}
	if !hasDeadline.Load() {
		t.Fatal("expected Reauthorize context to carry bounded deadline")
	}
	if !shutdownSeen.Load() {
		t.Fatal("expected ShutdownCtx cancellation to cancel Reauthorize context")
	}
	if pingCount.Load() >= streamAuthCheckEvery {
		t.Fatalf("expected Reauthorize failure on tick %d to suppress ping, got %d pings", streamAuthCheckEvery, pingCount.Load())
	}
	if !updatedBeforeThird.IsZero() && len(hub.Snapshot("cluster-1", "session", "sess-reauth-order")) != 0 {
		t.Fatal("expected peer removed after failed Reauthorize")
	}
}

func TestStreamHandlerBodyValidationAndPeerIDBeforeResolve(t *testing.T) {
	hub := NewHubWithTiming(nil, time.Minute, time.Minute, nil)
	defer hub.Close()

	var resolveCalls atomic.Int32
	handler := NewStreamHandler(StreamConfig{
		Hub:      hub,
		Kind:     "session",
		Resource: "agents",
		Resolve: func(_ context.Context, _ virtualworkspace.Request, _ user.Info) (ResolveResult, error) {
			resolveCalls.Add(1)
			return ResolveResult{UID: "sess-1", DisplayName: "Alice"}, nil
		},
	})
	serve := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/presence-stream", strings.NewReader(body))
		req = req.WithContext(withTestIdentity(req.Context(), "cluster-1", "agents", "helper", &user.DefaultInfo{Name: "alice"}))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Oversized (>16 KiB) body -> 413 request_too_large.
	if rec := serve(`{"peerId":"p1","pad":"` + strings.Repeat("a", maxStreamRequestBytes) + `"}`); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body = %d %s, want 413", rec.Code, rec.Body.String())
	}
	// Malformed JSON -> 400 invalid_request.
	if rec := serve(`{"peerId":`); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed json = %d %s, want 400", rec.Code, rec.Body.String())
	}
	// Missing peerId -> 400 WITHOUT calling Resolve.
	if rec := serve(`{"sessionId":"sess-1"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing peerId = %d %s, want 400", rec.Code, rec.Body.String())
	}
	if got := resolveCalls.Load(); got != 0 {
		t.Fatalf("expected Resolve not called on invalid/missing peerId, got %d calls", got)
	}
}

func TestStreamHandlerClosesEvictedAndSupersededZombieStreams(t *testing.T) {
	hub := NewHubWithTiming(nil, time.Minute, time.Minute, nil)
	defer hub.Close()

	handler := NewStreamHandler(StreamConfig{
		Hub:               hub,
		Kind:              "session",
		Resource:          "agents",
		HeartbeatInterval: time.Hour,
		Resolve: func(_ context.Context, _ virtualworkspace.Request, _ user.Info) (ResolveResult, error) {
			return ResolveResult{UID: "sess-zombie", DisplayName: "Alice"}, nil
		},
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(withTestIdentity(r.Context(), "cluster-1", "agents", "helper", &user.DefaultInfo{Name: "alice"})))
	}))
	defer srv.Close()

	openStream := func(peerID string) (done <-chan struct{}, cancel func()) {
		ctx, cancelFn := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader(`{"peerId":"`+peerID+`"}`))
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("open stream %s: %v", peerID, err)
		}
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if strings.Contains(sc.Text(), `"peers":`) {
				break
			}
		}
		ch := make(chan struct{})
		go func() {
			for sc.Scan() {
			}
			_ = resp.Body.Close()
			close(ch)
		}()
		return ch, cancelFn
	}

	// Open MaxTabsPerActor + 1 distinct tabs; Tab 0's SSE stream must close promptly.
	dones := make([]<-chan struct{}, 0, MaxTabsPerActor+1)
	cancels := make([]func(), 0, MaxTabsPerActor+1)
	for i := range MaxTabsPerActor + 1 {
		d, c := openStream("tab-" + string(rune('a'+i)))
		dones = append(dones, d)
		cancels = append(cancels, c)
	}
	defer func() {
		for _, c := range cancels {
			c()
		}
	}()
	select {
	case <-dones[0]:
	case <-time.After(2 * time.Second):
		t.Fatal("evicted tab-a SSE stream remained open as a zombie")
	}

	// Reconnecting with the same peerId must close the superseded stream promptly.
	dOld, cOld := openStream("same-peer")
	defer cOld()
	dNew, cNew := openStream("same-peer")
	defer cNew()
	select {
	case <-dOld:
	case <-time.After(2 * time.Second):
		t.Fatal("superseded same-peer SSE stream remained open as a zombie")
	}
	select {
	case <-dNew:
		t.Fatal("newer same-peer SSE stream should stay open")
	case <-time.After(60 * time.Millisecond):
	}
}

func TestStreamHandlerExpiredReconnectDoesNotSelfTerminate(t *testing.T) {
	t0 := time.Date(2026, 12, 30, 21, 0, 0, 0, time.UTC)
	now := t0
	var mu sync.Mutex
	hub := NewHubWithTiming(nil, time.Minute, time.Hour, func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})
	defer hub.Close()

	// Seed an expired peer that has NOT been swept yet.
	if !hub.SetStream(context.Background(), "cluster-1", "session", "sess-exp", Peer{
		PeerID: "tab-exp", Actor: "alice", DisplayName: "Alice",
	}, "stale-stream") {
		t.Fatal("seed SetStream failed")
	}
	mu.Lock()
	now = now.Add(2 * time.Minute)
	mu.Unlock()

	handler := NewStreamHandler(StreamConfig{
		Hub:               hub,
		Kind:              "session",
		Resource:          "agents",
		HeartbeatInterval: time.Hour,
		Resolve: func(_ context.Context, _ virtualworkspace.Request, _ user.Info) (ResolveResult, error) {
			return ResolveResult{UID: "sess-exp", DisplayName: "Alice"}, nil
		},
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(withTestIdentity(r.Context(), "cluster-1", "agents", "helper", &user.DefaultInfo{Name: "alice"})))
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader(`{"peerId":"tab-exp"}`))
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("open reconnect stream: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if strings.Contains(sc.Text(), `"peers":`) {
			break
		}
	}
	done := make(chan struct{})
	go func() {
		for sc.Scan() {
		}
		close(done)
	}()

	// Stream must stay open and keep tab-exp registered.
	select {
	case <-done:
		t.Fatal("reconnecting expired peerId self-terminated its new SSE stream")
	case <-time.After(80 * time.Millisecond):
	}
	if snap := hub.Snapshot("cluster-1", "session", "sess-exp"); len(snap) != 1 || snap[0].PeerID != "tab-exp" {
		t.Fatalf("expected tab-exp registered, got %+v", snap)
	}
}

func TestStreamHandlerIgnoresOlderPreRegistrationEventsAndExitsOnCurrentRemove(t *testing.T) {
	t0 := time.Date(2026, 12, 30, 21, 0, 0, 0, time.UTC)
	hub := NewHubWithTiming(nil, time.Minute, time.Hour, func() time.Time { return t0 })
	defer hub.Close()

	handler := NewStreamHandler(StreamConfig{
		Hub:               hub,
		Kind:              "session",
		Resource:          "agents",
		HeartbeatInterval: time.Hour,
		Resolve: func(_ context.Context, _ virtualworkspace.Request, _ user.Info) (ResolveResult, error) {
			return ResolveResult{UID: "sess-prereg", DisplayName: "Alice"}, nil
		},
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(withTestIdentity(r.Context(), "cluster-1", "agents", "helper", &user.DefaultInfo{Name: "alice"})))
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader(`{"peerId":"tab-1"}`))
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if strings.Contains(sc.Text(), `"peers":`) {
			break
		}
	}
	done := make(chan struct{})
	var sawBogusRemove atomic.Bool
	go func() {
		for sc.Scan() {
			if strings.Contains(sc.Text(), `"action":"remove"`) {
				sawBogusRemove.Store(true)
			}
		}
		close(done)
	}()

	curVer := hub.peerVersion("cluster-1", "session", "sess-prereg", "tab-1")
	hub.dispatchLocal(Event{
		Cluster: "cluster-1", Kind: "session", ResourceUID: "sess-prereg",
		Action: ActionUpsert, PeerID: "tab-1", Actor: "alice", StreamID: "old-stream", Version: curVer - 1,
		Peer: &Peer{PeerID: "tab-1", Actor: "alice"},
	})
	hub.dispatchLocal(Event{
		Cluster: "cluster-1", Kind: "session", ResourceUID: "sess-prereg",
		Action: ActionRemove, PeerID: "tab-1", Actor: "alice", StreamID: "", Version: curVer - 1,
	})
	// Non-matching StreamID remove at Version >= curVer must be dropped (not emitted or close S1).
	hub.dispatchLocal(Event{
		Cluster: "cluster-1", Kind: "session", ResourceUID: "sess-prereg",
		Action: ActionRemove, PeerID: "tab-1", Actor: "alice", StreamID: "old-stream", Version: curVer,
	})
	select {
	case <-done:
		t.Fatal("older pre-registration or non-matching-stream remove terminated new stream")
	case <-time.After(60 * time.Millisecond):
	}
	if sawBogusRemove.Load() {
		t.Fatal("non-matching-stream remove emitted a bogus remove frame for live peerId")
	}

	// Explicit remove at current version MUST terminate the stream.
	hub.Remove(context.Background(), "cluster-1", "session", "sess-prereg", "tab-1", "alice")
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("explicit Remove at current version did not terminate stream")
	}
}
