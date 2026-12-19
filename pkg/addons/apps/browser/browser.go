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

// Package browser says where a Studio's browser is: the Playwright MCP server
// previews are looked at with and agents browse with.
//
// There are two backends. The default is an infrastructure Instance of the
// browser Template in the workspace, which the Studio creates and owns and
// which is reached through the Instance's proxy as the add-on. The other is
// an endpoint the platform's operator names (EnvURL): a Playwright MCP server
// they run themselves. With it a Studio creates no Instance, and the
// infrastructure add-on is not needed for the browser.
package browser

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"k8s.io/client-go/rest"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

const (
	// EnvURL names the variable holding the MCP endpoint of a browser the
	// operator provides, such as http://browser.example.svc:8931/mcp. Unset,
	// every Studio runs an Instance of its own.
	EnvURL = "RAILGRID_AGENTS_STUDIO_BROWSER_URL"
	// EnvToken names the variable holding a bearer token sent with every
	// request to EnvURL. Optional: for an endpoint that asks for one.
	EnvToken = "RAILGRID_AGENTS_STUDIO_BROWSER_TOKEN"
)

// Backend is where the browser is. The zero value is the workspace's own
// Instance.
type Backend struct {
	url   string
	token string
}

// Provided is the backend of an endpoint the operator provides, or the zero
// Backend when endpoint is empty. The endpoint is an http or https URL; a
// token without an endpoint is refused, since it would be sent nowhere.
func Provided(endpoint, token string) (Backend, error) {
	endpoint, token = strings.TrimSpace(endpoint), strings.TrimSpace(token)
	if endpoint == "" {
		if token != "" {
			return Backend{}, fmt.Errorf("%s is set without %s", EnvToken, EnvURL)
		}
		return Backend{}, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return Backend{}, fmt.Errorf("%s must be an http or https URL without credentials", EnvURL)
	}
	return Backend{url: strings.TrimSuffix(u.String(), "/"), token: token}, nil
}

// IsProvided reports whether the browser is one the operator provides, and
// not an Instance of the workspace.
func (b Backend) IsProvided() bool { return b.url != "" }

// Endpoint is the browser's MCP endpoint for the workspace config addresses.
func (b Backend) Endpoint(config *rest.Config) string {
	if b.IsProvided() {
		return b.url
	}
	return strings.TrimSuffix(config.Host, "/") + "/apis/infrastructure.railgrid.ai/v1alpha1/instances/" +
		url.PathEscape(appsv1alpha1.BrowserInstanceName) + "/proxy"
}

// HTTPClient is the client the endpoint is called with. The workspace's
// Instance is called as the add-on, with config's credential. A provided
// browser is not kcp: it is never sent that credential, only its own token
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
