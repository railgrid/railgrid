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

package turnauth

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testKey(seedByte byte) ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{seedByte}, ed25519.SeedSize))
}

func TestSignAndVerifyModes(t *testing.T) {
	priv := testKey(1)
	pub := priv.Public().(ed25519.PublicKey)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	v := NewStaticVerifier(pub)
	v.SetClock(func() time.Time { return now })

	t.Run("interactive private", func(t *testing.T) {
		tok, err := Sign(priv, Claims{
			Audience:          "worksuite.railgrid.ai",
			Subject:           "system:serviceaccount:default:agent-helper-abc",
			Cluster:           "cluster1",
			TurnID:            "turn-1",
			Mode:              ModeInteractive,
			ActUser:           "railgrid:alice@example.com",
			ActGroups:         []string{"system:authenticated", "team:eng"},
			SessionVisibility: VisibilityPrivate,
		}, now)
		if err != nil {
			t.Fatalf("Sign: %v", err)
		}
		actor, err := v.Verify(t.Context(), tok, "worksuite.railgrid.ai", "cluster1", "system:serviceaccount:default:agent-helper-abc")
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		if actor.Mode != ModeInteractive || actor.Visibility != VisibilityPrivate || actor.TurnID != "turn-1" {
			t.Fatalf("actor = %+v", actor)
		}
		if actor.User == nil || actor.User.GetName() != "railgrid:alice@example.com" || !slices.Equal(actor.User.GetGroups(), []string{"system:authenticated", "team:eng"}) {
			t.Fatalf("actor.User = %+v", actor.User)
		}
	})

	t.Run("interactive shared", func(t *testing.T) {
		tok, err := Sign(priv, Claims{
			Audience:          "worksuite.railgrid.ai",
			Subject:           "system:serviceaccount:default:agent-helper-abc",
			Cluster:           "cluster1",
			TurnID:            "turn-2",
			Mode:              ModeInteractive,
			ActUser:           "railgrid:bob@example.com",
			SessionVisibility: VisibilityShared,
		}, now)
		if err != nil {
			t.Fatalf("Sign: %v", err)
		}
		actor, err := v.Verify(t.Context(), tok, "worksuite.railgrid.ai", "cluster1", "system:serviceaccount:default:agent-helper-abc")
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		if actor.Mode != ModeInteractive || actor.Visibility != VisibilityShared || actor.User.GetName() != "railgrid:bob@example.com" {
			t.Fatalf("actor = %+v", actor)
		}
	})

	t.Run("autonomous", func(t *testing.T) {
		tok, err := Sign(priv, Claims{
			Audience: "worksuite.railgrid.ai",
			Subject:  "system:serviceaccount:default:agent-helper-abc",
			Cluster:  "cluster1",
			TurnID:   "turn-3",
			Mode:     ModeAutonomous,
		}, now)
		if err != nil {
			t.Fatalf("Sign: %v", err)
		}
		actor, err := v.Verify(t.Context(), tok, "worksuite.railgrid.ai", "cluster1", "system:serviceaccount:default:agent-helper-abc")
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		if actor.Mode != ModeAutonomous || actor.User != nil || actor.TurnID != "turn-3" {
			t.Fatalf("actor = %+v", actor)
		}
	})
}

