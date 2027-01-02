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

package authentication

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/mux"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/railgrid/railgrid/pkg/addons/sdk/turnauth"
)

type staticTurnKeys struct {
	keys  turnauth.KeySet
	err   error
	calls atomic.Int32
}

func (s *staticTurnKeys) Keys(context.Context) (turnauth.KeySet, error) {
	s.calls.Add(1)
	return s.keys, s.err
}

func TestKCPTurnKeysEnsureAndRead(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: IdentityKeysSecretNamespace}})
	store := &KCPTurnKeys{source: turnauth.NewSecretKeySourceWithClient(client, IdentityKeysSecretNamespace, TurnKeysSecretName)}

	if err := store.Ensure(t.Context()); err != nil {
		t.Fatalf("Ensure first: %v", err)
	}
	first, err := store.Keys(t.Context())
	if err != nil {
		t.Fatalf("Keys first: %v", err)
	}
	if len(first.Signing) != ed25519.PrivateKeySize {
		t.Fatalf("unexpected signing key len %d", len(first.Signing))
	}

	// Second Ensure leaves existing Secret untouched.
	if err := store.Ensure(t.Context()); err != nil {
		t.Fatalf("Ensure second: %v", err)
	}
	second, err := store.Keys(t.Context())
	if err != nil {
		t.Fatalf("Keys second: %v", err)
	}
	if !bytes.Equal(first.Signing, second.Signing) {
		t.Fatal("Ensure overwrote existing turn identity key")
	}

	// Rotation keeps previous public key.
	sec, err := client.CoreV1().Secrets(IdentityKeysSecretNamespace).Get(t.Context(), TurnKeysSecretName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	oldPub := first.Signing.Public().(ed25519.PublicKey)
	sec.Data["signing.previous"] = oldPub
	sec.Data["signing.seed"] = bytes.Repeat([]byte{7}, ed25519.SeedSize)
	if _, err := client.CoreV1().Secrets(IdentityKeysSecretNamespace).Update(t.Context(), sec, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	rotated, err := store.Keys(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(rotated.Previous) != 1 || !bytes.Equal(rotated.Previous[0], oldPub) {
		t.Fatalf("unexpected previous keys: %+v", rotated.Previous)
	}
}

func TestHandleTurnJWKSAndVerifierRoundTrip(t *testing.T) {
	priv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{11}, ed25519.SeedSize))
	oldPriv := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{12}, ed25519.SeedSize))
	ks := turnauth.KeySet{
		Signing:  priv,
		Previous: []ed25519.PublicKey{oldPriv.Public().(ed25519.PublicKey)},
	}
	src := &staticTurnKeys{keys: ks}
	h := handleTurnJWKS(src)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, turnauth.PathTurnsJWKS, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", nosniff)
	}
	// Second request hits cache without re-reading backing KeySource.
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, turnauth.PathTurnsJWKS, nil))
	if rec2.Code != http.StatusOK || src.calls.Load() != 1 {
		t.Fatalf("expected cached JWKS hit (calls=%d, code=%d)", src.calls.Load(), rec2.Code)
	}
	// HEAD returns 200 with headers and empty body.
	headRec := httptest.NewRecorder()
	h.ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, turnauth.PathTurnsJWKS, nil))
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("HEAD status=%d bodyLen=%d", headRec.Code, headRec.Body.Len())
	}
	var doc turnauth.JWKS
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Keys) != 2 {
		t.Fatalf("expected 2 JWKs, got %d", len(doc.Keys))
	}
	// No private key material ("d") in response.
	if bytes.Contains(rec.Body.Bytes(), []byte(`"d"`)) {
		t.Fatalf("JWKS leaked private key material: %s", rec.Body.String())
	}

	srv := httptest.NewServer(h)
	defer srv.Close()
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	v := turnauth.NewVerifierWithURL(srv.URL, srv.Client())
	v.SetClock(func() time.Time { return now })

	tok, err := turnauth.Sign(oldPriv, turnauth.Claims{
		Audience: "worksuite.railgrid.ai", Subject: "system:serviceaccount:default:agent-a",
		Cluster: "c1", TurnID: "t1", Mode: turnauth.ModeInteractive,
		ActUser: "railgrid:alice", SessionVisibility: turnauth.VisibilityPrivate,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	actor, err := v.Verify(t.Context(), tok, "worksuite.railgrid.ai", "c1", "system:serviceaccount:default:agent-a")
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if actor.User.GetName() != "railgrid:alice" {
		t.Fatalf("actor.User = %v", actor.User)
	}

	// Unavailable keys return 503 with no-store and nosniff.
	errRec := httptest.NewRecorder()
	handleTurnJWKS(&staticTurnKeys{err: errors.New("kcp down")}).ServeHTTP(errRec, httptest.NewRequest(http.MethodGet, turnauth.PathTurnsJWKS, nil))
	if errRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("error status = %d, want 503", errRec.Code)
	}
	if errRec.Header().Get("Cache-Control") != "no-store" || errRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("503 missing security headers: %v", errRec.Header())
	}

	// Empty KeySet returns 503.
	emptyRec := httptest.NewRecorder()
	handleTurnJWKS(&staticTurnKeys{}).ServeHTTP(emptyRec, httptest.NewRequest(http.MethodGet, turnauth.PathTurnsJWKS, nil))
	if emptyRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("empty keyset status = %d, want 503", emptyRec.Code)
	}

	// Method restriction: POST -> 405.
	r := mux.NewRouter()
	r.HandleFunc(turnauth.PathTurnsJWKS, h).Methods(http.MethodGet, http.MethodHead)
	postRec := httptest.NewRecorder()
	r.ServeHTTP(postRec, httptest.NewRequest(http.MethodPost, turnauth.PathTurnsJWKS, nil))
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", postRec.Code)
	}
}
