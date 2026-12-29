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

// App access: the platform's sign-in in front of a private app, the
// infrastructure add-on's access gate (railgrid-access-proxy,
// pkg/addons/infrastructure/access-proxy). The protocol:
//
//  1. A browser without a gate session is sent to PathAppAuthorize with the
//     Instance (cluster, group, resource, name), the gate's callback as
//     redirect_uri and a state nonce the gate also put in a cookie.
//  2. Here the browser is signed in and the person authorized, and sent back
//     to the callback with a one-use code (codeTTL).
//  3. The gate exchanges the code at PathAppExchange, server to server, for
//     who the person is and how long its own session may last (sessionTTL),
//     and sets its own cookie.
//
// The person is signed in with the console's session, which is the console's
// page's: a bearer in its storage, not a cookie the hub could read. So
// authorize sends the browser to the console's page (PortalAppAccessPath),
// which asks PathAppGrant with that bearer, or signs in first and asks then.
// A person may see the app when kcp says they may get the Instance's access
// subresource in its workspace (AccessSubresource): members through the role
// the hub keeps for the add-ons a workspace bound, anyone else through a
// binding a member wrote. The code goes only to the host the Instance is
// served on.
//
// A browser that is not a person's, the App Studio's shared browser taking a
// look at a private preview, is signed in through a handoff: the add-on that
// runs the Instance (HandoffIssuer) asks PathAppHandoff for a one-use URL on
// behalf of a caller kcp let call its instances/access verb, and the browser
// opening it gets a short cookie for that one app, which authorize honours
// instead of the console's session.
//
// Handoff sessions travel sealed in their cookie (sealSession), so every
// replica opens them. The one-use codes (sign-in, handoff and Railgrid Auth)
// are still kept in this process: with more than one replica a code is spent
// only at the replica that minted it, and a restart drops them.

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/mux"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/sdk/statuspage"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/authentication/appauth"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/builder"
)

// The app access routes, all below PathPrefix + "/apps". The two under
// apps/gate are the access gate's: it appends them to the API address it is
// given. The other two are the console's, called with the signed-in
// person's bearer from its app-access page.
const (
	PathAppAuthorize = appauth.PathAuthorize
	PathAppExchange  = appauth.PathExchange
	PathAppGrant     = appauth.PathGrant
	PathAppHandoff   = appauth.PathHandoff

	// PortalAppAccessPath is the console's page that signs a person in to an
	// app, on the console's address (AppAccessOptions.ConsoleURL).
	PortalAppAccessPath = "/app-access"

	// AppCallbackPath is the gate's callback on the app's host.
	AppCallbackPath = appauth.CallbackPath

	// AppGroup and AppResource are the kind a private app is: an Instance of
	// the infrastructure add-on.
	AppGroup    = "infrastructure.railgrid.ai"
	AppResource = "instances"
	// AccessSubresource is what a person must be allowed to get on the
	// Instance to see its app. Nothing serves it to a person: it is the
	// question kcp is asked.
	AccessSubresource = "access"

	// codeTTL bounds the one browser redirect a code survives.
	codeTTL = 2 * time.Minute
	// sessionTTL is how long the gate keeps its session before it signs the
	// browser in again, and so how long a revoked binding still lets one in.
	sessionTTL = 15 * time.Minute
	// handoffCodeTTL bounds a handoff URL between its mint and its opening.
	handoffCodeTTL = time.Minute
	// maxEntries bounds each in-memory store.
	maxEntries = 10000

	handoffCookie = "railgrid-app-handoff"
	// clusterNameExtra is where kcp says which logical cluster a
	// ServiceAccount's token belongs to.
	clusterNameExtra = "authentication.kcp.io/cluster-name"
)

var (
	// segment is a logical cluster name or an object name.
	segment = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)
	// stateRE bounds the gate's opaque state.
	stateRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
)

// ErrNoApp is an Instance that is not there or serves no app on a host.
var ErrNoApp = errors.New("no app is served for this instance")

