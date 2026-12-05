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

// Package oauthgithub is "Connect with GitHub": GitHub's OAuth web flow, run
// in a popup the add-on's pages open.
//
// Its three endpoints are objects of the add-on's ui resource, served by the
// add-on's virtual workspace like main.js (virtualworkspace.UIHandlers), so
// kcp forwards them and the console reaches them on its own origin, through
// the hub, at /services/portal/addons/<add-on>/<name>:
//
//   - oauth-config   whether the flow is on, and the scopes it asks for;
//   - oauth-start    redirects the popup to GitHub's authorize page, carrying
//     the state the page made;
//   - oauth-callback where GitHub sends the popup back: exchanges the code for
//     a token (with the client secret, which never leaves the server) and
//     answers a page holding the result as inert JSON.
//
// The callback is on the console's own origin, so the page that opened the
// popup reads the result out of it directly, checks the state, closes it and
// stores the token as the signed-in user, like a pasted one. Nothing is
// posted between windows and the callback runs no script, which the console's
// Content-Security-Policy would refuse anyway.
package oauthgithub

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"strings"
	"time"

	"golang.org/x/oauth2"
	ghoauth "golang.org/x/oauth2/github"

	"github.com/railgrid/railgrid/pkg/addons/sdk/statuspage"
)

// The names of the flow's objects of the ui resource.
const (
	ConfigName   = "oauth-config"
	StartName    = "oauth-start"
	CallbackName = "oauth-callback"
)

// ResultElementID is the id of the element of the callback page that holds
// the result, as JSON: what the opener reads.
const ResultElementID = "railgrid-github-oauth"

// defaultScopes are what the flow asks for unless GITHUB_OAUTH_SCOPES says
// otherwise. workflow is needed to write files under .github/workflows,
// read:packages to list a repository's packages, and delete_repo to delete a
// repository (repo alone does not allow it).
const defaultScopes = "repo,workflow,delete_repo,read:org,admin:public_key,read:packages"

// Config is the flow's configuration.
type Config struct {
	ClientID     string
	ClientSecret string
	// RedirectURL is the callback as registered on the GitHub OAuth App: the
	// console's origin, then /services/portal/addons/<add-on>/oauth-callback.
	RedirectURL string
	Scopes      []string

	// Endpoint and APIURL are GitHub's; set for tests.
	Endpoint oauth2.Endpoint
	APIURL   string
}

// FromEnv reads the flow's configuration: GITHUB_OAUTH_CLIENT_ID and
// GITHUB_OAUTH_CLIENT_SECRET turn it on. The callback is
// GITHUB_OAUTH_REDIRECT_URL, by default the add-on's on consoleURL (the
// console's origin). enabled is false, with no error, when the flow is off.
func FromEnv(consoleURL, addon string) (cfg Config, enabled bool, err error) {
	cfg.ClientID = os.Getenv("GITHUB_OAUTH_CLIENT_ID")
	cfg.ClientSecret = os.Getenv("GITHUB_OAUTH_CLIENT_SECRET")
	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		return Config{}, false, nil
	}
	cfg.RedirectURL = os.Getenv("GITHUB_OAUTH_REDIRECT_URL")
	if cfg.RedirectURL == "" {
		if consoleURL == "" {
			return Config{}, false, fmt.Errorf("GITHUB_OAUTH_REDIRECT_URL is unset, and so is the console's address to derive it from")
		}
		cfg.RedirectURL = CallbackURL(consoleURL, addon)
	}
	scopes := os.Getenv("GITHUB_OAUTH_SCOPES")
	if scopes == "" {
		scopes = defaultScopes
	}
	for _, s := range strings.Split(scopes, ",") {
		if s = strings.TrimSpace(s); s != "" {
			cfg.Scopes = append(cfg.Scopes, s)
		}
	}
	return cfg, true, nil
}

// CallbackURL is where GitHub sends the popup back for the add-on, on the
// console at consoleURL.
func CallbackURL(consoleURL, addon string) string {
	return strings.TrimRight(consoleURL, "/") + "/services/portal/addons/" + addon + "/" + CallbackName
}

// Flow serves the flow's three objects.
type Flow struct {
	cfg     Config
	enabled bool
	oauth   *oauth2.Config
	client  *http.Client
}

// New returns the flow. Off, it still answers oauth-config, so the pages
// know to offer only a pasted token.
func New(cfg Config, enabled bool) *Flow {
	f := &Flow{cfg: cfg, enabled: enabled, client: &http.Client{Timeout: 15 * time.Second}}
	if cfg.APIURL == "" {
		f.cfg.APIURL = "https://api.github.com"
	}
	if enabled {
		endpoint := cfg.Endpoint
		if endpoint.AuthURL == "" {
			endpoint = ghoauth.Endpoint
		}
		f.oauth = &oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			RedirectURL:  cfg.RedirectURL,
			Endpoint:     endpoint,
			Scopes:       cfg.Scopes,
		}
	}
	return f
}

