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

// Package mcpconnect implements Remote MCP OAuth 2.1 discovery (RFC 9728 +
// RFC 8414), Dynamic Client Registration (RFC 7591), PKCE S256 authorization
// code exchange, proactive refresh-token renewal, and the console-origin
// popup callback page served via virtualworkspace.UIHandlers.
package mcpconnect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/netguard"
	"github.com/railgrid/railgrid/pkg/addons/sdk/statuspage"
)

const (
	// CallbackName is the UIHandler path segment for OAuth redirects.
	CallbackName = "oauth-callback"
	// CallbackScriptName is the UIHandler path segment for the external
	// same-origin callback helper script (CSP script-src 'self').
	CallbackScriptName = "oauth-callback.js"
	// CallbackPath is the console-origin path external OAuth servers redirect to.
	CallbackPath = "/addons/ai/" + CallbackName
	// CallbackScriptPath is the console-origin path serving CallbackScriptHandler.
	CallbackScriptPath = "/addons/ai/" + CallbackScriptName
	// ResultElementID is the inert JSON element ID read by the opener popup loop.
	ResultElementID = "railgrid-ai-oauth"

	httpTimeout         = 15 * time.Second
	maxMetadataBytes    = 256 << 10
	maxTokenBytes       = 256 << 10
	maxAuthServers      = 3
	maxExpiresInSeconds = 10 * 365 * 24 * 3600
	maxErrorCodeLen     = 128
	maxErrorMessageLen  = 512
)

// CallbackURL returns the OAuth redirect URL for consoleURL, or "" when unset.
func CallbackURL(consoleURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(consoleURL), "/")
	if trimmed == "" {
		return ""
	}
	return trimmed + CallbackPath
}

// NewHTTPClient returns an SSRF-guarded HTTP client for probing MCP servers,
// fetching OAuth metadata, and calling token endpoints. Redirects are not
// followed automatically so credentials and probes stay scoped to explicit URLs.
func NewHTTPClient(allowPrivate bool) *http.Client {
	return &http.Client{
		Timeout: httpTimeout,
		Transport: &http.Transport{
			DialContext:           netguard.Dialer(httpTimeout, allowPrivate).DialContext,
			TLSHandshakeTimeout:   httpTimeout,
			ResponseHeaderTimeout: httpTimeout,
			IdleConnTimeout:       30 * time.Second,
			MaxIdleConns:          64,
			MaxIdleConnsPerHost:   8,
			ForceAttemptHTTP2:     true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// ComputeRefreshAfter returns the earliest time proactive refresh should run
// for a token valid from now until expiresAt, scaling lead time down for
// short-lived tokens so they do not spin in an immediate refresh loop.
func ComputeRefreshAfter(now, expiresAt time.Time, lead, minRequeue time.Duration) time.Time {
	if expiresAt.IsZero() {
		return time.Time{}
	}
	lifetime := expiresAt.Sub(now)
	if lifetime <= 0 {
		return now.UTC()
	}
	adaptiveLead := lead
	if third := lifetime / 3; third < adaptiveLead {
		adaptiveLead = third
	}
	target := expiresAt.Add(-adaptiveLead)
	minAt := now.Add(minRequeue)
	if expiresAt.After(minAt) {
		if target.Before(minAt) {
			target = minAt
		}
	} else {
		half := lifetime / 2
		if half < time.Second {
			half = time.Second
		}
		target = now.Add(half)
	}
	return target.UTC()
}

// CallbackResult is rendered as inert JSON inside CallbackHandler's HTML page.
type CallbackResult struct {
	Type             string `json:"type"`
	State            string `json:"state"`
	Code             string `json:"code,omitempty"`
	Error            string `json:"error,omitempty"`
	ErrorDescription string `json:"errorDescription,omitempty"`
}

// CallbackHandler serves GET /addons/ai/oauth-callback on the console's own
// origin with zero inline JavaScript, embedding only the authorization code and
// state as HTML-escaped JSON plus an external same-origin script that broadcasts
// the result across COOP-severed popups and attempts to close the window.
func CallbackHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		res := CallbackResult{
			Type:             ResultElementID,
			State:            sanitizeText(q.Get("state"), maxErrorMessageLen),
			Code:             strings.TrimSpace(q.Get("code")),
			Error:            sanitizeText(q.Get("error"), maxErrorCodeLen),
			ErrorDescription: sanitizeText(q.Get("error_description"), maxErrorMessageLen),
		}
		if res.Error != "" && res.ErrorDescription != "" {
			res.Error = sanitizeText(res.Error+": "+res.ErrorDescription, maxErrorMessageLen)
		} else if res.Error == "" && (res.Code == "" || res.State == "") {
			res.Error = "The OAuth provider did not return an authorization code and state."
		}
		payload, _ := json.Marshal(res)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		page := statuspage.Page{
			Title:   "MCP connection authorization",
			Heading: "Authorization received",
			Message: "Completing connection setup. Return to Railgrid if this window does not close.",
			State:   statuspage.Success,
			Script:  template.HTML(`<script type="application/json" id="` + ResultElementID + `">` + string(payload) + `</script><script src="` + CallbackScriptPath + `" defer></script>`), //nolint:gosec // inert JSON, HTML-escaped by json.Marshal + static same-origin script
		}
		if res.Error != "" {
			page.Heading = "Authorization failed"
			page.Message = res.Error
			page.State = statuspage.Error
		}
		_ = statuspage.Render(w, page)
	})
}

