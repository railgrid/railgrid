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
	"net/smtp"
	"strings"
	"testing"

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
	SMTPSendMail = func(addr string, _ smtp.Auth, from string, to []string, msg []byte) error {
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
	SMTPSendMail = func(string, smtp.Auth, string, []string, []byte) error {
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

	// Control chars in subject/target/from are rejected before touching SMTP.
	injectedSubject := base
	injectedSubject.Subject = "Hello\r\nBcc: evil@attacker.com"
	if err := Send(context.Background(), injectedSubject); err == nil {
		t.Fatal("expected CRLF subject to be rejected")
	}
	injectedTarget := base
	injectedTarget.Target = "ops@example.com\r\nBcc: evil@attacker.com"
	if err := Send(context.Background(), injectedTarget); err == nil {
		t.Fatal("expected CRLF target to be rejected")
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