// OAuth2Config is the OAuth App, for renewing an expiring token
// (tenant.OAuthRefresher); nil while the flow is off.
func (f *Flow) OAuth2Config() *oauth2.Config { return f.oauth }

// Handlers are the flow's objects of the ui resource, by name.
func (f *Flow) Handlers() map[string]http.Handler {
	return map[string]http.Handler{
		ConfigName:   http.HandlerFunc(f.serveConfig),
		StartName:    http.HandlerFunc(f.serveStart),
		CallbackName: http.HandlerFunc(f.serveCallback),
	}
}

// UIConfig is oauth-config: public, like the pages.
type UIConfig struct {
	Enabled bool   `json:"enabled"`
	Scopes  string `json:"scopes,omitempty"`
}

func (f *Flow) serveConfig(w http.ResponseWriter, _ *http.Request) {
	out := UIConfig{Enabled: f.enabled}
	if f.enabled {
		out.Scopes = strings.Join(f.cfg.Scopes, ", ")
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (f *Flow) serveStart(w http.ResponseWriter, r *http.Request) {
	if !f.enabled {
		http.Error(w, "Connect with GitHub is not configured", http.StatusNotFound)
		return
	}
	// The page made the state and checks it when it reads the result; it is
	// handed through GitHub unchanged.
	state := r.URL.Query().Get("state")
	if state == "" || len(state) > 128 {
		http.Error(w, "missing or invalid state", http.StatusBadRequest)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, f.oauth.AuthCodeURL(state), http.StatusFound)
}

func (f *Flow) serveCallback(w http.ResponseWriter, r *http.Request) {
	if !f.enabled {
		http.Error(w, "Connect with GitHub is not configured", http.StatusNotFound)
		return
	}
	q := r.URL.Query()
	state := q.Get("state")
	if e := q.Get("error"); e != "" {
		f.render(w, Result{State: state, Error: strings.TrimSpace(e + ": " + q.Get("error_description"))})
		return
	}
	code := q.Get("code")
	if code == "" || state == "" {
		f.render(w, Result{State: state, Error: "GitHub sent no code or state back"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, oauth2.HTTPClient, f.client)
	token, err := f.oauth.Exchange(ctx, code)
	if err != nil {
		f.render(w, Result{State: state, Error: "exchanging the code with GitHub failed: " + err.Error()})
		return
	}
	login, scopes, err := f.user(ctx, token.AccessToken)
	if err != nil {
		login = "" // The token works without it; the page asks for the owner.
	}
	res := Result{State: state, Token: token.AccessToken, Login: login, Scopes: scopes}
	// An OAuth App with expiring user tokens issues an 8h token and a refresh
	// token; the page stores both, and the add-on renews the token with them
	// (tenant.OAuthRefresher).
	if token.RefreshToken != "" && !token.Expiry.IsZero() {
		res.RefreshToken = token.RefreshToken
		res.Expiry = token.Expiry.UTC().Format(time.RFC3339)
	}
	f.render(w, res)
}

// user reads who the token is for, and the scopes it was granted.
func (f *Flow) user(ctx context.Context, token string) (login, scopes string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(f.cfg.APIURL, "/")+"/user", nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := f.client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = resp.Body.Close() }()
	scopes = resp.Header.Get("X-OAuth-Scopes")
	if resp.StatusCode != http.StatusOK {
		return "", scopes, fmt.Errorf("github /user: %s", resp.Status)
	}
	var u struct {
		Login string `json:"login"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&u); err != nil {
		return "", scopes, err
	}
	return u.Login, scopes, nil
}

// Result is what the callback page holds for the opener.
type Result struct {
	Type  string `json:"type"`
	State string `json:"state"`
	Token string `json:"token,omitempty"`
	// RefreshToken and Expiry are set for an expiring token.
	RefreshToken string `json:"refreshToken,omitempty"`
	Expiry       string `json:"expiry,omitempty"`
	Login        string `json:"login,omitempty"`
	Scopes       string `json:"scopes,omitempty"`
	Error        string `json:"error,omitempty"`
}

// render answers the callback page: a status for the person in the popup,
// and the result as inert JSON for the page that opened it. It runs no
// script; the JSON is HTML-escaped, so nothing in it can close the element.
func (f *Flow) render(w http.ResponseWriter, res Result) {
	res.Type = ResultElementID
	payload, _ := json.Marshal(res) // json.Marshal escapes <, > and &.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	page := statuspage.Page{
		Title:   "GitHub connection",
		Heading: "GitHub connected",
		Message: "Connected. Return to the console to finish.",
		State:   statuspage.Success,
		Script:  template.HTML(`<script type="application/json" id="` + ResultElementID + `">` + string(payload) + `</script>`), //nolint:gosec // inert JSON, HTML-escaped by json.Marshal
	}
	if res.Error != "" {
		page.Heading = "GitHub connection failed"
		page.Message = res.Error
		page.State = statuspage.Error
	}
	_ = statuspage.Render(w, page)
}
