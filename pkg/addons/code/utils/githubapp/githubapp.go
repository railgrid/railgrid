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

// Package githubapp is the server's part of creating a GitHub App from the
// add-on's pages, with GitHub's App manifest flow in a popup.
//
// The page posts the manifest to GitHub itself (githubApp.ts). GitHub then
// sends the popup back to the console twice, to two objects of the add-on's
// ui resource (virtualworkspace.UIHandlers), at /addons/<add-on>/<name>:
//
//   - github-app-created   after the person confirmed the App: exchanges the
//     one-time code for the App's ID and private key;
//   - github-app-installed after they installed it: carries the
//     installation's ID.
//
// Both answer a page holding the result as inert JSON, as the OAuth callback
// does (oauthgithub): the page that opened the popup reads it from there,
// checks the state, and stores the App as the signed-in user. The server
// keeps nothing between the two, and the App is the workspace's own, so there
// is nothing to configure.
//
// A failure is answered with 200 too: the hub shows the browser nothing of
// any other answer.
package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/sdk/statuspage"
)

// The names of the flow's objects of the ui resource.
const (
	CreatedName   = "github-app-created"
	InstalledName = "github-app-installed"
)

// ResultElementID is the id of the element of either page that holds the
// result, as JSON: what the opener reads.
const ResultElementID = "railgrid-github-app"

var (
	// The code goes into the path of a request to GitHub.
	codePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
	slugPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,99}$`)
	idPattern   = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
)

// Flow serves the flow's two objects.
type Flow struct {
	client *http.Client
	apiURL string
}

// New returns the flow. apiURL is GitHub's API, set for tests; empty is
// api.github.com.
func New(apiURL string) *Flow {
	if apiURL == "" {
		apiURL = "https://api.github.com"
	}
	return &Flow{
		client: &http.Client{
			Timeout: 15 * time.Second,
			// The code is in the path: it goes to GitHub and nowhere else.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		apiURL: strings.TrimRight(apiURL, "/"),
	}
}

// Handlers are the flow's objects of the ui resource, by name.
func (f *Flow) Handlers() map[string]http.Handler {
	return map[string]http.Handler{
		CreatedName:   http.HandlerFunc(f.serveCreated),
		InstalledName: http.HandlerFunc(f.serveInstalled),
	}
}

// Result is what either page holds for the opener.
type Result struct {
	Type  string `json:"type"`
	State string `json:"state"`
	Error string `json:"error,omitempty"`

	// The App, from github-app-created.
	AppID      string `json:"appID,omitempty"`
	Slug       string `json:"slug,omitempty"`
	Name       string `json:"name,omitempty"`
	Owner      string `json:"owner,omitempty"`
	PrivateKey string `json:"privateKey,omitempty"`

	// From github-app-installed: the installation, or Requested when the
	// person may only ask an owner of the organization to install the App.
	InstallationID string `json:"installationID,omitempty"`
	Requested      bool   `json:"requested,omitempty"`
}

func (f *Flow) serveCreated(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state, code := q.Get("state"), q.Get("code")
	if state == "" || !codePattern.MatchString(code) {
		render(w, Result{State: state, Error: "GitHub sent no code or state back"}, "", "")
		return
	}
	app, err := f.convert(r.Context(), code)
	if err != nil {
		render(w, Result{State: state, Error: err.Error()}, "", "")
		return
	}
	render(w, Result{
		State:      state,
		AppID:      strconv.FormatInt(app.ID, 10),
		Slug:       app.Slug,
		Name:       app.Name,
		Owner:      app.Owner.Login,
		PrivateKey: app.PEM,
	}, "GitHub App created", "Continuing to the install page. If nothing happens, return to the console.")
}

// serveInstalled hands the installation's ID on. The ID is whatever the
// browser was sent here with and proves nothing: the Connection is validated
// by minting an installation token with the App's own key, which GitHub
// refuses for an installation of another App.
func (f *Flow) serveInstalled(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res := Result{State: q.Get("state")}
	if q.Get("setup_action") == "request" {
		res.Requested = true
		render(w, res, "Installation requested", "An owner of the organization has to approve the App. Return to the console.")
		return
	}
	id := q.Get("installation_id")
	if !idPattern.MatchString(id) {
		res.Error = "GitHub sent no installation back"
		render(w, res, "", "")
		return
	}
	res.InstallationID = id
	render(w, res, "GitHub App installed", "Installed. Return to the console to finish.")
}

// app is what GitHub answers for a manifest's code, as far as it is used.
type app struct {
	ID    int64  `json:"id"`
	Slug  string `json:"slug"`
	Name  string `json:"name"`
	PEM   string `json:"pem"`
	Owner struct {
		Login string `json:"login"`
	} `json:"owner"`
}

// convert exchanges the one-time code for the App. The code is the only
// credential: GitHub hands it to the redirect and takes it once, within an
// hour.
func (f *Flow) convert(ctx context.Context, code string) (*app, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.apiURL+"/app-manifests/"+code+"/conversions", nil)
	if err != nil {
		return nil, errors.New("the request to GitHub could not be made")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := f.client.Do(req)
	if err != nil {
		// The error names the URL, and with it the code.
		return nil, errors.New("GitHub could not be reached")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("GitHub refused the App's code (HTTP %d)", resp.StatusCode)
	}
	var out app
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, errors.New("GitHub answered an unreadable App")
	}
	if out.ID <= 0 || !slugPattern.MatchString(out.Slug) || !strings.Contains(out.PEM, "PRIVATE KEY") {
		return nil, errors.New("GitHub answered an incomplete App")
	}
	return &out, nil
}

// render answers a page: a status for the person in the popup, and the result
// as inert JSON for the page that opened it. It runs no script; the JSON is
// HTML-escaped, so nothing in it can close the element.
func render(w http.ResponseWriter, res Result, heading, message string) {
	res.Type = ResultElementID
	payload, _ := json.Marshal(res) // json.Marshal escapes <, > and &.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store") // It may hold a private key.
	w.Header().Set("Referrer-Policy", "no-referrer")
	page := statuspage.Page{
		Title:   "GitHub App",
		Heading: heading,
		Message: message,
		State:   statuspage.Success,
		Script:  template.HTML(`<script type="application/json" id="` + ResultElementID + `">` + string(payload) + `</script>`), //nolint:gosec // inert JSON, HTML-escaped by json.Marshal
	}
	if res.Error != "" {
		page.Heading = "GitHub App setup failed"
		page.Message = res.Error
		page.State = statuspage.Error
	}
	_ = statuspage.Render(w, page)
}
