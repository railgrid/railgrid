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
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	oidc "github.com/coreos/go-oidc"
	"github.com/gorilla/mux"
	"golang.org/x/oauth2"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/telemetry"
	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/util/kubeconfig"
	"github.com/railgrid/railgrid/pkg/util/ratelimit"
)

// Handler provides OAuth2/OIDC authentication endpoints.
type Handler struct {
	oidcProvider   *oidc.Provider
	oauth2Config   *oauth2.Config
	oidcConfig     *OIDCConfig
	railgridClient tenancyclient.TenantsV1alpha1Interface
	// hubExternalURL is the hub's public address, the origin a console
	// callback must be on; apiURL is kcp's, what kubeconfigs point at.
	hubExternalURL           string
	apiURL                   string
	devMode                  bool
	logger                   klog.Logger
	trustedProxies           []netip.Prefix
	deviceStore              DeviceStore
	deviceLimiter            *ratelimit.IPRateLimiter
	deviceStartLimiter       *ratelimit.IPRateLimiter
	deviceGlobalStartLimiter *ratelimit.IPRateLimiter
	refreshLimiter           *ratelimit.IPRateLimiter
	refreshHTTPClient        *http.Client
	telemetry                telemetry.Recorder
}

// SetTelemetry installs the recorder for hub-confirmed sign-up events.
func (h *Handler) SetTelemetry(r telemetry.Recorder) {
	h.telemetry = r
}

// NewHandler creates a new OIDC auth handler.
func NewHandler(ctx context.Context, config *OIDCConfig, railgridClient tenancyclient.TenantsV1alpha1Interface, hubExternalURL, apiURL string, devMode bool) (*Handler, error) {
	if config.IssuerURL == "" {
		return nil, fmt.Errorf("OIDC issuer URL is required")
	}

	// In dev mode, skip TLS verification for OIDC discovery and token/JWKS
	// requests (self-signed certs). Clone DefaultTransport once to preserve
	// dial/keepalive/proxy settings and avoid leaking transports per request.
	providerCtx := ctx
	var refreshClient *http.Client
	if devMode {
		var tr *http.Transport
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			tr = base.Clone()
		} else {
			tr = &http.Transport{}
		}
		if tr.TLSClientConfig == nil {
			tr.TLSClientConfig = &tls.Config{}
		}
		tr.TLSClientConfig.InsecureSkipVerify = true //nolint:gosec // dev mode only
		refreshClient = &http.Client{Transport: tr}
		providerCtx = oidc.ClientContext(ctx, refreshClient)
	} else {
		refreshClient = &http.Client{Transport: http.DefaultTransport}
	}

	provider, err := oidc.NewProvider(providerCtx, config.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("failed to create OIDC provider: %w", err)
	}
	endpoint, err := oauth2EndpointWithBrowserAuthURL(provider.Endpoint(), config.BrowserAuthURL)
	if err != nil {
		return nil, err
	}

	// No ClientSecret: railgrid uses PKCE (public client). Dex must be configured
	// with public: true for this client ID.
	oauth2Config := &oauth2.Config{
		ClientID:    config.ClientID,
		RedirectURL: config.RedirectURL,
		Endpoint:    endpoint,
		Scopes:      config.Scopes,
	}

	handler := &Handler{
		oidcProvider:      provider,
		oauth2Config:      oauth2Config,
		oidcConfig:        config,
		railgridClient:    railgridClient,
		hubExternalURL:    hubExternalURL,
		apiURL:            apiURL,
		devMode:           devMode,
		refreshLimiter:    ratelimit.NewIPRateLimiter(time.Second, refreshRateLimitBurst),
		refreshHTTPClient: refreshClient,
		logger:            klog.Background().WithName("auth-handler"),
	}

	return handler, nil
}

// oauth2EndpointWithBrowserAuthURL keeps discovery-derived token exchange and
// issuer verification internal while optionally replacing only the endpoint
// emitted in browser redirects. This supports split-horizon IdPs without
// changing the issuer claim that tokens must contain.
func oauth2EndpointWithBrowserAuthURL(endpoint oauth2.Endpoint, rawURL string) (oauth2.Endpoint, error) {
	if rawURL == "" {
		return endpoint, nil
	}
	browserURL, err := url.Parse(rawURL)
	if err != nil || browserURL.Host == "" || browserURL.Scheme != "https" || browserURL.User != nil || browserURL.Fragment != "" {
		return oauth2.Endpoint{}, fmt.Errorf("invalid OIDC browser authorization URL")
	}
	endpoint.AuthURL = browserURL.String()
	return endpoint, nil
}

