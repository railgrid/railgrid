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
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/mux"
	jose "gopkg.in/go-jose/go-jose.v2"
	"gopkg.in/go-jose/go-jose.v2/jwt"

	"github.com/railgrid/railgrid/pkg/util/ratelimit"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newRefreshTestFixture(t *testing.T, devMode bool, tokenHandler func(w http.ResponseWriter, r *http.Request)) (*Handler, *mux.Router, func(aud string, exp time.Time) string) {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}

	var issuer *httptest.Server
	issuer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":                 issuer.URL,
				"authorization_endpoint": issuer.URL + "/authorize",
				"token_endpoint":         issuer.URL + "/token",
				"jwks_uri":               issuer.URL + "/keys",
			})
		case "/keys":
			_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey}}})
		case "/token":
			tokenHandler(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(issuer.Close)

	config := DefaultOIDCConfig()
	config.IssuerURL = issuer.URL
	config.ClientID = "railgrid"
	config.RedirectURL = "https://api.example.test" + PathCallback

	h, err := NewHandler(t.Context(), config, nil, "https://console.example.test", "https://api.example.test", devMode)
	if err != nil {
		t.Fatal(err)
	}
	router := mux.NewRouter()
	h.RegisterRoutes(router)

	sign := func(aud string, exp time.Time) string {
		t.Helper()
		tok, err := jwt.Signed(signer).Claims(map[string]any{
			"iss":   issuer.URL,
			"aud":   aud,
			"sub":   "user-1",
			"email": "user@example.test",
			"exp":   exp.Unix(),
		}).CompactSerialize()
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	return h, router, sign
}

func doRefresh(router http.Handler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "https://api.example.test"+PathRefresh, strings.NewReader(body))
	req.Header.Set("Origin", "https://console.example.test")
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.10:12345"
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	return rr
}

