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
	"errors"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestVerifySlack(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	body := []byte(`{"type":"event_callback"}`)
	for name, tc := range map[string]struct {
		ts     int64
		secret string
		sign   string
		want   error
	}{
		"signed now":       {ts: now.Unix(), secret: "s", sign: "s"},
		"wrong secret":     {ts: now.Unix(), secret: "s", sign: "t", want: ErrSignatureInvalid},
		"replayed later":   {ts: now.Add(-10 * time.Minute).Unix(), secret: "s", sign: "s", want: ErrSignatureStale},
		"no secret stored": {ts: now.Unix(), secret: "", sign: "s", want: ErrNoSecret},
	} {
		r := httptest.NewRequest("POST", "/", nil)
		ts := strconv.FormatInt(tc.ts, 10)
		r.Header.Set("X-Slack-Request-Timestamp", ts)
		r.Header.Set("X-Slack-Signature", SlackSignature(tc.sign, ts, body))
		if err := VerifySlack(tc.secret, r, body, now); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}

func TestVerifyTelegram(t *testing.T) {
	r := httptest.NewRequest("POST", "/", nil)
	r.Header.Set("X-Telegram-Bot-Api-Secret-Token", "abc")
	if err := VerifyTelegram("abc", r); err != nil {
		t.Error(err)
	}
	if err := VerifyTelegram("abd", r); !errors.Is(err, ErrSignatureInvalid) {
		t.Errorf("a wrong token: %v", err)
	}
	if err := VerifyTelegram("", r); !errors.Is(err, ErrNoSecret) {
		t.Errorf("no secret: %v", err)
	}
}

func TestParse(t *testing.T) {
	if got := ParseTelegram([]byte(`{"update_id":7,"message":{"text":"hi","chat":{"id":42},"from":{"is_bot":false}}}`)); got != (Inbound{Text: "hi", Chat: "42", ID: "7"}) {
		t.Errorf("telegram = %+v", got)
	}
	if got := ParseTelegram([]byte(`{"update_id":8,"message":{"text":"me","chat":{"id":42},"from":{"is_bot":true}}}`)); got.Text != "" {
		t.Errorf("a bot's own message reads as %+v", got)
	}
	if got := ParseSlack([]byte(`{"type":"event_callback","event_id":"E1","event":{"type":"message","text":"hey","channel":"C1","ts":"1.2"}}`)); got != (Inbound{Text: "hey", Chat: "C1", ID: "E1"}) {
		t.Errorf("slack = %+v", got)
	}
	if got := SlackChallenge([]byte(`{"type":"url_verification","challenge":"xyz"}`)); got != "xyz" {
		t.Errorf("challenge = %q", got)
	}
}