// HandleAuthorize redirects to the OIDC provider for authentication.
//
// CLI mode:    GET /services/authentication/oidc/authorize?p=<port>&s=<sessionID>&v=<codeVerifier>
// Portal mode: GET /services/authentication/oidc/authorize?redirect_uri=<url>&s=<sessionID>&v=<codeVerifier>
//
// The CLI generates a PKCE code_verifier and passes it as "v". The hub stores
// it in the OAuth2 state and sends the corresponding S256 code_challenge to
// the OIDC provider. The verifier is recovered from state in HandleCallback
// and used to exchange the auth code — no client secret needed.
//
// When redirect_uri is provided (portal flow), it is used as the callback URL
// instead of the CLI localhost callback. The redirect_uri must share the same
// origin as the hub external URL.
func (h *Handler) HandleAuthorize(w http.ResponseWriter, r *http.Request) {
	sessionID := r.URL.Query().Get("s")
	codeVerifier := r.URL.Query().Get("v")
	redirectURI := r.URL.Query().Get("redirect_uri")
	port := r.URL.Query().Get("p")

	if sessionID == "" {
		http.Error(w, "missing s (session) parameter", http.StatusBadRequest)
		return
	}
	if codeVerifier == "" {
		http.Error(w, "missing v (PKCE code_verifier) parameter", http.StatusBadRequest)
		return
	}

	var callbackURL string
	if redirectURI != "" {
		// Portal flow: validate redirect_uri against the hub's external URL.
		if err := h.validateRedirectURI(redirectURI); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		callbackURL = redirectURI
	} else if port != "" {
		// CLI flow: build localhost callback URL from port.
		portNum, err := strconv.Atoi(port)
		if err != nil || portNum < 1 || portNum > 65535 {
			http.Error(w, "invalid port parameter: must be a number between 1 and 65535", http.StatusBadRequest)
			return
		}
		callbackURL = fmt.Sprintf("http://127.0.0.1:%d/callback", portNum)
	} else {
		http.Error(w, "missing p (port) or redirect_uri parameter", http.StatusBadRequest)
		return
	}

	authCode := tenancyv1alpha1.AuthCode{
		RedirectURL:  callbackURL,
		SessionID:    sessionID,
		CodeVerifier: codeVerifier,
	}

	stateJSON, err := json.Marshal(authCode)
	if err != nil {
		http.Error(w, "failed to encode state", http.StatusInternalServerError)
		return
	}
	state := base64.URLEncoding.EncodeToString(stateJSON)

	// Include S256 code_challenge derived from the verifier in the auth URL.
	options := []oauth2.AuthCodeOption{oauth2.S256ChallengeOption(codeVerifier)}
	// Account switching is an explicit user action.  Force the IdP to show its
	// login/account chooser instead of silently reusing an existing IdP cookie.
	if force := r.URL.Query().Get("force"); force == "1" || strings.EqualFold(force, "true") || r.URL.Query().Get("switch") == "1" {
		options = append(options, oauth2.SetAuthURLParam("prompt", "login"), oauth2.SetAuthURLParam("max_age", "0"))
	}
	if hint := strings.TrimSpace(r.URL.Query().Get("login_hint")); hint != "" && len(hint) <= 320 && identity.IsEmail(hint) {
		options = append(options, oauth2.SetAuthURLParam("login_hint", hint))
	}
	authURL := h.oauth2Config.AuthCodeURL(state, options...)
	http.Redirect(w, r, authURL, http.StatusFound)
}

// validateRedirectURI checks that the redirect URI shares the same origin as
// the hub external URL or is a localhost address (for development).
func (h *Handler) validateRedirectURI(redirectURI string) error {
	parsed, err := url.Parse(redirectURI)
	if err != nil {
		return fmt.Errorf("invalid redirect_uri: %w", err)
	}
	if parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("redirect_uri must be an absolute URL")
	}

	// Allow localhost for development.
	host := strings.Split(parsed.Host, ":")[0]
	if host == "localhost" || host == "127.0.0.1" {
		return nil
	}

	// Validate against hub external URL origin.
	if !h.isHubOrigin(parsed) {
		return fmt.Errorf("redirect_uri origin must match hub external URL")
	}

	return nil
}