const callbackScriptBody = `(function(){try{var el=document.getElementById('` + ResultElementID + `');if(!el||!el.textContent)return;var data=JSON.parse(el.textContent);if(typeof BroadcastChannel==='function'){var ch=new BroadcastChannel('` + ResultElementID + `');ch.postMessage(data);ch.close();}window.close();}catch(e){}})();`

// CallbackScriptHandler serves the static same-origin JS for CallbackHandler so
// COOP-isolated OAuth popups can deliver results via BroadcastChannel without
// violating script-src 'self'.
func CallbackScriptHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", http.MethodGet+", "+http.MethodHead)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method == http.MethodHead {
			return
		}
		_, _ = io.WriteString(w, callbackScriptBody)
	})
}

// DiscoverRequest drives OAuth 2.1 metadata discovery (+ optional DCR) for a
// remote MCP endpoint.
type DiscoverRequest struct {
	MCPURL       string
	CallbackURL  string
	ClientID     string
	Scopes       []string
	AllowPrivate bool
}

// DiscoverResult describes the discovered authentication requirements for an
// MCP server.
type DiscoverResult struct {
	RequiresAuth          bool     `json:"requiresAuth"`
	SupportsOAuth         bool     `json:"supportsOAuth"`
	RequiresClientID      bool     `json:"requiresClientID,omitempty"`
	DCRUsed               bool     `json:"dcrUsed,omitempty"`
	AuthorizationEndpoint string   `json:"authorizationEndpoint,omitempty"`
	TokenEndpoint         string   `json:"tokenEndpoint,omitempty"`
	RegistrationEndpoint  string   `json:"registrationEndpoint,omitempty"`
	CallbackURL           string   `json:"callbackURL,omitempty"`
	Resource              string   `json:"resource,omitempty"`
	Scopes                []string `json:"scopes,omitempty"`
	ClientID              string   `json:"clientID,omitempty"`
	ClientSecret          string   `json:"clientSecret,omitempty"`
	Message               string   `json:"message,omitempty"`
}

