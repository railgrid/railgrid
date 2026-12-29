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

package channels

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/smtp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
)

func TestSendToSMTPSubjectOverrideDoesNotMutateSpecConfig(t *testing.T) {
	oldSendMail := SMTPSendMail
	t.Cleanup(func() { SMTPSendMail = oldSendMail })

	var captured []struct {
		addr string
		from string
		to   []string
		msg  string
	}
	SMTPSendMail = func(_ context.Context, addr string, _ smtp.Auth, from string, to []string, msg []byte) error {
		captured = append(captured, struct {
			addr string
			from string
			to   []string
			msg  string
		}{addr: addr, from: from, to: append([]string(nil), to...), msg: string(msg)})
		return nil
	}

	ch := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "mail"},
		Spec: agentsv1alpha1.ChannelSpec{
			Type:      agentsv1alpha1.ChannelSMTP,
			Target:    "ops@example.com",
			SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "mail-secret"},
			Config: map[string]string{
				"host":    "smtp.example.com",
				"port":    "587",
				"from":    "noreply@example.com",
				"subject": "Default Subject",
			},
		},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "mail-secret", Namespace: agentsv1alpha1.SecretNamespace},
		Data:       map[string][]byte{agentsv1alpha1.SecretKeyToken: []byte("smtp-pass-secret")},
	}
	c := fakes.Client(ch, secret)

	if err := SendTo(context.Background(), c, ch, "oncall@example.com", "Disk full", WithSubject("Urgent Alert")); err != nil {
		t.Fatalf("SendTo with subject override: %v", err)
	}
	if ch.Spec.Config["subject"] != "Default Subject" {
		t.Fatalf("ch.Spec.Config[subject] was mutated to %q", ch.Spec.Config["subject"])
	}
	if err := SendTo(context.Background(), c, ch, "", "Daily summary"); err != nil {
		t.Fatalf("SendTo default subject: %v", err)
	}
	if len(captured) != 2 {
		t.Fatalf("captured %d emails, want 2", len(captured))
	}
	if !strings.Contains(captured[0].msg, "Subject: Urgent Alert\r\n") || captured[0].to[0] != "oncall@example.com" {
		t.Errorf("first email = %+v, want Urgent Alert to oncall@example.com", captured[0])
	}
	if !strings.Contains(captured[1].msg, "Subject: Default Subject\r\n") || captured[1].to[0] != "ops@example.com" {
		t.Errorf("second email = %+v, want Default Subject to ops@example.com", captured[1])
	}
}

func TestSendSMTPRejectsHeaderInjectionAndRedactsPassword(t *testing.T) {
	oldSendMail := SMTPSendMail
	t.Cleanup(func() { SMTPSendMail = oldSendMail })

	const secretPass = "super-secret-smtp-password"
	user := "bot@example.com"
	b64Pass := base64.StdEncoding.EncodeToString([]byte(secretPass))
	b64Plain := base64.StdEncoding.EncodeToString([]byte("\x00" + user + "\x00" + secretPass))

	called := 0
	SMTPSendMail = func(context.Context, string, smtp.Auth, string, []string, []byte) error {
		called++
		return errors.New("535 auth failed for " + secretPass + " (" + b64Pass + " / " + b64Plain + ")")
	}

	base := Message{
		Type:   agentsv1alpha1.ChannelSMTP,
		Token:  secretPass,
		Target: "ops@example.com",
		Config: map[string]string{"host": "smtp.example.com", "from": "noreply@example.com", "username": user},
		Text:   "hello",
	}

	// Control chars in subject/target/from are rejected as ErrChannelMisconfigured before touching SMTP.
	injectedSubject := base
	injectedSubject.Subject = "Hello\r\nBcc: evil@attacker.com"
	if err := Send(context.Background(), injectedSubject); !errors.Is(err, ErrChannelMisconfigured) {
		t.Fatalf("CRLF subject err = %v, want ErrChannelMisconfigured", err)
	}
	injectedTarget := base
	injectedTarget.Target = "ops@example.com\r\nBcc: evil@attacker.com"
	if err := Send(context.Background(), injectedTarget); !errors.Is(err, ErrChannelMisconfigured) {
		t.Fatalf("CRLF target err = %v, want ErrChannelMisconfigured", err)
	}
	if called != 0 {
		t.Fatalf("SMTPSendMail called %d times for header injection attempts", called)
	}

	// SMTP errors never leak the password or its base64 encodings.
	err := Send(context.Background(), base)
	if err == nil {
		t.Fatal("expected SMTP failure")
	}
	for _, needle := range []string{secretPass, b64Pass, b64Plain} {
		if strings.Contains(err.Error(), needle) {
			t.Errorf("SMTP error leaked secret %q: %v", needle, err)
		}
	}
}

