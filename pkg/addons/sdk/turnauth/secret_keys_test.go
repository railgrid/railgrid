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
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestSecretKeySourceEnsureAndRotate(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}})
	src := NewSecretKeySourceWithClient(client, "default", TurnKeysSecretName)

	if err := src.Ensure(t.Context()); err != nil {
		t.Fatalf("first Ensure: %v", err)
	}
	first, err := src.Keys(t.Context())
	if err != nil {
		t.Fatalf("first Keys: %v", err)
	}
	firstPub := first.Signing.Public().(ed25519.PublicKey)

	// Idempotent second Ensure preserves the key.
	if err := src.Ensure(t.Context()); err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	again, err := src.Keys(t.Context())
	if err != nil {
		t.Fatalf("second Keys: %v", err)
	}
	if KeyID(again.Signing.Public().(ed25519.PublicKey)) != KeyID(firstPub) {
		t.Fatalf("second Ensure replaced signing key")
	}

	// Rotate: move old public key into signing.previous and write a new seed.
	sec, err := client.CoreV1().Secrets("default").Get(t.Context(), TurnKeysSecretName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get secret: %v", err)
	}
	newSeed := make([]byte, ed25519.SeedSize)
	newSeed[0] = 42
	sec.Data[turnPreviousKey] = append([]byte(nil), firstPub...)
	sec.Data[turnSigningSeedKey] = newSeed
	if _, err := client.CoreV1().Secrets("default").Update(t.Context(), sec, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("update secret: %v", err)
	}

	rotated, err := src.Keys(t.Context())
	if err != nil {
		t.Fatalf("rotated Keys: %v", err)
	}
	if len(rotated.Previous) != 1 || KeyID(rotated.Previous[0]) != KeyID(firstPub) {
		t.Fatalf("unexpected previous keys: %+v", rotated.Previous)
	}
	if KeyID(rotated.Signing.Public().(ed25519.PublicKey)) == KeyID(firstPub) {
		t.Fatalf("expected new signing key after rotation")
	}
}