func TestSignRejectsInvalidClaims(t *testing.T) {
	priv := testKey(2)
	now := time.Now()
	const validSA = "system:serviceaccount:default:agent-helper-0123456789"
	cases := map[string]Claims{
		"system actor prefix": {
			Audience: "a", Subject: validSA, Cluster: "c", TurnID: "t",
			Mode: ModeInteractive, ActUser: "system:serviceaccount:default:x", SessionVisibility: VisibilityPrivate,
		},
		"bare system actor": {
			Audience: "a", Subject: validSA, Cluster: "c", TurnID: "t",
			Mode: ModeInteractive, ActUser: "system", SessionVisibility: VisibilityPrivate,
		},
		"disallowed system group": {
			Audience: "a", Subject: validSA, Cluster: "c", TurnID: "t",
			Mode: ModeInteractive, ActUser: "alice", ActGroups: []string{"system:masters"}, SessionVisibility: VisibilityPrivate,
		},
		"blank group": {
			Audience: "a", Subject: validSA, Cluster: "c", TurnID: "t",
			Mode: ModeInteractive, ActUser: "alice", ActGroups: []string{""}, SessionVisibility: VisibilityPrivate,
		},
		"too many groups": {
			Audience: "a", Subject: validSA, Cluster: "c", TurnID: "t",
			Mode: ModeInteractive, ActUser: "alice", ActGroups: makeGroups(maxActGroups + 1), SessionVisibility: VisibilityPrivate,
		},
		"control char in group": {
			Audience: "a", Subject: validSA, Cluster: "c", TurnID: "t",
			Mode: ModeInteractive, ActUser: "alice", ActGroups: []string{"team:a\nb"}, SessionVisibility: VisibilityPrivate,
		},
		"bare sa prefix subject": {
			Audience: "a", Subject: "system:serviceaccount:", Cluster: "c", TurnID: "t",
			Mode: ModeAutonomous,
		},
		"empty sa name subject": {
			Audience: "a", Subject: "system:serviceaccount:default:", Cluster: "c", TurnID: "t",
			Mode: ModeAutonomous,
		},
		"extra colon in subject": {
			Audience: "a", Subject: "system:serviceaccount:default:a:b", Cluster: "c", TurnID: "t",
			Mode: ModeAutonomous,
		},
		"missing visibility": {
			Audience: "a", Subject: validSA, Cluster: "c", TurnID: "t",
			Mode: ModeInteractive, ActUser: "alice",
		},
		"autonomous with act_user": {
			Audience: "a", Subject: validSA, Cluster: "c", TurnID: "t",
			Mode: ModeAutonomous, ActUser: "alice",
		},
		"unknown mode": {
			Audience: "a", Subject: validSA, Cluster: "c", TurnID: "t",
			Mode: "delegated",
		},
		"negative iat": {
			Audience: "a", Subject: validSA, Cluster: "c", TurnID: "t",
			Mode: ModeAutonomous, IssuedAt: -1,
		},
		"exp before iat": {
			Audience: "a", Subject: validSA, Cluster: "c", TurnID: "t",
			Mode: ModeAutonomous, IssuedAt: 100, ExpiresAt: 99,
		},
		"lifetime exceeds MaxTTL": {
			Audience: "a", Subject: validSA, Cluster: "c", TurnID: "t",
			Mode: ModeAutonomous, IssuedAt: now.Unix(), ExpiresAt: now.Add(MaxTTL + time.Second).Unix(),
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Sign(priv, c, now); err == nil {
				t.Fatalf("expected error for %s", name)
			}
		})
	}
}

func makeGroups(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = "team:g"
	}
	return out
}

func signRaw(t *testing.T, priv ed25519.PrivateKey, headerJSON, payloadJSON []byte) string {
	t.Helper()
	input := base64.RawURLEncoding.EncodeToString(headerJSON) + "." + base64.RawURLEncoding.EncodeToString(payloadJSON)
	return input + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, []byte(input)))
}

func TestIsAgentServiceAccount(t *testing.T) {
	valid := []string{
		"system:serviceaccount:default:agent-helper-0123456789",
		"system:serviceaccount:default:agent-my.agent-1-abcdef0123",
		"system:serviceaccount:default:agent-a-0000000000",
	}
	for _, u := range valid {
		if !IsAgentServiceAccount(u) {
			t.Errorf("IsAgentServiceAccount(%q) = false, want true", u)
		}
	}
	invalid := []string{
		"system:serviceaccount:default:my-workspace-token",
		"system:serviceaccount:default:agent-helper",
		"system:serviceaccount:default:agent--0123456789",
		"system:serviceaccount:default:agent-helper-012345678",
		"system:serviceaccount:default:agent-helper-01234567890",
		"system:serviceaccount:default:agent-helper-012345678A",
		"system:serviceaccount:default:agent-helper-012345678g",
		"system:serviceaccount:other:agent-helper-0123456789",
		"system:serviceaccount:default:project-helper-0123456789",
		"railgrid:alice@example.com",
		"",
	}
	for _, u := range invalid {
		if IsAgentServiceAccount(u) {
			t.Errorf("IsAgentServiceAccount(%q) = true, want false", u)
		}
	}
}

