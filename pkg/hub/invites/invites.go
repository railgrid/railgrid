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

// Package invites signs and verifies stateless HMAC-SHA256 invitation tokens
// used by /join/<token>. Tokens carry no email or secret material; the hub
// looks up live Membership and User state when a link is opened.
package invites

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// TokenTTL is how long a minted /join/<token> link remains valid.
	// The underlying pending Membership stays active until accepted or revoked.
	TokenTTL = 7 * 24 * time.Hour

	tokenVersion    = 1
	maxInviterRunes = 120
	maxTokenLength  = 2048
	minKeyBytes     = 32
	hmacDomain      = "railgrid:invite:v1\n"
)

// ErrInvalidToken is returned when a token is malformed, unsigned, or fails
// HMAC verification.
var ErrInvalidToken = errors.New("invalid invite token")

// Payload is the signed claims embedded in a /join/<token> URL.
type Payload struct {
	V         int    `json:"v"`
	Org       string `json:"org"`
	Workspace string `json:"ws,omitempty"`
	User      string `json:"u"`
	Inviter   string `json:"by,omitempty"`
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
}

// Sign encodes and HMAC-signs p under key.
func Sign(key []byte, p Payload) (string, error) {
	if len(key) < minKeyBytes {
		return "", errors.New("invite signing key must be at least 32 bytes")
	}
	if p.Org == "" || p.User == "" || p.ExpiresAt <= 0 {
		return "", errors.New("invite token payload requires org, user, and positive expiresAt")
	}
	p.V = tokenVersion
	p.Inviter = truncateRunes(strings.TrimSpace(p.Inviter), maxInviterRunes)

	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	mac := computeMAC(key, encoded)
	return encoded + "." + base64.RawURLEncoding.EncodeToString(mac), nil
}

// Verify checks token's signature and structure against key. When the signature
// is valid but now is past ExpiresAt, it returns (payload, true, nil).
func Verify(key []byte, token string, now time.Time) (Payload, bool, error) {
	if len(key) < minKeyBytes || token == "" || len(token) > maxTokenLength {
		return Payload{}, false, ErrInvalidToken
	}
	encoded, sigEncoded, ok := strings.Cut(token, ".")
	if !ok || encoded == "" || sigEncoded == "" || strings.Contains(sigEncoded, ".") {
		return Payload{}, false, ErrInvalidToken
	}
	if len(sigEncoded) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
		return Payload{}, false, ErrInvalidToken
	}
	sig, err := base64.RawURLEncoding.Strict().DecodeString(sigEncoded)
	if err != nil || len(sig) != sha256.Size {
		return Payload{}, false, ErrInvalidToken
	}
	want := computeMAC(key, encoded)
	if !hmac.Equal(sig, want) {
		return Payload{}, false, ErrInvalidToken
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return Payload{}, false, ErrInvalidToken
	}
	var p Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return Payload{}, false, ErrInvalidToken
	}
	if p.V != tokenVersion || p.Org == "" || p.User == "" || p.ExpiresAt <= 0 {
		return Payload{}, false, ErrInvalidToken
	}
	if now.Unix() > p.ExpiresAt {
		return p, true, nil
	}
	return p, false, nil
}

func computeMAC(key []byte, encodedPayload string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(hmacDomain))
	h.Write([]byte(encodedPayload))
	return h.Sum(nil)
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i]
		}
		n++
	}
	return s
}
