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

// Package authentication is the authentication virtual workspace. Mounted on
// kcp's address under PathPrefix, forwarded by kcp's proxy without
// authenticating the caller, it is how a person signs in: the OIDC
// authorization-code flow against the configured identity provider, or a
// static token. It hands out no credential of its own. The result of a login
// is the OIDC ID token (or the static token itself), which kcp authenticates
// natively on every later request, and a kubeconfig pointed at kcp. It is
// also how a person signed in to the console is signed in to a private app
// (apps.go).
//
// It is a handler-based virtual workspace open to anonymous callers: its
// routes are what a person uses before they have a credential.
package authentication

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"strings"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"

	"github.com/railgrid/railgrid/pkg/virtual-workspaces/builder"

	"github.com/gorilla/mux"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/sdk/turnauth"
	tenancyclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/telemetry"
)

// The authentication virtual workspace's routes on kcp's address.
const (
	PathPrefix       = "/services/authentication"
	PathConfig       = PathPrefix + "/config"
	PathAuthorize    = PathPrefix + "/oidc/authorize"
	PathCallback     = PathPrefix + "/oidc/callback"
	PathRefresh      = PathPrefix + "/oidc/refresh"
	PathTokenLogin   = PathPrefix + "/token-login"
	PathInviteLookup = PathPrefix + "/invites/lookup"

	PathDeviceStart     = PathPrefix + "/device/start"
	PathDeviceVerify    = PathPrefix + "/device"
	PathDevicePoll      = PathPrefix + "/device/poll"
	PathDeviceAck       = PathPrefix + "/device/ack"
	DeviceLoginHPKEInfo = "railgrid-device-login-v1"
)

// Options configures the authentication virtual workspace.
type Options struct {
	// ExternalURL is the console's public address, the hub's own: the origin
	// a console callback must be on.
	ExternalURL string
	// APIURL is kcp's public address, where this virtual workspace is
	// mounted: where the identity provider redirects back to, and what
	// minted kubeconfigs point at.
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
	// pre-authentication rate limiters may believe. kcp itself is one.
	TrustedProxies []netip.Prefix
	DevMode        bool
	// DeviceStore holds short-lived CLI device-login state across replicas.
	// Unset disables device sign-in.
	DeviceStore DeviceStore
	// Apps signs people in to private apps (apps.go). Unset, there is no
	// app access.
	Apps *AppAccess
	// TurnKeys publishes the hub's Ed25519 turn-assertion public keys at
	// turnauth.PathTurnsJWKS. Unset omits the route.
	TurnKeys turnauth.KeySource
	// Telemetry records hub-confirmed sign-up events; nil records nothing.
	Telemetry telemetry.Recorder
	// InviteKey verifies stateless /join/<token> invite tokens on PathInviteLookup.
	InviteKey func(context.Context) ([]byte, error)
	// InviteEmailDelivery advertises whether the hub's outbound notification
	// webhook is enabled for member.invited emails.
	InviteEmailDelivery bool
}

// VirtualWorkspace serves the authentication routes.
type VirtualWorkspace struct {
	opts         Options
	oidc         *Handler // nil without an identity provider
	tokenLogin   *TokenLogin
	inviteLookup *inviteLookupHandler
}

// Name is the virtual workspace's name in the root API server.
const Name = "authentication"

// New builds the authentication virtual workspace. users must target the
// workspace holding User objects.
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
		config.RedirectURL = opts.APIURL + PathCallback
		handler, err := NewHandler(ctx, &config, users, opts.ExternalURL, opts.APIURL, opts.DevMode)
		if err != nil {
			return nil, err
		}
		handler.SetTrustedProxies(opts.TrustedProxies)
		if opts.DeviceStore != nil {
			handler.SetDeviceLoginStore(opts.DeviceStore)
		}
		handler.SetTelemetry(opts.Telemetry)
		vw.oidc = handler
	}
	vw.tokenLogin = NewTokenLogin(users, opts.StaticTokens, opts.APIURL, opts.DevMode)
	vw.tokenLogin.SetTrustedProxies(opts.TrustedProxies)
	vw.tokenLogin.SetTelemetry(opts.Telemetry)
	if opts.InviteKey != nil {
		vw.inviteLookup = newInviteLookupHandler(users, opts.InviteKey, opts.TrustedProxies)
	}
	return vw, nil
}

func (vw *VirtualWorkspace) tokenLoginEnabled() bool {
	return len(vw.opts.StaticTokens) > 0 && !vw.opts.DisableTokenLogin
}

// NamedVirtualWorkspace returns the virtual workspace for the root API server. It
// admits anonymous callers; none of its routes requires a credential.
func (vw *VirtualWorkspace) NamedVirtualWorkspace() rootapiserver.NamedVirtualWorkspace {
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
	if vw.opts.TurnKeys != nil {
		router.HandleFunc(turnauth.PathTurnsJWKS, handleTurnJWKS(vw.opts.TurnKeys)).Methods(http.MethodGet, http.MethodHead)
		logger.Info("Turn identity JWKS enabled", "path", turnauth.PathTurnsJWKS)
	}
	if vw.inviteLookup != nil {
		router.Handle(PathInviteLookup, vw.inviteLookup).Methods(http.MethodPost)
	}
	return builder.Handler(Name, PathPrefix, router, builder.AllowAll)
}

// Config is what a client needs to know before anyone has signed in: which
// login methods exist, where the identity provider is for CLI / oidc-login
// clients (browser clients refresh via PathRefresh), and kcp's public
// address, the one this is served on.
type Config struct {
	OIDC                bool   `json:"oidc"`
	DeviceLogin         bool   `json:"deviceLogin,omitempty"`
	TokenLogin          bool   `json:"tokenLogin"`
	InviteEmailDelivery bool   `json:"inviteEmailDelivery,omitempty"`
	IssuerURL           string `json:"issuerUrl,omitempty"`
	ClientID            string `json:"clientId,omitempty"`
	APIURL              string `json:"apiUrl,omitempty"`
}

func (vw *VirtualWorkspace) handleConfig(w http.ResponseWriter, _ *http.Request) {
	config := Config{
		OIDC:                vw.oidc != nil,
		TokenLogin:          vw.tokenLoginEnabled(),
		InviteEmailDelivery: vw.opts.InviteEmailDelivery,
		APIURL:              strings.TrimRight(vw.opts.APIURL, "/"),
	}
	if vw.oidc != nil {
		config.DeviceLogin = vw.oidc.deviceLoginEnabled()
		config.IssuerURL = vw.opts.OIDC.IssuerURL
		config.ClientID = vw.opts.OIDC.ClientID
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(config)
}