// AppKCP is what app access asks kcp, as the hub.
type AppKCP interface {
	// Authenticate is who token is, asked in cluster (a logical cluster or a
	// workspace path); nil when kcp does not know it.
	Authenticate(ctx context.Context, cluster, token string) (user.Info, error)
	// Allowed is a SubjectAccessReview in cluster.
	Allowed(ctx context.Context, cluster string, who user.Info, attrs authorizationv1.ResourceAttributes) (bool, error)
	// AppHost is the host the Instance name in cluster serves its app on,
	// ErrNoApp when none.
	AppHost(ctx context.Context, cluster, name string) (string, error)
	// ClusterName is the logical cluster of the workspace at path.
	ClusterName(ctx context.Context, path string) (string, error)
	// AppIdentity is the Railgrid Auth of the Instance name in cluster,
	// ErrNoApp when it serves no app.
	AppIdentity(ctx context.Context, cluster, name string) (IdentityApp, error)
}

// AppAccessOptions configures app access.
type AppAccessOptions struct {
	KCP AppKCP
	// ExternalURL is kcp's public address, where this virtual workspace is
	// mounted: where a handoff URL points.
	ExternalURL string
	// ConsoleURL is the console's public address, the hub's own: where a
	// browser is sent to sign in to an app (PortalAppAccessPath).
	ConsoleURL string
	// HandoffIssuer is the workspace path of the add-on that runs the
	// Instances, whose ServiceAccounts alone may ask for a handoff. Empty
	// turns handoffs off.
	HandoffIssuer string
	// IdentityIssuer, IdentityKeys and IdentityAccounts turn on Railgrid
	// Auth (apps_identity.go): the issuer its assertions name, the keys they
	// are signed with, and the accounts of the people they name. Any of them
	// missing turns it off.
	IdentityIssuer   string
	IdentityKeys     IdentityKeys
	IdentityAccounts IdentityAccounts
	// Now and Random are test seams.
	Now    func() time.Time
	Random io.Reader
}

// AppAccess serves the app access routes.
type AppAccess struct {
	opts AppAccessOptions

	issuerMu      sync.Mutex
	issuerCluster string

	mu            sync.Mutex
	codes         map[string]appCode      // one-use codes, by code
	handoffs      map[string]appHandoff   // one-use handoff codes, by code
	identityCodes map[string]identityCode // one-use Railgrid Auth codes, by code

	keysMu    sync.Mutex
	keys      IdentityKeySet
	keysUntil time.Time
}

// appRef is the Instance an app is.
type appRef struct {
	Cluster, Group, Resource, Name string
}

func (r appRef) valid() bool {
	return segment.MatchString(r.Cluster) && segment.MatchString(r.Name) && r.Group == AppGroup && r.Resource == AppResource
}

// appCode is what a code was minted for.
type appCode struct {
	ref     appRef
	host    string // the callback's host, port included
	user    string
	expires time.Time
}

// appHandoff is a handoff: a code, then the session its cookie carries.
type appHandoff struct {
	ref     appRef
	url     string // where the browser is sent once it holds the cookie
	user    string
	expires time.Time
}

// NewAppAccess builds app access.
func NewAppAccess(opts AppAccessOptions) *AppAccess {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Random == nil {
		opts.Random = rand.Reader
	}
	return &AppAccess{
		opts:          opts,
		codes:         map[string]appCode{},
		handoffs:      map[string]appHandoff{},
		identityCodes: map[string]identityCode{},
	}
}

// RegisterRoutes mounts the app access routes.
func (a *AppAccess) RegisterRoutes(router *mux.Router) {
	router.HandleFunc(PathAppAuthorize, a.handleAuthorize).Methods(http.MethodGet)
	router.HandleFunc(PathAppExchange, a.handleExchange).Methods(http.MethodPost)
	router.HandleFunc(PathAppGrant, a.handleGrant).Methods(http.MethodPost)
	if a.opts.HandoffIssuer != "" {
		router.HandleFunc(PathAppHandoff, a.handleHandoffMint).Methods(http.MethodPost)
		router.HandleFunc(PathAppHandoff, a.handleHandoffOpen).Methods(http.MethodGet)
	}
	if a.identityEnabled() {
		router.HandleFunc(PathAppIdentityAuthorize, a.handleIdentityAuthorize).Methods(http.MethodGet)
		router.HandleFunc(PathAppIdentityExchange, a.handleIdentityExchange).Methods(http.MethodPost)
		router.HandleFunc(PathAppIdentityJWKS, a.handleIdentityJWKS).Methods(http.MethodGet)
	}
}

