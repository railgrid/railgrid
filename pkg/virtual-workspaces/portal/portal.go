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

// Package portal is the portal virtual workspace: it serves the web console
// under PathPrefix, either from the build embedded in the binary
// or by proxying a Vite dev server.
package portal

import (
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"

	"github.com/railgrid/railgrid/pkg/virtual-workspaces/builder"
)

// PathPrefix is where the portal virtual workspace is mounted on kcp's address.
const PathPrefix = "/services/portal"

// Name is the virtual workspace's name in the root API server.
const Name = "portal"

// Options configures the portal virtual workspace.
type Options struct {
	// DevURL, when set, proxies the console to a Vite dev server (hot reload,
	// no rebuild) instead of serving the embedded build.
	DevURL string
	// FrameSources are additional CSP frame-src source expressions.
	FrameSources []string
	// AddonUI resolves where a core add-on serves its micro-frontend. Unset,
	// the console loads none.
	AddonUI AddonUI
	// OrganizationAddons serves organizations' own add-ons'
	// micro-frontends, to the holders of a grant (orgaddons.go). Unset, it
	// serves none: the platform does not allow them.
	OrganizationAddons *OrganizationAddons
}

// NamedVirtualWorkspace returns the portal virtual workspace for the root API
// server. It admits anonymous callers: the console is static files, and its
// sign-in page must load before anyone has a credential.
func NamedVirtualWorkspace(opts Options) (rootapiserver.NamedVirtualWorkspace, error) {
	console, err := New(opts)
	if err != nil {
		return rootapiserver.NamedVirtualWorkspace{}, err
	}
	return builder.Handler(Name, PathPrefix, console, builder.AllowAll), nil
}

// New returns the handler serving the console. It answers every path under
// PathPrefix; the caller mounts it there. Without DevURL the binary must be
// built with -tags portal_embed for the console itself; without either it
// serves the add-ons' micro-frontends alone, which do not depend on the
// console's build, and answers anything else with ServiceUnavailable.
func New(opts Options) (http.Handler, error) {
	var handler http.Handler
	if opts.DevURL != "" {
		target, err := url.Parse(opts.DevURL)
		if err != nil {
			return nil, fmt.Errorf("parsing portal dev URL: %w", err)
		}
		// Paths are forwarded unchanged: Vite is configured with the same
		// base, so it already expects PathPrefix.
		handler = &httputil.ReverseProxy{
			Rewrite: func(r *httputil.ProxyRequest) {
				r.Out.URL.Scheme = target.Scheme
				r.Out.URL.Host = target.Host
				r.Out.Host = target.Host
				if r.In.ContentLength == 0 {
					r.Out.Body = http.NoBody
				}
			},
		}
	} else {
		dist, err := embeddedDist()
		switch {
		case err == nil:
			handler = spaHandler(dist)
		case opts.AddonUI == nil && opts.OrganizationAddons == nil:
			return nil, err
		default:
			reason := err.Error()
			handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, reason, http.StatusServiceUnavailable)
			})
		}
	}
	if opts.AddonUI != nil {
		console, addons := handler, addonsHandler(opts.AddonUI)
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, AddonsPrefix) {
				addons.ServeHTTP(w, r)
				return
			}
			console.ServeHTTP(w, r)
		})
	}
	// The prefix is the hub's whether or not the platform allows
	// organizations' add-ons: the console's router never sees it.
	console, organizationAddons := handler, http.NotFoundHandler()
	if opts.OrganizationAddons != nil {
		organizationAddons = opts.OrganizationAddons.handler()
	}
	handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, OrganizationAddonsPrefix) {
			organizationAddons.ServeHTTP(w, r)
			return
		}
		console.ServeHTTP(w, r)
	})
	// The MCP App proxy document has a policy of its own (mcpapp.go).
	return withMCPAppSandbox(WithSecurityHeaders(handler, opts.FrameSources...)), nil
}

// spaHandler serves the built console from dist: a request for an existing
// file gets that file, anything else gets index.html so the client-side
// router handles it.
func spaHandler(dist fs.FS) http.Handler {
	files := http.StripPrefix(PathPrefix, http.FileServer(http.FS(dist)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, PathPrefix), "/")
		if name != "" {
			if f, err := dist.Open(name); err == nil {
				_ = f.Close()
				files.ServeHTTP(w, r)
				return
			}
		}
		// Served without a redirect, so the bare prefix and deep links both
		// land on the application.
		index := r.Clone(r.Context())
		index.URL.Path = PathPrefix + "/"
		files.ServeHTTP(w, index)
	})
}
