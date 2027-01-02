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
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/sdk/turnauth"
)

const (
	// TurnKeysSecretName is the Secret in IdentityKeysSecretNamespace holding
	// the hub's Ed25519 turn-assertion signing key and rotated public keys.
	TurnKeysSecretName = turnauth.TurnKeysSecretName

	// turnJWKSCacheTTL bounds live kcp Secret reads on the unauthenticated JWKS endpoint.
	turnJWKSCacheTTL = 20 * time.Second
	// turnJWKSCacheGrace serves the last loaded KeySet briefly on transient kcp outages.
	turnJWKSCacheGrace = 2 * time.Minute
	// turnJWKSLoadTimeout bounds a singleflight Secret read for JWKS.
	turnJWKSLoadTimeout = 10 * time.Second
)

// KCPTurnKeys stores the hub's turn-identity Ed25519 keys in a Secret of the
// hub's own workspace (IdentityKeysSecretNamespace/TurnKeysSecretName). Every
// hub replica ensures and reads the same Secret; the first to create it wins.
//
// Two-step rotation:
//  1. Publish the new key's public key (32 bytes) in signing.previous and wait
//     longer than turnJWKSCacheTTL so the JWKS cache exposes it before signing.
//  2. Move the old public key to signing.previous and write the new 32-byte
//     seed to signing.seed. Drop the old public key only after
//     signerKeyCacheTTL + turnauth.DefaultTTL (grace) + turnauth.DefaultTTL
//     (token TTL) + turnauth.JWKSCacheTTL + turnauth.ClockSkew.
type KCPTurnKeys struct {
	source *turnauth.SecretKeySource
}

// NewKCPTurnKeys creates a KCPTurnKeys store backed by the workspace config addresses.
func NewKCPTurnKeys(config *rest.Config) (*KCPTurnKeys, error) {
	source, err := turnauth.NewSecretKeySource(config, IdentityKeysSecretNamespace, TurnKeysSecretName)
	if err != nil {
		return nil, err
	}
	return &KCPTurnKeys{source: source}, nil
}

// Ensure creates TurnKeysSecretName with a fresh Ed25519 seed if absent, or
// validates existing Secret contents.
func (k *KCPTurnKeys) Ensure(ctx context.Context) error {
	return k.source.Ensure(ctx)
}

// Keys reads the current turn-identity KeySet from kcp.
func (k *KCPTurnKeys) Keys(ctx context.Context) (turnauth.KeySet, error) {
	return k.source.Keys(ctx)
}

type cachedTurnKeys struct {
	source turnauth.KeySource
	ttl    time.Duration
	grace  time.Duration
	now    func() time.Time

	loads     singleflight.Group
	mu        sync.Mutex
	keys      turnauth.KeySet
	hasKeys   bool
	keysUntil time.Time
}

func newCachedTurnKeys(source turnauth.KeySource, ttl, grace time.Duration, now func() time.Time) *cachedTurnKeys {
	if now == nil {
		now = time.Now
	}
	return &cachedTurnKeys{
		source: source,
		ttl:    ttl,
		grace:  grace,
		now:    now,
	}
}

func (c *cachedTurnKeys) Keys(ctx context.Context) (turnauth.KeySet, error) {
	if err := ctx.Err(); err != nil {
		return turnauth.KeySet{}, err
	}
	c.mu.Lock()
	if c.hasKeys && c.now().Before(c.keysUntil) {
		ks := c.keys
		c.mu.Unlock()
		return ks, nil
	}
	c.mu.Unlock()

	res := c.loads.DoChan("keys", func() (any, error) {
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), turnJWKSLoadTimeout)
		defer cancel()
		ks, err := c.source.Keys(loadCtx)

		c.mu.Lock()
		defer c.mu.Unlock()
		now := c.now()
		if err != nil {
			if c.hasKeys && now.Before(c.keysUntil.Add(c.grace)) {
				return c.keys, nil
			}
			return turnauth.KeySet{}, err
		}
		c.keys = ks
		c.hasKeys = true
		c.keysUntil = now.Add(c.ttl)
		return ks, nil
	})
	select {
	case loaded := <-res:
		if loaded.Err != nil {
			return turnauth.KeySet{}, loaded.Err
		}
		return loaded.Val.(turnauth.KeySet), nil
	case <-ctx.Done():
		return turnauth.KeySet{}, ctx.Err()
	}
}

// handleTurnJWKS serves GET/HEAD turnauth.PathTurnsJWKS with the Ed25519 public JWKS.
func handleTurnJWKS(keys turnauth.KeySource) http.HandlerFunc {
	cached := newCachedTurnKeys(keys, turnJWKSCacheTTL, turnJWKSCacheGrace, time.Now)
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		ks, err := cached.Keys(r.Context())
		if err != nil {
			klog.FromContext(r.Context()).Error(err, "turn identity: signing keys are unavailable")
			http.Error(w, "turn identity keys are temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		jwks := turnauth.PublicJWKs(ks)
		if len(jwks) == 0 {
			http.Error(w, "turn identity keys are temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		_ = json.NewEncoder(w).Encode(turnauth.JWKS{Keys: jwks})
	}
}