// appRequest is a sign-in request: the Instance, the gate's callback and its
// state. identity is set for a Railgrid Auth sign-in (apps_identity.go),
// whose callback is the gate's identity callback.
type appRequest struct {
	ref      appRef
	redirect *url.URL
	state    string
	identity *identityAsk
}

// parseAppRequest reads a sign-in request. allowIdentity admits Railgrid
// Auth's, told apart by its callback; the gate's own sign-in never takes one.
func parseAppRequest(get func(string) string, allowIdentity bool) (appRequest, error) {
	req := appRequest{
		ref:   appRef{Cluster: get("cluster"), Group: get("group"), Resource: get("resource"), Name: get("name")},
		state: get("state"),
	}
	if !req.ref.valid() || !stateRE.MatchString(req.state) {
		return appRequest{}, errors.New("malformed app sign-in request")
	}
	redirect, err := url.Parse(get("redirect_uri"))
	if err != nil || redirect.Scheme != "https" || redirect.Hostname() == "" || redirect.User != nil ||
		redirect.RawQuery != "" || redirect.Fragment != "" || redirect.Opaque != "" {
		return appRequest{}, errors.New("the redirect is not an app's sign-in callback")
	}
	switch {
	case redirect.EscapedPath() == AppCallbackPath:
	case allowIdentity && redirect.EscapedPath() == AppIdentityCallbackPath:
		ask, err := parseIdentityAsk(get, redirect)
		if err != nil {
			return appRequest{}, err
		}
		req.identity = &ask
	default:
		return appRequest{}, errors.New("the redirect is not an app's sign-in callback")
	}
	req.redirect = redirect
	return req, nil
}

func (r appRequest) query() url.Values {
	query := url.Values{
		"cluster": {r.ref.Cluster}, "group": {r.ref.Group}, "resource": {r.ref.Resource}, "name": {r.ref.Name},
		"redirect_uri": {r.redirect.String()}, "state": {r.state},
	}
	if r.identity != nil {
		query.Set("app_id", r.identity.appID)
		query.Set("code_challenge", r.identity.codeChallenge)
		query.Set("code_challenge_method", identityPKCEMethod)
	}
	return query
}

// handleAuthorize is where the gate sends a browser without a session:
//
//	GET PathAppAuthorize?cluster=&group=&resource=&name=&redirect_uri=&state=
//
// A browser holding a handoff for this app is sent back with a code. Any
// other goes to the console's page, which has the person's session.
func (a *AppAccess) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	req, err := parseAppRequest(r.URL.Query().Get, false)
	if err != nil {
		renderAppError(w, http.StatusBadRequest, "Invalid app sign-in", "This sign-in link is not valid. Open the app again.")
		return
	}
	if handoff, ok := a.handoffSession(r, req.ref); ok {
		location, status, err := a.issue(r.Context(), req, handoff.user)
		if err != nil {
			renderAppError(w, status, "App sign-in failed", err.Error())
			return
		}
		http.Redirect(w, r, location, http.StatusFound)
		return
	}
	http.Redirect(w, r, strings.TrimRight(a.opts.ConsoleURL, "/")+PortalAppAccessPath+"?"+req.query().Encode(), http.StatusFound)
}

// grantRequest is the console page's ask: the sign-in request it was sent.
type grantRequest struct {
	Cluster     string `json:"cluster"`
	Group       string `json:"group"`
	Resource    string `json:"resource"`
	Name        string `json:"name"`
	RedirectURI string `json:"redirect_uri"`
	State       string `json:"state"`
	// AppID, CodeChallenge and CodeChallengeMethod are a Railgrid Auth
	// sign-in's (apps_identity.go).
	AppID               string `json:"app_id,omitempty"`
	CodeChallenge       string `json:"code_challenge,omitempty"`
	CodeChallengeMethod string `json:"code_challenge_method,omitempty"`
}