// isHubOrigin reports whether u is on the console's origin: the console's
// callbacks are, the CLI's loopback one (plain http on a port of its own) is
// not, even when the console is reached by the same address.
func (h *Handler) isHubOrigin(u *url.URL) bool {
	hub, err := url.Parse(h.hubExternalURL)
	if err != nil || hub.Hostname() == "" {
		return false
	}
	return webOrigin(u) == webOrigin(hub)
}

// webOrigin is u's origin, scheme://host[:port], with the scheme's default
// port left out, so that two spellings of one origin compare equal.
func webOrigin(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := u.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host
}

// HandleCallback handles the OIDC callback after authentication.
// GET /services/authentication/oidc/callback?code=<code>&state=<state>
func (h *Handler) HandleCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	code := r.URL.Query().Get("code")
	stateParam := r.URL.Query().Get("state")
	var authCode tenancyv1alpha1.AuthCode
	var device deviceRequest
	var deviceFinished bool
	isDevice := strings.HasPrefix(stateParam, deviceStatePrefix)
	if isDevice {
		state, ok := h.takeDeviceBrowserState(w, r, stateParam)
		if !ok {
			return
		}
		device = state.deviceRequest
		defer func() {
			if !deviceFinished {
				h.recordDeviceLoginFailure(ctx, device)
			}
		}()
		if oauthErr := r.URL.Query().Get("error"); oauthErr != "" {
			errCode := "server_error"
			if oauthErr == "access_denied" {
				errCode = "access_denied"
			}
			deviceFinished = h.completeDeviceLogin(w, r, device, deviceResult{Error: errCode})
			return
		}
		authCode.CodeVerifier = state.Verifier
	} else {
		// Decode the state to get the browser callback URL.
		stateJSON, err := base64.URLEncoding.DecodeString(stateParam)
		if err != nil {
			http.Error(w, "invalid state parameter", http.StatusBadRequest)
			return
		}
		if err := json.Unmarshal(stateJSON, &authCode); err != nil {
			http.Error(w, "invalid state payload", http.StatusBadRequest)
			return
		}
	}
	callbackError := func(status int, plain, heading, message string) {
		if isDevice {
			renderDeviceStatusError(w, status, heading, message)
			return
		}
		http.Error(w, plain, status)
	}
	if code == "" {
		callbackError(http.StatusBadRequest, "missing authorization code", "CLI sign-in failed", "The sign-in response was missing an authorization code. Start a new sign-in from the terminal.")
		return
	}

	// Exchange code for tokens using the PKCE code_verifier (no client secret).
	exchangeCtx := ctx
	if h.devMode {
		tr := &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // dev mode only
		}
		httpClient := &http.Client{Transport: tr}
		exchangeCtx = context.WithValue(ctx, oauth2.HTTPClient, httpClient)
	}

	token, err := h.oauth2Config.Exchange(exchangeCtx, code, oauth2.VerifierOption(authCode.CodeVerifier))
	if err != nil {
		h.logger.Error(err, "failed to exchange code for token")
		callbackError(http.StatusInternalServerError, "token exchange failed", "CLI sign-in failed", "Railgrid could not complete sign-in with your identity provider. Start a new sign-in from the terminal.")
		return
	}

	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok {
		callbackError(http.StatusInternalServerError, "missing id_token", "CLI sign-in failed", "Your identity provider did not return an ID token. Start a new sign-in from the terminal.")
		return
	}

	verifier := h.oidcProvider.Verifier(&oidc.Config{ClientID: h.oidcConfig.ClientID})
	idToken, err := verifier.Verify(ctx, rawIDToken)
	if err != nil {
		h.logger.Error(err, "failed to verify ID token")
		callbackError(http.StatusInternalServerError, "token verification failed", "CLI sign-in failed", "Railgrid could not verify your sign-in token. Start a new sign-in from the terminal.")
		return
	}

	var claims struct {
		Email string `json:"email"`
		Name  string `json:"name"`
		Sub   string `json:"sub"`
		// Most IdPs send a JSON bool; a few (e.g. Cognito) send "true".
		EmailVerified any `json:"email_verified"`
	}
	if err := idToken.Claims(&claims); err != nil {
		h.logger.Error(err, "failed to parse ID token claims")
		callbackError(http.StatusInternalServerError, "failed to parse claims", "CLI sign-in failed", "Railgrid could not read your account details from the identity provider. Start a new sign-in from the terminal.")
		return
	}

	identity := oidcIdentity{
		Issuer:        h.oidcConfig.IssuerURL,
		Subject:       claims.Sub,
		Email:         claims.Email,
		EmailVerified: emailVerifiedClaim(claims.EmailVerified),
		Name:          claims.Name,
	}

	// Create or update the User. The organization bootstrap controller creates
	// the personal workspace and fills in its default cluster asynchronously.
	userID, firstLogin, err := h.seedUser(ctx, identity)
	if errors.Is(err, errAccountBeingDeleted) {
		callbackError(http.StatusServiceUnavailable, err.Error(), "CLI sign-in unavailable", "Your account is being deleted and cannot sign in right now.")
		return
	}
	if err != nil {
		h.logger.Error(err, "failed to seed user")
		callbackError(http.StatusInternalServerError, "failed to create user", "CLI sign-in failed", "Railgrid could not prepare your account for sign-in. Start a new sign-in from the terminal.")
		return
	}

	// A new portal user can choose an organization while the personal
	// workspace is provisioning. CLI kubeconfigs still wait for a cluster.
	// The console's callback is on the hub's own origin; the CLI's is on
	// the loopback address it listens on.
	var clusterName string
	callback, _ := url.Parse(authCode.RedirectURL)
	portalCallback := callback != nil && h.isHubOrigin(callback)
	if !firstLogin || !portalCallback {
		clusterName = h.lookupDefaultCluster(ctx, userID)
	}

	kubeconfigBytes, err := h.generateKubeconfig(clusterName)
	if err != nil {
		h.logger.Error(err, "failed to generate kubeconfig")
		callbackError(http.StatusInternalServerError, "failed to generate kubeconfig", "CLI sign-in failed", "Railgrid could not generate CLI credentials. Start a new sign-in from the terminal.")
		return
	}

	// Build response with OIDC credentials so the CLI can cache and refresh tokens.
	// ClientSecret is intentionally absent — PKCE public client flow needs none.
	resp := tenancyv1alpha1.LoginResponse{
		Kubeconfig:   kubeconfigBytes,
		ExpiresAt:    token.Expiry.Unix(),
		Email:        claims.Email,
		UserID:       userID,
		FirstLogin:   firstLogin,
		IDToken:      rawIDToken,
		RefreshToken: token.RefreshToken,
		IssuerURL:    h.oidcConfig.IssuerURL,
		ClientID:     h.oidcConfig.ClientID,
	}
	if isDevice {
		deviceFinished = h.completeDeviceLogin(w, r, device, deviceResult{LoginResponse: resp})
		return
	}
	respJSON, err := json.Marshal(resp)
	if err != nil {
		http.Error(w, "failed to encode response", http.StatusInternalServerError)
		return
	}
	encoded := base64.URLEncoding.EncodeToString(respJSON)
	redirectURL := authCode.RedirectURL + "?response=" + encoded
	if firstLogin && portalCallback {
		// The portal now holds a session and the firstLogin flag. Until this
		// point a failed callback, or a first sign-in through the CLI, leaves
		// the marker in place so the next portal login still onboards.
		h.clearPortalOnboardingPending(ctx, userID)
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, redirectURL, http.StatusFound)
}

