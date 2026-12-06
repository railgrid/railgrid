// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

package tenant

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"

	api "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
)

// Secret keys the "Connect with GitHub" flow writes next to the access token
// when the OAuth App issues expiring user tokens (8h access token plus a
// refresh token). Empty or absent values mean the token does not expire.
const (
	OAuthRefreshTokenKey = "refreshToken"
	OAuthExpiryKey       = "expiry" // RFC 3339
)

// OAuthRefreshSkew renews a token this long before it expires, so a request
// started with it does not fail mid-flight. The Connection controller requeues
// itself for expiry minus this skew.
const OAuthRefreshSkew = 5 * time.Minute

// saveBackoff is the first wait between attempts to write a rotated pair
// back; it doubles up to saveBackoffMax, for as long as the caller's context
// allows.
const (
	saveBackoff    = 250 * time.Millisecond
	saveBackoffMax = 5 * time.Second
	saveAttempts   = 6
)

// ErrOAuthReconnectRequired means the stored token expired and could not be
// renewed; only a new "Connect with GitHub" authorization can recover.
var ErrOAuthReconnectRequired = errors.New("GitHub OAuth token expired and could not be refreshed; reconnect GitHub")

// ErrOAuthTokenExpired is a stored token past its expiry. Readers never renew
// it: the Connection controller does, ahead of the expiry.
var ErrOAuthTokenExpired = errors.New("GitHub OAuth token expired; the Connection controller renews it")

// SecretStore reads and conditionally rewrites one credential Secret. Only
// the Connection controller writes through it.
type SecretStore interface {
	// Load returns the Secret's decoded data and its resourceVersion.
	Load(ctx context.Context) (data map[string][]byte, resourceVersion string, err error)
	// Save replaces the given keys, failing if the Secret changed since
	// resourceVersion.
	Save(ctx context.Context, data map[string][]byte, resourceVersion string) error
}

// OAuthRefresher renews expiring GitHub OAuth user tokens with the add-on's
// OAuth App credentials and stores the rotated pair back into the Secret.
//
// The Connection controller is its only caller: it is leader-elected and
// reconciles one Connection at a time, so a refresh token, which GitHub lets
// be spent once, is never spent twice. Every other path reads the Secret.
type OAuthRefresher struct {
	// Config holds the OAuth App client ID, secret and token endpoint.
	Config *oauth2.Config
	Now    func() time.Time

	// unsaved holds, per Secret, a rotated pair GitHub issued that could not
	// be written back yet. The refresh token it replaced is spent, so the
	// pair is the only valid credential left: it is kept until it is stored
	// (or a reconnect stores another one), and never spent again meanwhile.
	mu      sync.Mutex
	unsaved map[string]unsavedPair
}

type unsavedPair struct {
	spent   []byte
	updated map[string][]byte
}

func (r *OAuthRefresher) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// StoredExpiry reads the expiry the OAuth flow writes next to an expiring
// token. ok is false for a credential that does not expire on its own as far
// as this add-on knows.
func StoredExpiry(data map[string][]byte) (expiry time.Time, ok bool, err error) {
	raw := strings.TrimSpace(string(data[OAuthExpiryKey]))
	if raw == "" {
		return time.Time{}, false, nil
	}
	expiry, err = time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("credential %s is not RFC 3339: %w", OAuthExpiryKey, err)
	}
	return expiry, true, nil
}

// Refreshable reports whether the connection's credential may be renewed
// here: an OAuth token for github.com (the OAuth App cannot mint GHES tokens).
func (r *OAuthRefresher) Refreshable(conn *api.Connection) bool {
	return r != nil && r.Config != nil && conn.Spec.Type == api.CredentialTypeOAuth && conn.Spec.BaseURL == ""
}

// Due reports whether data carries a refreshable token that expires within
// the skew.
func (r *OAuthRefresher) Due(data map[string][]byte) (bool, error) {
	if strings.TrimSpace(string(data[OAuthRefreshTokenKey])) == "" {
		return false, nil
	}
	expiry, ok, err := StoredExpiry(data)
	if err != nil || !ok {
		return false, err
	}
	return !expiry.After(r.now().Add(OAuthRefreshSkew)), nil
}