func TestHandleRefreshSuccess(t *testing.T) {
	var (
		gotGrant   string
		gotRefresh string
		gotClient  string
		gotScope   string
		issuedTok  atomic.Value
	)
	exp := time.Now().Add(2 * time.Hour).Truncate(time.Second)

	_, router, sign := newRefreshTestFixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		gotGrant = r.PostForm.Get("grant_type")
		gotRefresh = r.PostForm.Get("refresh_token")
		gotClient = r.PostForm.Get("client_id")
		gotScope = r.PostForm.Get("scope")
		tok := issuedTok.Load().(string)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id_token":      tok,
			"refresh_token": "rotated-refresh",
			"expires_in":    3600,
		})
	})
	wantTok := sign("railgrid", exp)
	issuedTok.Store(wantTok)

	rr := doRefresh(router, `{"refreshToken":"old-refresh"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	if got := rr.Header().Get("Pragma"); got != "no-cache" {
		t.Fatalf("Pragma = %q, want no-cache", got)
	}
	if got := rr.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}
	if gotGrant != "refresh_token" || gotRefresh != "old-refresh" || gotClient != "railgrid" {
		t.Fatalf("upstream form = (%q, %q, %q)", gotGrant, gotRefresh, gotClient)
	}
	if gotScope != "openid profile email offline_access" {
		t.Fatalf("upstream scope = %q", gotScope)
	}

	var resp refreshResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.IDToken != wantTok || resp.RefreshToken != "rotated-refresh" || resp.ExpiresAt != exp.Unix() {
		t.Fatalf("response = %+v, want idToken=%q refreshToken=rotated-refresh expiresAt=%d", resp, wantTok, exp.Unix())
	}
}

func TestHandleRefreshValidation(t *testing.T) {
	_, router, _ := newRefreshTestFixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("upstream token endpoint should not be called on invalid request")
	})

	cases := []struct {
		name string
		body string
	}{
		{name: "empty body", body: ""},
		{name: "invalid json", body: "{not-json"},
		{name: "missing token", body: `{}`},
		{name: "whitespace token", body: `{"refreshToken":"   "}`},
		{name: "oversized body", body: `{"refreshToken":"` + strings.Repeat("a", maxRefreshBodyBytes+1) + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := doRefresh(router, tc.body)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body = %s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestHandleRefreshUpstreamStatusMapping(t *testing.T) {
	cases := []struct {
		name       string
		upStatus   int
		upBody     string
		wantStatus int
		wantError  string
	}{
		{
			name:       "invalid_grant 400 -> 401",
			upStatus:   http.StatusBadRequest,
			upBody:     `{"error":"invalid_grant","error_description":"token expired"}`,
			wantStatus: http.StatusUnauthorized,
			wantError:  "invalid_grant",
		},
		{
			name:       "invalid_token 401 -> 401",
			upStatus:   http.StatusUnauthorized,
			upBody:     `{"error":"invalid_token"}`,
			wantStatus: http.StatusUnauthorized,
			wantError:  "invalid_grant",
		},
		{
			name:       "empty body 401 -> 401",
			upStatus:   http.StatusUnauthorized,
			upBody:     ``,
			wantStatus: http.StatusUnauthorized,
			wantError:  "invalid_grant",
		},
		{
			name:       "invalid_client 401 -> 502",
			upStatus:   http.StatusUnauthorized,
			upBody:     `{"error":"invalid_client"}`,
			wantStatus: http.StatusBadGateway,
			wantError:  "upstream_unavailable",
		},
		{
			name:       "invalid_request 400 -> 502",
			upStatus:   http.StatusBadRequest,
			upBody:     `{"error":"invalid_request"}`,
			wantStatus: http.StatusBadGateway,
			wantError:  "upstream_unavailable",
		},
		{
			name:       "temporarily_unavailable 400 -> 503",
			upStatus:   http.StatusBadRequest,
			upBody:     `{"error":"temporarily_unavailable"}`,
			wantStatus: http.StatusServiceUnavailable,
			wantError:  "upstream_unavailable",
		},
		{
			name:       "server_error 400 -> 502",
			upStatus:   http.StatusBadRequest,
			upBody:     `{"error":"server_error"}`,
			wantStatus: http.StatusBadGateway,
			wantError:  "upstream_unavailable",
		},
		{
			name:       "rate limit 429 -> 503",
			upStatus:   http.StatusTooManyRequests,
			upBody:     `{"error":"slow_down"}`,
			wantStatus: http.StatusServiceUnavailable,
			wantError:  "upstream_unavailable",
		},
		{
			name:       "service unavailable 503 -> 503",
			upStatus:   http.StatusServiceUnavailable,
			upBody:     `down`,
			wantStatus: http.StatusServiceUnavailable,
			wantError:  "upstream_unavailable",
		},
		{
			name:       "internal error 500 -> 502",
			upStatus:   http.StatusInternalServerError,
			upBody:     `boom`,
			wantStatus: http.StatusBadGateway,
			wantError:  "upstream_unavailable",
		},
		{
			name:       "unexpected 418 -> 502",
			upStatus:   http.StatusTeapot,
			upBody:     `teapot`,
			wantStatus: http.StatusBadGateway,
			wantError:  "upstream_unavailable",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, router, _ := newRefreshTestFixture(t, false, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.upStatus)
				_, _ = w.Write([]byte(tc.upBody))
			})
			rr := doRefresh(router, `{"refreshToken":"some-refresh"}`)
			if rr.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d; body = %s", rr.Code, tc.wantStatus, rr.Body.String())
			}
			var resp refreshErrorResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal error: %v", err)
			}
			if resp.Error != tc.wantError {
				t.Fatalf("error code = %q, want %q", resp.Error, tc.wantError)
			}
		})
	}
}

func TestHandleRefreshUpstreamNetworkAndTimeout(t *testing.T) {
	h, router, _ := newRefreshTestFixture(t, false, func(w http.ResponseWriter, r *http.Request) {})
	h.refreshHTTPClient = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection refused")
		}),
	}
	rr := doRefresh(router, `{"refreshToken":"tok"}`)
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("network error status = %d, want 502", rr.Code)
	}

	h.refreshHTTPClient = &http.Client{
		Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, context.DeadlineExceeded
		}),
	}
	rr = doRefresh(router, `{"refreshToken":"tok"}`)
	if rr.Code != http.StatusGatewayTimeout {
		t.Fatalf("timeout status = %d, want 504", rr.Code)
	}
}

func TestHandleRefreshRejectsMissingOrInvalidIDToken(t *testing.T) {
	t.Run("missing id_token", func(t *testing.T) {
		_, router, _ := newRefreshTestFixture(t, false, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "acc", "expires_in": 3600})
		})
		rr := doRefresh(router, `{"refreshToken":"tok"}`)
		if rr.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502; body = %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("wrong audience", func(t *testing.T) {
		var issuedTok atomic.Value
		_, router, sign := newRefreshTestFixture(t, false, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"id_token": issuedTok.Load().(string)})
		})
		issuedTok.Store(sign("other-client", time.Now().Add(time.Hour)))
		rr := doRefresh(router, `{"refreshToken":"tok"}`)
		if rr.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502; body = %s", rr.Code, rr.Body.String())
		}
	})

	t.Run("malformed id_token", func(t *testing.T) {
		_, router, _ := newRefreshTestFixture(t, false, func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"id_token": "not-a-jwt"})
		})
		rr := doRefresh(router, `{"refreshToken":"tok"}`)
		if rr.Code != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502; body = %s", rr.Code, rr.Body.String())
		}
	})
}