// annotationPortalOnboardingPending marks a User whose first portal sign-in
// has not completed yet. seedUser sets it on creation, whichever client
// created the User; the portal callback clears it once it has issued the
// session that carries firstLogin.
const annotationPortalOnboardingPending = "tenancy.railgrid.ai/portal-onboarding-pending"

func (h *Handler) clearPortalOnboardingPending(ctx context.Context, userID string) {
	user, err := h.railgridClient.Users().Get(ctx, userID, metav1.GetOptions{})
	if err != nil {
		h.logger.Error(err, "failed to read user to record portal onboarding", "user", userID)
		return
	}
	if _, pending := user.Annotations[annotationPortalOnboardingPending]; !pending {
		return
	}
	delete(user.Annotations, annotationPortalOnboardingPending)
	if _, err := h.railgridClient.Users().Update(ctx, user, metav1.UpdateOptions{}); err != nil {
		// The next portal login offers onboarding again, which is harmless.
		h.logger.Error(err, "failed to record portal onboarding", "user", userID)
	}
}

// RegisterRoutes registers the OIDC login routes. They carry no guessable
// secret (authorize only mints a redirect to the IdP, callback consumes a
// one-use PKCE-bound state), so they are not rate-limited: a per-address
// budget would break legitimate bursts behind one NAT.
func (h *Handler) RegisterRoutes(router *mux.Router) {
	router.HandleFunc(PathAuthorize, h.HandleAuthorize).Methods(http.MethodGet)
	router.HandleFunc(PathCallback, h.HandleCallback).Methods(http.MethodGet)
	// PathRefresh is intentionally not wrapped with http.NewCrossOriginProtection:
	// the console calls the API origin cross-origin (governed by kcp's CORS
	// allowlist) and authenticates with the refresh token in the JSON body, not
	// ambient cookies.
	router.HandleFunc(PathRefresh, h.HandleRefresh).Methods(http.MethodPost)
	if h.deviceLoginEnabled() {
		h.registerDeviceLoginLimits()
		sameOrigin := http.NewCrossOriginProtection()
		router.Handle(PathDeviceStart, sameOrigin.Handler(h.deviceRateLimitMiddleware(h.deviceStartLimiter, h.deviceGlobalStartLimiter, h.startDeviceLogin))).Methods(http.MethodPost)
		router.HandleFunc(PathDeviceVerify, h.showDeviceCodePage).Methods(http.MethodGet)
		router.Handle(PathDeviceVerify, sameOrigin.Handler(h.deviceRateLimitMiddleware(h.deviceLimiter, nil, h.approveDeviceLogin))).Methods(http.MethodPost)
		router.Handle(PathDevicePoll, sameOrigin.Handler(h.deviceRateLimitMiddleware(h.deviceLimiter, nil, h.pollDeviceLogin))).Methods(http.MethodPost)
		router.Handle(PathDeviceAck, sameOrigin.Handler(h.deviceRateLimitMiddleware(h.deviceLimiter, nil, h.ackDeviceLogin))).Methods(http.MethodPost)
	}
}

