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

package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace/vwtest"
)

// enable-inbound persists the intent (spec.receive) and calls nobody: the
// Channel reconciler registers the webhook.
func TestEnableInboundOnlyAsks(t *testing.T) {
	called := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called++
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer api.Close()
	previous := channels.TelegramAPI
	channels.TelegramAPI = api.URL
	defer func() { channels.TelegramAPI = previous }()

	ch := &agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "tg"},
		Spec: agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42", SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "tg"}}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "tg", Namespace: agentsv1alpha1.SecretNamespace},
		Data: map[string][]byte{agentsv1alpha1.SecretKeyToken: []byte("bot")}}
	f := newFixture(ch, secret)
	f.server.opts.PublicURL, f.server.opts.Key = "https://agents.example", []byte("k")
	w := f.call(t, http.MethodPost, "channels", "tg", "enable-inbound", "", `{}`)
	var out enableInboundResponse
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != http.StatusOK || out.WebhookURL == "" || out.Registered || out.Note == "" {
		t.Fatalf("enable-inbound: %d %s", w.Code, w.Body)
	}
	var got agentsv1alpha1.Channel
	_ = f.client.Get(context.Background(), client.ObjectKey{Name: "tg"}, &got)
	if !got.Spec.Receive || got.Status.InboundRegistered != "" {
		t.Errorf("channel = %+v / %+v; want spec.receive and nothing registered", got.Spec, got.Status)
	}
	if called != 0 {
		t.Errorf("the verb called Telegram %d times", called)
	}
}

func TestChannelSpecAllowsTarget(t *testing.T) {
	cases := []struct {
		name   string
		spec   agentsv1alpha1.ChannelSpec
		target string
		want   bool
	}{
		{
			name:   "empty target always allowed for backward compatibility",
			spec:   agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42"},
			target: "",
			want:   true,
		},
		{
			name:   "exact match with default target allowed without allowlists",
			spec:   agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42"},
			target: "42",
			want:   true,
		},
		{
			name:   "disallowed override denied on telegram",
			spec:   agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42"},
			target: "99",
			want:   false,
		},
		{
			name:   "allowedRecipients exact match allowed",
			spec:   agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42", AllowedRecipients: []string{"-100999", "77"}},
			target: "-100999",
			want:   true,
		},
		{
			name:   "allowedDomains ignored on non-smtp channels",
			spec:   agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42", AllowedDomains: []string{"example.com"}},
			target: "alice@example.com",
			want:   false,
		},
		{
			name:   "smtp allowedDomains case-insensitive match",
			spec:   agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelSMTP, Target: "ops@example.com", AllowedDomains: []string{"Example.Com"}},
			target: "alice@EXAMPLE.COM",
			want:   true,
		},
		{
			name:   "smtp allowedDomains rejects different domain",
			spec:   agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelSMTP, Target: "ops@example.com", AllowedDomains: []string{"example.com"}},
			target: "alice@evil.com",
			want:   false,
		},
		{
			name:   "smtp allowedDomains rejects subdomain and suffix spoofing",
			spec:   agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelSMTP, Target: "ops@example.com", AllowedDomains: []string{"example.com"}},
			target: "alice@sub.example.com",
			want:   false,
		},
		{
			name:   "smtp allowedDomains rejects notexample.com",
			spec:   agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelSMTP, Target: "ops@example.com", AllowedDomains: []string{"example.com"}},
			target: "alice@notexample.com",
			want:   false,
		},
		{
			name:   "smtp allowedDomains rejects display name and angle brackets",
			spec:   agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelSMTP, Target: "ops@example.com", AllowedDomains: []string{"example.com"}},
			target: "Alice <alice@example.com>",
			want:   false,
		},
		{
			name:   "smtp allowedDomains rejects multiple addresses",
			spec:   agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelSMTP, Target: "ops@example.com", AllowedDomains: []string{"example.com"}},
			target: "alice@example.com, evil@attacker.com",
			want:   false,
		},
		{
			name:   "smtp allowedDomains rejects control characters",
			spec:   agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelSMTP, Target: "ops@example.com", AllowedDomains: []string{"example.com"}},
			target: "alice@example.com\r\nBcc: evil@attacker.com",
			want:   false,
		},
		{
			name:   "smtp allowedRecipients exact match allowed outside allowedDomains",
			spec:   agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelSMTP, Target: "ops@example.com", AllowedRecipients: []string{"partner@external.org"}, AllowedDomains: []string{"example.com"}},
			target: "partner@external.org",
			want:   true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.spec.AllowsTarget(tc.target); got != tc.want {
				t.Errorf("AllowsTarget(%q) = %v, want %v", tc.target, got, tc.want)
			}
		})
	}
}

