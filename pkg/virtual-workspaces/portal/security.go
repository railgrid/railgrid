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

package portal

import (
	"net/http"
	"net/url"
	"path"
	"strings"
)

const shareDataCSP = "default-src 'none'; frame-ancestors 'none'"

func isPublicSharePath(rawPath string) bool {
	cleanedPath := strings.ToLower(path.Clean("/" + rawPath))
	return cleanedPath == "/s" || strings.HasPrefix(cleanedPath, "/s/") ||
		cleanedPath == "/join" || strings.HasPrefix(cleanedPath, "/join/")
}

func isPublicHandlerPath(rawPath string) bool {
	cleanedPath := strings.ToLower(path.Clean("/" + rawPath))
	return cleanedPath == "/public" || strings.HasPrefix(cleanedPath, PublicHandlersPrefix)
}

func isShareTokenAddonRequest(r *http.Request) bool {
	if isPublicHandlerPath(r.URL.Path) {
		return true
	}
	return strings.HasPrefix(r.URL.Path, AddonsPrefix) &&
		(r.Header.Get(ShareTokenHeader) != "" || r.Method == http.MethodPost)
}

// WithSecurityHeaders sets the console's Content-Security-Policy and related
// headers. There is no 'unsafe-inline' for scripts: the console ships no
// inline script (the theme pre-paint bootstrap is a static file), so an
// injected inline handler or <script> is refused by the browser. frame-src
// lists 'self', kcp's API origin and the optional configured sources;
// connect-src 'self' plus kcp's API at apiURL, over HTTPS and WebSocket, the
// one other origin the console talks to.
//
// The API origin is in frame-src because a private app preview's access gate
// sends its frame through the hub's authorize route, which is served on the
// API host: without it the browser blocks that hop and the preview never
// loads.
//
// Applied to both the embedded build and the dev-server proxy so the dev
// experience matches production.
func WithSecurityHeaders(next http.Handler, apiURL string, frameSources ...string) http.Handler {
	connectSources := apiConnectSources(apiURL)
	if len(connectSources) > 0 {
		frameSources = append([]string{connectSources[0]}, frameSources...)
	}
	csp := portalContentSecurityPolicy(connectSources, frameSources)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if isShareTokenAddonRequest(r) {
			w.Header().Set("Content-Security-Policy", shareDataCSP)
			w.Header().Set("Referrer-Policy", "no-referrer")
		} else {
			w.Header().Set("Content-Security-Policy", csp)
			if isPublicSharePath(r.URL.Path) {
				w.Header().Set("Referrer-Policy", "no-referrer")
				w.Header().Set("X-Robots-Tag", "noindex, nofollow")
				w.Header().Set("Cache-Control", "no-store")
			} else {
				w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
			}
		}
		next.ServeHTTP(w, r)
	})
}

// portalContentSecurityPolicy renders the portal CSP. Keep the directive list
// in lockstep with the test asserting the exact header value: every change
// here is a security-relevant change to what the browser will execute.
//
// object-src, base-uri and frame-ancestors do not fall back to default-src:
// without them an injected <object>/<embed> could load a plugin document, an
// injected <base> could redirect every relative script and API URL in the
// document to another origin, and any site could frame the portal for
// clickjacking. None of the three has a legitimate use in the portal.
func portalContentSecurityPolicy(connectSources, frameSources []string) string {
	return "default-src 'self'; " +
		"frame-src " + strings.Join(portalFrameSources(frameSources), " ") + "; " +
		"img-src 'self' data: blob:; " +
		"script-src 'self'; " +
		"style-src 'self' 'unsafe-inline'; " +
		"connect-src " + strings.Join(append([]string{"'self'"}, connectSources...), " ") + "; " +
		"font-src 'self' data:; " +
		"object-src 'none'; " +
		"base-uri 'self'; " +
		"frame-ancestors 'self'"
}

// apiConnectSources are the connect-src entries for kcp's API at apiURL: its
// origin first, then the same host over WebSocket (a terminal, a watch).
// Nothing for an address that is not an absolute URL with a host.
func apiConnectSources(apiURL string) []string {
	u, err := url.Parse(strings.TrimSpace(apiURL))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil
	}
	ws := "wss"
	if u.Scheme == "http" {
		ws = "ws"
	}
	return []string{u.Scheme + "://" + u.Host, ws + "://" + u.Host}
}

func portalFrameSources(frameSources []string) []string {
	sources := []string{"'self'"}
	seen := map[string]struct{}{"'self'": {}}
	for _, sourceList := range frameSources {
		if strings.Contains(sourceList, ";") {
			continue
		}
		for _, source := range strings.FieldsFunc(sourceList, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
		}) {
			source = strings.TrimSpace(source)
			if source == "" {
				continue
			}
			if _, ok := seen[source]; ok {
				continue
			}
			sources = append(sources, source)
			seen[source] = struct{}{}
		}
	}
	return sources
}