// SetTrustedProxies tells the handler which connection peers are reverse
// proxies whose X-Forwarded-For may be believed.
func (h *Handler) SetTrustedProxies(prefixes []netip.Prefix) {
	h.trustedProxies = prefixes
}

// oidcIdentity is the part of a verified ID token that seedUser binds to a
// User.
type oidcIdentity struct {
	Issuer        string
	Subject       string
	Email         string
	EmailVerified bool
	Name          string
}

func (id oidcIdentity) provider() tenancyv1alpha1.OIDCProvider {
	verified := id.EmailVerified
	return tenancyv1alpha1.OIDCProvider{
		Name:          "dex",
		Issuer:        id.Issuer,
		ProviderID:    id.Subject,
		Email:         id.Email,
		EmailVerified: &verified,
	}
}

// emailVerifiedClaim reads the email_verified claim, which most IdPs send as
// a JSON bool and a few (e.g. Cognito) as the string "true".
func emailVerifiedClaim(claim any) bool {
	switch v := claim.(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	}
	return false
}

// recordIdentityEmail brings the User's spec.oidcProviders entry for the
// identity that just signed in up to date with its claims: the email it
// presents and whether the issuer verified it. A changed email takes the
// claim's verification as it is; an unchanged one is only ever upgraded to
// verified, so an entry written before EmailVerified was recorded stays
// trusted (identity.EmailLinkable) until its email changes. An entry without
// an issuer gets the current one, and a missing entry is added. Reports
// whether anything changed.
func recordIdentityEmail(user *tenancyv1alpha1.User, id oidcIdentity) bool {
	entry := identity.IdentityEntry(user, id.Issuer, id.Subject)
	if entry == nil {
		user.Spec.OIDCProviders = append(user.Spec.OIDCProviders, id.provider())
		return true
	}
	changed := false
	if entry.Issuer == "" {
		entry.Issuer = id.Issuer
		changed = true
	}
	verified := id.EmailVerified
	switch {
	case !strings.EqualFold(entry.Email, id.Email):
		entry.Email = id.Email
		entry.EmailVerified = &verified
		changed = true
	case verified && (entry.EmailVerified == nil || !*entry.EmailVerified):
		entry.EmailVerified = &verified
		changed = true
	}
	return changed
}

