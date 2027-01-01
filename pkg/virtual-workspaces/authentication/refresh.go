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
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	oidc "github.com/coreos/go-oidc"
)

const (
	maxRefreshBodyBytes   = 16 << 10
	maxUpstreamBodyBytes  = 1 << 20
	refreshRateLimitBurst = 30
	refreshRequestTimeout = 15 * time.Second
)

type refreshRequest struct {
	RefreshToken string `json:"refreshToken"`
}

type refreshResponse struct {
	IDToken      string `json:"idToken"`
	RefreshToken string `json:"refreshToken,omitempty"`
	ExpiresAt    int64  `json:"expiresAt"`
}

type refreshErrorResponse struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

func writeRefreshError(w http.ResponseWriter, status int, code, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(refreshErrorResponse{
		Error:   code,
		Message: message,
	})
}

func (h *Handler) refreshClient() *http.Client {
	if h.refreshHTTPClient != nil {
		return h.refreshHTTPClient
	}
	return http.DefaultClient
}

// HandleRefresh exchanges a refresh token with the configured OIDC provider
// server-side so browser clients never depend on IdP CORS headers.
//
// POST /services/authentication/oidc/refresh with body {"refreshToken": "..."}
func (h *Handler) HandleRefresh(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Referrer-Policy", "no-referrer")

	if !h.devMode && h.refreshLimiter != nil && !h.refreshLimiter.Allow(deviceRateLimitKey(r, h.trustedProxies)) {
		w.Header().Set("Retry-After", "1")
		writeRefreshError(w, http.StatusTooManyRequests, "rate_limited", "Too many refresh attempts; retry shortly")
		return
	}

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, maxRefreshBodyBytes+1))
	if err != nil || len(rawBody) > maxRefreshBodyBytes {
		writeRefreshError(w, http.StatusBadRequest, "invalid_request", "refreshToken is required")
		return
	}
	var body refreshRequest
	if err := json.Unmarshal(rawBody, &body); err != nil {
		writeRefreshError(w, http.StatusBadRequest, "invalid_request", "refreshToken is required")
		return
	}
	refreshTok := strings.TrimSpace(body.RefreshToken)
	if refreshTok == "" {
		writeRefreshError(w, http.StatusBadRequest, "invalid_request", "refreshToken is required")
		return
	}

	if h.oauth2Config == nil || h.oauth2Config.Endpoint.TokenURL == "" || h.oidcProvider == nil || h.oidcConfig == nil {
		writeRefreshError(w, http.StatusServiceUnavailable, "upstream_unavailable", "Identity provider unavailable")
		return
	}

	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshTok},
		"client_id":     {h.oidcConfig.ClientID},
	}
	if len(h.oidcConfig.Scopes) > 0 {
		form.Set("scope", strings.Join(h.oidcConfig.Scopes, " "))
	}

	upstreamCtx, cancel := context.WithTimeout(r.Context(), refreshRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(upstreamCtx, http.MethodPost, h.oauth2Config.Endpoint.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		h.logger.Error(err, "failed to construct OIDC refresh request")
		writeRefreshError(w, http.StatusServiceUnavailable, "upstream_unavailable", "Identity provider unavailable")
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	client := h.refreshClient()
	resp, err := client.Do(req)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		h.logger.Error(err, "OIDC refresh upstream request failed")
		var netErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
			writeRefreshError(w, http.StatusGatewayTimeout, "upstream_unavailable", "Identity provider unavailable")
			return
		}
		writeRefreshError(w, http.StatusBadGateway, "upstream_unavailable", "Identity provider unavailable")
		return
	}
	defer func() { _ = resp.Body.Close() }()

	upstreamBody, err := io.ReadAll(io.LimitReader(resp.Body, maxUpstreamBodyBytes))
	if err != nil {
		h.logger.Error(err, "failed to read OIDC refresh response")
		writeRefreshError(w, http.StatusBadGateway, "upstream_unavailable", "Identity provider unavailable")
		return
	}

	if resp.StatusCode != http.StatusOK {
		var oauthErr struct {
			Error            string `json:"error"`
			ErrorDescription string `json:"error_description"`
		}
		_ = json.Unmarshal(upstreamBody, &oauthErr)

		switch {
		case resp.StatusCode == http.StatusTooManyRequests ||
			resp.StatusCode == http.StatusServiceUnavailable ||
			oauthErr.Error == "temporarily_unavailable":
			writeRefreshError(w, http.StatusServiceUnavailable, "upstream_unavailable", "Identity provider temporarily unavailable")
		case resp.StatusCode >= 500 || oauthErr.Error == "server_error":
			writeRefreshError(w, http.StatusBadGateway, "upstream_unavailable", "Identity provider temporarily unavailable")
		case (resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized) &&
			(oauthErr.Error == "invalid_grant" || oauthErr.Error == "invalid_token" || oauthErr.Error == ""):
			writeRefreshError(w, http.StatusUnauthorized, "invalid_grant", "Refresh token expired or revoked")
		default:
			h.logger.Error(nil, "unexpected OIDC refresh rejection from identity provider", "status", resp.StatusCode, "oauthError", oauthErr.Error)
			writeRefreshError(w, http.StatusBadGateway, "upstream_unavailable", "Identity provider returned an unexpected error")
		}
		return
	}

	var tokenResp struct {
		IDToken      string `json:"id_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(upstreamBody, &tokenResp); err != nil {
		h.logger.Error(err, "failed to decode OIDC refresh response")
		writeRefreshError(w, http.StatusBadGateway, "invalid_upstream_response", "Identity provider returned an invalid response")
		return
	}
	if tokenResp.IDToken == "" {
		writeRefreshError(w, http.StatusBadGateway, "invalid_upstream_response", "Identity provider did not return an ID token")
		return
	}

	verifier := h.oidcProvider.Verifier(&oidc.Config{ClientID: h.oidcConfig.ClientID})
	verifyCtx := oidc.ClientContext(upstreamCtx, client)
	idToken, err := verifier.Verify(verifyCtx, tokenResp.IDToken)
	if err != nil {
		h.logger.Error(err, "failed to verify refreshed ID token")
		writeRefreshError(w, http.StatusBadGateway, "invalid_id_token", "Failed to verify refreshed ID token")
		return
	}

	var expiresAt int64
	if !idToken.Expiry.IsZero() {
		expiresAt = idToken.Expiry.Unix()
	} else if tokenResp.ExpiresIn > 0 {
		expiresAt = time.Now().Unix() + tokenResp.ExpiresIn
	}

	out := refreshResponse{
		IDToken:      tokenResp.IDToken,
		RefreshToken: tokenResp.RefreshToken,
		ExpiresAt:    expiresAt,
	}
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(out)
}