func TestVerifyStrictParsingAndClaims(t *testing.T) {
	priv := testKey(5)
	pub := priv.Public().(ed25519.PublicKey)
	kid := KeyID(pub)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	v := NewStaticVerifier(pub)
	v.SetClock(func() time.Time { return now })
	const sa = "system:serviceaccount:default:agent-helper-0123456789"
	hdr, _ := json.Marshal(jwsHeader{Algorithm: Algorithm, Type: TokenType, KeyID: kid})

	validTok, err := Sign(priv, Claims{
		Audience: "worksuite.railgrid.ai", Subject: sa, Cluster: "c1", TurnID: "t1",
		Mode: ModeInteractive, ActUser: "alice", SessionVisibility: VisibilityPrivate,
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	// Whitespace around or inside token rejected (no TrimSpace).
	for name, tok := range map[string]string{
		"leading space":  " " + validTok,
		"trailing nl":    validTok + "\n",
		"embedded cr":    strings.Replace(validTok, ".", ".\r", 1),
		"oversized":      strings.Repeat("a", maxTokenBytes+1),
		"padded segment": validTok + "=",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := v.Verify(t.Context(), tok, "worksuite.railgrid.ai", "c1", sa); !errors.Is(err, ErrInvalidToken) {
				t.Errorf("%s: got err=%v, want ErrInvalidToken", name, err)
			}
		})
	}

	// Signature malleability: flip a trailing unused bit in the 86th char of parts[2].
	parts := strings.Split(validTok, ".")
	sigChars := []byte(parts[2])
	alphabet := "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	idx := strings.IndexByte(alphabet, sigChars[len(sigChars)-1])
	sigChars[len(sigChars)-1] = alphabet[idx^1]
	malleated := parts[0] + "." + parts[1] + "." + string(sigChars)
	if _, err := v.Verify(t.Context(), malleated, "worksuite.railgrid.ai", "c1", sa); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("malleated signature should be rejected, got err=%v", err)
	}

	// Strict header/claims JSON rejections.
	validClaimsMap := func() map[string]any {
		return map[string]any{
			"iss": Issuer, "aud": "worksuite.railgrid.ai", "sub": sa, "cluster": "c1",
			"turn_id": "t1", "mode": ModeInteractive, "act_user": "alice",
			"session_visibility": VisibilityPrivate, "iat": now.Unix(), "exp": now.Add(DefaultTTL).Unix(),
		}
	}
	mustJSON := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	badRaw := map[string]string{
		"crit header":          signRaw(t, priv, []byte(`{"alg":"EdDSA","typ":"railgrid-turn+jwt","kid":"`+kid+`","crit":["exp"]}`), mustJSON(validClaimsMap())),
		"wrong case header":    signRaw(t, priv, []byte(`{"ALG":"EdDSA","typ":"railgrid-turn+jwt","kid":"`+kid+`"}`), mustJSON(validClaimsMap())),
		"duplicate header key": signRaw(t, priv, []byte(`{"alg":"none","alg":"EdDSA","typ":"railgrid-turn+jwt","kid":"`+kid+`"}`), mustJSON(validClaimsMap())),
		"trailing header JSON": signRaw(t, priv, append(hdr, []byte(` {}`)...), mustJSON(validClaimsMap())),
		"nbf claim rejected":   signRaw(t, priv, hdr, func() []byte { m := validClaimsMap(); m["nbf"] = now.Unix(); return mustJSON(m) }()),
		"wrong case claim":     signRaw(t, priv, hdr, []byte(`{"iss":"railgrid:turns","aud":"worksuite.railgrid.ai","sub":"`+sa+`","cluster":"c1","turn_id":"t1","mode":"autonomous","iat":1798804800,"exp":1798804860,"Act_User":"alice"}`)),
		"duplicate claim key":  signRaw(t, priv, hdr, []byte(`{"iss":"railgrid:turns","aud":"worksuite.railgrid.ai","sub":"`+sa+`","cluster":"c1","turn_id":"t1","mode":"interactive","act_user":"bob","act_user":"alice","session_visibility":"private","iat":1798804800,"exp":1798804860}`)),
		"trailing claim JSON":  signRaw(t, priv, hdr, append(mustJSON(validClaimsMap()), []byte(` 1`)...)),
		"not yet valid": signRaw(t, priv, hdr, func() []byte {
			m := validClaimsMap()
			m["iat"] = now.Add(ClockSkew + 2*time.Second).Unix()
			m["exp"] = now.Add(DefaultTTL).Unix()
			return mustJSON(m)
		}()),
		"exp <= iat": signRaw(t, priv, hdr, func() []byte { m := validClaimsMap(); m["exp"] = m["iat"]; return mustJSON(m) }()),
		"lifetime > MaxTTL": signRaw(t, priv, hdr, func() []byte {
			m := validClaimsMap()
			m["exp"] = now.Add(MaxTTL + time.Second).Unix()
			return mustJSON(m)
		}()),
		"unexpected iss":             signRaw(t, priv, hdr, func() []byte { m := validClaimsMap(); m["iss"] = "other"; return mustJSON(m) }()),
		"whitespace turn_id":         signRaw(t, priv, hdr, func() []byte { m := validClaimsMap(); m["turn_id"] = "   "; return mustJSON(m) }()),
		"untrimmed act_user":         signRaw(t, priv, hdr, func() []byte { m := validClaimsMap(); m["act_user"] = " alice "; return mustJSON(m) }()),
		"bare system act_user":       signRaw(t, priv, hdr, func() []byte { m := validClaimsMap(); m["act_user"] = "system"; return mustJSON(m) }()),
		"system:masters act_group":   signRaw(t, priv, hdr, func() []byte { m := validClaimsMap(); m["act_groups"] = []string{"system:masters"}; return mustJSON(m) }()),
		"autonomous with act_groups": signRaw(t, priv, hdr, mustJSON(map[string]any{"iss": Issuer, "aud": "worksuite.railgrid.ai", "sub": sa, "cluster": "c1", "turn_id": "t1", "mode": ModeAutonomous, "act_groups": []string{"team:eng"}, "iat": now.Unix(), "exp": now.Add(DefaultTTL).Unix()})),
		"autonomous with visibility": signRaw(t, priv, hdr, mustJSON(map[string]any{"iss": Issuer, "aud": "worksuite.railgrid.ai", "sub": sa, "cluster": "c1", "turn_id": "t1", "mode": ModeAutonomous, "session_visibility": VisibilityPrivate, "iat": now.Unix(), "exp": now.Add(DefaultTTL).Unix()})),
	}
	for name, tok := range badRaw {
		t.Run(name, func(t *testing.T) {
			if _, err := v.Verify(t.Context(), tok, "worksuite.railgrid.ai", "c1", sa); !errors.Is(err, ErrInvalidToken) {
				t.Errorf("%s: got err=%v, want ErrInvalidToken", name, err)
			}
		})
	}
}