// adoptInvitedUser finds a pending invited User (matching email,
// case-insensitive, and crucially NO IdP identity yet) and binds it to
// the just-verified OIDC subject: it stamps the sub label, records the OIDC
// provider, and drops the invited marker. Returns nil when no adoptable user
// exists. Bound accounts are never matched by email here — an IdP identity
// label is the only credential-grade identity link; see linkByVerifiedEmail
// for the opt-in exception.
func (h *Handler) adoptInvitedUser(ctx context.Context, id oidcIdentity, subHash string) (*tenancyv1alpha1.User, error) {
	list, err := h.railgridClient.Users().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing users for invite adoption: %w", err)
	}
	want := strings.ToLower(strings.TrimSpace(id.Email))
	if want == "" {
		return nil, nil
	}
	for i := range list.Items {
		user := &list.Items[i]
		if strings.ToLower(user.Spec.Email) != want || user.DeletionTimestamp != nil {
			continue
		}
		if boundTo(user, subHash) {
			// A concurrent sign-in of this identity (a second tab) adopted
			// it between this sign-in's lookup and this list.
			return user, nil
		}
		if identity.HasOIDCIdentity(user) {
			// Already bound to an IdP subject; email similarity grants
			// nothing.
			continue
		}
		if user.Labels == nil {
			user.Labels = map[string]string{}
		}
		user.Labels[identity.LabelSubject] = subHash
		delete(user.Labels, tenancyv1alpha1.InvitedUserLabel)
		user.Spec.OIDCProviders = append(user.Spec.OIDCProviders, id.provider())
		updated, err := h.railgridClient.Users().Update(ctx, user, metav1.UpdateOptions{})
		if err != nil {
			return nil, fmt.Errorf("adopting invited user %s: %w", user.Name, err)
		}
		if h.telemetry != nil {
			h.telemetry.Record(ctx, "user_signed_up", map[string]string{"method": "oidc", "source": "invited"})
		}
		return updated, nil
	}
	return nil, nil
}

// boundTo reports whether user holds the identity with the given
// OIDCSubjectHash, as its primary identity or as a linked one.
func boundTo(user *tenancyv1alpha1.User, subHash string) bool {
	return user.Labels[identity.LabelSubject] == subHash || user.Labels[identity.LinkedIdentityLabel(subHash)] == "true"
}

// linkByVerifiedEmail links an identity no User is bound to yet onto the one
// existing, already-bound User with the same email. This is what lets an
// account survive an IdP change: Dex derives sub from the connector, so a new
// connector (or a new IdP behind the same hostname) presents every returning
// person as an unknown subject.
//
// It runs only for issuers listed in LinkVerifiedEmailIssuers, only when the
// token asserts email_verified, and only when exactly one bound User has that
// email and presents it through an identity not recorded as unverified
// (identity.EmailLinkable): an account seeded from an unverified claim must
// not be able to capture the identity of whoever owns the email. Anything
// else returns nil and the caller falls back to creating a new User. Listing
// an issuer therefore trusts it to verify email ownership for every
// connector it fronts.
func (h *Handler) linkByVerifiedEmail(ctx context.Context, id oidcIdentity, subHash string) (*tenancyv1alpha1.User, error) {
	if !id.EmailVerified || !h.linkingEnabled(id.Issuer) {
		return nil, nil
	}
	want := strings.ToLower(strings.TrimSpace(id.Email))
	if want == "" {
		return nil, nil
	}
	list, err := h.railgridClient.Users().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing users for identity linking: %w", err)
	}
	var match *tenancyv1alpha1.User
	for i := range list.Items {
		user := &list.Items[i]
		if strings.ToLower(user.Spec.Email) != want || user.DeletionTimestamp != nil || !identity.HasOIDCIdentity(user) || !identity.EmailLinkable(user, want) {
			continue
		}
		if user.Labels["tenants.railgrid.ai/auth-type"] == "static-token" {
			continue
		}
		if match != nil {
			h.logger.Info("not linking OIDC identity: several users share its verified email", "issuer", id.Issuer, "users", []string{match.Name, user.Name})
			return nil, nil
		}
		match = user
	}
	if match == nil {
		return nil, nil
	}
	match.Labels[identity.LinkedIdentityLabel(subHash)] = "true"
	match.Spec.OIDCProviders = append(match.Spec.OIDCProviders, id.provider())
	updated, err := h.railgridClient.Users().Update(ctx, match, metav1.UpdateOptions{})
	if err != nil {
		return nil, fmt.Errorf("linking OIDC identity to user %s: %w", match.Name, err)
	}
	h.logger.Info("linked OIDC identity to existing user by verified email", "user", updated.Name, "issuer", id.Issuer)
	return updated, nil
}

