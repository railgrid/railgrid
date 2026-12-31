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

package invites

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func testKey(b byte) []byte {
	return bytes.Repeat([]byte{b}, 32)
}

func TestSignAndVerifyRoundTrip(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	key := testKey(7)

	// Org-scoped invite with inviter truncation.
	longName := "  " + strings.Repeat("é", 150) + "  "
	tok, err := Sign(key, Payload{
		Org:       "org-123",
		User:      "invited-abc",
		Inviter:   longName,
		IssuedAt:  now.Unix(),
		ExpiresAt: now.Add(TokenTTL).Unix(),
	})
	if err != nil {
		t.Fatalf("Sign org token: %v", err)
	}
	got, expired, err := Verify(key, tok, now.Add(time.Hour))
	if err != nil || expired {
		t.Fatalf("Verify org token = (%+v, %v, %v)", got, expired, err)
	}
	if got.V != 1 || got.Org != "org-123" || got.Workspace != "" || got.User != "invited-abc" {
		t.Fatalf("unexpected payload: %+v", got)
	}
	if n := utf8.RuneCountInString(got.Inviter); n != maxInviterRunes {
		t.Fatalf("inviter rune count = %d, want %d", n, maxInviterRunes)
	}

	// Workspace-scoped invite.
	wsTok, err := Sign(key, Payload{
		Org:       "org-123",
		Workspace: "ws-456",
		User:      "invited-abc",
		Inviter:   "Alice",
		IssuedAt:  now.Unix(),
		ExpiresAt: now.Add(TokenTTL).Unix(),
	})
	if err != nil {
		t.Fatalf("Sign workspace token: %v", err)
	}
	gotWS, expired, err := Verify(key, wsTok, now.Add(TokenTTL))
	if err != nil || expired {
		t.Fatalf("Verify at exact expiry boundary = (%+v, %v, %v)", gotWS, expired, err)
	}
	if gotWS.Workspace != "ws-456" || gotWS.Inviter != "Alice" {
		t.Fatalf("unexpected workspace payload: %+v", gotWS)
	}

	// One second past expiry reports expired=true with valid payload.
	gotExp, expired, err := Verify(key, wsTok, now.Add(TokenTTL+time.Second))
	if err != nil || !expired || gotExp.Org != "org-123" {
		t.Fatalf("Verify past expiry = (%+v, %v, %v), want expired=true", gotExp, expired, err)
	}
}

func TestVerifyRejectsTamperingWrongKeyAndMalformedTokens(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	key := testKey(1)
	otherKey := testKey(2)

	tok, err := Sign(key, Payload{
		Org:       "org-1",
		User:      "invited-1",
		IssuedAt:  now.Unix(),
		ExpiresAt: now.Add(TokenTTL).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := Verify(otherKey, tok, now); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("wrong key err = %v, want ErrInvalidToken", err)
	}

	enc, sig, _ := strings.Cut(tok, ".")
	tamperedPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"org":"org-2","u":"invited-1","iat":1,"exp":9999999999}`))
	for name, bad := range map[string]string{
		"empty":            "",
		"no separator":     enc,
		"extra separator":  tok + ".extra",
		"empty sig":        enc + ".",
		"tampered payload": tamperedPayload + "." + sig,
		"tampered sig":     enc + "." + sig[:len(sig)-1] + "A",
		"newline in sig":   enc + "." + sig[:5] + "\n" + sig[5:],
		"newline payload":  enc[:5] + "\r\n" + enc[5:] + "." + sig,
		"too long":         strings.Repeat("a", maxTokenLength+1),
	} {
		if _, _, err := Verify(key, bad, now); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("%s: err = %v, want ErrInvalidToken", name, err)
		}
	}

	if _, err := Sign([]byte("short"), Payload{Org: "o", User: "u", ExpiresAt: 10}); err == nil {
		t.Error("expected Sign to reject short key")
	}
	if _, err := Sign(key, Payload{Org: "", User: "u", ExpiresAt: 10}); err == nil {
		t.Error("expected Sign to reject empty org")
	}
}