func TestHandleRefreshRateLimit(t *testing.T) {
	var issuedTok atomic.Value
	h, router, sign := newRefreshTestFixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id_token": issuedTok.Load().(string)})
	})
	issuedTok.Store(sign("railgrid", time.Now().Add(time.Hour)))
	h.SetTrustedProxies([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/24")})
	h.refreshLimiter = ratelimit.NewIPRateLimiter(time.Minute, 1)

	req := func(xff string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "https://api.example.test"+PathRefresh, strings.NewReader(`{"refreshToken":"tok"}`))
		r.RemoteAddr = "10.0.0.1:443"
		r.Header.Set("X-Forwarded-For", xff)
		r.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, r)
		return rr
	}

	if rr := req("203.0.113.5"); rr.Code != http.StatusOK {
		t.Fatalf("first request = %d, want 200", rr.Code)
	}
	rr := req("203.0.113.5")
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("second request = %d, want 429", rr.Code)
	}
	if rr.Header().Get("Retry-After") != "1" {
		t.Fatalf("Retry-After = %q, want 1", rr.Header().Get("Retry-After"))
	}

	// Dev mode bypasses the limiter.
	var devTok atomic.Value
	hDev, routerDev, signDev := newRefreshTestFixture(t, true, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id_token": devTok.Load().(string)})
	})
	devTok.Store(signDev("railgrid", time.Now().Add(time.Hour)))
	hDev.refreshLimiter = ratelimit.NewIPRateLimiter(time.Minute, 1)
	for i := range 3 {
		if rr := doRefresh(routerDev, `{"refreshToken":"tok"}`); rr.Code != http.StatusOK {
			t.Fatalf("dev mode request %d = %d, want 200", i+1, rr.Code)
		}
	}
}

func TestHandleRefreshOmitsNonRotatedRefreshToken(t *testing.T) {
	var issuedTok atomic.Value
	_, router, sign := newRefreshTestFixture(t, false, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id_token":   issuedTok.Load().(string),
			"expires_in": 3600,
		})
	})
	issuedTok.Store(sign("railgrid", time.Now().Add(time.Hour)))

	rr := doRefresh(router, `{"refreshToken":"secret-caller-refresh"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "refreshToken") || strings.Contains(rr.Body.String(), "secret-caller-refresh") {
		t.Fatalf("non-rotated refreshToken should not be echoed in response: %s", rr.Body.String())
	}
}

func TestHandleRefreshUsesDiscoveryTokenURLWithBrowserAuthURL(t *testing.T) {
	var (
		hitToken  atomic.Bool
		issuedTok atomic.Value
	)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}

	var issuer *httptest.Server
	issuer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":                 issuer.URL,
				"authorization_endpoint": issuer.URL + "/internal-auth",
				"token_endpoint":         issuer.URL + "/internal-token",
				"jwks_uri":               issuer.URL + "/keys",
			})
		case "/keys":
			_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey}}})
		case "/internal-token":
			hitToken.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"id_token": issuedTok.Load().(string)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer issuer.Close()

	tok, err := jwt.Signed(signer).Claims(map[string]any{
		"iss": issuer.URL,
		"aud": "railgrid",
		"sub": "user-1",
		"exp": time.Now().Add(time.Hour).Unix(),
	}).CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	issuedTok.Store(tok)

	config := DefaultOIDCConfig()
	config.IssuerURL = issuer.URL
	config.BrowserAuthURL = "https://login.public.example/dex/auth"
	config.ClientID = "railgrid"
	config.RedirectURL = "https://api.example.test" + PathCallback

	h, err := NewHandler(t.Context(), config, nil, "https://console.example.test", "https://api.example.test", false)
	if err != nil {
		t.Fatal(err)
	}
	router := mux.NewRouter()
	h.RegisterRoutes(router)

	rr := doRefresh(router, `{"refreshToken":"tok"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	if !hitToken.Load() {
		t.Fatal("expected refresh to use discovery-derived /internal-token endpoint")
	}
}