func (h *Handler) linkingEnabled(issuer string) bool {
	issuer = strings.TrimSuffix(issuer, "/")
	for _, allowed := range h.oidcConfig.LinkVerifiedEmailIssuers {
		if strings.TrimSuffix(strings.TrimSpace(allowed), "/") == issuer {
			return true
		}
	}
	return false
}

// bindIdentity returns the User bound to id, binding it first when none holds
// it yet: linking onto an existing account (opt-in per issuer), then adopting
// a pending invited User with the same email. Invitations pre-provision the
// account so memberships and app-access grants written before first sign-in
// apply immediately; only users WITHOUT an IdP identity are adoptable, since
// without linking an email match must never re-bind an account that already
// belongs to another IdP subject. Returns nil when the identity is new.
//
// A conflict on the binding Update means a concurrent sign-in for the same
// identity (two tabs, a double click) bound it first: the lookup runs once
// more and lands on that User instead of failing the request.
func (h *Handler) bindIdentity(ctx context.Context, id oidcIdentity, subHash string) (*tenancyv1alpha1.User, error) {
	var err error
	for attempt := 0; attempt < 2; attempt++ {
		var user *tenancyv1alpha1.User
		if user, err = identity.FindUserByOIDCSubject(ctx, h.railgridClient, subHash); err != nil || user != nil {
			return user, err
		}
		if user, err = h.linkByVerifiedEmail(ctx, id, subHash); err == nil && user == nil {
			user, err = h.adoptInvitedUser(ctx, id, subHash)
		}
		if !apierrors.IsConflict(err) {
			return user, err
		}
	}
	return nil, err
}

// seedUser creates or updates a User CRD based on OIDC claims.
func (h *Handler) seedUser(ctx context.Context, id oidcIdentity) (string, bool, error) {
	subHash := identity.OIDCSubjectHash(id.Issuer, id.Subject)
	email, name := id.Email, id.Name

	user, err := h.bindIdentity(ctx, id, subHash)
	if err != nil {
		return "", false, err
	}
	if user != nil && user.DeletionTimestamp != nil {
		return "", false, errAccountBeingDeleted
	}

	now := metav1.Now()

	if user != nil {
		// Reconcile spec fields that may have drifted on legacy users created
		// before the sub→email RBAC switch. Without this, an old User CRD keeps
		// railgrid:<sub> in RBACIdentity forever, which no longer matches the
		// kcp-extracted username (now email-based) and locks the user out.
		//
		// An email that differs only in case keeps the stored spelling: kcp
		// RBAC is bound to it, and linked identities may spell the same email
		// differently, so rewriting it on every sign-in would flip the RBAC
		// identity between them.
		if strings.EqualFold(user.Spec.Email, email) {
			email = user.Spec.Email
		}
		wantRBAC := fmt.Sprintf("railgrid:%s", email)
		changed := user.Spec.RBACIdentity != wantRBAC || user.Spec.Email != email || user.Spec.Name != name
		user.Spec.RBACIdentity = wantRBAC
		if identity.SetRBACIdentityLabel(user) {
			changed = true
		}
		user.Spec.Email = email
		user.Spec.Name = name
		if recordIdentityEmail(user, id) {
			changed = true
		}
		if changed {
			updatedSpec, err := h.railgridClient.Users().Update(ctx, user, metav1.UpdateOptions{})
			if err != nil {
				return "", false, fmt.Errorf("updating user spec: %w", err)
			}
			user = updatedSpec
		}

		// Update status with last login.
		user.Status.Active = true
		user.Status.LastLogin = &now
		updated, err := h.railgridClient.Users().UpdateStatus(ctx, user, metav1.UpdateOptions{})
		if err != nil {
			return "", false, fmt.Errorf("updating user status: %w", err)
		}
		return updated.Name, updated.Annotations[annotationPortalOnboardingPending] == "true", nil
	}

	// Create new user. Its name is derived from the identity: two first
	// sign-ins at once (two tabs, a double click) both miss the lookup above,
	// and collide on the name instead of making two accounts.
	user = &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{
			Name: oidcUserName(subHash),
			Labels: map[string]string{
				identity.LabelSubject: subHash,
			},
			Annotations: map[string]string{
				annotationPortalOnboardingPending: "true",
			},
		},
		Spec: tenancyv1alpha1.UserSpec{
			Email:         email,
			Name:          name,
			RBACIdentity:  fmt.Sprintf("railgrid:%s", email),
			OIDCProviders: []tenancyv1alpha1.OIDCProvider{id.provider()},
		},
	}
	identity.SetRBACIdentityLabel(user)

	created, err := h.railgridClient.Users().Create(ctx, user, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		existing, getErr := h.railgridClient.Users().Get(ctx, user.Name, metav1.GetOptions{})
		switch {
		case getErr != nil:
			return "", false, fmt.Errorf("getting user after create conflict: %w", getErr)
		case existing.DeletionTimestamp != nil:
			return "", false, errAccountBeingDeleted
		case existing.Labels[identity.LabelSubject] != subHash:
			return "", false, fmt.Errorf("user %s exists for another identity", existing.Name)
		}
		return existing.Name, existing.Annotations[annotationPortalOnboardingPending] == "true", nil
	}
	if err != nil {
		return "", false, fmt.Errorf("creating user: %w", err)
	}
	if h.telemetry != nil {
		h.telemetry.Record(ctx, "user_signed_up", map[string]string{"method": "oidc", "source": "organic"})
	}

	// Update status.
	created.Status.Active = true
	created.Status.LastLogin = &now
	if _, err := h.railgridClient.Users().UpdateStatus(ctx, created, metav1.UpdateOptions{}); err != nil {
		h.logger.Error(err, "failed to update new user status", "user", created.Name)
	}

	return created.Name, true, nil
}