func TestSendChannelDefaultTargetOverridesAndValidation(t *testing.T) {
	var mu sync.Mutex
	var deliveries []struct {
		ChatID string `json:"chat_id"`
		Text   string `json:"text"`
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			ChatID string `json:"chat_id"`
			Text   string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		deliveries = append(deliveries, payload)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer api.Close()
	prevAPI := channels.TelegramAPI
	channels.TelegramAPI = api.URL
	t.Cleanup(func() { channels.TelegramAPI = prevAPI })

	ch := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "alerts"},
		Spec: agentsv1alpha1.ChannelSpec{
			Type:              agentsv1alpha1.ChannelTelegram,
			Target:            "42",
			AllowedRecipients: []string{"-100777"},
			AllowedDomains:    []string{"example.com"},
			SecretRef:         &agentsv1alpha1.LocalObjectReference{Name: "tg-secret"},
		},
	}
	noTarget := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "empty-target"},
		Spec: agentsv1alpha1.ChannelSpec{
			Type:      agentsv1alpha1.ChannelTelegram,
			SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "tg-secret"},
		},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "tg-secret", Namespace: agentsv1alpha1.SecretNamespace},
		Data:       map[string][]byte{agentsv1alpha1.SecretKeyToken: []byte("bot-token-value")},
	}
	f := newFixture(ch, noTarget, secret)

	// 1. Default target delivery (backward-compatible empty target).
	w := f.call(t, http.MethodPost, "channels", "alerts", "send", "", `{"text":"  deploy complete  "}`)
	if w.Code != http.StatusOK {
		t.Fatalf("default send: %d %s", w.Code, w.Body)
	}
	var out sendResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || out.Deduplicated || out.Channel != "alerts" || out.Type != "telegram" || out.Target != "42" {
		t.Fatalf("unexpected default send response: %+v", out)
	}

	// 2. Allowed recipient override succeeds.
	w = f.call(t, http.MethodPost, "channels", "alerts", "send", "", `{"text":"escalate","target":"-100777"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("allowed override: %d %s", w.Code, w.Body)
	}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if !out.OK || out.Target != "-100777" {
		t.Fatalf("unexpected override response: %+v", out)
	}

	// 3. Disallowed open-relay override rejected with 403 Forbidden.
	for _, disallowed := range []string{"99999", "alice@example.com"} {
		w = f.call(t, http.MethodPost, "channels", "alerts", "send", "", fmt.Sprintf(`{"text":"spam","target":%q}`, disallowed))
		if w.Code != http.StatusForbidden {
			t.Fatalf("disallowed target %q: got %d (%s), want 403", disallowed, w.Code, w.Body)
		}
	}

	// 4. Input validation errors (400), missing channel (404), method not allowed (405), unconfigured target (422).
	for _, bad := range []string{
		``,
		`{}`,
		`{"text":"   "}`,
		`{"text":"` + strings.Repeat("a", maxSendTextBytes+1) + `"}`,
		`{"text":"ok","unknown":1}`,
		`{"text":"ok"}{"text":"extra"}`,
		`{"text":"ok","subject":"bad\r\nheader"}`,
		`{"text":"ok","target":"42\r\ninject"}`,
		`{"text":"ok","idempotencyKey":"bad\nkey"}`,
	} {
		if w := f.call(t, http.MethodPost, "channels", "alerts", "send", "", bad); w.Code != http.StatusBadRequest {
			t.Errorf("bad body %q: got %d (%s), want 400", bad[:min(len(bad), 40)], w.Code, w.Body)
		}
	}
	if w := f.call(t, http.MethodGet, "channels", "alerts", "send", "", ""); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET send: got %d, want 405", w.Code)
	}
	if w := f.call(t, http.MethodPost, "channels", "missing", "send", "", `{"text":"hi"}`); w.Code != http.StatusNotFound {
		t.Errorf("missing channel: got %d, want 404", w.Code)
	}
	if w := f.call(t, http.MethodPost, "channels", "empty-target", "send", "", `{"text":"hi"}`); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("empty target channel: got %d (%s), want 422", w.Code, w.Body)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(deliveries) != 2 {
		t.Fatalf("got %d deliveries, want 2: %+v", len(deliveries), deliveries)
	}
	if deliveries[0].ChatID != "42" || deliveries[0].Text != "deploy complete" {
		t.Errorf("first delivery = %+v", deliveries[0])
	}
	if deliveries[1].ChatID != "-100777" || deliveries[1].Text != "escalate" {
		t.Errorf("second delivery = %+v", deliveries[1])
	}
}

func TestSendChannelSMTPDomainOverrideAndSubjectWithoutMutatingSpec(t *testing.T) {
	oldSendMail := channels.SMTPSendMail
	t.Cleanup(func() { channels.SMTPSendMail = oldSendMail })

	var mu sync.Mutex
	var sent []struct {
		to  []string
		msg string
	}
	channels.SMTPSendMail = func(_ context.Context, _ string, _ smtp.Auth, _ string, to []string, msg []byte) error {
		mu.Lock()
		sent = append(sent, struct {
			to  []string
			msg string
		}{to: append([]string(nil), to...), msg: string(msg)})
		mu.Unlock()
		return nil
	}

	ch := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "email"},
		Spec: agentsv1alpha1.ChannelSpec{
			Type:              agentsv1alpha1.ChannelSMTP,
			Target:            "ops@railgrid.test",
			AllowedRecipients: []string{"pager@partner.test"},
			AllowedDomains:    []string{"railgrid.test"},
			SecretRef:         &agentsv1alpha1.LocalObjectReference{Name: "smtp-secret"},
			Config: map[string]string{
				"host":    "smtp.railgrid.test",
				"port":    "587",
				"from":    "alerts@railgrid.test",
				"subject": "Original Spec Subject",
			},
		},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "smtp-secret", Namespace: agentsv1alpha1.SecretNamespace},
		Data:       map[string][]byte{agentsv1alpha1.SecretKeyToken: []byte("smtp-secret-password")},
	}
	f := newFixture(ch, secret)

	// 1. Domain override (case-insensitive) + subject override.
	w := f.call(t, http.MethodPost, "channels", "email", "send", "",
		`{"text":"incident opened","subject":"SEV-1 Incident","target":"oncall@RAILGRID.TEST"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("smtp domain + subject override: %d %s", w.Code, w.Body)
	}

	// Verify stored Channel spec.config was NOT mutated.
	var stored agentsv1alpha1.Channel
	if err := f.client.Get(context.Background(), client.ObjectKey{Name: "email"}, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Spec.Config["subject"] != "Original Spec Subject" {
		t.Fatalf("stored spec.config.subject mutated to %q", stored.Spec.Config["subject"])
	}

	// 2. Explicit allowedRecipient without subject uses default spec subject.
	w = f.call(t, http.MethodPost, "channels", "email", "send", "",
		`{"text":"partner heads up","target":"pager@partner.test"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("smtp allowed recipient: %d %s", w.Code, w.Body)
	}

	// 3. Open-relay domain override rejected with 403 Forbidden.
	for _, target := range []string{"victim@evil.test", "victim@sub.railgrid.test", "Victim <oncall@railgrid.test>"} {
		w = f.call(t, http.MethodPost, "channels", "email", "send", "",
			fmt.Sprintf(`{"text":"phish","target":%q}`, target))
		if w.Code != http.StatusForbidden {
			t.Fatalf("open-relay target %q: got %d (%s), want 403", target, w.Code, w.Body)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 2 {
		t.Fatalf("sent %d emails, want 2", len(sent))
	}
	if sent[0].to[0] != "oncall@RAILGRID.TEST" || !strings.Contains(sent[0].msg, "Subject: SEV-1 Incident\r\n") {
		t.Errorf("first email = %+v", sent[0])
	}
	if sent[1].to[0] != "pager@partner.test" || !strings.Contains(sent[1].msg, "Subject: Original Spec Subject\r\n") {
		t.Errorf("second email = %+v", sent[1])
	}
}

func TestSendChannelIdempotencyAndConcurrency(t *testing.T) {
	var failNext atomic.Bool
	var sendCount atomic.Int32
	blockCh := make(chan struct{})
	inFlightEntered := make(chan struct{}, 2)
	var blockOnce sync.Once

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if failNext.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if sendCount.Add(1) == 1 {
			// Hold first call open only when test enables blocking.
			select {
			case inFlightEntered <- struct{}{}:
			default:
			}
			<-blockCh
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer api.Close()
	prevAPI := channels.TelegramAPI
	channels.TelegramAPI = api.URL
	t.Cleanup(func() { channels.TelegramAPI = prevAPI })

	ch1 := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "alerts"},
		Spec:       agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42", SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "tg"}},
	}
	ch2 := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "ops"},
		Spec:       agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "43", SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "tg"}},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "tg", Namespace: agentsv1alpha1.SecretNamespace},
		Data:       map[string][]byte{agentsv1alpha1.SecretKeyToken: []byte("bot-token")},
	}

	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	f := newFixture(ch1, ch2, secret)
	f.server.opts.Now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	f.server.sendDedup = newSendIdempotencyCache(5*time.Minute, 2)

	callSend := func(clusterName, caller, channelName, body, headerKey string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		if headerKey != "" {
			r.Header.Set("Idempotency-Key", headerKey)
		}
		ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
			Cluster: clusterName, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
			Resource: "channels", Name: channelName, Verb: "send",
		})
		ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: caller})
		w := httptest.NewRecorder()
		f.server.ServeHTTP(w, r.WithContext(ctx))
		return w
	}

	// 1. Concurrent identical retries deduplicate cleanly without double-sending,
	// while a concurrent request with the same key and a DIFFERENT payload gets 409 Conflict.
	var wg sync.WaitGroup
	results := make([]sendResponse, 2)
	codes := make([]int, 2)
	var inFlightConflictCode int
	wg.Add(3)
	go func() {
		defer wg.Done()
		w := callSend(fakes.Cluster, "alice", "alerts", `{"text":"hello","idempotencyKey":"k-concurrent"}`, "")
		codes[0] = w.Code
		_ = json.Unmarshal(w.Body.Bytes(), &results[0])
	}()
	// Wait until first request enters the upstream call before launching concurrent requests.
	<-inFlightEntered
	go func() {
		defer wg.Done()
		w := callSend(fakes.Cluster, "alice", "alerts", `{"text":"hello","idempotencyKey":"k-concurrent"}`, "")
		codes[1] = w.Code
		_ = json.Unmarshal(w.Body.Bytes(), &results[1])
	}()
	go func() {
		defer wg.Done()
		w := callSend(fakes.Cluster, "alice", "alerts", `{"text":"DIFFERENT PAYLOAD","idempotencyKey":"k-concurrent"}`, "")
		inFlightConflictCode = w.Code
	}()
	// Give the concurrent goroutines a brief moment to hit the in-flight entry, then release.
	time.Sleep(20 * time.Millisecond)
	blockOnce.Do(func() { close(blockCh) })
	wg.Wait()

	if codes[0] != http.StatusOK || codes[1] != http.StatusOK {
		t.Fatalf("concurrent send codes = %v, want [200 200]", codes)
	}
	if inFlightConflictCode != http.StatusConflict {
		t.Fatalf("in-flight payload mismatch code = %d, want 409", inFlightConflictCode)
	}
	if sendCount.Load() != 1 {
		t.Fatalf("concurrent duplicate caused %d upstream sends, want 1", sendCount.Load())
	}
	if results[0].Deduplicated == results[1].Deduplicated {
		t.Fatalf("expected exactly one deduplicated=true and one deduplicated=false, got %+v", results)
	}

	// 2. Subsequent retry via Idempotency-Key header is deduplicated too.
	w := callSend(fakes.Cluster, "alice", "alerts", `{"text":"hello"}`, "k-concurrent")
	var hdrOut sendResponse
	_ = json.Unmarshal(w.Body.Bytes(), &hdrOut)
	if w.Code != http.StatusOK || !hdrOut.OK || !hdrOut.Deduplicated || sendCount.Load() != 1 {
		t.Fatalf("header retry: code=%d out=%+v sends=%d", w.Code, hdrOut, sendCount.Load())
	}

	// 2b. Cached idempotency key reuse with different text or subject returns 409 Conflict (never silently drops).
	for _, mismatched := range []string{
		`{"text":"different message","idempotencyKey":"k-concurrent"}`,
		`{"text":"hello","subject":"Different Subject","idempotencyKey":"k-concurrent"}`,
	} {
		cw := callSend(fakes.Cluster, "alice", "alerts", mismatched, "")
		if cw.Code != http.StatusConflict || sendCount.Load() != 1 {
			t.Fatalf("cached mismatch %s: code=%d body=%s sends=%d, want 409", mismatched, cw.Code, cw.Body, sendCount.Load())
		}
	}

	// 3. Conflicting body idempotencyKey and Idempotency-Key header rejected with 400.
	if w := callSend(fakes.Cluster, "alice", "alerts", `{"text":"hello","idempotencyKey":"k1"}`, "k2"); w.Code != http.StatusBadRequest {
		t.Fatalf("conflicting keys: got %d, want 400", w.Code)
	}

	// 4. Policy check runs BEFORE idempotency cache: disallowed override still returns 403.
	if w := callSend(fakes.Cluster, "alice", "alerts", `{"text":"hello","target":"evil","idempotencyKey":"k-concurrent"}`, ""); w.Code != http.StatusForbidden {
		t.Fatalf("policy bypass via cached key: got %d, want 403", w.Code)
	}

	// 5. Scoping: different caller, different channel, different cluster each send independently.
	if w := callSend(fakes.Cluster, "bob", "alerts", `{"text":"hello","idempotencyKey":"k-concurrent"}`, ""); w.Code != http.StatusOK || sendCount.Load() != 2 {
		t.Fatalf("different caller: code=%d sends=%d", w.Code, sendCount.Load())
	}
	if w := callSend(fakes.Cluster, "alice", "ops", `{"text":"hello","idempotencyKey":"k-concurrent"}`, ""); w.Code != http.StatusOK || sendCount.Load() != 3 {
		t.Fatalf("different channel: code=%d sends=%d", w.Code, sendCount.Load())
	}
	// Because maxEntries=2, inserting bob/alerts and alice/ops evicted alice/alerts!
	if w := callSend(fakes.Cluster, "alice", "alerts", `{"text":"hello","idempotencyKey":"k-concurrent"}`, ""); w.Code != http.StatusOK || sendCount.Load() != 4 {
		t.Fatalf("after bounded eviction: code=%d sends=%d, want 4", w.Code, sendCount.Load())
	}

	// 6. TTL expiration causes a fresh send.
	clockMu.Lock()
	now = now.Add(6 * time.Minute)
	clockMu.Unlock()
	w = callSend(fakes.Cluster, "alice", "alerts", `{"text":"hello","idempotencyKey":"k-concurrent"}`, "")
	var postTTL sendResponse
	_ = json.Unmarshal(w.Body.Bytes(), &postTTL)
	if w.Code != http.StatusOK || postTTL.Deduplicated || sendCount.Load() != 5 {
		t.Fatalf("after TTL expiry: code=%d out=%+v sends=%d", w.Code, postTTL, sendCount.Load())
	}

	// 7. Failed delivery is NOT cached, so retry succeeds.
	failNext.Store(true)
	if w := callSend(fakes.Cluster, "alice", "alerts", `{"text":"retry me","idempotencyKey":"k-fail"}`, ""); w.Code != http.StatusBadGateway {
		t.Fatalf("failed send: got %d, want 502", w.Code)
	}
	failNext.Store(false)
	w = callSend(fakes.Cluster, "alice", "alerts", `{"text":"retry me","idempotencyKey":"k-fail"}`, "")
	var recovered sendResponse
	_ = json.Unmarshal(w.Body.Bytes(), &recovered)
	if w.Code != http.StatusOK || !recovered.OK || recovered.Deduplicated || sendCount.Load() != 6 {
		t.Fatalf("retry after failure: code=%d out=%+v sends=%d", w.Code, recovered, sendCount.Load())
	}
}

type auditRecord struct {
	msg string
	kv  map[string]any
}

type capturingLogSink struct {
	mu      *sync.Mutex
	records *[]auditRecord
}

func (s capturingLogSink) Init(logr.RuntimeInfo)          {}
func (s capturingLogSink) Enabled(int) bool               { return true }
func (s capturingLogSink) WithValues(...any) logr.LogSink { return s }
func (s capturingLogSink) WithName(string) logr.LogSink   { return s }
func (s capturingLogSink) Error(error, string, ...any)    {}
func (s capturingLogSink) Info(_ int, msg string, keysAndValues ...any) {
	kv := make(map[string]any, len(keysAndValues)/2)
	for i := 0; i+1 < len(keysAndValues); i += 2 {
		if k, ok := keysAndValues[i].(string); ok {
			kv[k] = keysAndValues[i+1]
		}
	}
	s.mu.Lock()
	*s.records = append(*s.records, auditRecord{msg: msg, kv: kv})
	s.mu.Unlock()
}

type secretErrorClient struct {
	client.Client
	secretErr error
}

func (c secretErrorClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, isSecret := obj.(*corev1.Secret); isSecret && c.secretErr != nil {
		return c.secretErr
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

type singleClusterManager struct {
	c client.Client
}

func (m singleClusterManager) GetCluster(context.Context, multicluster.ClusterName) (cluster.Cluster, error) {
	return fakes.Manager{C: m.c}.GetCluster(context.Background(), fakes.Cluster)
}

func TestSendChannelAuditLogAndSecretNonExposure(t *testing.T) {
	const (
		botToken      = "123456:ULTRA-SECRET-BOT-TOKEN"
		smtpPassword  = "SUPER-SECRET-SMTP-PASSWORD"
		webhookSecret = "T00000/B00000/WEBHOOK-SECRET-PATH"
		rawSecretErr  = "apiserver exploded on secret confidential-secret-name with raw-secret-detail"
	)

	var logMu sync.Mutex
	var records []auditRecord
	logger := logr.New(capturingLogSink{mu: &logMu, records: &records})

	callLogged := func(srv *Server, channelName, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		ctx := klog.NewContext(r.Context(), logger)
		ctx = virtualworkspace.WithRequest(ctx, virtualworkspace.Request{
			Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
			Resource: "channels", Name: channelName, Verb: "send",
		})
		ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "system:serviceaccount:default:notifier"})
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r.WithContext(ctx))
		return w
	}

	// 1. Telegram transport failure must not expose bot token in response or logs.
	prevAPI := channels.TelegramAPI
	channels.TelegramAPI = "http://127.0.0.1:1"
	t.Cleanup(func() { channels.TelegramAPI = prevAPI })

	tgCh := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "tg"},
		Spec:       agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42", SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "confidential-secret-name"}},
	}
	tgMissingSecret := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "tg-missing"},
		Spec:       agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42", SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "missing-secret-name"}},
	}
	smtpCh := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "smtp"},
		Spec: agentsv1alpha1.ChannelSpec{
			Type:      agentsv1alpha1.ChannelSMTP,
			Target:    "ops@example.com",
			SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "smtp-secret"},
			Config:    map[string]string{"host": "smtp.example.com", "from": "noreply@example.com"},
		},
	}
	slackWebhookCh := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "slack-hook"},
		Spec:       agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelSlack, Target: "https://hooks.slack.com/services/" + webhookSecret},
	}
	tgSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "confidential-secret-name", Namespace: agentsv1alpha1.SecretNamespace},
		Data:       map[string][]byte{agentsv1alpha1.SecretKeyToken: []byte(botToken)},
	}
	smtpSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "smtp-secret", Namespace: agentsv1alpha1.SecretNamespace},
		Data:       map[string][]byte{agentsv1alpha1.SecretKeyToken: []byte(smtpPassword)},
	}

	oldSendMail := channels.SMTPSendMail
	channels.SMTPSendMail = func(context.Context, string, smtp.Auth, string, []string, []byte) error {
		return errors.New("535 rejected credentials " + smtpPassword)
	}
	t.Cleanup(func() { channels.SMTPSendMail = oldSendMail })

	f := newFixture(tgCh, tgMissingSecret, smtpCh, slackWebhookCh, tgSecret, smtpSecret)

	// Telegram dial failure -> 502, no bot token.
	w := callLogged(f.server, "tg", `{"text":"ping","idempotencyKey":"audit-1"}`)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("tg dial failure: got %d (%s), want 502", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), botToken) {
		t.Fatalf("response leaked bot token: %s", w.Body)
	}

	// Missing secret -> 422, no secret name exposed.
	w = callLogged(f.server, "tg-missing", `{"text":"ping","idempotencyKey":"audit-2"}`)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("missing secret: got %d (%s), want 422", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "missing-secret-name") {
		t.Fatalf("response leaked secret name: %s", w.Body)
	}

	// SMTP error echoing password -> 502, password scrubbed.
	w = callLogged(f.server, "smtp", `{"text":"ping","idempotencyKey":"audit-3"}`)
	if w.Code != http.StatusBadGateway {
		t.Fatalf("smtp failure: got %d (%s), want 502", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), smtpPassword) {
		t.Fatalf("response leaked SMTP password: %s", w.Body)
	}

	// Unexpected secret read error -> 503, raw secret error NOT exposed.
	errClient := secretErrorClient{Client: fakes.Client(tgCh, tgSecret), secretErr: errors.New(rawSecretErr)}
	errSrv := New(Options{Clusters: singleClusterManager{c: errClient}})
	w = callLogged(errSrv, "tg", `{"text":"ping","idempotencyKey":"audit-4"}`)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("secret read error: got %d (%s), want 503", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "raw-secret-detail") || strings.Contains(w.Body.String(), "confidential-secret-name") {
		t.Fatalf("response leaked raw secret error: %s", w.Body)
	}

	// Slack webhook failure/redaction: webhook secret path never exposed in response.
	w = callLogged(f.server, "slack-hook", `{"text":"ping","target":"https://evil.example/hook","idempotencyKey":"audit-5"}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("slack disallowed override: got %d, want 403", w.Code)
	}
	// Successful Telegram send for audit record check.
	okAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer okAPI.Close()
	channels.TelegramAPI = okAPI.URL
	w = callLogged(f.server, "tg", `{"text":"all good","idempotencyKey":"audit-ok"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("tg ok: %d %s", w.Code, w.Body)
	}
	w = callLogged(f.server, "tg", `{"text":"all good","idempotencyKey":"audit-ok"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("tg dedup: %d %s", w.Code, w.Body)
	}

	// Verify redactTarget hides webhook secret paths.
	if got := redactTarget("https://hooks.slack.com/services/" + webhookSecret); got != "https://hooks.slack.com" || strings.Contains(got, webhookSecret) {
		t.Fatalf("redactTarget = %q, want origin only", got)
	}

	// Verify audit logs contain structured fields and ZERO secrets.
	logMu.Lock()
	defer logMu.Unlock()
	if len(records) < 7 {
		t.Fatalf("got %d audit records, want >= 7", len(records))
	}
	sawOutcomes := map[string]bool{}
	for _, rec := range records {
		if rec.msg != "channel send" {
			continue
		}
		if rec.kv["cluster"] != fakes.Cluster || rec.kv["caller"] != "system:serviceaccount:default:notifier" || rec.kv["channel"] == "" || rec.kv["channelType"] == "" {
			t.Errorf("incomplete audit record: %+v", rec.kv)
		}
		if outcome, ok := rec.kv["outcome"].(string); ok {
			sawOutcomes[outcome] = true
		}
		serialized, _ := json.Marshal(rec.kv)
		for _, secretStr := range []string{botToken, smtpPassword, webhookSecret, "raw-secret-detail", "confidential-secret-name", "missing-secret-name"} {
			if strings.Contains(string(serialized), secretStr) {
				t.Errorf("audit log leaked %q: %s", secretStr, serialized)
			}
		}
	}
	for _, wantOutcome := range []string{"sent", "deduplicated", "denied", "failed"} {
		if !sawOutcomes[wantOutcome] {
			t.Errorf("missing audit log for outcome %q; saw %v", wantOutcome, sawOutcomes)
		}
	}
}

type channelSendReviews struct {
	mu     sync.Mutex
	asked  []authorizationv1.ResourceAttributes
	grants map[string]map[string]bool // user -> "verb:resource/subresource" -> allowed
}

func (r *channelSendReviews) TokenReview(_ context.Context, clusterName string, review *authenticationv1.TokenReview) error {
	if clusterName != fakes.Cluster || review.Spec.Token == "" || review.Spec.Token == "unknown" {
		return nil
	}
	review.Status = authenticationv1.TokenReviewStatus{
		Authenticated: true,
		User: authenticationv1.UserInfo{
			Username: review.Spec.Token,
			Groups:   []string{"system:authenticated"},
		},
	}
	return nil
}

func (r *channelSendReviews) SubjectAccessReview(_ context.Context, _ string, review *authorizationv1.SubjectAccessReview) error {
	attrs := *review.Spec.ResourceAttributes
	r.mu.Lock()
	r.asked = append(r.asked, attrs)
	r.mu.Unlock()
	key := attrs.Verb + ":" + attrs.Resource
	if attrs.Subresource != "" {
		key += "/" + attrs.Subresource
	}
	review.Status.Allowed = r.grants[review.Spec.User][key]
	return nil
}

func newVirtualWorkspaceSendHarness(t *testing.T, objects ...client.Object) (*httptest.Server, *channelSendReviews) {
	t.Helper()
	certs, err := vwtest.Generate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reviews := &channelSendReviews{
		grants: map[string]map[string]bool{
			"allowed-addon": {
				"create:channels/send": true,
				"get:channels":         true,
			},
			"get-only-user": {
				"get:channels": true,
			},
			"send-only-user": {
				"create:channels/send": true,
			},
		},
	}
	c := fakes.Client(objects...)
	srv := New(Options{
		Reviewer: virtualworkspace.NewReviewer(reviews),
		Clusters: fakes.Manager{C: c},
	})
	vwSrv, err := virtualworkspace.New(virtualworkspace.Options{
		Name:              Name,
		ClientCAFile:      certs.CAFile,
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{srv.VirtualWorkspace()},
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(vwSrv.Handler())
	t.Cleanup(ts.Close)
	return ts, reviews
}

func TestSendChannelRBACAndCrossAddonVerbcall(t *testing.T) {
	var sentCount atomic.Int32
	var lastChatID, lastText string
	var mu sync.Mutex
	tgAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			ChatID string `json:"chat_id"`
			Text   string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		lastChatID, lastText = payload.ChatID, payload.Text
		mu.Unlock()
		sentCount.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer tgAPI.Close()
	prevAPI := channels.TelegramAPI
	channels.TelegramAPI = tgAPI.URL
	t.Cleanup(func() { channels.TelegramAPI = prevAPI })

	ch := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "alerts"},
		Spec: agentsv1alpha1.ChannelSpec{
			Type:              agentsv1alpha1.ChannelTelegram,
			Target:            "42",
			AllowedRecipients: []string{"100"},
			SecretRef:         &agentsv1alpha1.LocalObjectReference{Name: "tg-secret"},
		},
	}
	noSecretCh := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "broken"},
		Spec: agentsv1alpha1.ChannelSpec{
			Type:      agentsv1alpha1.ChannelTelegram,
			Target:    "42",
			SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "nonexistent-secret"},
		},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "tg-secret", Namespace: agentsv1alpha1.SecretNamespace},
		Data:       map[string][]byte{agentsv1alpha1.SecretKeyToken: []byte("bot-secret-token")},
	}

	ts, reviews := newVirtualWorkspaceSendHarness(t, ch, noSecretCh, secret)
	channelsGVR := schema.GroupVersionResource{
		Group:    agentsv1alpha1.GroupName,
		Version:  agentsv1alpha1.Version,
		Resource: "channels",
	}
	cfgFor := func(token string) *rest.Config {
		return &rest.Config{
			Host:        ts.URL + "/clusters/" + fakes.Cluster,
			BearerToken: token,
		}
	}

	// 1. Authorized cross-addon sdk/verbcall.Call delivers and returns envelope result.
	var out sendResponse
	err := verbcall.Call(t.Context(), cfgFor("allowed-addon"), channelsGVR, "alerts", "send", map[string]any{
		"text":           "build succeeded",
		"target":         "100",
		"idempotencyKey": "vc-1",
	}, &out)
	if err != nil {
		t.Fatalf("verbcall.Call authorized: %v", err)
	}
	if !out.OK || out.Deduplicated || out.Channel != "alerts" || out.Target != "100" || out.IdempotencyKey != "vc-1" {
		t.Fatalf("unexpected verbcall result: %+v", out)
	}
	mu.Lock()
	if lastChatID != "100" || lastText != "build succeeded" {
		t.Errorf("delivered (%q, %q), want (100, build succeeded)", lastChatID, lastText)
	}
	mu.Unlock()

	// Verify SAR checked both create on channels/send and get on channels.
	reviews.mu.Lock()
	sawCreateSend, sawGetChan := false, false
	for _, a := range reviews.asked {
		if a.Resource == "channels" && a.Subresource == "send" && a.Verb == "create" && a.Name == "alerts" {
			sawCreateSend = true
		}
		if a.Resource == "channels" && a.Subresource == "" && a.Verb == "get" && a.Name == "alerts" {
			sawGetChan = true
		}
	}
	reviews.mu.Unlock()
	if !sawCreateSend || !sawGetChan {
		t.Fatalf("expected SAR for create channels/send and get channels; saw createSend=%v getChan=%v", sawCreateSend, sawGetChan)
	}

	// 2. Retry with same idempotencyKey via verbcall.Call deduplicates without double-sending.
	var retryOut sendResponse
	err = verbcall.Call(t.Context(), cfgFor("allowed-addon"), channelsGVR, "alerts", "send", map[string]any{
		"text":           "build succeeded",
		"target":         "100",
		"idempotencyKey": "vc-1",
	}, &retryOut)
	if err != nil {
		t.Fatalf("verbcall.Call retry: %v", err)
	}
	if !retryOut.OK || !retryOut.Deduplicated || sentCount.Load() != 1 {
		t.Fatalf("verbcall retry = %+v, sentCount=%d", retryOut, sentCount.Load())
	}

	// 2b. Reusing idempotencyKey with a different target or payload via verbcall.Call returns 409 idempotency_conflict (non-retryable).
	var verbErr *verbcall.Error
	err = verbcall.Call(t.Context(), cfgFor("allowed-addon"), channelsGVR, "alerts", "send", map[string]any{
		"text":           "different payload",
		"target":         "100",
		"idempotencyKey": "vc-1",
	}, &out)
	if !errors.As(err, &verbErr) || verbErr.Status != http.StatusConflict || verbErr.Code != "idempotency_conflict" || verbErr.Retryable {
		t.Fatalf("idempotency conflict via verbcall: got %v, want 409 idempotency_conflict non-retryable", err)
	}
	err = verbcall.Call(t.Context(), cfgFor("allowed-addon"), channelsGVR, "alerts", "send", map[string]any{
		"text":           "build succeeded",
		"target":         "42",
		"idempotencyKey": "vc-1",
	}, &out)
	if !errors.As(err, &verbErr) || verbErr.Status != http.StatusConflict || verbErr.Code != "idempotency_conflict" || verbErr.Retryable {
		t.Fatalf("idempotency target mismatch via verbcall: got %v, want 409 idempotency_conflict non-retryable", err)
	}

	// 3. Open-relay override via verbcall.Call returns typed *verbcall.Error (403 forbidden).
	err = verbcall.Call(t.Context(), cfgFor("allowed-addon"), channelsGVR, "alerts", "send", map[string]any{
		"text":   "spam",
		"target": "999",
	}, &out)
	if !errors.As(err, &verbErr) || verbErr.Status != http.StatusForbidden || verbErr.Code != "forbidden" || verbErr.Retryable {
		t.Fatalf("open-relay via verbcall: got %v, want 403 forbidden *verbcall.Error", err)
	}

	// 4. Missing channel via verbcall.Call returns typed *verbcall.Error (404 not_found).
	err = verbcall.Call(t.Context(), cfgFor("allowed-addon"), channelsGVR, "does-not-exist", "send", map[string]any{
		"text": "hello",
	}, &out)
	if !errors.As(err, &verbErr) || verbErr.Status != http.StatusNotFound || verbErr.Code != "not_found" {
		t.Fatalf("missing channel via verbcall: got %v, want 404 not_found", err)
	}

	// 5. Missing secret via verbcall.Call returns typed *verbcall.Error (422) without leaking secret name.
	err = verbcall.Call(t.Context(), cfgFor("allowed-addon"), channelsGVR, "broken", "send", map[string]any{
		"text": "hello",
	}, &out)
	if !errors.As(err, &verbErr) || verbErr.Status != http.StatusUnprocessableEntity || verbErr.Code != "credential_missing" {
		t.Fatalf("missing secret via verbcall: got %v, want 422 credential_missing", err)
	}
	if strings.Contains(verbErr.Message, "nonexistent-secret") {
		t.Fatalf("verbcall error leaked secret name: %v", verbErr)
	}

	// 6. Oversized body via verbcall.Call returns typed *verbcall.Error (413 input_too_large).
	err = verbcall.Call(t.Context(), cfgFor("allowed-addon"), channelsGVR, "alerts", "send", map[string]any{
		"text": strings.Repeat("x", maxBody+1024),
	}, &out)
	if !errors.As(err, &verbErr) || verbErr.Status != http.StatusRequestEntityTooLarge || verbErr.Code != "input_too_large" {
		t.Fatalf("oversized body via verbcall: got %v, want 413 input_too_large", err)
	}

	// 7. RBAC denial via virtualworkspace authorization: missing channels/send, missing get channels, or unauthenticated.
	for _, tc := range []struct {
		token      string
		wantStatus int
	}{
		{"get-only-user", http.StatusForbidden},
		{"send-only-user", http.StatusForbidden},
		{"unknown", http.StatusUnauthorized},
		{"", http.StatusUnauthorized},
	} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost,
			ts.URL+"/clusters/"+fakes.Cluster+"/apis/"+agentsv1alpha1.GroupName+"/"+agentsv1alpha1.Version+"/channels/alerts/send",
			strings.NewReader(`{"text":"unauthorized"}`))
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("token %q request failed: %v", tc.token, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tc.wantStatus {
			t.Errorf("token %q: got HTTP %d, want %d", tc.token, resp.StatusCode, tc.wantStatus)
		}
	}

	if sentCount.Load() != 1 {
		t.Fatalf("unexpected extra deliveries after denied/failed calls: got %d, want 1", sentCount.Load())
	}
}