// handleGrant answers the console's page, with the person's bearer:
//
//	POST PathAppGrant {cluster, group, resource, name, redirect_uri, state}
//
// 200 {"location"} sends the browser back to the gate with a code; 401 is a
// session kcp does not know, 403 a person who may not see the app.
func (a *AppAccess) handleGrant(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	var body grantRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
		writeAppJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid", "message": "the request could not be read"})
		return
	}
	req, err := parseAppRequest(func(key string) string {
		return map[string]string{
			"cluster": body.Cluster, "group": body.Group, "resource": body.Resource, "name": body.Name, "redirect_uri": body.RedirectURI, "state": body.State,
			"app_id": body.AppID, "code_challenge": body.CodeChallenge, "code_challenge_method": body.CodeChallengeMethod,
		}[key]
	}, a.identityEnabled())
	if err != nil {
		writeAppJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid", "message": err.Error()})
		return
	}
	who, err := a.authenticate(r.Context(), req.ref.Cluster, requestBearer(r))
	if err != nil {
		klog.FromContext(r.Context()).Error(err, "app sign-in: token review failed")
		writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable", "message": "the sign-in could not be checked; try again"})
		return
	}
	if who == nil {
		writeAppJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated", "message": "sign in to the console first"})
		return
	}
	allowed, err := a.opts.KCP.Allowed(r.Context(), req.ref.Cluster, who, authorizationv1.ResourceAttributes{
		Verb: "get", Group: req.ref.Group, Resource: req.ref.Resource, Subresource: AccessSubresource, Name: req.ref.Name,
	})
	if err != nil {
		klog.FromContext(r.Context()).Error(err, "app sign-in: access review failed", "app", req.ref.Name)
		writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable", "message": "access could not be checked; try again"})
		return
	}
	if !allowed {
		writeAppJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "user": who.GetName(),
			"message": "your account may not open this app; ask someone in its workspace to share it with you"})
		return
	}
	if req.identity != nil {
		location, status, err := a.issueIdentity(r.Context(), req, who)
		if err != nil {
			code := "invalid"
			if status == http.StatusForbidden {
				code = "forbidden"
			}
			writeAppJSON(w, status, map[string]string{"error": code, "user": who.GetName(), "message": err.Error()})
			return
		}
		writeAppJSON(w, http.StatusOK, map[string]string{"location": location})
		return
	}
	location, status, err := a.issue(r.Context(), req, who.GetName())
	if err != nil {
		writeAppJSON(w, status, map[string]string{"error": "invalid", "message": err.Error()})
		return
	}
	writeAppJSON(w, http.StatusOK, map[string]string{"location": location})
}

// issue mints a code for user and answers the callback it goes to. The
// callback's host must be the one the Instance serves its app on: a code is
// never handed to any other.
func (a *AppAccess) issue(ctx context.Context, req appRequest, who string) (string, int, error) {
	host, err := a.opts.KCP.AppHost(ctx, req.ref.Cluster, req.ref.Name)
	if errors.Is(err, ErrNoApp) {
		return "", http.StatusBadRequest, errors.New("this app is not served on a URL")
	}
	if err != nil {
		klog.FromContext(ctx).Error(err, "app sign-in: reading the instance failed", "app", req.ref.Name)
		return "", http.StatusServiceUnavailable, errors.New("the app could not be looked up; try again")
	}
	if !strings.EqualFold(strings.TrimSuffix(req.redirect.Hostname(), "."), strings.TrimSuffix(host, ".")) {
		return "", http.StatusBadRequest, errors.New("the sign-in does not return to this app's own address")
	}
	code, err := a.random()
	if err != nil {
		return "", http.StatusInternalServerError, errors.New("the sign-in could not be completed")
	}
	a.mu.Lock()
	a.sweepLocked()
	a.codes[code] = appCode{ref: req.ref, host: strings.ToLower(req.redirect.Host), user: who, expires: a.opts.Now().Add(codeTTL)}
	a.mu.Unlock()
	target := *req.redirect
	target.RawQuery = url.Values{"code": {code}, "state": {req.state}}.Encode()
	return target.String(), http.StatusOK, nil
}