func TestSendSMTPTarpitHonorsContextDeadlineAndIPv6(t *testing.T) {
	// 1. A tarpitted SMTP listener that accepts TCP but never sends a banner
	// must be interrupted by ctx timeout rather than blocking indefinitely.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var accepted []net.Conn
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			accepted = append(accepted, c)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-done
		for _, c := range accepted {
			_ = c.Close()
		}
	})

	host, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = Send(ctx, Message{
		Type:   agentsv1alpha1.ChannelSMTP,
		Token:  "pass",
		Target: "ops@example.com",
		Config: map[string]string{"host": host, "port": port, "from": "noreply@example.com"},
		Text:   "hello",
	})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected tarpitted SMTP send to fail on context timeout")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("tarpit err = %v, want DeadlineExceeded", err)
	}
	if elapsed > 2*time.Second {
		t.Errorf("tarpitted SMTP send blocked for %v, want prompt timeout", elapsed)
	}

	// 2. IPv6 literals are formatted with net.JoinHostPort (brackets).
	oldSendMail := SMTPSendMail
	t.Cleanup(func() { SMTPSendMail = oldSendMail })
	var gotAddr string
	SMTPSendMail = func(_ context.Context, addr string, _ smtp.Auth, _ string, _ []string, _ []byte) error {
		gotAddr = addr
		return nil
	}
	if err := Send(context.Background(), Message{
		Type:   agentsv1alpha1.ChannelSMTP,
		Token:  "pass",
		Target: "ops@example.com",
		Config: map[string]string{"host": "::1", "port": "2525", "from": "noreply@example.com"},
		Text:   "ipv6",
	}); err != nil {
		t.Fatalf("ipv6 SMTP send: %v", err)
	}
	if gotAddr != "[::1]:2525" {
		t.Fatalf("SMTP addr = %q, want [::1]:2525", gotAddr)
	}
}

func TestSendHTTPRejectsRedirects(t *testing.T) {
	var targetHits atomic.Int32
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectTarget.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirectTarget.URL+"/secret", http.StatusFound)
	}))
	defer redirector.Close()

	prevTG := TelegramAPI
	TelegramAPI = redirector.URL
	t.Cleanup(func() { TelegramAPI = prevTG })

	err := Send(context.Background(), Message{
		Type:   agentsv1alpha1.ChannelTelegram,
		Token:  "bot-token",
		Target: "42",
		Text:   "no redirect",
	})
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("redirect err = %v, want HTTP 302 refusal", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("httpClient followed redirect %d times", targetHits.Load())
	}
}