// oidcUserName is the name of the User created for the identity with the
// given OIDCSubjectHash.
func oidcUserName(subjectHash string) string {
	return "user-" + subjectHash[:32]
}

// lookupDefaultCluster returns the User's spec.defaultCluster, polling
// briefly to give the organization bootstrap controller time to
// materialize the personal Org's default child Workspace and patch the
// field. Without the poll, a fresh user's first login would get a
// kubeconfig pointing at the bare hub (no /clusters/{name}) and every
// kubectl request would 404 until they logged in a second time.
//
// The legacy setDefaultCluster method was removed when the auth handler
// stopped calling CreateTenantWorkspace; the organization bootstrap
// controller is now the sole writer of User.spec.DefaultCluster.
func (h *Handler) lookupDefaultCluster(ctx context.Context, userID string) string {
	// The bootstrap controller's chain (org workspace + child workspace
	// + ClusterRoleBinding + cluster-hash lookup) takes ~10-25s on a cold start; the poll
	// budget needs to cover that with margin. On subsequent logins the
	// field is already set and the first iteration returns immediately.
	const (
		pollInterval = 500 * time.Millisecond
		pollTimeout  = 90 * time.Second
	)
	start := time.Now()
	deadline := start.Add(pollTimeout)
	for {
		user, err := h.railgridClient.Users().Get(ctx, userID, metav1.GetOptions{})
		if err == nil && user.Spec.DefaultCluster != "" {
			if elapsed := time.Since(start); elapsed > pollInterval {
				h.logger.Info("Waited for bootstrap controller to populate User.spec.defaultCluster", "userID", userID, "waited", elapsed.String())
			}
			return user.Spec.DefaultCluster
		}
		if time.Now().After(deadline) {
			h.logger.Info("User.spec.defaultCluster still empty after poll; issuing kubeconfig without cluster name", "userID", userID, "waited", pollTimeout.String())
			return ""
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(pollInterval):
		}
	}
}

// generateKubeconfig writes the kubeconfig for the person's default
// workspace; clusterName is empty while that workspace is being prepared.
func (h *Handler) generateKubeconfig(clusterName string) ([]byte, error) {
	return kubeconfig.Options{
		ExternalURL:   h.apiURL,
		DevMode:       h.devMode,
		OIDCIssuerURL: h.oidcConfig.IssuerURL,
		OIDCClientID:  h.oidcConfig.ClientID,
		OIDCScopes:    h.oidcConfig.Scopes,
	}.Write("railgrid", clusterName, "")
}
