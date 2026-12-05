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

package inboundtoken

import (
	"strings"
	"testing"
)

func TestTokensAreStableAndSeparate(t *testing.T) {
	key := []byte("k")
	a := Token(key, Webhook, "c1", "deploys")
	if a == "" || a != Token(key, Webhook, "c1", "deploys") {
		t.Fatalf("a token is derived the same way every time, got %q", a)
	}
	for name, other := range map[string]string{
		"another purpose":   Token(key, Channel, "c1", "deploys"),
		"another workspace": Token(key, Webhook, "c2", "deploys"),
		"another name":      Token(key, Webhook, "c1", "deploys2"),
		"another key":       Token([]byte("j"), Webhook, "c1", "deploys"),
	} {
		if other == a {
			t.Errorf("%s gives the same token", name)
		}
	}
	if !Valid(key, Webhook, "c1", "deploys", a) || Valid(key, Channel, "c1", "deploys", a) {
		t.Error("Valid does not agree with Token")
	}
	if Token(nil, Webhook, "c1", "deploys") != "" || Valid(nil, Webhook, "c1", "deploys", "") {
		t.Error("no key mints nothing and accepts nothing")
	}
}

func TestURL(t *testing.T) {
	got := URL("https://hooks.example.com/", []byte("k"), Webhook, "c1", "deploys")
	if !strings.HasPrefix(got, "https://hooks.example.com/webhooks/c1/deploys/") || strings.HasSuffix(got, "/") {
		t.Errorf("URL = %q", got)
	}
	if got := URL("https://hooks.example.com", []byte("k"), Channel, "c1", "tg"); !strings.HasPrefix(got, "https://hooks.example.com/channels/c1/tg/") {
		t.Errorf("channel URL = %q", got)
	}
	if URL("", []byte("k"), Webhook, "c1", "x") != "" || URL("https://x", nil, Webhook, "c1", "x") != "" {
		t.Error("no base or no key mints no URL")
	}
}
