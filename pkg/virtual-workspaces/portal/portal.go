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

// Package portal serves the web console at the root of the hub's own public
// address, either from the build embedded in the binary or by proxying a
// Vite dev server. The console calls kcp's API on another origin
// (Options.APIURL); what it loads from its own origin is here: its files,
// the add-ons' micro-frontends and the MCP App sandbox.
package portal

import (
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/util/ratelimit"
)

// Options configures the console.
type Options struct {
	// DevURL, when set, proxies the console to a Vite dev server (hot reload,
	// no rebuild) instead of serving the embedded build.
	DevURL string
	// APIURL is kcp's public address, the one origin besides its own the
	// console's policy lets it connect to.
	APIURL string
	// FrameSources are additional CSP frame-src source expressions.
	FrameSources []string
	// AddonUI resolves where a core add-on serves its micro-frontend. Unset,
	// the console loads none.
	AddonUI AddonUI
	// OrganizationAddons serves organizations' own add-ons'
	// micro-frontends, to the holders of a grant (orgaddons.go). Unset, it
	// serves none: the platform does not allow them.
	OrganizationAddons *OrganizationAddons
	// PublicHandlerUI resolves where an organization's add-on serves its
	// public UI handlers under PublicHandlersPrefix
	// (/public/<org>/<addon>/<handler>). When unset and OrganizationAddons is
	// configured, OrganizationAddons' resolver is used.
	PublicHandlerUI OrganizationAddonUI
	// ShareTokenLimiter, when set, rate-limits requests to /addons/<name>/*
	// carrying X-Railgrid-Share-Token by client IP, and serves as the fallback
	// limiter for PublicHandlerLimiter when unset.
	ShareTokenLimiter func(ip string) bool
	// PublicHandlerLimiter, when set, rate-limits requests to /public/* and
	// POST requests to /addons/* by a key scoped to (clientIP, org/addon) once
	// the target has been resolved. Falls back to ShareTokenLimiter when unset.
	PublicHandlerLimiter func(key string) bool
	// PublicLookupLimiter, when set, rate-limits uncached/unknown target
	// lookups on /public/* and POST /addons/* strictly by client IP before
	// invoking resolvers, preventing random org/add-on name rotation from
	// flooding kcp or churning PublicHandlerLimiter. When unset and
	// PublicHandlerLimiter (or fallback) is active, defaults to 10 req/s
	// (burst 60) per IP.
	PublicLookupLimiter func(ip string) bool
	// ClientIP resolves the caller's IP for rate limiters.
	ClientIP func(*http.Request) string
}

// New returns the handler serving the console. It answers every path it is
// given, the caller mounts it at the root behind everything else the hub
// serves there. Without DevURL the binary must be built with
// -tags portal_embed for the console itself; without either it serves the
// add-ons' micro-frontends alone, which do not depend on the console's
// build, and answers anything else with ServiceUnavailable.
func New(opts Options) (http.Handler, error) {
	publicUI := opts.PublicHandlerUI
	if publicUI == nil && opts.OrganizationAddons != nil {
		publicUI = opts.OrganizationAddons.resolver()
	}
	publicLimiter := opts.PublicHandlerLimiter
	if publicLimiter == nil {
		publicLimiter = opts.ShareTokenLimiter
	}
	publicLookupLimiter := opts.PublicLookupLimiter
	if publicLookupLimiter == nil && publicLimiter != nil {
		publicLookupLimiter = ratelimit.NewIPRateLimiter(time.Second/10, 60).Allow
	}

	var handler http.Handler
	if opts.DevURL != "" {
		target, err := url.Parse(opts.DevURL)
		if err != nil {
			return nil, fmt.Errorf("parsing portal dev URL: %w", err)
		}
		// Paths are forwarded unchanged: Vite serves from the root too.
		handler = &httputil.ReverseProxy{
			Rewrite: func(r *httputil.ProxyRequest) {
				r.Out.URL.Scheme = target.Scheme
				r.Out.URL.Host = target.Host
				r.Out.Host = target.Host
				if r.In.ContentLength == 0 {
					r.Out.Body = http.NoBody
				}
			},
			ModifyResponse: func(resp *http.Response) error {
				if resp.Request != nil && isPublicSharePath(resp.Request.URL.Path) {
					resp.Header.Del("Cache-Control")
				}
				return nil
			},
		}
	} else {
		dist, err := embeddedDist()
		switch {
		case err == nil:
			handler = spaHandler(dist)
		case opts.AddonUI == nil && opts.OrganizationAddons == nil && publicUI == nil:
			return nil, err
		default:
			reason := err.Error()
			handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, reason, http.StatusServiceUnavailable)
			})
		}
	}
	if opts.AddonUI != nil {
		next, addons := handler, addonsHandler(opts.AddonUI, opts.ShareTokenLimiter, publicLookupLimiter, publicLimiter, opts.ClientIP)
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, AddonsPrefix) {
				addons.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	// The /public/ prefix is the hub's whether or not a resolver is configured:
	// the console's router never sees it.
	nextForPublic, publicHandlers := handler, http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stampPublicResponseHeaders(w.Header())
		http.NotFound(w, r)
	}))
	if publicUI != nil {
		publicHandlers = publicHandlersHandler(publicUI, publicLookupLimiter, publicLimiter, opts.ClientIP)
	}
	handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, PublicHandlersPrefix) {
			publicHandlers.ServeHTTP(w, r)
			return
		}
		nextForPublic.ServeHTTP(w, r)
	})
	// The prefix is the hub's whether or not the platform allows
	// organizations' add-ons: the console's router never sees it.
	nextForOrg, organizationAddons := handler, http.NotFoundHandler()
	if opts.OrganizationAddons != nil {
		organizationAddons = opts.OrganizationAddons.handler()
	}
	handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, OrganizationAddonsPrefix) {
			organizationAddons.ServeHTTP(w, r)
			return
		}
		nextForOrg.ServeHTTP(w, r)
	})
	// The MCP App proxy document has a policy of its own (mcpapp.go).
	return withMCPAppSandbox(WithSecurityHeaders(handler, opts.APIURL, opts.FrameSources...)), nil
}

// spaHandler serves the built console from dist: a request for an existing
// file gets that file, anything else gets index.html so the client-side
// router handles it.
func spaHandler(dist fs.FS) http.Handler {
	files := http.FileServer(http.FS(dist))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name != "" {
			if f, err := dist.Open(name); err == nil {
				_ = f.Close()
				files.ServeHTTP(w, r)
				return
			}
		}
		// Served without a redirect, so the bare address and deep links
		// both land on the application.
		index := r.Clone(r.Context())
		index.URL.Path = "/"
		files.ServeHTTP(w, index)
	})
}