// exchangeRequest and exchangeResponse are the gate's exchange.
type exchangeRequest struct {
	Code     string `json:"code"`
	Host     string `json:"host"`
	Cluster  string `json:"cluster"`
	Group    string `json:"group"`
	Resource string `json:"resource"`
	Name     string `json:"name"`
}

type exchangeResponse struct {
	Allowed           bool   `json:"allowed"`
	UserID            string `json:"userId"`
	SessionTTLSeconds int64  `json:"sessionTtlSeconds"`
}

// handleExchange spends a code, for the gate:
//
//	POST PathAppExchange {code, host, cluster, group, resource, name}
//
// A code that is unknown, spent, expired or minted for another app or host is
// 410, which the gate answers by signing the browser in again.
func (a *AppAccess) handleExchange(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	var req exchangeRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, "malformed exchange request", http.StatusBadRequest)
		return
	}
	ref := appRef{Cluster: req.Cluster, Group: req.Group, Resource: req.Resource, Name: req.Name}
	if !ref.valid() || req.Code == "" || req.Host == "" {
		http.Error(w, "malformed exchange request", http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	code, ok := a.codes[req.Code]
	delete(a.codes, req.Code)
	a.mu.Unlock()
	if !ok || !a.opts.Now().Before(code.expires) || code.ref != ref || !strings.EqualFold(code.host, req.Host) {
		http.Error(w, "sign-in expired", http.StatusGone)
		return
	}
	writeAppJSON(w, http.StatusOK, exchangeResponse{Allowed: true, UserID: code.user, SessionTTLSeconds: int64(sessionTTL / time.Second)})
}

// handoffRequest is the add-on's ask for a handoff.
type handoffRequest struct {
	Cluster string `json:"cluster"`
	Name    string `json:"name"`
	// URL is the app's URL, where the browser is sent with its cookie.
	URL string `json:"url"`
	// User is who the add-on asks for, as kcp told it: a label.
	User string `json:"user"`
}

// handleHandoffMint answers the add-on that runs the Instances, with its own
// bearer:
//
//	POST PathAppHandoff {cluster, name, url, user} -> {url, expiresAt}
//
// The add-on decides who may have one (whoever kcp let call its
// instances/access verb); the hub checks that it is that add-on asking, and
// that the URL is the app's.
func (a *AppAccess) handleHandoffMint(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	issuer, err := a.issuer(r.Context())
	if err != nil {
		klog.FromContext(r.Context()).Error(err, "app handoff: resolving the issuer workspace failed")
		writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
		return
	}
	who, err := a.authenticate(r.Context(), a.opts.HandoffIssuer, requestBearer(r))
	if err != nil {
		writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
		return
	}
	if who == nil {
		writeAppJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
		return
	}
	if clusters := who.GetExtra()[clusterNameExtra]; len(clusters) != 1 || clusters[0] != issuer || !strings.HasPrefix(who.GetName(), "system:serviceaccount:") {
		writeAppJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "message": "only the add-on that runs the app may ask for a handoff"})
		return
	}
	var body handoffRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
		writeAppJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid"})
		return
	}
	ref := appRef{Cluster: body.Cluster, Group: AppGroup, Resource: AppResource, Name: body.Name}
	target, err := url.Parse(body.URL)
	if !ref.valid() || err != nil || target.Scheme != "https" || target.User != nil || target.Hostname() == "" {
		writeAppJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid"})
		return
	}
	host, err := a.opts.KCP.AppHost(r.Context(), ref.Cluster, ref.Name)
	if errors.Is(err, ErrNoApp) || (err == nil && !strings.EqualFold(target.Hostname(), host)) {
		writeAppJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid", "message": "the URL is not this app's"})
		return
	}
	if err != nil {
		writeAppJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "unavailable"})
		return
	}
	code, err := a.random()
	if err != nil {
		writeAppJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	expires := a.opts.Now().Add(handoffCodeTTL)
	user := strings.TrimSpace(body.User)
	if user == "" {
		user = who.GetName()
	}
	a.mu.Lock()
	a.sweepLocked()
	a.handoffs[code] = appHandoff{ref: ref, url: target.String(), user: user, expires: expires}
	a.mu.Unlock()
	writeAppJSON(w, http.StatusOK, map[string]any{
		"url":       strings.TrimRight(a.opts.ExternalURL, "/") + PathAppHandoff + "?" + url.Values{"code": {code}}.Encode(),
		"expiresAt": expires.UTC().Format(time.RFC3339),
	})
}

