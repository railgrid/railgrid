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
	"crypto/rand"
	"errors"
	"fmt"
	"io"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
)

const (
	// TurnKeysSecretName is the Secret name holding an Ed25519 turn-assertion
	// signing seed and rotated previous public keys.
	TurnKeysSecretName = "railgrid-turn-identity-keys"

	turnSigningSeedKey = "signing.seed"
	turnPreviousKey    = "signing.previous"
)

var errSecretTurnKeys = errors.New("the turn identity keys are missing or malformed")

// SecretKeySource stores Ed25519 turn-identity keys in a Kubernetes Secret.
// Every replica ensures and reads the same Secret; the first to create it wins.
//
// Two-step rotation:
//  1. Publish the new key's public key (32 bytes) in signing.previous and wait
//     longer than the hub JWKS cache TTL so verifiers can discover it before
//     any token is signed with it.
//  2. Move the old public key into signing.previous and write the new 32-byte
//     seed to signing.seed. Drop the old public key only after
//     signerKeyCacheTTL + DefaultTTL (grace) + DefaultTTL (token TTL) +
//     JWKSCacheTTL + ClockSkew.
type SecretKeySource struct {
	client    kubernetes.Interface
	namespace string
	name      string
	random    io.Reader
}

// NewSecretKeySource creates a SecretKeySource backed by the cluster config.
func NewSecretKeySource(config *rest.Config, namespace, name string) (*SecretKeySource, error) {
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	return NewSecretKeySourceWithClient(client, namespace, name), nil
}

// NewSecretKeySourceWithClient creates a SecretKeySource using client directly.
func NewSecretKeySourceWithClient(client kubernetes.Interface, namespace, name string) *SecretKeySource {
	return &SecretKeySource{
		client:    client,
		namespace: namespace,
		name:      name,
		random:    rand.Reader,
	}
}

// Ensure creates the Secret with a fresh Ed25519 seed if absent, or validates
// the existing Secret contents so corrupt keys fail fast at startup.
func (k *SecretKeySource) Ensure(ctx context.Context) error {
	secrets := k.client.CoreV1().Secrets(k.namespace)
	existing, err := secrets.Get(ctx, k.name, metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		if err != nil {
			return fmt.Errorf("reading the turn identity keys: %w", err)
		}
		if _, err := keySetFromSecret(existing); err != nil {
			return err
		}
		return nil
	}
	fresh, err := k.generate()
	if err != nil {
		return err
	}
	if _, err := secrets.Create(ctx, fresh, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating the turn identity keys: %w", err)
	}
	return nil
}

// Keys reads the current turn-identity KeySet from the Secret.
func (k *SecretKeySource) Keys(ctx context.Context) (KeySet, error) {
	secret, err := k.client.CoreV1().Secrets(k.namespace).Get(ctx, k.name, metav1.GetOptions{})
	if err != nil {
		return KeySet{}, fmt.Errorf("reading the turn identity keys: %w", err)
	}
	return keySetFromSecret(secret)
}

func (k *SecretKeySource) generate() (*corev1.Secret, error) {
	seed := make([]byte, ed25519.SeedSize)
	if _, err := io.ReadFull(k.random, seed); err != nil {
		return nil, err
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: k.name, Namespace: k.namespace},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{turnSigningSeedKey: seed},
	}, nil
}

func keySetFromSecret(secret *corev1.Secret) (KeySet, error) {
	if secret == nil {
		return KeySet{}, errSecretTurnKeys
	}
	seed := secret.Data[turnSigningSeedKey]
	previous := secret.Data[turnPreviousKey]
	if len(seed) != ed25519.SeedSize || len(previous)%ed25519.PublicKeySize != 0 {
		return KeySet{}, errSecretTurnKeys
	}
	if len(previous)/ed25519.PublicKeySize > maxPreviousKeys {
		return KeySet{}, fmt.Errorf("%w: signing.previous exceeds maximum of %d keys", errSecretTurnKeys, maxPreviousKeys)
	}
	keys := KeySet{Signing: ed25519.NewKeyFromSeed(seed)}
	for i := 0; i < len(previous); i += ed25519.PublicKeySize {
		keys.Previous = append(keys.Previous, ed25519.PublicKey(bytes.Clone(previous[i:i+ed25519.PublicKeySize])))
	}
	return keys, nil
}

type mergedKeySource struct {
	primary KeySource
	extras  []KeySource
}

// MergeKeySources returns a KeySource whose signing key comes from primary and
// whose Previous list includes the signing and previous public keys of each
// readable extra source. NotFound errors from extras are skipped silently;
// other errors are logged and skipped so an optional source does not take down
// the primary JWKS response. Context cancellation returns immediately.
func MergeKeySources(primary KeySource, extras ...KeySource) KeySource {
	return mergedKeySource{primary: primary, extras: extras}
}

func (m mergedKeySource) Keys(ctx context.Context) (KeySet, error) {
	if err := ctx.Err(); err != nil {
		return KeySet{}, fmt.Errorf("%w: %w", ErrKeysUnavailable, err)
	}
	if m.primary == nil {
		return KeySet{}, ErrKeysUnavailable
	}
	out, err := m.primary.Keys(ctx)
	if err != nil {
		return KeySet{}, err
	}
	for _, extra := range m.extras {
		if err := ctx.Err(); err != nil {
			return KeySet{}, fmt.Errorf("%w: %w", ErrKeysUnavailable, err)
		}
		if extra == nil {
			continue
		}
		ks, err := extra.Keys(ctx)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return KeySet{}, fmt.Errorf("%w: %w", ErrKeysUnavailable, ctxErr)
			}
			if apierrors.IsNotFound(err) {
				continue
			}
			klog.FromContext(ctx).Error(err, "turn identity: skipping unreadable extra key source")
			continue
		}
		if len(ks.Signing) == ed25519.PrivateKeySize {
			out.Previous = append(out.Previous, ks.Signing.Public().(ed25519.PublicKey))
		}
		out.Previous = append(out.Previous, ks.Previous...)
	}
	return out, nil
}