// Discover probes mcpURL for OAuth 2.1 requirements using RFC 9728 Protected
// Resource Metadata, RFC 8414 Authorization Server Metadata, and optional
// RFC 7591 Dynamic Client Registration.
func Discover(ctx context.Context, client *http.Client, req DiscoverRequest) (DiscoverResult, error) {
	if client == nil {
		client = NewHTTPClient(req.AllowPrivate)
	}
	mcpURL := strings.TrimSpace(req.MCPURL)
	parsedMCP, err := parseHTTPURL(mcpURL, req.AllowPrivate)
	if err != nil {
		return DiscoverResult{}, fmt.Errorf("invalid MCP URL: %w", err)
	}

	probeCode, wwwAuths, err := probeMCPEndpoint(ctx, client, parsedMCP.String())
	if err != nil {
		return DiscoverResult{}, err
	}
	if probeCode >= 200 && probeCode < 300 {
		return DiscoverResult{
			RequiresAuth: false,
			Message:      "Server responded without authentication.",
		}, nil
	}

	prmURLFromHeader, wwwScope := parseWWWAuthenticateHeaders(wwwAuths)
	prm, prmFound := fetchProtectedResourceMetadata(ctx, client, parsedMCP, prmURLFromHeader, req.AllowPrivate)

	var issuers []string
	if prmFound {
		for _, candidate := range prm.AuthorizationServers {
			if c := strings.TrimSpace(candidate); c != "" {
				issuers = append(issuers, c)
			}
		}
	}
	if len(issuers) == 0 {
		issuers = append(issuers, originURL(parsedMCP))
	}

	var asMeta authorizationServerMetadata
	var asFound bool
	var lastErr error
	tried := 0
	for _, issuer := range issuers {
		if tried >= maxAuthServers {
			break
		}
		tried++
		meta, found, aerr := fetchAuthorizationServerMetadata(ctx, client, issuer, req.AllowPrivate)
		if aerr != nil {
			lastErr = aerr
			continue
		}
		if found && meta.AuthorizationEndpoint != "" && meta.TokenEndpoint != "" {
			asMeta, asFound = meta, true
			break
		}
	}
	if !asFound && lastErr != nil && len(issuers) == 1 {
		return DiscoverResult{}, lastErr
	}
	if !asFound || asMeta.AuthorizationEndpoint == "" || asMeta.TokenEndpoint == "" {
		if probeCode == http.StatusUnauthorized || probeCode == http.StatusForbidden {
			return DiscoverResult{
				RequiresAuth:  true,
				SupportsOAuth: false,
				Message:       "Server requires authentication but does not advertise OAuth 2.1 metadata; configure a Bearer token or custom headers instead.",
			}, nil
		}
		return DiscoverResult{}, fmt.Errorf("MCP server answered HTTP %d without OAuth 2.1 metadata", probeCode)
	}

	if !slices.Contains(asMeta.CodeChallengeMethodsSupported, "S256") {
		return DiscoverResult{}, errors.New("authorization server does not advertise PKCE S256 support")
	}

	parsedAuth, err := parseHTTPURL(asMeta.AuthorizationEndpoint, req.AllowPrivate)
	if err != nil {
		return DiscoverResult{}, fmt.Errorf("invalid authorization endpoint in metadata: %w", err)
	}
	parsedToken, err := parseHTTPURL(asMeta.TokenEndpoint, req.AllowPrivate)
	if err != nil {
		return DiscoverResult{}, fmt.Errorf("invalid token endpoint in metadata: %w", err)
	}
	regEndpoint := strings.TrimSpace(asMeta.RegistrationEndpoint)
	if regEndpoint != "" {
		parsedReg, regErr := parseHTTPURL(regEndpoint, req.AllowPrivate)
		if regErr != nil {
			return DiscoverResult{}, fmt.Errorf("invalid registration endpoint in metadata: %w", regErr)
		}
		regEndpoint = parsedReg.String()
	}

	resource := parsedMCP.String()
	if prmFound && strings.TrimSpace(prm.Resource) != "" {
		parsedRes, rerr := parseHTTPURL(prm.Resource, req.AllowPrivate)
		if rerr != nil || !matchesResource(parsedMCP, parsedRes) {
			return DiscoverResult{}, errors.New("protected resource metadata resource does not match MCP endpoint")
		}
		resource = parsedRes.String()
	}

	explicitScopes := normalizeScopes(req.Scopes)
	var scopes []string
	switch {
	case len(explicitScopes) > 0:
		scopes = explicitScopes
	case wwwScope != "":
		scopes = normalizeScopes(strings.Fields(wwwScope))
	case prmFound && len(prm.ScopesSupported) > 0:
		scopes = normalizeScopes(prm.ScopesSupported)
	}
	supportsRefresh := len(asMeta.GrantTypesSupported) == 0 || slices.Contains(asMeta.GrantTypesSupported, "refresh_token")
	if len(explicitScopes) == 0 && len(scopes) > 0 && supportsRefresh &&
		slices.Contains(asMeta.ScopesSupported, "offline_access") &&
		!slices.Contains(scopes, "offline_access") {
		scopes = normalizeScopes(append(scopes, "offline_access"))
	}

	callbackURL := strings.TrimSpace(req.CallbackURL)
	out := DiscoverResult{
		RequiresAuth:          true,
		SupportsOAuth:         true,
		AuthorizationEndpoint: parsedAuth.String(),
		TokenEndpoint:         parsedToken.String(),
		RegistrationEndpoint:  regEndpoint,
		CallbackURL:           callbackURL,
		Resource:              resource,
		Scopes:                scopes,
		ClientID:              strings.TrimSpace(req.ClientID),
	}

	if out.ClientID == "" && out.RegistrationEndpoint != "" && callbackURL != "" {
		if authMethod := chooseDCRAuthMethod(asMeta.TokenEndpointAuthMethodsSupported); authMethod != "" {
			reg, err := registerDynamicClient(ctx, client, out.RegistrationEndpoint, callbackURL, authMethod, req.AllowPrivate)
			if err == nil && reg.ClientID != "" {
				out.ClientID = reg.ClientID
				out.ClientSecret = reg.ClientSecret
				out.DCRUsed = true
				out.Message = "Discovered OAuth 2.1 server and registered Railgrid dynamically (PKCE S256)."
				return out, nil
			}
		}
	}

	if out.ClientID == "" {
		out.RequiresClientID = true
		out.Message = "Discovered OAuth 2.1 server; provide an OAuth Client ID to authorize."
	} else {
		out.Message = "Discovered OAuth 2.1 server metadata."
	}
	return out, nil
}