// handleHandoffOpen is the browser opening a handoff URL:
//
//	GET PathAppHandoff?code=
//
// It spends the code, sets the cookie authorize honours for that one app, and
// sends the browser to the app, whose gate signs it in.
func (a *AppAccess) handleHandoffOpen(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	code := r.URL.Query().Get("code")
	a.mu.Lock()
	handoff, ok := a.handoffs[code]
	delete(a.handoffs, code)
	a.mu.Unlock()
	if !ok || !a.opts.Now().Before(handoff.expires) {
		renderAppError(w, http.StatusGone, "Sign-in link expired", "This one-use sign-in link was used already or has expired.")
		return
	}
	handoff.expires = a.opts.Now().Add(sessionTTL)
	value, err := a.sealSession(r.Context(), handoff)
	if err != nil {
		renderAppError(w, http.StatusInternalServerError, "App sign-in failed", "The sign-in could not be completed.")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: handoffCookie, Value: value, Path: PathPrefix + "/apps/",
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: int(sessionTTL / time.Second),
	})
	http.Redirect(w, r, handoff.url, http.StatusFound)
}

// handoffSession is the browser's handoff for ref, if it holds one.
func (a *AppAccess) handoffSession(r *http.Request, ref appRef) (appHandoff, bool) {
	cookie, err := r.Cookie(handoffCookie)
	if err != nil || cookie.Value == "" {
		return appHandoff{}, false
	}
	session, err := a.openSession(r.Context(), cookie.Value)
	if err != nil || session.ref != ref || !a.opts.Now().Before(session.expires) {
		return appHandoff{}, false
	}
	return session, true
}

// A handoff session is not kept by the hub: the cookie carries it, sealed
// (AES-256-GCM) under a key derived from the Railgrid Auth keys every
// replica reads from the one Secret, so any replica opens what another
// sealed, and a restart loses none. It is not one-use (a session never was):
// within its sessionTTL it signs the browser in to the one app it names.
// Rotating the subject key ends every session.

// sealedSession is what the cookie carries.
type sealedSession struct {
	Cluster  string `json:"c"`
	Group    string `json:"g"`
	Resource string `json:"r"`
	Name     string `json:"n"`
	User     string `json:"u"`
	Expires  int64  `json:"e"`
}

const sessionSealContext = "railgrid-app-handoff-session-v1"

func (a *AppAccess) sessionAEAD(ctx context.Context) (cipher.AEAD, error) {
	if a.opts.IdentityKeys == nil {
		return nil, errors.New("handoff sessions need the app identity keys")
	}
	keys, err := a.identityKeys(ctx)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, keys.Subject)
	mac.Write([]byte(sessionSealContext))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (a *AppAccess) sealSession(ctx context.Context, session appHandoff) (string, error) {
	aead, err := a.sessionAEAD(ctx)
	if err != nil {
		return "", err
	}
	plain, err := json.Marshal(sealedSession{
		Cluster: session.ref.Cluster, Group: session.ref.Group, Resource: session.ref.Resource, Name: session.ref.Name,
		User: session.user, Expires: session.expires.Unix(),
	})
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(a.opts.Random, nonce); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(aead.Seal(nonce, nonce, plain, []byte(sessionSealContext))), nil
}

func (a *AppAccess) openSession(ctx context.Context, value string) (appHandoff, error) {
	aead, err := a.sessionAEAD(ctx)
	if err != nil {
		return appHandoff{}, err
	}
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(raw) < aead.NonceSize() {
		return appHandoff{}, errors.New("not a session")
	}
	plain, err := aead.Open(nil, raw[:aead.NonceSize()], raw[aead.NonceSize():], []byte(sessionSealContext))
	if err != nil {
		return appHandoff{}, err
	}
	var sealed sealedSession
	if err := json.Unmarshal(plain, &sealed); err != nil {
		return appHandoff{}, err
	}
	return appHandoff{
		ref:     appRef{Cluster: sealed.Cluster, Group: sealed.Group, Resource: sealed.Resource, Name: sealed.Name},
		user:    sealed.User,
		expires: time.Unix(sealed.Expires, 0),
	}, nil
}

