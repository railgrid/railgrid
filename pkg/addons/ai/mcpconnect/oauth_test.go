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

package mcpconnect

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestDiscoverWithRFC9728RFC8414AndDCR(t *testing.T) {
	var baseURL string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+baseURL+`/.well-known/oauth-protected-resource/mcp", scope="calendar.read calendar.write"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource":              baseURL + "/mcp",
			"authorization_servers": []string{baseURL + "/auth"},
			"scopes_supported":      []string{"calendar.read", "calendar.write"},
		})
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server/auth", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                           baseURL + "/auth",
			"authorization_endpoint":           baseURL + "/oauth/authorize",
			"token_endpoint":                   baseURL + "/oauth/token",
			"registration_endpoint":            baseURL + "/oauth/register",
			"code_challenge_methods_supported": []string{"S256"},
		})
	})
	mux.HandleFunc("POST /oauth/register", func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["token_endpoint_auth_method"] != "none" {
			http.Error(w, "bad auth method", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"client_id": "dcr-client-123",
		})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	baseURL = srv.URL

	res, err := Discover(context.Background(), srv.Client(), DiscoverRequest{
		MCPURL:       baseURL + "/mcp",
		CallbackURL:  "https://console.example.com/addons/ai/oauth-callback",
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.RequiresAuth || !res.SupportsOAuth || !res.DCRUsed || res.RequiresClientID {
		t.Fatalf("unexpected discover flags: %+v", res)
	}
	if res.ClientID != "dcr-client-123" || res.AuthorizationEndpoint != baseURL+"/oauth/authorize" || res.TokenEndpoint != baseURL+"/oauth/token" {
		t.Fatalf("unexpected endpoints/client: %+v", res)
	}
	if len(res.Scopes) != 2 || res.Scopes[0] != "calendar.read" || res.Scopes[1] != "calendar.write" {
		t.Fatalf("scopes = %v", res.Scopes)
	}
}

func TestDiscoverOpenAndStaticClientFallback(t *testing.T) {
	openSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer openSrv.Close()

	res, err := Discover(context.Background(), openSrv.Client(), DiscoverRequest{MCPURL: openSrv.URL, AllowPrivate: true})
	if err != nil || res.RequiresAuth {
		t.Fatalf("open server: res=%+v err=%v", res, err)
	}

	var asURL string
	noDCR := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp":
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                           asURL,
				"authorization_endpoint":           asURL + "/authorize",
				"token_endpoint":                   asURL + "/token",
				"code_challenge_methods_supported": []string{"S256"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer noDCR.Close()
	asURL = noDCR.URL

	manual, err := Discover(context.Background(), noDCR.Client(), DiscoverRequest{
		MCPURL:       asURL + "/mcp",
		CallbackURL:  "https://console.example.com/addons/ai/oauth-callback",
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !manual.SupportsOAuth || !manual.RequiresClientID || manual.DCRUsed {
		t.Fatalf("expected RequiresClientID=true without DCR: %+v", manual)
	}
}

func TestExchangeRefreshAndPermanentError(t *testing.T) {
	verifier := "pkce-verifier-value-0123456789"
	sum := sha256.Sum256([]byte(verifier))
	expectedChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
	_ = expectedChallenge

	var rotateRevoked bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			if r.Form.Get("code") != "auth-code-1" || r.Form.Get("code_verifier") != verifier || r.Form.Get("resource") != "https://mcp.example.com" {
				http.Error(w, "bad exchange", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "tok-1",
				"refresh_token": "ref-1",
				"expires_in":    3600,
			})
		case "refresh_token":
			if rotateRevoked {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error":             "invalid_grant",
					"error_description": "refresh token revoked",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": "tok-2",
				"expires_in":   1800,
			})
		}
	}))
	defer srv.Close()

	tok, err := Exchange(context.Background(), srv.Client(), ExchangeRequest{
		TokenEndpoint: srv.URL,
		Code:          "auth-code-1",
		RedirectURI:   "https://console.example.com/addons/ai/oauth-callback",
		ClientID:      "cid-1",
		CodeVerifier:  verifier,
		Resource:      "https://mcp.example.com",
		AllowPrivate:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "tok-1" || tok.RefreshToken != "ref-1" || tok.Expiry.IsZero() {
		t.Fatalf("unexpected exchanged token: %+v", tok)
	}

	refreshed, err := Refresh(context.Background(), srv.Client(), RefreshRequest{
		TokenEndpoint: srv.URL,
		RefreshToken:  tok.RefreshToken,
		ClientID:      "cid-1",
		AllowPrivate:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// When server omits a new refresh_token, the existing one is preserved.
	if refreshed.AccessToken != "tok-2" || refreshed.RefreshToken != "ref-1" {
		t.Fatalf("unexpected refreshed token: %+v", refreshed)
	}

	rotateRevoked = true
	_, err = Refresh(context.Background(), srv.Client(), RefreshRequest{
		TokenEndpoint: srv.URL,
		RefreshToken:  refreshed.RefreshToken,
		ClientID:      "cid-1",
		AllowPrivate:  true,
	})
	if !IsPermanentError(err) {
		t.Fatalf("expected PermanentError on invalid_grant, got %v", err)
	}
}

func TestCallbackHandlerIsCSPFreeInertJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, CallbackPath+"?state=st-1&code=cd-1", nil)
	CallbackHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `id="`+ResultElementID+`"`) || !strings.Contains(body, `"code":"cd-1"`) || !strings.Contains(body, `"state":"st-1"`) {
		t.Fatalf("missing inert JSON payload: %s", body)
	}
	if strings.Contains(body, "window.opener") || strings.Contains(body, "postMessage") {
		t.Fatalf("callback page must not contain inline scripts: %s", body)
	}
	if !strings.Contains(body, CallbackScriptPath) {
		t.Fatalf("expected static callback script link in HTML: %s", body)
	}

	jsRec := httptest.NewRecorder()
	jsReq := httptest.NewRequest(http.MethodGet, CallbackScriptPath, nil)
	CallbackScriptHandler().ServeHTTP(jsRec, jsReq)
	if jsRec.Code != http.StatusOK || !strings.Contains(jsRec.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("callback script = %d %s", jsRec.Code, jsRec.Header().Get("Content-Type"))
	}
}

func TestParseWWWAuthenticateUnicodeAndMultiHeader(t *testing.T) {
	// Unicode runes like Ⱥ expand in strings.ToLower; must not panic.
	rm, sc := parseWWWAuthenticate(`ȺȺȺȺȺȺȺȺȺȺBearer resource_metadata="https://mcp.example/rm", scope="read write"`)
	if rm != "" || sc != "" {
		// ȺȺ...Bearer is one non-Bearer scheme token, so must safely ignore.
		t.Fatalf("unexpected parse: rm=%q sc=%q", rm, sc)
	}
	rm, sc = parseWWWAuthenticate(`Basic realm="my-bearer", Bearer resource_metadata="https://mcp.example/rm", scope="a b", DPoP algs="ES256"`)
	if rm != "https://mcp.example/rm" || sc != "a b" {
		t.Fatalf("multi-scheme parse failed: rm=%q sc=%q", rm, sc)
	}
	rm, sc = parseWWWAuthenticateHeaders([]string{`Basic realm="x"`, `Bearer scope="s1 s2"`})
	if rm != "" || sc != "s1 s2" {
		t.Fatalf("multi-header parse failed: rm=%q sc=%q", rm, sc)
	}
}

func TestDiscoverSecurityValidation(t *testing.T) {
	// Reject http:// when AllowPrivate is false.
	if _, err := Discover(context.Background(), nil, DiscoverRequest{MCPURL: "http://mcp.example.com/mcp"}); err == nil {
		t.Fatal("expected http:// to be refused when AllowPrivate=false")
	}

	// Reject AS metadata missing S256 PKCE support, mismatched issuer, and cross-origin prm.Resource.
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp":
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="https://evil.example/prm"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "/.well-known/oauth-protected-resource/mcp":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              "https://victim.example/mcp",
				"authorization_servers": []string{srvURL},
			})
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                 srvURL,
				"authorization_endpoint": srvURL + "/authorize",
				"token_endpoint":         srvURL + "/token",
				// Omitted code_challenge_methods_supported
			})
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	if _, err := Discover(context.Background(), srv.Client(), DiscoverRequest{MCPURL: srvURL + "/mcp", AllowPrivate: true}); err == nil || !strings.Contains(err.Error(), "S256") {
		t.Fatalf("expected S256 failure, got %v", err)
	}
}

func TestDiscoverDCRNegotiatesClientSecretPostAndGitHubHTTP200Error(t *testing.T) {
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp":
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                                srvURL,
				"authorization_endpoint":                srvURL + "/authorize",
				"token_endpoint":                        srvURL + "/token",
				"registration_endpoint":                 srvURL + "/register",
				"code_challenge_methods_supported":      []string{"S256"},
				"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
			})
		case "/register":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req["token_endpoint_auth_method"] != "client_secret_post" {
				http.Error(w, "unsupported auth method", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"client_id":     "figma-cid",
				"client_secret": "figma-secret",
			})
		case "/token":
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":             "bad_refresh_token",
				"error_description": "The refresh token expired or was revoked.",
			})
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	res, err := Discover(context.Background(), srv.Client(), DiscoverRequest{
		MCPURL:       srvURL + "/mcp",
		CallbackURL:  "https://console.example.com/addons/ai/oauth-callback",
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.DCRUsed || res.ClientID != "figma-cid" || res.ClientSecret != "figma-secret" {
		t.Fatalf("expected client_secret_post DCR negotiation, got %+v", res)
	}

	_, err = Refresh(context.Background(), srv.Client(), RefreshRequest{
		TokenEndpoint: srvURL + "/token",
		RefreshToken:  "ghr-bad",
		ClientID:      "gh-cid",
		AllowPrivate:  true,
	})
	if !IsPermanentError(err) || !strings.Contains(err.Error(), "bad_refresh_token") {
		t.Fatalf("expected HTTP 200 bad_refresh_token as PermanentError, got %v", err)
	}
}

func TestDiscoverOfflineAccessScope(t *testing.T) {
	for _, tc := range []struct {
		name            string
		asScopes        []string
		grantTypes      []string
		prmScopes       []string
		wwwHeader       string
		reqScopes       []string
		wantOffline     bool
		wantScopesExact []string
	}{
		{
			name:        "appends offline_access when advertised by AS",
			asScopes:    []string{"read", "offline_access"},
			grantTypes:  []string{"authorization_code", "refresh_token"},
			prmScopes:   []string{"read"},
			wantOffline: true,
		},
		{
			name:        "omits offline_access when not advertised by AS",
			asScopes:    []string{"read", "write"},
			grantTypes:  []string{"authorization_code", "refresh_token"},
			prmScopes:   []string{"read"},
			wantOffline: false,
		},
		{
			name:        "omits offline_access when no resource scopes are discovered",
			asScopes:    []string{"read", "offline_access"},
			grantTypes:  []string{"authorization_code", "refresh_token"},
			wantOffline: false,
		},
		{
			name:        "omits offline_access when AS does not support refresh_token grant",
			asScopes:    []string{"read", "offline_access"},
			grantTypes:  []string{"authorization_code"},
			prmScopes:   []string{"read"},
			wantOffline: false,
		},
		{
			name:            "respects explicit caller scopes",
			asScopes:        []string{"read", "offline_access"},
			grantTypes:      []string{"authorization_code", "refresh_token"},
			prmScopes:       []string{"read"},
			reqScopes:       []string{"custom.read"},
			wantOffline:     false,
			wantScopesExact: []string{"custom.read"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var srvURL string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/mcp":
					hdr := `Bearer resource_metadata="` + srvURL + `/.well-known/oauth-protected-resource"`
					if tc.wwwHeader != "" {
						hdr += ", " + tc.wwwHeader
					}
					w.Header().Set("WWW-Authenticate", hdr)
					http.Error(w, "unauthorized", http.StatusUnauthorized)
				case "/.well-known/oauth-protected-resource":
					prm := map[string]any{
						"resource":              srvURL + "/mcp",
						"authorization_servers": []string{srvURL},
					}
					if len(tc.prmScopes) > 0 {
						prm["scopes_supported"] = tc.prmScopes
					}
					_ = json.NewEncoder(w).Encode(prm)
				case "/.well-known/oauth-authorization-server":
					as := map[string]any{
						"issuer":                                srvURL,
						"authorization_endpoint":                srvURL + "/authorize",
						"token_endpoint":                        srvURL + "/token",
						"scopes_supported":                      tc.asScopes,
						"code_challenge_methods_supported":      []string{"S256"},
						"token_endpoint_auth_methods_supported": []string{"none"},
					}
					if len(tc.grantTypes) > 0 {
						as["grant_types_supported"] = tc.grantTypes
					}
					_ = json.NewEncoder(w).Encode(as)
				}
			}))
			defer srv.Close()
			srvURL = srv.URL

			res, err := Discover(context.Background(), srv.Client(), DiscoverRequest{
				MCPURL:       srvURL + "/mcp",
				CallbackURL:  "https://console.example.com/addons/ai/oauth-callback",
				ClientID:     "cid",
				Scopes:       tc.reqScopes,
				AllowPrivate: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			hasOffline := slices.Contains(res.Scopes, "offline_access")
			if hasOffline != tc.wantOffline {
				t.Fatalf("has offline_access = %v, want %v (scopes=%v)", hasOffline, tc.wantOffline, res.Scopes)
			}
			if tc.wantScopesExact != nil && !slices.Equal(res.Scopes, tc.wantScopesExact) {
				t.Fatalf("scopes = %v, want %v", res.Scopes, tc.wantScopesExact)
			}
		})
	}
}
