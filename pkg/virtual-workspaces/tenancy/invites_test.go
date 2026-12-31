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

package tenancy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ktesting "k8s.io/client-go/testing"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/invites"
	"github.com/railgrid/railgrid/pkg/hub/notifications"
)

func testInviteKey() []byte {
	return bytes.Repeat([]byte{9}, 32)
}

func startTestWebhook(t *testing.T) (*notifications.Dispatcher, *[]notifications.Event, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var events []notifications.Event
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ev notifications.Event
		if err := json.NewDecoder(r.Body).Decode(&ev); err == nil {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	d, err := notifications.NewDispatcher(notifications.Config{WebhookURL: srv.URL, WebhookSecret: "test-secret"}, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go d.Run(ctx)
	return d, &events, &mu
}

func callInvite(t *testing.T, h *membershipInvite, ctx context.Context, name string, body any) (*httptest.ResponseRecorder, error) {
	t.Helper()
	handler, err := h.Connect(ctx, name, nil, nil)
	if err != nil {
		return nil, err
	}
	var reader *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", reader)
	handler.ServeHTTP(rec, req)
	return rec, nil
}

func TestMembershipInviteMintResendAndAutoNotify(t *testing.T) {
	e, ms := membershipEnv(t)
	now := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	d, events, mu := startTestWebhook(t)
	key := testInviteKey()
	e.mgr.now = func() time.Time { return now }
	e.mgr.WithInvites("https://console.example.com", func(context.Context) ([]byte, error) { return key, nil }, d)

	sub := &membershipInvite{mgr: e.mgr}

	// Auto-notify fires on direct POST when notify annotation is omitted.
	obj, err := ms.Create(as("alice", "o1"), newMembership("friend@example.com", member, tenancyv1alpha1.InviteAnnotation, "true"), nil, nil)
	wantCode(t, err, 0)
	invitedName := obj.(*tenancyv1alpha1.Membership).Name

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(*events)
		mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	if len(*events) != 1 || (*events)[0].Type != notifications.EventMemberInvited {
		mu.Unlock()
		t.Fatalf("expected 1 member.invited webhook on direct create, got %+v", *events)
	}
	mu.Unlock()

	// Suppressed when tenants.railgrid.ai/notify is "false".
	suppressed := newMembership("quiet@example.com", member)
	suppressed.Annotations = map[string]string{
		tenancyv1alpha1.InviteAnnotation: "true",
		tenancyv1alpha1.NotifyAnnotation: "false",
	}
	quietObj, err := ms.Create(as("alice", "o1"), suppressed, nil, nil)
	wantCode(t, err, 0)
	quietName := quietObj.(*tenancyv1alpha1.Membership).Name
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	if len(*events) != 1 {
		mu.Unlock()
		t.Fatalf("expected notify=false to suppress webhook, got %d events", len(*events))
	}
	mu.Unlock()

	// Non-admin gets 403.
	if _, err := callInvite(t, sub, as("bob", "o1"), invitedName, nil); err == nil {
		t.Fatal("expected 403 for non-admin")
	}

	// Active member gets 409.
	recActive, err := callInvite(t, sub, as("alice", "o1"), "bob", nil)
	wantCode(t, err, 0)
	if recActive.Code != http.StatusConflict {
		t.Fatalf("active member status = %d, want 409", recActive.Code)
	}

	// Admin mints /join/<token> with landing workspace for the pending member.
	e.join(quietName, "o1", "w1", member)
	recMint, err := callInvite(t, sub, as("alice", "o1"), quietName, InviteRequest{Workspace: "w1", Notify: true})
	wantCode(t, err, 0)
	if recMint.Code != http.StatusOK {
		t.Fatalf("mint status = %d body=%s", recMint.Code, recMint.Body.String())
	}
	var resp InviteResponse
	if err := json.Unmarshal(recMint.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.EmailQueued || !strings.HasPrefix(resp.JoinURL, "https://console.example.com/join/") {
		t.Fatalf("unexpected mint response: %+v", resp)
	}
	tok := strings.TrimPrefix(resp.JoinURL, "https://console.example.com/join/")
	payload, expired, err := invites.Verify(key, tok, now)
	if err != nil || expired || payload.Org != "o1" || payload.Workspace != "w1" || payload.User != quietName {
		t.Fatalf("verified token = (%+v, %v, %v)", payload, expired, err)
	}

	// Resend immediately hits 1/min cooldown -> 429 + Retry-After, EVEN with a different workspace!
	rec429, err := callInvite(t, sub, as("alice", "o1"), quietName, InviteRequest{Workspace: "w1", Resend: true})
	wantCode(t, err, 0)
	if rec429.Code != http.StatusTooManyRequests || rec429.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 429 with Retry-After, got code=%d headers=%v", rec429.Code, rec429.Header())
	}
	rec429Bypass, err := callInvite(t, sub, as("alice", "o1"), quietName, InviteRequest{Resend: true})
	wantCode(t, err, 0)
	if rec429Bypass.Code != http.StatusTooManyRequests {
		t.Fatalf("expected workspace-omitted resend to share cooldown (429), got %d", rec429Bypass.Code)
	}

	// Non-member workspace in body is rejected with 400; add-on workspace is rejected with 400.
	recBadWS, err := callInvite(t, sub, as("alice", "o1"), quietName, InviteRequest{Workspace: "w2"})
	wantCode(t, err, 0)
	if recBadWS.Code != http.StatusBadRequest {
		t.Fatalf("non-member workspace status = %d, want 400", recBadWS.Code)
	}
	e.workspace("o1", "addon-dev")
	e.join(quietName, "o1", "addon-dev", member)
	recAddon, err := callInvite(t, sub, as("alice", "o1"), quietName, InviteRequest{Workspace: "addon-dev"})
	wantCode(t, err, 0)
	if recAddon.Code != http.StatusBadRequest {
		t.Fatalf("addon workspace status = %d, want 400", recAddon.Code)
	}

	// After cooldown elapses, resend succeeds and emits event with resend=true.
	now = now.Add(time.Minute + time.Second)
	recResend, err := callInvite(t, sub, as("alice", "o1"), quietName, InviteRequest{Workspace: "w1", Resend: true})
	wantCode(t, err, 0)
	if recResend.Code != http.StatusOK {
		t.Fatalf("resend after cooldown status = %d body=%s", recResend.Code, recResend.Body.String())
	}

	// Personal org refuses invite minting.
	e.org("personal", func(o *tenancyv1alpha1.Organization) { o.Spec.Personal = true })
	e.join("alice", "personal", "", admin)
	recPersonal, err := callInvite(t, sub, as("alice", "personal"), invitedName, nil)
	wantCode(t, err, 0)
	if recPersonal.Code != http.StatusBadRequest {
		t.Fatalf("personal org status = %d, want 400", recPersonal.Code)
	}

	// Unconfigured notifier returns 503 for resend while still allowing link minting.
	e.mgr.notifier = nil
	rec503, err := callInvite(t, sub, as("alice", "o1"), invitedName, InviteRequest{Resend: true})
	wantCode(t, err, 0)
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("resend without notifier status = %d, want 503", rec503.Code)
	}
	recMintOnly, err := callInvite(t, sub, as("alice", "o1"), invitedName, nil)
	wantCode(t, err, 0)
	if recMintOnly.Code != http.StatusOK {
		t.Fatalf("mint without notifier status = %d, want 200", recMintOnly.Code)
	}

	// Key lookup error returns 503 without leaking internal Secret names.
	e.mgr.inviteKey = func(context.Context) ([]byte, error) {
		return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, "railgrid-invite-key")
	}
	recKeyErr, err := callInvite(t, sub, as("alice", "o1"), invitedName, nil)
	wantCode(t, err, 0)
	if recKeyErr.Code != http.StatusServiceUnavailable || strings.Contains(recKeyErr.Body.String(), "railgrid-invite-key") {
		t.Fatalf("key error response = (%d, %s), want 503 without secret name", recKeyErr.Code, recKeyErr.Body.String())
	}
	e.mgr.inviteKey = func(context.Context) ([]byte, error) { return key, nil }

	// Cross-org active user probe returns 404 NotFound (never 409 Conflict).
	recCrossOrg, err := callInvite(t, sub, as("alice", "o1"), "carol", nil)
	wantCode(t, err, 0)
	if recCrossOrg.Code != http.StatusNotFound {
		t.Fatalf("cross-org active user probe status = %d, want 404", recCrossOrg.Code)
	}

	// Workspace-scoped call for an org member not in w1 returns 404 NotFound.
	recWS404, err := callInvite(t, sub, as("alice", "o1:w1"), invitedName, nil)
	wantCode(t, err, 0)
	if recWS404.Code != http.StatusNotFound {
		t.Fatalf("workspace-scoped non-member status = %d, want 404", recWS404.Code)
	}

	// Concurrent resend calls allow at most 1 through and return 429 for the rest.
	e.mgr.notifier = d
	now = now.Add(2 * time.Minute)
	const concurrent = 8
	codes := make(chan int, concurrent)
	var wg sync.WaitGroup
	for range concurrent {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec, callErr := callInvite(t, sub, as("alice", "o1"), quietName, InviteRequest{Resend: true})
			if callErr != nil {
				codes <- 0
				return
			}
			codes <- rec.Code
		}()
	}
	wg.Wait()
	close(codes)
	var okCount, rateCount int
	for c := range codes {
		switch c {
		case http.StatusOK:
			okCount++
		case http.StatusTooManyRequests:
			rateCount++
		default:
			t.Fatalf("unexpected concurrent resend status = %d", c)
		}
	}
	if okCount != 1 || rateCount != concurrent-1 {
		t.Fatalf("concurrent resends: ok=%d 429=%d, want 1/%d", okCount, rateCount, concurrent-1)
	}

	// Fail closed: transient Users().Get error returns 503 rather than treating active user as pending.
	e.client.PrependReactor("get", "users", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("kcp unavailable")
	})
	recUserErr, err := callInvite(t, sub, as("alice", "o1"), invitedName, nil)
	wantCode(t, err, 0)
	if recUserErr.Code != http.StatusServiceUnavailable {
		t.Fatalf("transient Users().Get error status = %d, want 503", recUserErr.Code)
	}
}