func TestVerifyRejectsTamperingAndMismatches(t *testing.T) {
	priv := testKey(3)
	other := testKey(4)
	pub := priv.Public().(ed25519.PublicKey)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	v := NewStaticVerifier(pub)
	v.SetClock(func() time.Time { return now })

	tok, err := Sign(priv, Claims{
		Audience:          "worksuite.railgrid.ai",
		Subject:           "system:serviceaccount:default:agent-1",
		Cluster:           "c1",
		TurnID:            "turn-1",
		Mode:              ModeInteractive,
		ActUser:           "alice",
		SessionVisibility: VisibilityPrivate,
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := v.Verify(t.Context(), tok, "other.railgrid.ai", "c1", "system:serviceaccount:default:agent-1"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("wrong aud: %v", err)
	}
	if _, err := v.Verify(t.Context(), tok, "worksuite.railgrid.ai", "c2", "system:serviceaccount:default:agent-1"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("wrong cluster: %v", err)
	}
	if _, err := v.Verify(t.Context(), tok, "worksuite.railgrid.ai", "c1", "system:serviceaccount:default:agent-2"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("wrong sub: %v", err)
	}
	if _, err := Sign(priv, Claims{
		Audience:          "worksuite.railgrid.ai",
		Subject:           "railgrid:admin@example.com",
		Cluster:           "c1",
		TurnID:            "turn-human",
		Mode:              ModeInteractive,
		ActUser:           "railgrid:admin@example.com",
		SessionVisibility: VisibilityPrivate,
	}, now); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("non-SA subject in Sign: %v", err)
	}
	// Even if signed with a trusted key bypassing validateClaimsForSign, Verify must reject non-SA subjects.
	humanClaims := Claims{
		Issuer:            Issuer,
		Audience:          "worksuite.railgrid.ai",
		Subject:           "railgrid:admin@example.com",
		Cluster:           "c1",
		TurnID:            "turn-human",
		Mode:              ModeInteractive,
		ActUser:           "railgrid:admin@example.com",
		SessionVisibility: VisibilityPrivate,
		IssuedAt:          now.Unix(),
		ExpiresAt:         now.Add(DefaultTTL).Unix(),
	}
	hHdr, _ := json.Marshal(jwsHeader{Algorithm: Algorithm, Type: TokenType, KeyID: KeyID(pub)})
	hBody, _ := json.Marshal(humanClaims)
	hIn := base64.RawURLEncoding.EncodeToString(hHdr) + "." + base64.RawURLEncoding.EncodeToString(hBody)
	hTok := hIn + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, []byte(hIn)))
	if _, err := v.Verify(t.Context(), hTok, "worksuite.railgrid.ai", "c1", "railgrid:admin@example.com"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("non-SA subject in Verify: %v", err)
	}

	// Forged signature with another key.
	parts := strings.Split(tok, ".")
	forgedSig := ed25519.Sign(other, []byte(parts[0]+"."+parts[1]))
	forged := parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(forgedSig)
	_, forgedErr := v.Verify(t.Context(), forged, "worksuite.railgrid.ai", "c1", "system:serviceaccount:default:agent-1")
	if !errors.Is(forgedErr, ErrInvalidToken) {
		t.Errorf("forged signature: %v", forgedErr)
	}
	if forgedErr != nil && strings.Contains(forgedErr.Error(), tok) {
		t.Errorf("error leaked raw token")
	}

	// Expired past clock skew.
	v.SetClock(func() time.Time { return now.Add(DefaultTTL + ClockSkew + time.Second) })
	if _, err := v.Verify(t.Context(), tok, "worksuite.railgrid.ai", "c1", "system:serviceaccount:default:agent-1"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("expired: %v", err)
	}

	// Wrong typ header.
	v.SetClock(func() time.Time { return now })
	badHdr, _ := json.Marshal(jwsHeader{Algorithm: Algorithm, Type: "JWT", KeyID: KeyID(pub)})
	p0 := base64.RawURLEncoding.EncodeToString(badHdr)
	sig := ed25519.Sign(priv, []byte(p0+"."+parts[1]))
	badTyp := p0 + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(sig)
	if _, err := v.Verify(t.Context(), badTyp, "worksuite.railgrid.ai", "c1", "system:serviceaccount:default:agent-1"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("wrong typ: %v", err)
	}

	// Wrong alg header.
	noneHdr, _ := json.Marshal(jwsHeader{Algorithm: "none", Type: TokenType, KeyID: KeyID(pub)})
	p0 = base64.RawURLEncoding.EncodeToString(noneHdr)
	sig = ed25519.Sign(priv, []byte(p0+"."+parts[1]))
	badAlg := p0 + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(sig)
	if _, err := v.Verify(t.Context(), badAlg, "worksuite.railgrid.ai", "c1", "system:serviceaccount:default:agent-1"); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("wrong alg: %v", err)
	}
}

