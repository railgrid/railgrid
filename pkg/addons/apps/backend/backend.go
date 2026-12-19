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

// Package backend says where a Studio's services are: the SearXNG its
// projects and agents search with, and the Playwright MCP server previews are
// looked at with and agents browse with.
//
// Each service has two backends. The default is an infrastructure Instance in
// the workspace, which the Studio creates and owns and which is reached
// through the Instance's proxy as the add-on. The other is an endpoint the
// platform's operator names (EnvSearchURL, EnvBrowserURL): a server they run
// themselves. A Studio creates no Instance for a service that is provided,
// and with both provided it needs the infrastructure add-on for neither.
package backend

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"k8s.io/client-go/rest"
)

const (
	// EnvSearchURL names the variable holding the address of a SearXNG the
	// operator provides, such as http://search.example.svc:8080: its JSON
	// search API is at /search below it. Unset, every Studio runs an
	// Instance of its own.
	EnvSearchURL = "RAILGRID_AGENTS_STUDIO_SEARCH_URL"
	// EnvSearchToken names the variable holding a bearer token sent with
	// every request to EnvSearchURL. Optional: for an endpoint that asks
	// for one.
	EnvSearchToken = "RAILGRID_AGENTS_STUDIO_SEARCH_TOKEN"
	// EnvBrowserURL names the variable holding the MCP endpoint of a
	// Playwright MCP browser the operator provides, such as
	// http://browser.example.svc:8931/mcp. Unset, every Studio runs an
	// Instance of its own.
	EnvBrowserURL = "RAILGRID_AGENTS_STUDIO_BROWSER_URL"
	// EnvBrowserToken is EnvSearchToken for EnvBrowserURL.
	EnvBrowserToken = "RAILGRID_AGENTS_STUDIO_BROWSER_TOKEN"
)

// Backends are where the Studio's services are. The zero value is an
// Instance of the workspace for each.
type Backends struct {
	Search  Backend
	Browser Backend
}

// FromEnv reads the backends from the add-on's environment.
func FromEnv(env func(string) string) (Backends, error) {
	search, err := Provided(EnvSearchURL, EnvSearchToken, env(EnvSearchURL), env(EnvSearchToken))
	if err != nil {
		return Backends{}, err
	}
	browser, err := Provided(EnvBrowserURL, EnvBrowserToken, env(EnvBrowserURL), env(EnvBrowserToken))
	if err != nil {
		return Backends{}, err
	}
	return Backends{Search: search, Browser: browser}, nil
}

// Backend is where one service is. The zero value is the workspace's own
// Instance.
type Backend struct {
	url   string
	token string
}

// Provided is the backend of an endpoint the operator provides, or the zero
// Backend when endpoint is empty. The endpoint is an http or https URL; a
// token without an endpoint is refused, since it would be sent nowhere.
// urlEnv and tokenEnv name the variables the two came from, for the error.
func Provided(urlEnv, tokenEnv, endpoint, token string) (Backend, error) {
	endpoint, token = strings.TrimSpace(endpoint), strings.TrimSpace(token)
	if endpoint == "" {
		if token != "" {
			return Backend{}, fmt.Errorf("%s is set without %s", tokenEnv, urlEnv)
		}
		return Backend{}, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return Backend{}, fmt.Errorf("%s must be an http or https URL without credentials", urlEnv)
	}
	return Backend{url: strings.TrimSuffix(u.String(), "/"), token: token}, nil
}

// IsProvided reports whether the service is one the operator provides, and
// not an Instance of the workspace.
func (b Backend) IsProvided() bool { return b.url != "" }

// Endpoint is the service's address: the provided one, or the proxy of the
// Instance named instance in the workspace config addresses.
func (b Backend) Endpoint(config *rest.Config, instance string) string {
	if b.IsProvided() {
		return b.url
	}
	return strings.TrimSuffix(config.Host, "/") + "/apis/infrastructure.railgrid.ai/v1alpha1/instances/" +
		url.PathEscape(instance) + "/proxy"
}

// HTTPClient is the client the endpoint is called with. The workspace's
// Instance is called as the add-on, with config's credential. A provided
// service is not kcp: it is never sent that credential, only its own token
// when there is one.
func (b Backend) HTTPClient(config *rest.Config) (*http.Client, error) {
	if !b.IsProvided() {
		return rest.HTTPClientFor(config)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if b.token == "" {
		return &http.Client{Transport: transport}, nil
	}
	return &http.Client{Transport: bearer{token: b.token, next: transport}}, nil
}

type bearer struct {
	token string
	next  http.RoundTripper
}

func (t bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+t.token)
	return t.next.RoundTrip(req)
}