func TestMergeKeySources(t *testing.T) {
	primaryClient := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "railgrid-hub"}})
	primary := NewSecretKeySourceWithClient(primaryClient, "railgrid-hub", TurnKeysSecretName)
	if err := primary.Ensure(t.Context()); err != nil {
		t.Fatalf("primary Ensure: %v", err)
	}
	pKeys, err := primary.Keys(t.Context())
	if err != nil {
		t.Fatalf("primary Keys: %v", err)
	}
	pPub := pKeys.Signing.Public().(ed25519.PublicKey)

	extraClient := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}})
	extra := NewSecretKeySourceWithClient(extraClient, "default", TurnKeysSecretName)

	// Missing extra Secret must not fail the primary JWKS response.
	merged := MergeKeySources(primary, nil, extra)
	ks, err := merged.Keys(t.Context())
	if err != nil {
		t.Fatalf("merged Keys with missing extra: %v", err)
	}
	if jwks := PublicJWKs(ks); len(jwks) != 1 || jwks[0].KeyID != KeyID(pPub) {
		t.Fatalf("expected only primary key, got %+v", jwks)
	}

	// Once extra exists, both keys are published with primary signing key intact.
	if err := extra.Ensure(t.Context()); err != nil {
		t.Fatalf("extra Ensure: %v", err)
	}
	eKeys, err := extra.Keys(t.Context())
	if err != nil {
		t.Fatalf("extra Keys: %v", err)
	}
	ePub := eKeys.Signing.Public().(ed25519.PublicKey)

	ks, err = merged.Keys(t.Context())
	if err != nil {
		t.Fatalf("merged Keys with both: %v", err)
	}
	jwks := PublicJWKs(ks)
	if len(jwks) != 2 {
		t.Fatalf("expected 2 JWKs, got %d", len(jwks))
	}
	if jwks[0].KeyID != KeyID(pPub) || jwks[1].KeyID != KeyID(ePub) {
		t.Fatalf("unexpected JWKS order/kids: %+v", jwks)
	}

	// Primary failure propagates.
	broken := MergeKeySources(staticErrorKeySource{err: errors.New("boom")}, extra)
	if _, err := broken.Keys(t.Context()); err == nil {
		t.Fatalf("expected primary error to propagate")
	}

	// Nil primary returns ErrKeysUnavailable.
	if _, err := MergeKeySources(nil, extra).Keys(t.Context()); !errors.Is(err, ErrKeysUnavailable) {
		t.Fatalf("expected ErrKeysUnavailable for nil primary, got %v", err)
	}

	// Identical keys across primary and extra are deduplicated in PublicJWKs.
	dedup := MergeKeySources(primary, primary)
	dks, err := dedup.Keys(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := len(PublicJWKs(dks)); got != 1 {
		t.Fatalf("expected deduplicated JWK count 1, got %d", got)
	}

	// Canceled context returns immediately.
	cctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := merged.Keys(cctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Non-NotFound extra errors are skipped without failing primary.
	if ks, err := MergeKeySources(primary, staticErrorKeySource{err: errors.New("transient")}).Keys(t.Context()); err != nil || len(PublicJWKs(ks)) != 1 {
		t.Fatalf("expected transient extra error to skip cleanly, got ks=%+v err=%v", ks, err)
	}
}

func TestSecretKeySourceValidationAndAlreadyExists(t *testing.T) {
	badSeed := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: TurnKeysSecretName, Namespace: "default"},
		Data:       map[string][]byte{turnSigningSeedKey: []byte("short")},
	}
	badPrev := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: TurnKeysSecretName, Namespace: "default"},
		Data: map[string][]byte{
			turnSigningSeedKey: bytes.Repeat([]byte{1}, ed25519.SeedSize),
			turnPreviousKey:    []byte("not-multiple-of-32"),
		},
	}
	tooManyPrev := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: TurnKeysSecretName, Namespace: "default"},
		Data: map[string][]byte{
			turnSigningSeedKey: bytes.Repeat([]byte{1}, ed25519.SeedSize),
			turnPreviousKey:    bytes.Repeat([]byte{2}, (maxPreviousKeys+1)*ed25519.PublicKeySize),
		},
	}
	for name, sec := range map[string]*corev1.Secret{
		"bad seed":      badSeed,
		"bad previous":  badPrev,
		"too many prev": tooManyPrev,
	} {
		t.Run(name, func(t *testing.T) {
			client := fake.NewSimpleClientset(sec)
			src := NewSecretKeySourceWithClient(client, "default", TurnKeysSecretName)
			if err := src.Ensure(t.Context()); err == nil {
				t.Fatalf("Ensure(%s): expected validation error", name)
			}
			if _, err := src.Keys(t.Context()); err == nil {
				t.Fatalf("Keys(%s): expected validation error", name)
			}
		})
	}

	// Multiple previous keys within cap succeed.
	multi := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: TurnKeysSecretName, Namespace: "default"},
		Data: map[string][]byte{
			turnSigningSeedKey: bytes.Repeat([]byte{1}, ed25519.SeedSize),
			turnPreviousKey:    bytes.Repeat([]byte{2}, 2*ed25519.PublicKeySize),
		},
	}
	client := fake.NewSimpleClientset(multi)
	src := NewSecretKeySourceWithClient(client, "default", TurnKeysSecretName)
	ks, err := src.Keys(t.Context())
	if err != nil || len(ks.Previous) != 2 {
		t.Fatalf("multi previous: ks=%+v err=%v", ks, err)
	}

	// AlreadyExists race on Create is treated as success.
	raceClient := fake.NewSimpleClientset()
	raceClient.PrependReactor("create", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewAlreadyExists(schema.GroupResource{Resource: "secrets"}, TurnKeysSecretName)
	})
	if err := NewSecretKeySourceWithClient(raceClient, "default", TurnKeysSecretName).Ensure(t.Context()); err != nil {
		t.Fatalf("AlreadyExists Ensure should succeed, got %v", err)
	}
}

type staticErrorKeySource struct{ err error }

func (s staticErrorKeySource) Keys(context.Context) (KeySet, error) {
	return KeySet{}, s.err
}