func TestJWKSFetchRotationAndFailClosed(t *testing.T) {
	k1 := testKey(10)
	k2 := testKey(11)
	var mu sync.Mutex
	current := KeySet{Signing: k1}
	var fail atomic.Bool
	var hits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if fail.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		mu.Lock()
		ks := current
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(JWKS{Keys: PublicJWKs(ks)})
	}))
	defer srv.Close()

	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	v := NewVerifierWithURL(srv.URL, srv.Client())
	v.SetClock(func() time.Time { return now })

	const sa = "system:serviceaccount:default:agent-1"
	tok1, err := Sign(k1, Claims{
		Audience: "g", Subject: sa, Cluster: "c", TurnID: "t1", Mode: ModeAutonomous,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(t.Context(), tok1, "g", "c", sa); err != nil {
		t.Fatalf("verify tok1: %v", err)
	}
	if _, err := v.Verify(t.Context(), tok1, "g", "c", sa); err != nil {
		t.Fatalf("cached verify tok1: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 JWKS hit with cache, got %d", hits.Load())
	}

	// Rotate to k2 keeping k1 in Previous, advance past refresh backoff.
	mu.Lock()
	current = KeySet{Signing: k2, Previous: []ed25519.PublicKey{k1.Public().(ed25519.PublicKey)}}
	mu.Unlock()
	now = now.Add(jwksRefreshBackoff + time.Second)

	tok2, err := Sign(k2, Claims{
		Audience: "g", Subject: sa, Cluster: "c", TurnID: "t2", Mode: ModeAutonomous,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(t.Context(), tok2, "g", "c", sa); err != nil {
		t.Fatalf("verify tok2 after rotation: %v", err)
	}
	if _, err := v.Verify(t.Context(), tok1, "g", "c", sa); err != nil {
		t.Fatalf("verify previous key tok1 after rotation: %v", err)
	}
	if hits.Load() != 2 {
		t.Fatalf("expected JWKS refresh on unknown kid (2 hits), got %d", hits.Load())
	}

	// Unknown kid within backoff window must NOT trigger another JWKS fetch.
	k3 := testKey(12)
	tok3, err := Sign(k3, Claims{
		Audience: "g", Subject: sa, Cluster: "c", TurnID: "t3", Mode: ModeAutonomous,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(t.Context(), tok3, "g", "c", sa); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken for unknown kid, got %v", err)
	}
	if hits.Load() != 3 {
		t.Fatalf("expected 1 refresh for first unknown kid (3 hits), got %d", hits.Load())
	}
	if _, err := v.Verify(t.Context(), tok3, "g", "c", sa); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expected ErrInvalidToken within backoff, got %v", err)
	}
	if hits.Load() != 3 {
		t.Fatalf("expected unknown-kid backoff to suppress refresh (still 3 hits), got %d", hits.Load())
	}

	// Known key falls back during grace window when JWKS is transiently unavailable.
	fail.Store(true)
	now = now.Add(JWKSCacheTTL + time.Second)
	tok2Fresh, err := Sign(k2, Claims{
		Audience: "g", Subject: sa, Cluster: "c", TurnID: "t2-fresh", Mode: ModeAutonomous,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(t.Context(), tok2Fresh, "g", "c", sa); err != nil {
		t.Fatalf("expected grace fallback for known key when JWKS fails, got %v", err)
	}
	// Refresh failure backoff suppresses hammering JWKS on repeated failures.
	hitsAfterFail := hits.Load()
	if _, err := v.Verify(t.Context(), tok2Fresh, "g", "c", sa); err != nil {
		t.Fatalf("expected cached grace fallback during failure backoff, got %v", err)
	}
	if hits.Load() != hitsAfterFail {
		t.Fatalf("expected failure backoff to suppress refresh, hits %d -> %d", hitsAfterFail, hits.Load())
	}

	// Past grace window -> fails closed with ErrKeysUnavailable.
	now = now.Add(MaxTTL + time.Second)
	tok2Later, err := Sign(k2, Claims{
		Audience: "g", Subject: sa, Cluster: "c", TurnID: "t2-later", Mode: ModeAutonomous,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Verify(t.Context(), tok2Later, "g", "c", sa); !errors.Is(err, ErrKeysUnavailable) {
		t.Fatalf("expected ErrKeysUnavailable when JWKS fails past grace, got %v", err)
	}
}

func TestVerifierSingleflightAndNoRedirect(t *testing.T) {
	k1 := testKey(15)
	var hits atomic.Int32
	gate := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-gate
		_ = json.NewEncoder(w).Encode(JWKS{Keys: PublicJWKs(KeySet{Signing: k1})})
	}))
	defer srv.Close()

	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	v := NewVerifierWithURL(srv.URL, srv.Client())
	v.SetClock(func() time.Time { return now })
	const sa = "system:serviceaccount:default:agent-1"
	tok, err := Sign(k1, Claims{Audience: "g", Subject: sa, Cluster: "c", TurnID: "t1", Mode: ModeAutonomous}, now)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := v.Verify(t.Context(), tok, "g", "c", sa)
			errs <- err
		}()
	}
	time.Sleep(25 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Verify: %v", err)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("expected singleflight to coalesce into 1 JWKS fetch, got %d", hits.Load())
	}

	// Redirects are not followed.
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL, http.StatusFound)
	}))
	defer redirectSrv.Close()
	rv := NewVerifierWithURL(redirectSrv.URL, redirectSrv.Client())
	rv.SetClock(func() time.Time { return now })
	if _, err := rv.Verify(t.Context(), tok, "g", "c", sa); !errors.Is(err, ErrKeysUnavailable) {
		t.Fatalf("expected redirect to fail closed with ErrKeysUnavailable, got %v", err)
	}
}