func TestSendDiscordWebhookAllowlistAndPathEscape(t *testing.T) {
	// 1. Disallowed webhook URLs are rejected as ErrChannelMisconfigured (SSRF guard).
	for _, bad := range []string{
		"https://internal.cluster.local/admin",
		"http://169.254.169.254/latest/meta-data",
		"https://evil.example/api/webhooks/1/2",
		"https://discord.com@evil.example/api/webhooks/1/2",
		"https://discord.com/api/webhooks/",
		"https://discord.com/api/webhooks/../../v10/users/@me",
		"ftp://discord.com/api/webhooks/1/2",
	} {
		err := Send(context.Background(), Message{
			Type:   agentsv1alpha1.ChannelDiscord,
			Target: bad,
			Text:   "hello",
		})
		if !errors.Is(err, ErrChannelMisconfigured) {
			t.Errorf("discord target %q: err = %v, want ErrChannelMisconfigured", bad, err)
		}
	}
	for _, good := range []string{
		"https://discord.com/api/webhooks/123456/token_abc",
		"https://discordapp.com/api/webhooks/123456/token_abc",
	} {
		if !isDiscordWebhookURL(good) {
			t.Errorf("isDiscordWebhookURL(%q) = false, want true", good)
		}
	}

	// 2. Discord bot mode path-escapes channel ID so "/" or ".." cannot traverse API paths.
	var gotEscapedPath string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotEscapedPath = r.URL.EscapedPath()
		w.WriteHeader(http.StatusOK)
	}))
	defer api.Close()
	prevDiscord := DiscordAPI
	DiscordAPI = api.URL
	t.Cleanup(func() { DiscordAPI = prevDiscord })

	if err := Send(context.Background(), Message{
		Type:   agentsv1alpha1.ChannelDiscord,
		Token:  "bot-token",
		Target: "123/../evil",
		Text:   "hello",
	}); err != nil {
		t.Fatalf("discord bot send: %v", err)
	}
	if want := "/channels/123%2F..%2Fevil/messages"; gotEscapedPath != want {
		t.Fatalf("discord escaped path = %q, want %q", gotEscapedPath, want)
	}
}

func TestPermanentMisconfigurationsWrapErrChannelMisconfigured(t *testing.T) {
	cases := []struct {
		name string
		msg  Message
	}{
		{"unknown type", Message{Type: "carrier-pigeon", Target: "home", Text: "hi"}},
		{"telegram missing token", Message{Type: agentsv1alpha1.ChannelTelegram, Target: "42", Text: "hi"}},
		{"slack missing token", Message{Type: agentsv1alpha1.ChannelSlack, Target: "C123", Text: "hi"}},
		{"slack disallowed webhook host", Message{Type: agentsv1alpha1.ChannelSlack, Target: "https://evil.example/services/T/B/X", Text: "hi"}},
		{"discord missing token", Message{Type: agentsv1alpha1.ChannelDiscord, Target: "12345", Text: "hi"}},
		{"smtp missing host", Message{Type: agentsv1alpha1.ChannelSMTP, Target: "ops@example.com", Config: map[string]string{"from": "a@example.com"}, Text: "hi"}},
		{"smtp missing from", Message{Type: agentsv1alpha1.ChannelSMTP, Target: "ops@example.com", Config: map[string]string{"host": "smtp.example.com"}, Text: "hi"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Send(context.Background(), tc.msg)
			if !errors.Is(err, ErrChannelMisconfigured) {
				t.Errorf("err = %v, want ErrChannelMisconfigured", err)
			}
		})
	}
}

type failingReader struct {
	client.Reader
	err error
}

func (f failingReader) Get(_ context.Context, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
	return f.err
}

func TestReadCredentialWrapsUnexpectedErrors(t *testing.T) {
	ch := &agentsv1alpha1.Channel{
		ObjectMeta: metav1.ObjectMeta{Name: "tg"},
		Spec: agentsv1alpha1.ChannelSpec{
			Type:      agentsv1alpha1.ChannelTelegram,
			Target:    "42",
			SecretRef: &agentsv1alpha1.LocalObjectReference{Name: "tg-secret"},
		},
	}

	// Missing secret -> ErrNoCredential.
	if _, err := ReadCredential(context.Background(), fakes.Client(ch), ch); !errors.Is(err, ErrNoCredential) {
		t.Fatalf("missing secret err = %v, want ErrNoCredential", err)
	}

	// Unexpected API failure -> ErrCredentialRead.
	boom := errors.New("etcd backend failed reading secret tg-secret")
	if _, err := ReadCredential(context.Background(), failingReader{err: boom}, ch); !errors.Is(err, ErrCredentialRead) {
		t.Fatalf("unexpected secret read err = %v, want ErrCredentialRead", err)
	}
}
