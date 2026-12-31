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

package notifications

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestConfigValidate(t *testing.T) {
	cases := []struct {
		name    string
		cfg     Config
		wantErr bool
	}{
		{"disabled", Config{}, false},
		{"secret file without url", Config{WebhookSecretFile: "/tmp/s"}, true},
		{"secret env without url", Config{WebhookSecret: "abc"}, true},
		{"url without secret", Config{WebhookURL: "https://notify.example.com/hook"}, true},
		{"bad scheme", Config{WebhookURL: "ftp://notify.example.com/hook", WebhookSecret: "s"}, true},
		{"empty hostname", Config{WebhookURL: "https://:8080/hook", WebhookSecret: "s"}, true},
		{"userinfo forbidden", Config{WebhookURL: "https://user:pass@notify.example.com/hook", WebhookSecret: "s"}, true},
		{"fragment forbidden", Config{WebhookURL: "https://notify.example.com/hook#frag", WebhookSecret: "s"}, true},
		{"whitespace forbidden", Config{WebhookURL: "https://notify.example.com/ hook", WebhookSecret: "s"}, true},
		{"valid with inline secret", Config{WebhookURL: "https://notify.example.com/hooks/railgrid", WebhookSecret: "super-secret"}, false},
		{"valid with secret file", Config{WebhookURL: "http://127.0.0.1:8080/hook", WebhookSecretFile: "/etc/secret"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if (err != nil) != tc.wantErr {
				t.Fatalf("Validate() err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestDispatcherDeliversSignedEvent(t *testing.T) {
	secretDir := t.TempDir()
	secretFile := filepath.Join(secretDir, "secret")
	if err := os.WriteFile(secretFile, []byte("whsec_test_123\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	delivered := make(chan struct{}, 1)
	var gotSig, gotEvent, gotDelivery string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get(HeaderSignature)
		gotEvent = r.Header.Get(HeaderEvent)
		gotDelivery = r.Header.Get(HeaderDelivery)
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusAccepted)
		delivered <- struct{}{}
	}))
	defer srv.Close()

	d, err := NewDispatcher(Config{WebhookURL: srv.URL, WebhookSecretFile: secretFile}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	fixed := time.Unix(1_700_000_123, 0).UTC()
	d.now = func() time.Time { return fixed }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go d.Run(ctx)

	if !d.Emit(Event{
		ID:   "evt-1",
		Type: EventMemberInvited,
		Data: MemberInvitedData{
			Email:        "friend@example.com",
			Role:         "member",
			Organization: NamedRef{UUID: "org-1", Name: "Acme"},
			InvitedBy:    ActorRef{Name: "Alice", Email: "alice@example.com"},
			JoinURL:      "https://console.example.com/join/tok",
			ExpiresAt:    fixed.Add(7 * 24 * time.Hour),
			Resend:       false,
		},
	}) {
		t.Fatal("expected Emit to succeed")
	}

	select {
	case <-delivered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for webhook delivery")
	}

	if gotEvent != EventMemberInvited || gotDelivery != "evt-1" {
		t.Fatalf("headers: event=%q delivery=%q", gotEvent, gotDelivery)
	}
	wantSig := Sign([]byte("whsec_test_123"), fixed.Unix(), gotBody)
	if gotSig != wantSig || !strings.HasPrefix(gotSig, "t="+strconv.FormatInt(fixed.Unix(), 10)+",v1=") {
		t.Fatalf("signature = %q, want %q", gotSig, wantSig)
	}
	var env Event
	if err := json.Unmarshal(gotBody, &env); err != nil {
		t.Fatalf("invalid json body: %v", err)
	}
	if env.ID != "evt-1" || env.Type != EventMemberInvited {
		t.Fatalf("unexpected envelope: %+v", env)
	}
}

func TestDispatcherRetryAndNonRetryBehavior(t *testing.T) {
	var attempts atomic.Int32
	done := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		done <- struct{}{}
	}))
	defer srv.Close()

	d, err := NewDispatcher(Config{WebhookURL: srv.URL, WebhookSecret: "sec"}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	d.backoff = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go d.Run(ctx)

	d.Emit(Event{Type: EventMemberInvited, Data: map[string]string{"a": "b"}})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for retry delivery")
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}

	// 400 Bad Request must not be retried.
	var badAttempts atomic.Int32
	badDone := make(chan struct{}, 1)
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		badAttempts.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		badDone <- struct{}{}
	}))
	defer badSrv.Close()

	d2, err := NewDispatcher(Config{WebhookURL: badSrv.URL, WebhookSecret: "sec"}, badSrv.Client())
	if err != nil {
		t.Fatal(err)
	}
	d2.backoff = []time.Duration{5 * time.Millisecond}
	d2.deliver(ctx, Event{ID: "bad", Type: EventMemberInvited})
	<-badDone
	if badAttempts.Load() != 1 {
		t.Fatalf("400 attempts = %d, want 1", badAttempts.Load())
	}
}

func TestDispatcherQueueFullDropsWithoutBlockingAndNilSafe(t *testing.T) {
	var nilDispatcher *Dispatcher
	if nilDispatcher.Enabled() || nilDispatcher.Emit(Event{Type: EventMemberInvited}) {
		t.Fatal("nil dispatcher must report disabled and drop Emit")
	}

	d, err := NewDispatcher(Config{WebhookURL: "https://notify.example.com/hook", WebhookSecret: "sec"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for range queueSize {
		if !d.Emit(Event{Type: EventMemberInvited}) {
			t.Fatal("expected queue to accept event before full")
		}
	}
	if d.Emit(Event{Type: EventMemberInvited}) {
		t.Fatal("expected Emit to return false when queue is full")
	}
}

func TestConfigSanitizedURLAndNoRedirectsAndDrain(t *testing.T) {
	cfg := Config{WebhookURL: "https://user:pass@notify.example.com/hook?token=supersecret#frag"}
	if got := cfg.SanitizedURL(); got != "https://notify.example.com/hook" {
		t.Fatalf("SanitizedURL = %q, want userinfo/query/fragment stripped", got)
	}
	if err := ValidateWebhookURL("https://user:pass@notify.example.com/hook?token=secret"); err == nil || strings.Contains(err.Error(), "pass") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("expected ValidateWebhookURL to reject userinfo without echoing secrets, got %v", err)
	}

	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redirector.Close()

	d, err := NewDispatcher(Config{WebhookURL: redirector.URL, WebhookSecret: "sec"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	retryable, err := d.postOnce(context.Background(), Event{ID: "r1", Type: EventMemberInvited}, []byte(`{}`))
	if err == nil || retryable || targetHits.Load() != 0 {
		t.Fatalf("expected 307 redirect to fail without following, got retryable=%v err=%v targetHits=%d", retryable, err, targetHits.Load())
	}

	var drained atomic.Int32
	drainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		drained.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer drainSrv.Close()

	d2, err := NewDispatcher(Config{WebhookURL: drainSrv.URL, WebhookSecret: "sec"}, drainSrv.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	d2.Emit(Event{ID: "drain-1", Type: EventMemberInvited})
	cancel()
	d2.Run(ctx)
	if drained.Load() != 1 {
		t.Fatalf("expected queued event to drain on shutdown, drained=%d", drained.Load())
	}
}