// ExchangeRequest exchanges an authorization code using PKCE S256.
type ExchangeRequest struct {
	TokenEndpoint string
	Code          string
	RedirectURI   string
	ClientID      string
	ClientSecret  string
	CodeVerifier  string
	Resource      string
	AllowPrivate  bool
}

// RefreshRequest refreshes an access token via refresh_token grant.
type RefreshRequest struct {
	TokenEndpoint string
	RefreshToken  string
	ClientID      string
	ClientSecret  string
	Resource      string
	AllowPrivate  bool
}

// TokenResponse holds tokens parsed from an OAuth 2.1 token endpoint response.
type TokenResponse struct {
	AccessToken  string
	RefreshToken string
	TokenType    string
	Scope        string
	ExpiresIn    int64
	Expiry       time.Time
}

// PermanentError marks a non-retryable OAuth token error (e.g. invalid_grant)
// where a user must re-authorize interactively.
type PermanentError struct {
	Code    string
	Message string
}

func (e *PermanentError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("OAuth error %s: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("OAuth error %s", e.Code)
}

// IsPermanentError reports whether err indicates an OAuth grant or client was
// permanently rejected and cannot recover via background retries.
func IsPermanentError(err error) bool {
	var pe *PermanentError
	return errors.As(err, &pe)
}

// Exchange trades an OAuth authorization code + PKCE verifier for tokens.
func Exchange(ctx context.Context, client *http.Client, req ExchangeRequest) (TokenResponse, error) {
	parsedToken, err := parseHTTPURL(req.TokenEndpoint, req.AllowPrivate)
	if err != nil {
		return TokenResponse{}, fmt.Errorf("invalid token endpoint: %w", err)
	}
	if strings.TrimSpace(req.Code) == "" {
		return TokenResponse{}, errors.New("authorization code is required")
	}
	if strings.TrimSpace(req.RedirectURI) == "" {
		return TokenResponse{}, errors.New("redirect_uri is required")
	}
	if strings.TrimSpace(req.CodeVerifier) == "" {
		return TokenResponse{}, errors.New("PKCE code_verifier is required")
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", strings.TrimSpace(req.Code))
	form.Set("redirect_uri", strings.TrimSpace(req.RedirectURI))
	form.Set("code_verifier", strings.TrimSpace(req.CodeVerifier))
	if id := strings.TrimSpace(req.ClientID); id != "" {
		form.Set("client_id", id)
	}
	if sec := strings.TrimSpace(req.ClientSecret); sec != "" {
		form.Set("client_secret", sec)
	}
	if res := strings.TrimSpace(req.Resource); res != "" {
		form.Set("resource", res)
	}
	return postTokenForm(ctx, client, parsedToken.String(), form, "", req.AllowPrivate)
}

// Refresh requests a fresh access token using an existing refresh_token.
func Refresh(ctx context.Context, client *http.Client, req RefreshRequest) (TokenResponse, error) {
	parsedToken, err := parseHTTPURL(req.TokenEndpoint, req.AllowPrivate)
	if err != nil {
		return TokenResponse{}, fmt.Errorf("invalid token endpoint: %w", err)
	}
	rt := strings.TrimSpace(req.RefreshToken)
	if rt == "" {
		return TokenResponse{}, &PermanentError{Code: "missing_refresh_token", Message: "no refresh_token stored"}
	}
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", rt)
	if id := strings.TrimSpace(req.ClientID); id != "" {
		form.Set("client_id", id)
	}
	if sec := strings.TrimSpace(req.ClientSecret); sec != "" {
		form.Set("client_secret", sec)
	}
	if res := strings.TrimSpace(req.Resource); res != "" {
		form.Set("resource", res)
	}
	return postTokenForm(ctx, client, parsedToken.String(), form, rt, req.AllowPrivate)
}

func postTokenForm(ctx context.Context, client *http.Client, endpoint string, form url.Values, fallbackRefresh string, allowPrivate bool) (TokenResponse, error) {
	if client == nil {
		client = NewHTTPClient(allowPrivate)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return TokenResponse{}, err
	}
	httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	httpReq.Header.Set("Accept", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return TokenResponse{}, fmt.Errorf("calling token endpoint: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenBytes))
	if err != nil {
		return TokenResponse{}, fmt.Errorf("reading token response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errBody struct {
			Error            string `json:"error"`
			ErrorDescription string `json:"error_description"`
		}
		_ = json.Unmarshal(raw, &errBody)
		if err := classifyTokenError(resp.Status, resp.StatusCode, errBody.Error, errBody.ErrorDescription); err != nil {
			return TokenResponse{}, err
		}
		return TokenResponse{}, fmt.Errorf("token endpoint returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		AccessToken      string `json:"access_token"`
		RefreshToken     string `json:"refresh_token"`
		TokenType        string `json:"token_type"`
		Scope            string `json:"scope"`
		ExpiresIn        int64  `json:"expires_in"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return TokenResponse{}, fmt.Errorf("decoding token response: %w", err)
	}
	if strings.TrimSpace(payload.Error) != "" {
		return TokenResponse{}, classifyTokenError(resp.Status, resp.StatusCode, payload.Error, payload.ErrorDescription)
	}
	payload.AccessToken = strings.TrimSpace(payload.AccessToken)
	if payload.AccessToken == "" {
		return TokenResponse{}, errors.New("token endpoint response omitted access_token")
	}
	rt := strings.TrimSpace(payload.RefreshToken)
	if rt == "" {
		rt = fallbackRefresh
	}
	expiresIn := payload.ExpiresIn
	if expiresIn > maxExpiresInSeconds {
		expiresIn = maxExpiresInSeconds
	}
	var expiry time.Time
	if expiresIn > 0 {
		expiry = time.Now().UTC().Add(time.Duration(expiresIn) * time.Second)
	}
	return TokenResponse{
		AccessToken:  payload.AccessToken,
		RefreshToken: rt,
		TokenType:    strings.TrimSpace(payload.TokenType),
		Scope:        strings.TrimSpace(payload.Scope),
		ExpiresIn:    expiresIn,
		Expiry:       expiry,
	}, nil
}

func classifyTokenError(status string, statusCode int, rawCode, rawMsg string) error {
	code := sanitizeText(rawCode, maxErrorCodeLen)
	if code == "" {
		return nil
	}
	msg := sanitizeText(rawMsg, maxErrorMessageLen)
	switch code {
	case "invalid_grant", "invalid_client", "unauthorized_client", "bad_refresh_token":
		return &PermanentError{Code: code, Message: msg}
	}
	if msg != "" {
		return fmt.Errorf("token endpoint (%s): %s: %s", status, code, msg)
	}
	if statusCode > 0 {
		return fmt.Errorf("token endpoint (HTTP %d): %s", statusCode, code)
	}
	return fmt.Errorf("token endpoint: %s", code)
}

type protectedResourceMetadata struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

type authorizationServerMetadata struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint"`
	TokenEndpoint                     string   `json:"token_endpoint"`
	RegistrationEndpoint              string   `json:"registration_endpoint"`
	ScopesSupported                   []string `json:"scopes_supported"`
	GrantTypesSupported               []string `json:"grant_types_supported"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported"`
}

func probeMCPEndpoint(ctx context.Context, client *http.Client, endpoint string) (int, []string, error) {
	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"railgrid-ai","version":"1.0"}}}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(initBody))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("connecting to MCP server: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusMethodNotAllowed {
		getReq, gerr := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if gerr == nil {
			getReq.Header.Set("Accept", "application/json, text/event-stream")
			if getResp, gdoErr := client.Do(getReq); gdoErr == nil {
				_ = getResp.Body.Close()
				return getResp.StatusCode, getResp.Header.Values("WWW-Authenticate"), nil
			}
		}
	}
	return resp.StatusCode, resp.Header.Values("WWW-Authenticate"), nil
}

func fetchProtectedResourceMetadata(ctx context.Context, client *http.Client, parsedMCP *url.URL, headerURL string, allowPrivate bool) (protectedResourceMetadata, bool) {
	var candidates []string
	if headerURL != "" {
		if parsedHeader, err := parseHTTPURL(headerURL, allowPrivate); err == nil && sameOrigin(parsedMCP, parsedHeader) {
			candidates = append(candidates, parsedHeader.String())
		}
	}
	origin := originURL(parsedMCP)
	cleanedPath := strings.TrimRight(parsedMCP.EscapedPath(), "/")
	if cleanedPath != "" && cleanedPath != "/" {
		candidates = append(candidates, origin+"/.well-known/oauth-protected-resource"+cleanedPath)
	}
	candidates = append(candidates, origin+"/.well-known/oauth-protected-resource")

	for _, candidate := range candidates {
		var meta protectedResourceMetadata
		if ok, err := getJSON(ctx, client, candidate, &meta); err == nil && ok {
			return meta, true
		}
	}
	return protectedResourceMetadata{}, false
}

func fetchAuthorizationServerMetadata(ctx context.Context, client *http.Client, issuer string, allowPrivate bool) (authorizationServerMetadata, bool, error) {
	u, err := parseHTTPURL(issuer, allowPrivate)
	if err != nil {
		return authorizationServerMetadata{}, false, fmt.Errorf("invalid authorization server URL %q: %w", issuer, err)
	}
	origin := originURL(u)
	cleanedPath := strings.TrimRight(u.EscapedPath(), "/")
	var candidates []string
	if cleanedPath != "" && cleanedPath != "/" {
		candidates = append(candidates,
			origin+"/.well-known/oauth-authorization-server"+cleanedPath,
			origin+"/.well-known/openid-configuration"+cleanedPath,
			origin+cleanedPath+"/.well-known/openid-configuration",
		)
	} else {
		candidates = append(candidates,
			origin+"/.well-known/oauth-authorization-server",
			origin+"/.well-known/openid-configuration",
		)
	}
	expectedIssuer := normalizeIssuer(u)
	for _, candidate := range candidates {
		var meta authorizationServerMetadata
		if ok, err := getJSON(ctx, client, candidate, &meta); err == nil && ok && meta.AuthorizationEndpoint != "" && meta.TokenEndpoint != "" {
			if mi := strings.TrimSpace(meta.Issuer); mi != "" {
				parsedIssuer, ierr := parseHTTPURL(mi, allowPrivate)
				if ierr != nil || normalizeIssuer(parsedIssuer) != expectedIssuer {
					continue
				}
			}
			return meta, true, nil
		}
	}
	return authorizationServerMetadata{}, false, nil
}

type dcrResponse struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
}

func chooseDCRAuthMethod(supported []string) string {
	if len(supported) == 0 || slices.Contains(supported, "none") {
		return "none"
	}
	if slices.Contains(supported, "client_secret_post") {
		return "client_secret_post"
	}
	return ""
}

func registerDynamicClient(ctx context.Context, client *http.Client, registrationEndpoint, callbackURL, authMethod string, allowPrivate bool) (dcrResponse, error) {
	parsedReg, err := parseHTTPURL(registrationEndpoint, allowPrivate)
	if err != nil {
		return dcrResponse{}, err
	}
	if authMethod == "" {
		authMethod = "none"
	}
	body, err := json.Marshal(map[string]any{
		"client_name":                "Railgrid",
		"redirect_uris":              []string{strings.TrimSpace(callbackURL)},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": authMethod,
	})
	if err != nil {
		return dcrResponse{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, parsedReg.String(), bytes.NewReader(body))
	if err != nil {
		return dcrResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return dcrResponse{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return dcrResponse{}, fmt.Errorf("DCR returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes))
	if err != nil {
		return dcrResponse{}, err
	}
	var out dcrResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return dcrResponse{}, err
	}
	out.ClientID = strings.TrimSpace(out.ClientID)
	out.ClientSecret = strings.TrimSpace(out.ClientSecret)
	if out.ClientID == "" {
		return dcrResponse{}, errors.New("DCR response omitted client_id")
	}
	return out, nil
}

func getJSON(ctx context.Context, client *http.Client, targetURL string, out any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes))
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return false, err
	}
	return true, nil
}

func parseWWWAuthenticateHeaders(values []string) (resourceMetadata, scope string) {
	for _, h := range values {
		rm, sc := parseWWWAuthenticate(h)
		if resourceMetadata == "" && rm != "" {
			resourceMetadata = rm
		}
		if scope == "" && sc != "" {
			scope = sc
		}
		if resourceMetadata != "" && scope != "" {
			break
		}
	}
	return resourceMetadata, scope
}

// parseWWWAuthenticate extracts resource_metadata and scope parameters from a
// Bearer challenge header using pure byte-level ASCII scanning (never slicing
// the original string with indices from a lowercased Unicode copy).
func parseWWWAuthenticate(header string) (resourceMetadata, scope string) {
	i := 0
	inBearer := false
	for i < len(header) {
		for i < len(header) && (header[i] == ' ' || header[i] == '\t' || header[i] == ',') {
			i++
		}
		if i >= len(header) {
			break
		}
		start := i
		for i < len(header) && header[i] != '=' && header[i] != ' ' && header[i] != '\t' && header[i] != ',' {
			i++
		}
		tok := header[start:i]
		for i < len(header) && (header[i] == ' ' || header[i] == '\t') {
			i++
		}
		if i < len(header) && header[i] == '=' {
			i++
			for i < len(header) && (header[i] == ' ' || header[i] == '\t') {
				i++
			}
			var val string
			if i < len(header) && header[i] == '"' {
				i++
				var b strings.Builder
				escaped := false
				for i < len(header) {
					ch := header[i]
					i++
					if escaped {
						b.WriteByte(ch)
						escaped = false
						continue
					}
					if ch == '\\' {
						escaped = true
						continue
					}
					if ch == '"' {
						break
					}
					b.WriteByte(ch)
				}
				val = b.String()
			} else {
				valStart := i
				for i < len(header) && header[i] != ',' && header[i] != ' ' && header[i] != '\t' {
					i++
				}
				val = header[valStart:i]
			}
			if inBearer {
				if strings.EqualFold(tok, "resource_metadata") && resourceMetadata == "" {
					resourceMetadata = strings.TrimSpace(val)
				} else if strings.EqualFold(tok, "scope") && scope == "" {
					scope = strings.TrimSpace(val)
				}
			}
			continue
		}
		// Challenge scheme token (not followed by '=').
		if strings.EqualFold(tok, "Bearer") {
			inBearer = true
			continue
		}
		if inBearer {
			break
		}
		inBearer = false
	}
	return resourceMetadata, scope
}

func normalizeScopes(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		for _, part := range strings.Fields(s) {
			if !seen[part] {
				seen[part] = true
				out = append(out, part)
			}
		}
	}
	return out
}