func TestSendChannelMisconfigurationReturns422NonRetryableAndEnvelopeRequestID(t *testing.T) {
	noSecretRefTG := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "tg-no-secretref"},
		Spec:       agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelTelegram, Target: "42"},
	}
	badSMTP := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "smtp-no-host"},
		Spec:       agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelSMTP, Target: "ops@example.com", Config: map[string]string{"from": "noreply@example.com"}},
	}
	ssrfDiscord := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "discord-ssrf"},
		Spec:       agentsv1alpha1.ChannelSpec{Type: agentsv1alpha1.ChannelDiscord, Target: "https://169.254.169.254/latest/meta-data"},
	}
	unknownType := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "weird"},
		Spec:       agentsv1alpha1.ChannelSpec{Type: "pigeon", Target: "home"},
	}
	f := newFixture(noSecretRefTG, badSMTP, ssrfDiscord, unknownType)

	// 1. All permanent channel misconfigurations return 422 UnprocessableEntity with retryable=false.
	for _, chName := range []string{"tg-no-secretref", "smtp-no-host", "discord-ssrf", "weird"} {
		w := f.call(t, http.MethodPost, "channels", chName, "send", "", `{"input":{"text":"hello"}}`)
		if w.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: got HTTP %d (%s), want 422", chName, w.Code, w.Body)
			continue
		}
		var env sendEnvelope
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Error == nil {
			t.Errorf("%s: expected envelope error, got %s", chName, w.Body)
			continue
		}
		if env.Error.Code != "channel_not_configured" || env.Error.Retryable {
			t.Errorf("%s: error = %+v, want channel_not_configured non-retryable", chName, env.Error)
		}
		if strings.Contains(w.Body.String(), "169.254.169.254") {
			t.Errorf("%s: response echoed disallowed URL: %s", chName, w.Body)
		}
	}

	// 2. Oversized body starting with capital "requestID" still returns envelope 413.
	oversized := `{"requestID":"req-oversized","input":{"text":"` + strings.Repeat("z", maxBody+512) + `"}}`
	w := f.call(t, http.MethodPost, "channels", "tg-no-secretref", "send", "", oversized)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized requestID envelope: got %d (%s), want 413", w.Code, w.Body)
	}
	var env sendEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Error == nil || env.Error.Code != "input_too_large" {
		t.Fatalf("oversized requestID envelope body = %s, want envelope input_too_large", w.Body)
	}

	// 3. Control characters in X-Request-ID header or body requestId/requestID are rejected (replaced with safe ID).
	for _, tc := range []struct {
		name   string
		header string
		body   string
	}{
		{"header CRLF", "bad\r\nInjected: 1", `{"input":{"text":""}}`},
		{"body requestId CRLF", "", `{"requestId":"bad\r\nid","input":{"text":""}}`},
		{"body requestID CRLF", "", `{"requestID":"bad\nid","input":{"text":""}}`},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
		if tc.header != "" {
			r.Header.Set("X-Request-ID", tc.header)
		}
		ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
			Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
			Resource: "channels", Name: "tg-no-secretref", Verb: "send",
		})
		ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "alice"})
		rec := httptest.NewRecorder()
		f.server.ServeHTTP(rec, r.WithContext(ctx))
		gotHdr := rec.Header().Get("X-Request-ID")
		if gotHdr == "" || hasControlChars(gotHdr) || strings.Contains(gotHdr, "bad") {
			t.Errorf("%s: unsafe X-Request-ID header %q", tc.name, gotHdr)
		}
		var outEnv sendEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &outEnv); err != nil || outEnv.RequestID != gotHdr || hasControlChars(outEnv.RequestID) {
			t.Errorf("%s: unsafe envelope requestID %q (header %q)", tc.name, outEnv.RequestID, gotHdr)
		}
	}
}
