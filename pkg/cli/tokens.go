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

package cli

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// tokens is what a sign-in through an identity provider leaves on disk: the
// ID token kcp accepts, and what it takes to get the next one without asking
// the user again. One file for each railgrid address, readable by its owner
// only.
//
// A session with a static token has no such file: the token is in the
// kubeconfig.
type tokens struct {
	IDToken      string `json:"idToken"`
	RefreshToken string `json:"refreshToken,omitempty"`
	// ExpiresAt is when IDToken stops being accepted, in Unix seconds.
	ExpiresAt int64 `json:"expiresAt"`

	// Where the next ID token comes from.
	IssuerURL string `json:"issuerUrl"`
	ClientID  string `json:"clientId"`
	// InsecureSkipTLSVerify is set for a development identity provider with
	// a certificate nothing vouches for.
	InsecureSkipTLSVerify bool `json:"insecureSkipTLSVerify,omitempty"`
}

// refreshBefore is how long before an ID token expires a new one is fetched:
// a token handed out has to outlive the request it is for.
const refreshBefore = time.Minute

// errSignInAgain says the session cannot be continued without the user.
var errSignInAgain = errors.New("the session has expired")

// stateDir is where the command line keeps its files: $RAILGRID_HOME, else
// ~/.railgrid.
func stateDir() (string, error) {
	if dir := os.Getenv("RAILGRID_HOME"); dir != "" {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".railgrid"), nil
}

// tokensFile is the file of the session at one railgrid address.
func tokensFile(server string) (string, error) {
	dir, err := stateDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(strings.TrimRight(server, "/")))
	return filepath.Join(dir, "sessions", hex.EncodeToString(sum[:8])+".json"), nil
}

func loadTokens(server string) (*tokens, error) {
	file, err := tokensFile(server)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errSignInAgain
	}
	if err != nil {
		return nil, err
	}
	t := &tokens{}
	if err := json.Unmarshal(raw, t); err != nil || t.IDToken == "" {
		return nil, errSignInAgain
	}
	return t, nil
}

// saveTokens replaces the file in one step, so another command reading it
// meanwhile sees the old tokens or the new ones.
func saveTokens(server string, t *tokens) error {
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return writeTokensFile(server, raw)
}

func writeTokensFile(server string, raw []byte) error {
	file, err := tokensFile(server)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".session-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}

func snapshotTokens(server string) ([]byte, bool, error) {
	file, err := tokensFile(server)
	if err != nil {
		return nil, false, err
	}
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return raw, true, nil
}

func restoreTokens(server string, raw []byte, existed bool) error {
	if existed {
		return writeTokensFile(server, raw)
	}
	file, err := tokensFile(server)
	if err != nil {
		return err
	}
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// currentToken returns an ID token that is good for a while, fetching a new
// one from the identity provider when the saved one is about to expire.
//
// kubectl runs this for every command, and several at once. A refresh token
// is good for one use, so only one of them refreshes: the others wait for it
// and read what it saved.
func currentToken(ctx context.Context, server string) (*tokens, error) {
	t, err := loadTokens(server)
	if err != nil {
		return nil, err
	}
	fresh := func(t *tokens) bool { return time.Until(time.Unix(t.ExpiresAt, 0)) > refreshBefore }
	if fresh(t) {
		return t, nil
	}
	file, _ := tokensFile(server)
	unlock, err := lock(ctx, file+".lock")
	if err != nil {
		return nil, err
	}
	defer unlock()
	// Another command may have refreshed while this one waited.
	if t, err = loadTokens(server); err != nil {
		return nil, err
	}
	if fresh(t) {
		return t, nil
	}
	if t.RefreshToken == "" {
		return nil, errSignInAgain
	}
	next, err := refresh(ctx, t)
	if err != nil {
		return nil, err
	}
	if err := saveTokens(server, next); err != nil {
		return nil, err
	}
	return next, nil
}

// refresh trades the refresh token for a new ID token at the identity
// provider. railgrid is a public client there: there is no secret to send.
func refresh(ctx context.Context, t *tokens) (*tokens, error) {
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		Proxy:           http.ProxyFromEnvironment,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: t.InsecureSkipTLSVerify}, //nolint:gosec // only for a session signed in with --insecure-skip-tls-verify
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(t.IssuerURL, "/")+"/.well-known/openid-configuration", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reaching the identity provider: %w", err)
	}
	var discovery struct {
		TokenEndpoint string `json:"token_endpoint"`
	}
	err = json.NewDecoder(resp.Body).Decode(&discovery)
	_ = resp.Body.Close()
	if err != nil || discovery.TokenEndpoint == "" {
		return nil, fmt.Errorf("the identity provider at %s did not say where tokens are refreshed", t.IssuerURL)
	}

	config := oauth2.Config{ClientID: t.ClientID, Endpoint: oauth2.Endpoint{TokenURL: discovery.TokenEndpoint, AuthStyle: oauth2.AuthStyleInParams}}
	token, err := config.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, client), &oauth2.Token{RefreshToken: t.RefreshToken}).Token()
	if err != nil {
		var refused *oauth2.RetrieveError
		if errors.As(err, &refused) {
			// The provider answered, and the answer is no: the refresh token
			// was used, revoked, or outlived.
			return nil, errSignInAgain
		}
		return nil, fmt.Errorf("refreshing the session: %w", err)
	}
	idToken, _ := token.Extra("id_token").(string)
	if idToken == "" {
		return nil, errors.New("the identity provider refreshed the session without an ID token")
	}
	next := *t
	next.IDToken = idToken
	next.ExpiresAt = token.Expiry.Unix()
	if token.RefreshToken != "" {
		next.RefreshToken = token.RefreshToken
	}
	return &next, nil
}

// lock takes a lock file, waiting for whoever holds it. One left behind by a
// command that died is taken over after a while.
func lock(ctx context.Context, file string) (unlock func(), err error) {
	const stale = 30 * time.Second
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return nil, err
	}
	for {
		handle, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_ = handle.Close()
			return func() { _ = os.Remove(file) }, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if info, statErr := os.Stat(file); statErr == nil && time.Since(info.ModTime()) > stale {
			_ = os.Remove(file)
			continue
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}