// authenticate is who token is; nil without one, or one kcp does not know.
// When IdentityAccounts is configured and the verified caller is a platform
// user (not a ServiceAccount), canonical Railgrid identity extras are attached
// from the authoritative User account record.
func (a *AppAccess) authenticate(ctx context.Context, cluster, token string) (user.Info, error) {
	if token == "" {
		return nil, nil
	}
	who, err := a.opts.KCP.Authenticate(ctx, cluster, token)
	if err != nil || who == nil {
		return who, err
	}
	if a.opts.IdentityAccounts != nil && !virtualworkspace.IsServiceAccount(who) {
		if account, found, lookupErr := a.opts.IdentityAccounts(ctx, who.GetName()); lookupErr == nil && found {
			who = virtualworkspace.WithIdentityExtras(who, virtualworkspace.IdentityExtras{
				UserID:      account.ID,
				Email:       account.Email,
				DisplayName: account.DisplayName,
			})
		}
	}
	return who, nil
}

// issuer is the logical cluster of HandoffIssuer, asked once.
func (a *AppAccess) issuer(ctx context.Context) (string, error) {
	a.issuerMu.Lock()
	defer a.issuerMu.Unlock()
	if a.issuerCluster != "" {
		return a.issuerCluster, nil
	}
	name, err := a.opts.KCP.ClusterName(ctx, a.opts.HandoffIssuer)
	if err != nil {
		return "", err
	}
	a.issuerCluster = name
	return name, nil
}

func (a *AppAccess) random() (string, error) {
	buf := make([]byte, 32)
	if _, err := io.ReadFull(a.opts.Random, buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// sweepLocked drops what has expired and, at the bound, everything: a flood
// of sign-ins costs the ones in flight a second round, never memory.
func (a *AppAccess) sweepLocked() {
	now := a.opts.Now()
	for k, v := range a.codes {
		if !now.Before(v.expires) {
			delete(a.codes, k)
		}
	}
	for k, v := range a.handoffs {
		if !now.Before(v.expires) {
			delete(a.handoffs, k)
		}
	}
	for k, v := range a.identityCodes {
		if !now.Before(v.expires) {
			delete(a.identityCodes, k)
		}
	}
	if len(a.identityCodes) >= maxEntries {
		a.identityCodes = map[string]identityCode{}
	}
	if len(a.codes) >= maxEntries {
		a.codes = map[string]appCode{}
	}
	if len(a.handoffs) >= maxEntries {
		a.handoffs = map[string]appHandoff{}
	}
}

func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

func writeAppJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// renderAppError is a small page for a browser: no detail of policy or of
// which check failed.
func renderAppError(w http.ResponseWriter, status int, title, message string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	w.WriteHeader(status)
	_ = statuspage.Render(w, statuspage.Page{
		Title:   title,
		Heading: title,
		Message: message,
		State:   statuspage.Error,
	})
}

// bearerKey holds the bearer WithBearer kept.
type bearerKey struct{}

// WithBearer keeps the bearer of a request to an app access route that takes
// one in the request's context. It goes outside the API server's handler
// chain, whose authentication filter removes the Authorization header; this
// virtual workspace admits everyone there and reviews the bearer itself.
func WithBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if builder.HasPathPrefix(r.URL.Path, PathAppGrant) || builder.HasPathPrefix(r.URL.Path, PathAppHandoff) {
			if token := bearerToken(r); token != "" {
				r = r.WithContext(context.WithValue(r.Context(), bearerKey{}, token))
			}
		}
		next.ServeHTTP(w, r)
	})
}

// requestBearer is what WithBearer kept, or the header itself for a request
// that did not pass through the API server's chain.
func requestBearer(r *http.Request) string {
	if token, _ := r.Context().Value(bearerKey{}).(string); token != "" {
		return token
	}
	return bearerToken(r)
}

func bearerToken(r *http.Request) string {
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}