func TestFetchJWKSValidationAndCaps(t *testing.T) {
	k1 := testKey(30)
	pub1 := k1.Public().(ed25519.PublicKey)
	kid1 := KeyID(pub1)

	cases := map[string]string{
		"oversized body": `{"keys":[` + strings.Repeat(" ", maxJWKSBytes) + `]}`,
		"duplicate kid": func() string {
			b, _ := json.Marshal(JWKS{Keys: []JWK{
				{KeyType: "OKP", Curve: "Ed25519", Use: "sig", Algorithm: Algorithm, KeyID: kid1, X: base64.RawURLEncoding.EncodeToString(pub1)},
				{KeyType: "OKP", Curve: "Ed25519", Use: "sig", Algorithm: Algorithm, KeyID: kid1, X: base64.RawURLEncoding.EncodeToString(pub1)},
			}})
			return string(b)
		}(),
		"empty alg/use/kid": func() string {
			b, _ := json.Marshal(JWKS{Keys: []JWK{
				{KeyType: "OKP", Curve: "Ed25519", X: base64.RawURLEncoding.EncodeToString(pub1)},
			}})
			return string(b)
		}(),
		"non-Ed25519 only": `{"keys":[{"kty":"RSA","n":"abc","e":"AQAB"}]}`,
		"too many keys": func() string {
			jwks := make([]JWK, maxJWKSKeys+1)
			for i := range jwks {
				k := testKey(byte(i + 40)).Public().(ed25519.PublicKey)
				jwks[i] = JWK{KeyType: "OKP", Curve: "Ed25519", Use: "sig", Algorithm: Algorithm, KeyID: KeyID(k), X: base64.RawURLEncoding.EncodeToString(k)}
			}
			b, _ := json.Marshal(JWKS{Keys: jwks})
			return string(b)
		}(),
		"trailing JSON": `{"keys":[]} {}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			v := NewVerifierWithURL(srv.URL, srv.Client())
			if _, err := v.fetchJWKS(t.Context()); !errors.Is(err, ErrKeysUnavailable) {
				t.Fatalf("%s: got err=%v, want ErrKeysUnavailable", name, err)
			}
		})
	}
}

func TestPublicJWKsCapped(t *testing.T) {
	ks := KeySet{Signing: testKey(1)}
	for i := 0; i < maxJWKSKeys+10; i++ {
		ks.Previous = append(ks.Previous, testKey(byte(i+2)).Public().(ed25519.PublicKey))
	}
	if got := len(PublicJWKs(ks)); got != maxJWKSKeys {
		t.Fatalf("PublicJWKs len = %d, want %d", got, maxJWKSKeys)
	}
}

func TestHubOrigin(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
		bad  bool
	}{
		{in: "https://api.railgrid.ai:6443/clusters/abc123", want: "https://api.railgrid.ai:6443"},
		{in: "https://api.railgrid.ai/services/foo/clusters/abc123", want: "https://api.railgrid.ai"},
		{in: "https://api.railgrid.ai/clusters/abc/services/foo", want: "https://api.railgrid.ai"},
		{in: "https://api.railgrid.ai/?q=1#frag", want: "https://api.railgrid.ai"},
		{in: "http://127.0.0.1:8080/", want: "http://127.0.0.1:8080"},
		{in: "ftp://api.railgrid.ai", bad: true},
		{in: "https://user:pass@api.railgrid.ai", bad: true},
		{in: "api.railgrid.ai:6443", bad: true},
		{in: "", bad: true},
	} {
		got, err := hubOrigin(tc.in)
		if tc.bad {
			if err == nil {
				t.Errorf("hubOrigin(%q) = %q, want error", tc.in, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("hubOrigin(%q) = (%q, %v), want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestCachedSignerSingleflightAndContextError(t *testing.T) {
	k1 := testKey(20)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	var fail atomic.Bool
	src := keySourceFunc(func(context.Context) (KeySet, error) {
		calls.Add(1)
		if fail.Load() {
			return KeySet{}, context.DeadlineExceeded
		}
		return KeySet{Signing: k1}, nil
	})
	signer := NewSigner(src, func() time.Time { return now })
	claims := Claims{Audience: "g", Subject: "system:serviceaccount:default:agent-1", Cluster: "c", TurnID: "t1", Mode: ModeAutonomous}
	if _, err := signer.Sign(t.Context(), claims); err != nil {
		t.Fatal(err)
	}
	if _, err := signer.Sign(t.Context(), claims); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 key load, got %d", calls.Load())
	}
	// Cache expired but store briefly unavailable -> falls back for DefaultTTL.
	fail.Store(true)
	now = now.Add(signerKeyCacheTTL + 5*time.Second)
	if _, err := signer.Sign(t.Context(), claims); err != nil {
		t.Fatalf("expected grace fallback: %v", err)
	}
	// Past grace window -> fails closed and preserves wrapped cause.
	now = now.Add(DefaultTTL + time.Second)
	if _, err := signer.Sign(t.Context(), claims); !errors.Is(err, ErrKeysUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected ErrKeysUnavailable wrapping DeadlineExceeded, got %v", err)
	}
}

type keySourceFunc func(context.Context) (KeySet, error)

func (f keySourceFunc) Keys(ctx context.Context) (KeySet, error) { return f(ctx) }
