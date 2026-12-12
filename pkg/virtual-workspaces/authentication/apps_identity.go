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

// Railgrid Auth: an app's own sign-in of its users, through the access gate
// in front of it, through the gate (railgrid-access-proxy,
// pkg/addons/infrastructure/access-proxy):
//
//  1. The app links to the gate's /__railgrid/auth/login. The gate sends the
//     browser to PathAppIdentityAuthorize with the Instance, the app's
//     identity (app_id, "<ProjectUID>/<environment>"), its identity callback
//     on the app's origin, a state nonce and a PKCE challenge.
//  2. As for the gate's own sign-in (apps.go), the hub has no session: the
//     console's page signs the person in and posts the request, with their
//     bearer, to PathAppGrant. The person must be allowed to get the
//     Instance's access subresource, like anyone who opens a private app; a
//     non-production environment is for the workspace's members alone (get
//     on the Instance itself, which sharing an app never grants); and they
//     must have a Railgrid account. The callback must be on the host the
//     Instance is served on, and app_id the one the Instance was given.
//  3. The gate redeems the one-use code at PathAppIdentityExchange, server to
//     server, with the PKCE verifier. Everything is asked again, and the hub
//     answers with an assertion: a JWT, EdDSA, signed with the hub's key,
//     for the app (aud = app_id), naming the person by an opaque subject
//     that differs per app, for identityAssertionTTL.
//  4. The gate keeps the assertion in its own cookie and hands it to the
//     app's /api as X-Railgrid-App-Identity. The gate and the app's SDK check
//     it against PathAppIdentityJWKS.
//
// The gate requires the hub's address to be an origin in this mode: it
// appends /auth/apps/... itself, and the issuer is <origin>/auth/apps/identity.
// So these routes are also served at RootAppPathPrefix on the hub's public
// origin: kcp forwards the prefix to the hub (mappings.go), which serves it
// as this virtual workspace's (WithRootAppPaths). The issuer is the hub's
// external URL's origin with IdentityIssuerPath.

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/klog/v2"
)

const (
	// RootAppPathPrefix is where the gate finds the app sign-in routes on the
	// hub's origin; WithRootAppPaths serves it as PathPrefix+RootAppPathPrefix.
	RootAppPathPrefix = "/auth/apps"
	// IdentityIssuerPath is the issuer's path on the hub's origin.
	IdentityIssuerPath = RootAppPathPrefix + "/identity"

	PathAppIdentityAuthorize = PathPrefix + IdentityIssuerPath + "/authorize"
	PathAppIdentityExchange  = PathPrefix + IdentityIssuerPath + "/exchange"
	PathAppIdentityJWKS      = PathPrefix + IdentityIssuerPath + "/jwks"

	// AppIdentityCallbackPath is the gate's identity callback on the app's
	// origin.
	AppIdentityCallbackPath = "/__railgrid/auth/identity/callback"

	// ProductionEnvironment is the one environment people who are not the
	// workspace's members may sign in to.
	ProductionEnvironment = "production"

	// The Instance inputs the apps add-on sets for Railgrid Auth, and the one
	// the infrastructure add-on stamps.
	identityEnabledField     = "railgridAuth"
	identityAppIDField       = "railgridAuthAppID"
	identityEnvironmentField = "railgridAuthEnvironment"
	identityInstanceUIDField = "railgridAuthInstanceUID"

	// identityAssertionTTL is how long an assertion lasts: the gate refuses a
	// longer one, and it is how long a revoked grant still identifies someone
	// to the app.
	identityAssertionTTL = 15 * time.Minute
	identityPKCEMethod   = "S256"
	identityCodePrefix   = "rgid_"
	// identityKeyCacheTTL is how long the keys are kept between reads of
	// where they are stored: how long a rotation takes to reach this hub.
	identityKeyCacheTTL = time.Minute
)