func parseHTTPURL(raw string, allowPrivate bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, err
	}
	scheme := strings.ToLower(u.Scheme)
	if u.Host == "" || (scheme != "https" && (!allowPrivate || scheme != "http")) {
		if allowPrivate {
			return nil, errors.New("URL must use http or https with a host")
		}
		return nil, errors.New("URL must use https with a host")
	}
	u.Scheme = scheme
	if u.User != nil {
		return nil, errors.New("URL must not contain credentials")
	}
	if u.Fragment != "" {
		return nil, errors.New("URL must not contain a fragment")
	}
	return u, nil
}

func sameOrigin(a, b *url.URL) bool {
	return a != nil && b != nil && strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

func matchesResource(mcpURL, resourceURL *url.URL) bool {
	if !sameOrigin(mcpURL, resourceURL) {
		return false
	}
	mcpPath := strings.TrimRight(mcpURL.EscapedPath(), "/")
	resPath := strings.TrimRight(resourceURL.EscapedPath(), "/")
	return resPath == "" || resPath == mcpPath || strings.HasPrefix(mcpPath, resPath+"/")
}

func normalizeIssuer(u *url.URL) string {
	path := strings.TrimRight(u.EscapedPath(), "/")
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + path
}

func sanitizeText(raw string, maxLen int) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, strings.TrimSpace(raw))
	if len(cleaned) > maxLen {
		return cleaned[:maxLen]
	}
	return cleaned
}

func originURL(u *url.URL) string {
	return strings.ToLower(u.Scheme) + "://" + u.Host
}