// Refresh renews the token held in the Secret behind store and persists the
// rotated pair before returning it. key names the Secret (cluster, namespace,
// name) across calls.
//
// GitHub lets a refresh token be spent once. A pair that could not be written
// back after a bounded backoff is kept in memory and written first on the
// next call, rather than spending the dead refresh token again.
func (r *OAuthRefresher) Refresh(ctx context.Context, key, tokenKey string, store SecretStore) (map[string][]byte, error) {
	current, version, err := store.Load(ctx)
	if err != nil {
		return nil, err
	}
	if pending, ok := r.takeUnsaved(key); ok {
		if !bytes.Equal(bytes.TrimSpace(current[OAuthRefreshTokenKey]), pending.spent) {
			// Something else (a reconnect) stored a pair meanwhile: it wins.
			return r.Refresh(ctx, key, tokenKey, store)
		}
		return r.save(ctx, key, store, current, version, pending)
	}
	if due, err := r.Due(current); err != nil || !due {
		return current, err
	}
	spent := bytes.TrimSpace(current[OAuthRefreshTokenKey])
	expired := &oauth2.Token{RefreshToken: string(spent), Expiry: r.now().Add(-time.Minute)}
	token, err := r.Config.TokenSource(ctx, expired).Token()
	var rejected *oauth2.RetrieveError
	if errors.As(err, &rejected) || (err == nil && token.AccessToken == "") {
		// GitHub refused the refresh token: the authorization is gone, or a
		// reconnect stored a new pair meanwhile.
		return r.reloadRenewed(ctx, store)
	}
	if err != nil {
		return nil, fmt.Errorf("refresh GitHub OAuth token: %w", err)
	}
	updated := map[string][]byte{
		tokenKey:             []byte(token.AccessToken),
		OAuthRefreshTokenKey: []byte(token.RefreshToken),
		OAuthExpiryKey:       nil,
	}
	if !token.Expiry.IsZero() {
		updated[OAuthExpiryKey] = []byte(token.Expiry.UTC().Format(time.RFC3339))
	}
	return r.save(ctx, key, store, current, version, unsavedPair{spent: spent, updated: updated})
}

// save writes pair over current, retrying with backoff against a fresh read
// as long as the Secret still holds the spent refresh token. A pair it cannot
// store is kept for the next call.
func (r *OAuthRefresher) save(ctx context.Context, key string, store SecretStore, current map[string][]byte, version string, pair unsavedPair) (map[string][]byte, error) {
	wait := saveBackoff
	for attempt := 1; ; attempt++ {
		saveErr := store.Save(ctx, pair.updated, version)
		if saveErr == nil {
			maps.Copy(current, pair.updated)
			return current, nil
		}
		if attempt >= saveAttempts {
			r.keepUnsaved(key, pair)
			return nil, fmt.Errorf("storing the refreshed GitHub OAuth token (kept to store again; the old refresh token is spent): %w", saveErr)
		}
		select {
		case <-ctx.Done():
			r.keepUnsaved(key, pair)
			return nil, fmt.Errorf("storing the refreshed GitHub OAuth token (kept to store again): %w", errors.Join(saveErr, ctx.Err()))
		case <-time.After(wait):
		}
		wait = min(2*wait, saveBackoffMax)
		reread, rereadVersion, loadErr := store.Load(ctx)
		if loadErr != nil {
			continue
		}
		if !bytes.Equal(bytes.TrimSpace(reread[OAuthRefreshTokenKey]), pair.spent) {
			return reread, nil
		}
		current, version = reread, rereadVersion
	}
}

func (r *OAuthRefresher) keepUnsaved(key string, pair unsavedPair) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unsaved == nil {
		r.unsaved = map[string]unsavedPair{}
	}
	r.unsaved[key] = pair
}

func (r *OAuthRefresher) takeUnsaved(key string) (unsavedPair, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	pair, ok := r.unsaved[key]
	delete(r.unsaved, key)
	return pair, ok
}

// reloadRenewed returns the stored data if something renewed it meanwhile.
func (r *OAuthRefresher) reloadRenewed(ctx context.Context, store SecretStore) (map[string][]byte, error) {
	data, _, err := store.Load(ctx)
	if err != nil {
		return nil, err
	}
	if due, err := r.Due(data); err == nil && !due {
		return data, nil
	}
	return nil, ErrOAuthReconnectRequired
}
