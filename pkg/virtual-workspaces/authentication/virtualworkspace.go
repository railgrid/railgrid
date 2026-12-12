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

// Package authentication is the hub's sign-in. Served on the hub's own
// public address under PathPrefix, it is how a person signs in: the OIDC
// authorization-code flow against the configured identity provider, or a
// static token. It hands out no credential of its own. The result of a login
// is the OIDC ID token (or the static token itself), which kcp authenticates
// natively on every later request, and a kubeconfig pointed at kcp's public
// address. It is also how a person signed in to the console is signed in to
// a private app (apps.go).
//
// Its routes are what a person uses before they have a credential, so nothing
// here asks for one up front; the routes that need to know who is calling
// (app access) review the caller's bearer themselves.
package authentication

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"strings"

	"github.com/gorilla/mux"
	"k8s.io/klog/v2"

	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
)

// The sign-in's routes on the hub's address.
const (
	PathPrefix     = "/services/authentication"
	PathConfig     = PathPrefix + "/config"
	PathAuthorize  = PathPrefix + "/authorize"
	PathCallback   = PathPrefix + "/callback"
	PathTokenLogin = PathPrefix + "/token-login"
)

// Options configures the sign-in.
type Options struct {
	// ExternalURL is the hub's public address: where the identity provider
	// redirects back to, and the origin a console callback must be on.
	ExternalURL string
	// APIURL is kcp's public address: what minted kubeconfigs point at.
	APIURL string
	// OIDC enables the authorization-code login when IssuerURL is set.
	OIDC OIDCConfig
	// StaticTokens are bearer tokens accepted as-is. kcp must be configured
	// with the same tokens.
	StaticTokens []string
	// DisableTokenLogin removes the interactive static-token login. The
	// tokens keep authenticating API calls.
	DisableTokenLogin bool
	// TrustedProxies are the reverse proxies whose X-Forwarded-For the
	// token-login rate limiter may believe. kcp itself is one.
	TrustedProxies []netip.Prefix
	DevMode        bool
	// Apps signs people in to private apps (apps.go). Unset, there is no
	// app access.
	Apps *AppAccess
}

// VirtualWorkspace serves the authentication routes.
type VirtualWorkspace struct {
	opts       Options
	oidc       *Handler // nil without an identity provider
	tokenLogin *TokenLogin
}

// New builds the sign-in. users must target the workspace holding User
// objects.
func New(ctx context.Context, opts Options, users tenancyclient.TenantsV1alpha1Interface) (*VirtualWorkspace, error) {
	if opts.OIDC.IssuerURL == "" && len(opts.StaticTokens) == 0 {
		return nil, fmt.Errorf("authentication needs an OIDC issuer or a static token")
	}
	vw := &VirtualWorkspace{opts: opts}
	if opts.OIDC.IssuerURL != "" {
		config := opts.OIDC
		if len(config.Scopes) == 0 {
			config.Scopes = DefaultOIDCConfig().Scopes
		}
		config.RedirectURL = opts.ExternalURL + PathCallback
		handler, err := NewHandler(ctx, &config, users, opts.ExternalURL, opts.APIURL, opts.DevMode)
		if err != nil {
			return nil, err
		}
		vw.oidc = handler
	}
	vw.tokenLogin = NewTokenLogin(users, opts.StaticTokens, opts.APIURL, opts.DevMode)
	vw.tokenLogin.SetTrustedProxies(opts.TrustedProxies)
	return vw, nil
}

func (vw *VirtualWorkspace) tokenLoginEnabled() bool {
	return len(vw.opts.StaticTokens) > 0 && !vw.opts.DisableTokenLogin
}

// Handler serves the routes under PathPrefix, and RootAppPathPrefix for the
// app sign-in (WithRootAppPaths). None of them requires a credential up
// front.
func (vw *VirtualWorkspace) Handler() http.Handler {
	logger := klog.Background().WithName("authentication")
	router := mux.NewRouter()
	router.HandleFunc(PathConfig, vw.handleConfig).Methods(http.MethodGet)
	if vw.oidc != nil {
		vw.oidc.RegisterRoutes(router)
		logger.Info("OIDC login enabled", "issuer", vw.opts.OIDC.IssuerURL)
	}
	if vw.tokenLoginEnabled() {
		router.HandleFunc(PathTokenLogin, vw.tokenLogin.HandleTokenLoginRateLimited).Methods(http.MethodPost)
		logger.Info("Static token login enabled")
	}
	if vw.opts.Apps != nil {
		vw.opts.Apps.RegisterRoutes(router)
		logger.Info("App access enabled")
	}
	return WithRootAppPaths(router)
}

// Config is what a client needs to know before anyone has signed in: which
// login methods exist, where the identity provider is so the client can
// refresh its ID token against it directly, and where kcp's API is: the
// console is served on the hub's address and calls the API across origins.
type Config struct {
	OIDC       bool   `json:"oidc"`
	TokenLogin bool   `json:"tokenLogin"`
	IssuerURL  string `json:"issuerUrl,omitempty"`
	ClientID   string `json:"clientId,omitempty"`
	APIURL     string `json:"apiUrl,omitempty"`
}

func (vw *VirtualWorkspace) handleConfig(w http.ResponseWriter, _ *http.Request) {
	config := Config{OIDC: vw.oidc != nil, TokenLogin: vw.tokenLoginEnabled(), APIURL: strings.TrimRight(vw.opts.APIURL, "/")}
	if vw.oidc != nil {
		config.IssuerURL = vw.opts.OIDC.IssuerURL
		config.ClientID = vw.opts.OIDC.ClientID
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(config)
}