var (
	appIDProjectRE   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,251}[A-Za-z0-9])?$`)
	appEnvironmentRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	codeChallengeRE  = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	codeVerifierRE   = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)
)

// IdentityApp is what an Instance says about its Railgrid Auth.
type IdentityApp struct {
	Enabled     bool
	AppID       string
	Environment string
	// InstanceUID is the UID the infrastructure add-on stamped, which the
	// gate and the app are configured with.
	InstanceUID string
	// Host is the host the Instance is served on.
	Host string
}

func (a IdentityApp) valid() bool {
	project, environment, ok := strings.Cut(a.AppID, "/")
	return a.Enabled && ok && appIDProjectRE.MatchString(project) && environment == a.Environment &&
		appEnvironmentRE.MatchString(environment) && strings.TrimSpace(a.InstanceUID) != "" && a.Host != ""
}

// IdentityKeySet is the hub's Railgrid Auth keys.
type IdentityKeySet struct {
	// Signing signs every assertion.
	Signing ed25519.PrivateKey
	// Previous are keys rotated out, still published so that what they
	// signed verifies until it expires.
	Previous []ed25519.PublicKey
	// Subject derives each person's subject for an app; it is never
	// rotated, or every app would see new people.
	Subject []byte
}

// IdentityKeys is where the keys are kept.
type IdentityKeys interface {
	Keys(ctx context.Context) (IdentityKeySet, error)
}

// IdentityAccount is a person's Railgrid account.
type IdentityAccount struct {
	// ID is the account's name: stable, never shown to an app.
	ID string
	// DisplayName is the name the person chose, signed into the assertion.
	DisplayName string
}

// IdentityAccounts finds the account kcp authenticates as rbacIdentity;
// found is false when there is none.
type IdentityAccounts func(ctx context.Context, rbacIdentity string) (account IdentityAccount, found bool, err error)

// identityAsk is what a Railgrid Auth sign-in adds to an app sign-in.
type identityAsk struct {
	appID         string
	codeChallenge string
	// origin is the callback's origin, the app's.
	origin string
}

func parseIdentityAsk(get func(string) string, redirect *url.URL) (identityAsk, error) {
	ask := identityAsk{appID: get("app_id"), codeChallenge: get("code_challenge")}
	if !validAppID(ask.appID) || !codeChallengeRE.MatchString(ask.codeChallenge) || get("code_challenge_method") != identityPKCEMethod {
		return identityAsk{}, errors.New("malformed app identity request")
	}
	origin, err := canonicalOrigin(redirect)
	if err != nil {
		return identityAsk{}, errors.New("the redirect is not an app's sign-in callback")
	}
	ask.origin = origin
	return ask, nil
}

func validAppID(appID string) bool {
	project, environment, ok := strings.Cut(appID, "/")
	return ok && len(appID) <= 512 && appIDProjectRE.MatchString(project) && appEnvironmentRE.MatchString(environment)
}

// canonicalOrigin is u's https origin, the default port left out.
func canonicalOrigin(u *url.URL) (string, error) {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" {
		return "", errors.New("not an https origin")
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" && port != "443" {
		host += ":" + port
	}
	return "https://" + host, nil
}

// IdentityIssuer is the issuer of a hub whose external URL is externalURL:
// its origin with IdentityIssuerPath. Empty when the URL is not https.
func IdentityIssuer(externalURL string) string {
	u, err := url.Parse(strings.TrimSpace(externalURL))
	if err != nil {
		return ""
	}
	origin, err := canonicalOrigin(u)
	if err != nil {
		return ""
	}
	return origin + IdentityIssuerPath
}

// identityCode is what an identity code was minted for.
type identityCode struct {
	ref           appRef
	origin        string
	appID         string
	environment   string
	instanceUID   string
	codeChallenge string
	who           user.Info
	account       IdentityAccount
	expires       time.Time
}

func (a *AppAccess) identityEnabled() bool {
	return a.opts.IdentityKeys != nil && a.opts.IdentityAccounts != nil && a.opts.IdentityIssuer != ""
}

// handleIdentityAuthorize is where the gate sends a browser to sign in to an
// app:
//
//	GET PathAppIdentityAuthorize?cluster=&group=&resource=&name=&app_id=&redirect_uri=&state=&code_challenge=&code_challenge_method=S256
//
// Every parameter once, nothing else. The browser goes on to the console's
// page, which has the person's session.
func (a *AppAccess) handleIdentityAuthorize(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err == nil {
		for key, values := range query {
			switch key {
			case "cluster", "group", "resource", "name", "app_id", "redirect_uri", "state", "code_challenge", "code_challenge_method":
				if len(values) != 1 {
					err = errors.New("repeated parameter")
				}
			default:
				err = errors.New("unexpected parameter")
			}
		}
	}
	var req appRequest
	if err == nil {
		req, err = parseAppRequest(query.Get, true)
	}
	if err != nil || req.identity == nil {
		renderAppError(w, http.StatusBadRequest, "Invalid app sign-in", "This sign-in link is not valid. Open the app again.")
		return
	}
	http.Redirect(w, r, strings.TrimRight(a.opts.ConsoleURL, "/")+PortalAppAccessPath+"?"+req.query().Encode(), http.StatusFound)
}

// issueIdentity mints an identity code for who, whom kcp already let get the
// Instance's access subresource, and answers the callback it goes to.
func (a *AppAccess) issueIdentity(ctx context.Context, req appRequest, who user.Info) (string, int, error) {
	app, status, err := a.identityApp(ctx, req.ref, req.identity.appID, req.redirect.Hostname())
	if err != nil {
		return "", status, err
	}
	if allowed, err := a.identityEnvironmentAllowed(ctx, req.ref, app, who); err != nil {
		klog.FromContext(ctx).Error(err, "app identity: membership review failed", "app", req.ref.Name)
		return "", http.StatusServiceUnavailable, errors.New("access could not be checked; try again")
	} else if !allowed {
		return "", http.StatusForbidden, errors.New("this environment of the app is for its workspace's members")
	}
	account, found, err := a.opts.IdentityAccounts(ctx, who.GetName())
	if err != nil {
		klog.FromContext(ctx).Error(err, "app identity: account lookup failed")
		return "", http.StatusServiceUnavailable, errors.New("your account could not be checked; try again")
	}
	if !found || account.ID == "" {
		return "", http.StatusForbidden, errors.New("signing in to this app needs a Railgrid account")
	}
	code, err := a.random()
	if err != nil {
		return "", http.StatusInternalServerError, errors.New("the sign-in could not be completed")
	}
	code = identityCodePrefix + code
	a.mu.Lock()
	a.sweepLocked()
	a.identityCodes[code] = identityCode{
		ref: req.ref, origin: req.identity.origin, appID: app.AppID, environment: app.Environment, instanceUID: app.InstanceUID,
		codeChallenge: req.identity.codeChallenge, who: who, account: account, expires: a.opts.Now().Add(codeTTL),
	}
	a.mu.Unlock()
	target := *req.redirect
	target.RawQuery = url.Values{"code": {code}, "state": {req.state}}.Encode()
	return target.String(), http.StatusOK, nil
}

// identityApp reads the Instance's Railgrid Auth and checks it against what
// the sign-in names: the app's identity, and the host it returns to.
func (a *AppAccess) identityApp(ctx context.Context, ref appRef, appID, host string) (IdentityApp, int, error) {
	app, err := a.opts.KCP.AppIdentity(ctx, ref.Cluster, ref.Name)
	if errors.Is(err, ErrNoApp) {
		return IdentityApp{}, http.StatusBadRequest, errors.New("this app is not served on a URL")
	}
	if err != nil {
		klog.FromContext(ctx).Error(err, "app identity: reading the instance failed", "app", ref.Name)
		return IdentityApp{}, http.StatusServiceUnavailable, errors.New("the app could not be looked up; try again")
	}
	if !app.valid() || app.AppID != appID {
		return IdentityApp{}, http.StatusForbidden, errors.New("railgrid sign-in is not enabled for this app")
	}
	if !strings.EqualFold(strings.TrimSuffix(host, "."), strings.TrimSuffix(app.Host, ".")) {
		return IdentityApp{}, http.StatusBadRequest, errors.New("the sign-in does not return to this app's own address")
	}
	return app, http.StatusOK, nil
}

// identityEnvironmentAllowed: production is for anyone kcp lets open the
// app; any other environment for those who may get the Instance itself, the
// workspace's members. A share grants the access subresource alone.
func (a *AppAccess) identityEnvironmentAllowed(ctx context.Context, ref appRef, app IdentityApp, who user.Info) (bool, error) {
	if app.Environment == ProductionEnvironment {
		return true, nil
	}
	return a.opts.KCP.Allowed(ctx, ref.Cluster, who, authorizationv1.ResourceAttributes{
		Verb: "get", Group: ref.Group, Resource: ref.Resource, Name: ref.Name,
	})
}

// identityExchangeRequest is the gate's redemption.
type identityExchangeRequest struct {
	Code         string `json:"code"`
	Origin       string `json:"origin"`
	Cluster      string `json:"cluster"`
	Group        string `json:"group"`
	Resource     string `json:"resource"`
	Name         string `json:"name"`
	AppID        string `json:"app_id"`
	CodeVerifier string `json:"code_verifier"`
}

// identityExchangeResponse is what the gate takes: the assertion and its
// lifetime. The display name is in the assertion too.
type identityExchangeResponse struct {
	Assertion string              `json:"assertion"`
	ExpiresIn int64               `json:"expiresIn"`
	User      identityUserProfile `json:"user"`
}

type identityUserProfile struct {
	Name string `json:"name,omitempty"`
}

// handleIdentityExchange redeems an identity code, for the gate:
//
//	POST PathAppIdentityExchange {code, origin, cluster, group, resource, name, app_id, code_verifier}
//
// A code that is unknown, spent, expired, minted for another app, origin or
// verifier is 410, which the gate answers by signing in again. So is one
// whose person may no longer open the app, or whose app changed. A check that
// could not be made is 503 and leaves the code for the gate's retry.
func (a *AppAccess) handleIdentityExchange(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	var req identityExchangeRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "malformed identity exchange request", http.StatusBadRequest)
		return
	}
	ref := appRef{Cluster: req.Cluster, Group: req.Group, Resource: req.Resource, Name: req.Name}
	if !ref.valid() || !strings.HasPrefix(req.Code, identityCodePrefix) || !validAppID(req.AppID) || !codeVerifierRE.MatchString(req.CodeVerifier) {
		http.Error(w, "malformed identity exchange request", http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	code, ok := a.identityCodes[req.Code]
	a.mu.Unlock()
	if !ok || !a.opts.Now().Before(code.expires) || code.ref != ref || code.origin != req.Origin || code.appID != req.AppID ||
		!pkceMatches(req.CodeVerifier, code.codeChallenge) {
		// A wrong verifier spends the code: it was stolen or garbled.
		a.spendIdentityCode(req.Code)
		http.Error(w, "app sign-in expired", http.StatusGone)
		return
	}
	gone := func() {
		a.spendIdentityCode(req.Code)
		http.Error(w, "app sign-in expired", http.StatusGone)
	}
	unavailable := func(err error, what string) {
		klog.FromContext(r.Context()).Error(err, "app identity exchange: "+what, "app", ref.Name)
		http.Error(w, "app sign-in is temporarily unavailable", http.StatusServiceUnavailable)
	}
	host := strings.TrimPrefix(code.origin, "https://")
	if u, err := url.Parse(code.origin); err == nil {
		host = u.Hostname()
	}
	app, status, err := a.identityApp(r.Context(), ref, code.appID, host)
	if status == http.StatusServiceUnavailable {
		unavailable(err, "reading the instance failed")
		return
	}
	if err != nil || app.InstanceUID != code.instanceUID || app.Environment != code.environment {
		gone()
		return
	}
	allowed, err := a.opts.KCP.Allowed(r.Context(), ref.Cluster, code.who, authorizationv1.ResourceAttributes{
		Verb: "get", Group: ref.Group, Resource: ref.Resource, Subresource: AccessSubresource, Name: ref.Name,
	})
	if err != nil {
		unavailable(err, "access review failed")
		return
	}
	if !allowed {
		gone()
		return
	}
	if allowed, err := a.identityEnvironmentAllowed(r.Context(), ref, app, code.who); err != nil {
		unavailable(err, "membership review failed")
		return
	} else if !allowed {
		gone()
		return
	}
	account, found, err := a.opts.IdentityAccounts(r.Context(), code.who.GetName())
	if err != nil {
		unavailable(err, "account lookup failed")
		return
	}
	if !found || account.ID != code.account.ID {
		gone()
		return
	}
	keys, err := a.identityKeys(r.Context())
	if err != nil {
		unavailable(err, "the signing keys are unavailable")
		return
	}
	assertion, err := signIdentityAssertion(keys, a.opts.IdentityIssuer, app, account, a.opts.Now())
	if err != nil {
		unavailable(err, "signing failed")
		return
	}
	// One-use: only the request that takes the code answers with it.
	a.mu.Lock()
	_, still := a.identityCodes[req.Code]
	delete(a.identityCodes, req.Code)
	a.mu.Unlock()
	if !still {
		http.Error(w, "app sign-in expired", http.StatusGone)
		return
	}
	writeAppJSON(w, http.StatusOK, identityExchangeResponse{
		Assertion: assertion,
		ExpiresIn: int64(identityAssertionTTL / time.Second),
		User:      identityUserProfile{Name: displayName(account.DisplayName)},
	})
}

func (a *AppAccess) spendIdentityCode(code string) {
	a.mu.Lock()
	delete(a.identityCodes, code)
	a.mu.Unlock()
}

func pkceMatches(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge)) == 1
}

// identityJWK is one public key, as the gate and the app's SDK read it.
type identityJWK struct {
	KeyType   string `json:"kty"`
	Curve     string `json:"crv"`
	Use       string `json:"use"`
	Algorithm string `json:"alg"`
	KeyID     string `json:"kid"`
	X         string `json:"x"`
}

// handleIdentityJWKS publishes the keys an assertion may be signed with: the
// signing key first, then the ones rotated out.
//
//	GET PathAppIdentityJWKS
func (a *AppAccess) handleIdentityJWKS(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	keys, err := a.identityKeys(r.Context())
	if err != nil {
		klog.FromContext(r.Context()).Error(err, "app identity: the signing keys are unavailable")
		http.Error(w, "app identity keys are temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	writeAppJSON(w, http.StatusOK, map[string][]identityJWK{"keys": publicJWKs(keys)})
}

func publicJWKs(keys IdentityKeySet) []identityJWK {
	publics := append([]ed25519.PublicKey{keys.Signing.Public().(ed25519.PublicKey)}, keys.Previous...)
	out := make([]identityJWK, 0, len(publics))
	seen := map[string]bool{}
	for _, public := range publics {
		if len(public) != ed25519.PublicKeySize {
			continue
		}
		kid := identityKeyID(public)
		if seen[kid] {
			continue
		}
		seen[kid] = true
		out = append(out, identityJWK{KeyType: "OKP", Curve: "Ed25519", Use: "sig", Algorithm: "EdDSA", KeyID: kid, X: base64.RawURLEncoding.EncodeToString(public)})
	}
	return out
}

// identityKeys is the key set, read at most once per identityKeyCacheTTL.
func (a *AppAccess) identityKeys(ctx context.Context) (IdentityKeySet, error) {
	a.keysMu.Lock()
	defer a.keysMu.Unlock()
	now := a.opts.Now()
	if a.keys.Signing != nil && now.Before(a.keysUntil) {
		return a.keys, nil
	}
	keys, err := a.opts.IdentityKeys.Keys(ctx)
	if err != nil {
		if a.keys.Signing != nil && now.Before(a.keysUntil.Add(identityAssertionTTL)) {
			// The store is away for a moment: what was read a little ago
			// still signs.
			return a.keys, nil
		}
		return IdentityKeySet{}, err
	}
	if len(keys.Signing) != ed25519.PrivateKeySize || len(keys.Subject) < 32 {
		return IdentityKeySet{}, errors.New("the app identity keys are malformed")
	}
	a.keys, a.keysUntil = keys, now.Add(identityKeyCacheTTL)
	return keys, nil
}

// identityClaims are the assertion's claims, as the gate and the SDK read
// them.
type identityClaims struct {
	Issuer      string `json:"iss"`
	Audience    string `json:"aud"`
	Subject     string `json:"sub"`
	IssuedAt    int64  `json:"iat"`
	ExpiresAt   int64  `json:"exp"`
	AppID       string `json:"railgrid_app_id"`
	Environment string `json:"railgrid_environment"`
	InstanceUID string `json:"railgrid_instance_uid"`
	Name        string `json:"name,omitempty"`
}

// signIdentityAssertion signs account's assertion for app. Its audience is
// the app's identity; the subject is the account's, keyed per app, so two
// apps cannot tell they share a user and no app learns the account.
func signIdentityAssertion(keys IdentityKeySet, issuer string, app IdentityApp, account IdentityAccount, now time.Time) (string, error) {
	if issuer == "" || !app.valid() || account.ID == "" {
		return "", errors.New("an issuer, an app and an account are required")
	}
	public := keys.Signing.Public().(ed25519.PublicKey)
	header, err := json.Marshal(map[string]string{"alg": "EdDSA", "kid": identityKeyID(public), "typ": "JWT"})
	if err != nil {
		return "", err
	}
	issued := now.UTC().Truncate(time.Second)
	claims, err := json.Marshal(identityClaims{
		Issuer: issuer, Audience: app.AppID, Subject: identitySubject(keys.Subject, account.ID, app.AppID),
		IssuedAt: issued.Unix(), ExpiresAt: issued.Add(identityAssertionTTL).Unix(),
		AppID: app.AppID, Environment: app.Environment, InstanceUID: app.InstanceUID, Name: displayName(account.DisplayName),
	})
	if err != nil {
		return "", err
	}
	message := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(claims)
	return message + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(keys.Signing, []byte(message))), nil
}

// identitySubject is v1's: "rg1_" and an HMAC of the account and the app.
func identitySubject(key []byte, accountID, appID string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = io.WriteString(mac, "railgrid.app-identity.subject.v1\x00")
	for _, field := range []string{accountID, appID} {
		n := len(field)
		_, _ = mac.Write([]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)})
		_, _ = io.WriteString(mac, field)
	}
	return "rg1_" + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func identityKeyID(public ed25519.PublicKey) string {
	sum := sha256.Sum256(public)
	return base64.RawURLEncoding.EncodeToString(sum[:12])
}

// displayName is name when it is fit for a header: short, no control
// characters.
func displayName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 256 {
		return ""
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return name
}

// WithRootAppPaths serves RootAppPathPrefix, where kcp forwards it on the
// hub's origin, as this virtual workspace's. Nothing else is moved, and a
// path that is not clean (dot segments, doubled or encoded slashes) is not
// moved either: it cannot climb out of the prefix once it is under another.
func WithRootAppPaths(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if (p == RootAppPathPrefix || strings.HasPrefix(p, RootAppPathPrefix+"/")) && path.Clean(p) == p && r.URL.RawPath == "" {
			rewritten := r.Clone(r.Context())
			rewritten.URL.Path = PathPrefix + r.URL.Path
			rewritten.URL.RawPath = ""
			rewritten.RequestURI = rewritten.URL.RequestURI()
			r = rewritten
		}
		next.ServeHTTP(w, r)
	})
}

// errIdentityKeys says the key store holds something it cannot use.
var errIdentityKeys = fmt.Errorf("the stored app identity keys are malformed")
