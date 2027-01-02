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
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"sync/atomic"
	"time"

	utilcache "k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/util/ratelimit"
)

// AddonsPrefix is where the console loads the core add-ons'
// micro-frontends from: AddonsPrefix + "<add-on>/main.js". An
// organization's own add-on is served elsewhere, to a grant
// (OrganizationAddonsPrefix). It is part of the console's own origin
// and path, so the console's Content-Security-Policy ('self') covers it and
// no other address ever has to be allowed to run script there.
const AddonsPrefix = "/addons/"

// PublicHandlersPrefix is where organization add-ons serve public capability
// handlers (such as share-token APIs, intake form submissions, and webhooks):
//
//	PublicHandlersPrefix + "<organization>/<add-on>/<handler>"
//
// main.js and JavaScript assets are never served here: organization add-on
// scripts are served exclusively through OrganizationAddonsPrefix with
// signed SRI/digest grants.
const PublicHandlersPrefix = "/public/"

// ShareTokenHeader carries an opaque public-share capability token from a
// public viewer page to an add-on's ui handler without exposing the token in
// request URLs or reverse-proxy access logs.
const ShareTokenHeader = "X-Railgrid-Share-Token"

const (
	// maxErrorInspectBytes bounds how much of an upstream 4xx response body is
	// inspected to detect raw Kubernetes/kcp Status JSON.
	maxErrorInspectBytes int64 = 64 << 10
)

func publicRateLimitKey(ip, scope string) string {
	return ip + "|" + scope
}

// AddonUIFiles is where an add-on's micro-frontend is read from: each file
// is URL joined with its name, read with Transport. For an add-on it is the
// "ui" resource of its export in kcp, read as the hub.
type AddonUIFiles struct {
	URL       *url.URL
	Transport http.RoundTripper
}

// AddonUI says where an add-on's micro-frontend is read from: nil for a name
// that is no add-on with a UI the console may load.
type AddonUI func(ctx context.Context, name string) (*AddonUIFiles, error)

// addonUITTL is how long where an add-on's files are is remembered: every
// file of a bundle is a request, and each would otherwise be a read in kcp.
const addonUITTL = 30 * time.Second

type uiProxyPolicy struct {
	publicRoute   bool
	isPost        bool
	hasShareToken bool
	clientIP      string
}

type trackingBody struct {
	io.ReadCloser
	exceeded atomic.Bool
}

func (b *trackingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		b.exceeded.Store(true)
	}
	return n, err
}

func resolveClientIP(r *http.Request, clientIP func(*http.Request) string) string {
	if clientIP != nil {
		return clientIP(r)
	}
	return ratelimit.ClientIP(r, nil)
}

func stampPublicResponseHeaders(h http.Header) {
	h.Set("Cache-Control", "no-store")
	h.Set("X-Robots-Tag", "noindex, nofollow")
}

func isScriptFileName(name string) bool {
	if strings.EqualFold(name, addonScript) {
		return true
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".js", ".mjs", ".cjs":
		return true
	default:
		return false
	}
}

func isStaticAssetName(name string) bool {
	if isScriptFileName(name) {
		return true
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".css", ".map", ".svg", ".png", ".jpg", ".jpeg", ".gif", ".webp",
		".ico", ".woff", ".woff2", ".ttf", ".otf", ".wasm", ".html", ".htm",
		".json", ".txt", ".xml":
		return true
	default:
		return false
	}
}

// isDeniedPublicForwardHeader reports whether an incoming header must NEVER be
// forwarded from the browser/caller to an add-on on /public/ or POST /addons/.
// All other headers (including webhook signature and delivery headers such as
// Stripe-Signature, X-Hub-Signature-256, X-Slack-Signature, Svix-*,
// X-GitHub-Event, Idempotency-Key, Content-Type, and X-Railgrid-Share-Token)
// are forwarded cleanly.
func isDeniedPublicForwardHeader(name string, connectionTokens map[string]bool) bool {
	canonical := http.CanonicalHeaderKey(name)
	if connectionTokens[strings.ToLower(name)] {
		return true
	}
	if canonical == http.CanonicalHeaderKey(ShareTokenHeader) {
		return false
	}
	if strings.HasPrefix(canonical, "X-Remote-") ||
		strings.HasPrefix(canonical, "Impersonate-") ||
		strings.HasPrefix(canonical, "X-Forwarded-") ||
		strings.HasPrefix(canonical, "X-Kcp-") ||
		strings.HasPrefix(canonical, "X-Kubernetes-") ||
		strings.HasPrefix(canonical, "X-Railgrid-") {
		return true
	}
	switch canonical {
	case "Cookie", "Authorization", "Proxy-Authorization", "Www-Authenticate", "Proxy-Authenticate",
		"Host", "Content-Length", "Transfer-Encoding", "Connection", "Keep-Alive",
		"Proxy-Connection", "Te", "Trailer", "Upgrade", "Expect",
		"Forwarded", "X-Real-Ip", "True-Client-Ip", "Cf-Connecting-Ip", "X-Client-Ip",
		"Accept-Encoding", "If-None-Match", "If-Modified-Since", "If-Match", "If-Unmodified-Since", "If-Range", "Range":
		return true
	default:
		return false
	}
}

func connectionHeaderTokens(h http.Header) map[string]bool {
	values := h.Values("Connection")
	if len(values) == 0 {
		return nil
	}
	tokens := make(map[string]bool)
	for _, raw := range values {
		for _, tok := range strings.Split(raw, ",") {
			if trimmed := strings.ToLower(strings.TrimSpace(tok)); trimmed != "" {
				tokens[trimmed] = true
			}
		}
	}
	return tokens
}

func hasJavaScriptContentType(h http.Header) bool {
	for _, ct := range h.Values("Content-Type") {
		if isJavaScriptContentType(ct) {
			return true
		}
	}
	return false
}

func isJavaScriptContentType(ct string) bool {
	if ct == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil {
		mediaType = strings.TrimSpace(strings.SplitN(ct, ";", 2)[0])
	}
	switch strings.ToLower(mediaType) {
	case "text/javascript", "application/javascript", "application/x-javascript",
		"text/ecmascript", "application/ecmascript", "text/jscript":
		return true
	default:
		return false
	}
}

func isPreservedAddonErrorStatus(code int) bool {
	switch code {
	case http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusNotFound,
		http.StatusMethodNotAllowed,
		http.StatusRequestEntityTooLarge,
		http.StatusUnprocessableEntity,
		http.StatusTooManyRequests:
		return true
	default:
		return false
	}
}

func isKubeStatusJSON(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var probe struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		return false
	}
	return probe.Kind == "Status"
}

// isKubeStatusResponse inspects a bounded prefix of resp.Body to detect
// Kubernetes/kcp Status JSON payloads. It handles gzip-encoded responses up to
// limit bytes and fails closed on unreadable, oversized-when-decompressed, or
// unsupported Content-Encoding values so compressed Status JSON can never
// bypass sanitization.
func isKubeStatusResponse(resp *http.Response, limit int64) (bool, error) {
	prefix, complete, err := inspectResponsePrefix(resp, limit)
	if err != nil {
		return false, err
	}
	var encoding string
	for _, raw := range resp.Header.Values("Content-Encoding") {
		for _, part := range strings.Split(raw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if encoding != "" {
				// Multiple or stacked encodings: fail closed.
				return true, nil
			}
			encoding = part
		}
	}
	switch {
	case encoding == "" || strings.EqualFold(encoding, "identity"):
		if !complete {
			return true, nil
		}
		return isKubeStatusJSON(prefix), nil
	case strings.EqualFold(encoding, "gzip"):
		if !complete {
			return true, nil
		}
		zr, err := gzip.NewReader(bytes.NewReader(prefix))
		if err != nil {
			return true, nil
		}
		defer func() { _ = zr.Close() }()
		decoded, err := io.ReadAll(io.LimitReader(zr, limit+1))
		if err != nil || int64(len(decoded)) > limit {
			return true, nil
		}
		return isKubeStatusJSON(decoded), nil
	default:
		return true, nil
	}
}

func inspectResponsePrefix(resp *http.Response, limit int64) ([]byte, bool, error) {
	prefix, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(prefix)) <= limit {
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(prefix))
		return prefix, true, nil
	}
	orig := resp.Body
	resp.Body = struct {
		io.Reader
		io.Closer
	}{
		Reader: io.MultiReader(bytes.NewReader(prefix), orig),
		Closer: orig,
	}
	return prefix, false, nil
}

// addonsHandler serves AddonsPrefix: the static files of each add-on's
// micro-frontend and dynamic UI handlers, read from kcp. The files are public,
// like the console's own, so browser credentials never go upstream: requests
// are made as the hub.
func addonsHandler(resolve AddonUI, shareLimiter, lookupLimiter, publicLimiter func(string) bool, clientIP func(*http.Request) string) http.Handler {
	type target struct {
		files *AddonUIFiles
	}
	known := utilcache.NewLRUExpireCache(256)
	lookup := func(ctx context.Context, name string) (*AddonUIFiles, error) {
		if cached, ok := known.Get(name); ok {
			return cached.(target).files, nil
		}
		files, err := resolve(ctx, name)
		if err != nil {
			return nil, err
		}
		known.Add(name, target{files: files}, addonUITTL)
		return files, nil
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost {
			w.Header().Set("Allow", "GET, HEAD, POST")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		isPost := r.Method == http.MethodPost
		hasShareToken := r.Header.Get(ShareTokenHeader) != ""
		name, file, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, AddonsPrefix), "/")
		// The file is one object of the add-on's ui resource, named by one
		// path segment, and nothing else the add-on serves.
		if r.URL.RawPath != "" || len(validation.IsDNS1123Label(name)) > 0 || !virtualworkspace.ValidPathSegment(file) {
			if isPost || hasShareToken {
				stampPublicResponseHeaders(w.Header())
			}
			http.NotFound(w, r)
			return
		}
		if isPost && isStaticAssetName(file) {
			w.Header().Set("Allow", "GET, HEAD")
			stampPublicResponseHeaders(w.Header())
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		resolvedIP := resolveClientIP(r, clientIP)
		if isPost {
			if r.ContentLength > virtualworkspace.MaxUIRouteBodyBytes {
				stampPublicResponseHeaders(w.Header())
				http.Error(w, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
				return
			}
			var upstream *AddonUIFiles
			if cached, ok := known.Get(name); ok {
				upstream = cached.(target).files
				if upstream == nil {
					stampPublicResponseHeaders(w.Header())
					if lookupLimiter != nil && !lookupLimiter(resolvedIP) {
						w.Header().Set("Retry-After", "1")
						http.Error(w, "too many requests", http.StatusTooManyRequests)
						return
					}
					http.NotFound(w, r)
					return
				}
			} else {
				if lookupLimiter != nil && !lookupLimiter(resolvedIP) {
					stampPublicResponseHeaders(w.Header())
					w.Header().Set("Retry-After", "1")
					http.Error(w, "too many requests", http.StatusTooManyRequests)
					return
				}
				var err error
				upstream, err = resolve(r.Context(), name)
				if err != nil {
					stampPublicResponseHeaders(w.Header())
					klog.FromContext(r.Context()).Error(err, "Resolving an add-on's UI", "addon", name)
					http.Error(w, "the add-on's UI is unavailable", http.StatusBadGateway)
					return
				}
				known.Add(name, target{files: upstream}, addonUITTL)
				if upstream == nil {
					stampPublicResponseHeaders(w.Header())
					http.NotFound(w, r)
					return
				}
			}
			limiter := publicLimiter
			if limiter == nil {
				limiter = shareLimiter
			}
			if limiter != nil && !limiter(publicRateLimitKey(resolvedIP, "addon/"+name)) {
				stampPublicResponseHeaders(w.Header())
				w.Header().Set("Retry-After", "1")
				http.Error(w, "too many requests", http.StatusTooManyRequests)
				return
			}
			serveUIProxy(w, r, upstream, file, name, uiProxyPolicy{
				isPost:        true,
				hasShareToken: hasShareToken,
				clientIP:      resolvedIP,
			})
			return
		}
		if shareLimiter != nil && hasShareToken {
			if !shareLimiter(resolvedIP) {
				stampPublicResponseHeaders(w.Header())
				w.Header().Set("Retry-After", "1")
				http.Error(w, "too many requests", http.StatusTooManyRequests)
				return
			}
		}
		upstream, err := lookup(r.Context(), name)
		if err != nil {
			if hasShareToken {
				stampPublicResponseHeaders(w.Header())
			}
			klog.FromContext(r.Context()).Error(err, "Resolving an add-on's UI", "addon", name)
			http.Error(w, "the add-on's UI is unavailable", http.StatusBadGateway)
			return
		}
		if upstream == nil {
			if hasShareToken {
				stampPublicResponseHeaders(w.Header())
			}
			http.NotFound(w, r)
			return
		}
		serveUIProxy(w, r, upstream, file, name, uiProxyPolicy{
			isPost:        false,
			hasShareToken: hasShareToken,
			clientIP:      resolvedIP,
		})
	})
}

// publicHandlersHandler serves PublicHandlersPrefix:
// /public/<organization>/<add-on>/<handler>.
// It allows GET, HEAD, and POST for org-scoped capability handlers while
// refusing main.js and JavaScript assets so organization script approval
// (OrganizationAddonsPrefix) can never be bypassed.
func publicHandlersHandler(resolve OrganizationAddonUI, lookupLimiter, limiter func(string) bool, clientIP func(*http.Request) string) http.Handler {
	type target struct {
		files *AddonUIFiles
	}
	known := utilcache.NewLRUExpireCache(256)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost {
			w.Header().Set("Allow", "GET, HEAD, POST")
			stampPublicResponseHeaders(w.Header())
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.URL.RawPath != "" {
			stampPublicResponseHeaders(w.Header())
			http.NotFound(w, r)
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, PublicHandlersPrefix), "/")
		if len(parts) != 3 {
			stampPublicResponseHeaders(w.Header())
			http.NotFound(w, r)
			return
		}
		org, addonName, handlerName := parts[0], parts[1], parts[2]
		if len(validation.IsDNS1123Label(org)) > 0 || len(validation.IsDNS1123Label(addonName)) > 0 ||
			!virtualworkspace.ValidPathSegment(handlerName) || isStaticAssetName(handlerName) {
			stampPublicResponseHeaders(w.Header())
			http.NotFound(w, r)
			return
		}
		isPost := r.Method == http.MethodPost
		if isPost && r.ContentLength > virtualworkspace.MaxUIRouteBodyBytes {
			stampPublicResponseHeaders(w.Header())
			http.Error(w, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
			return
		}
		resolvedIP := resolveClientIP(r, clientIP)
		cacheKey := org + "/" + addonName
		var upstream *AddonUIFiles
		if cached, ok := known.Get(cacheKey); ok {
			upstream = cached.(target).files
			if upstream == nil {
				stampPublicResponseHeaders(w.Header())
				if lookupLimiter != nil && !lookupLimiter(resolvedIP) {
					w.Header().Set("Retry-After", "1")
					http.Error(w, "too many requests", http.StatusTooManyRequests)
					return
				}
				http.NotFound(w, r)
				return
			}
		} else {
			if lookupLimiter != nil && !lookupLimiter(resolvedIP) {
				stampPublicResponseHeaders(w.Header())
				w.Header().Set("Retry-After", "1")
				http.Error(w, "too many requests", http.StatusTooManyRequests)
				return
			}
			var err error
			upstream, err = resolve(r.Context(), org, addonName)
			if err != nil {
				stampPublicResponseHeaders(w.Header())
				klog.FromContext(r.Context()).Error(err, "Resolving an organization add-on's public handler", "organization", org, "addon", addonName)
				http.Error(w, "the add-on's UI is unavailable", http.StatusBadGateway)
				return
			}
			known.Add(cacheKey, target{files: upstream}, addonUITTL)
			if upstream == nil {
				stampPublicResponseHeaders(w.Header())
				http.NotFound(w, r)
				return
			}
		}
		if limiter != nil && !limiter(publicRateLimitKey(resolvedIP, "public/"+org+"/"+addonName)) {
			stampPublicResponseHeaders(w.Header())
			w.Header().Set("Retry-After", "1")
			http.Error(w, "too many requests", http.StatusTooManyRequests)
			return
		}
		serveUIProxy(w, r, upstream, handlerName, cacheKey, uiProxyPolicy{
			publicRoute:   true,
			isPost:        isPost,
			hasShareToken: r.Header.Get(ShareTokenHeader) != "",
			clientIP:      resolvedIP,
		})
	})
}

func serveUIProxy(w http.ResponseWriter, r *http.Request, upstream *AddonUIFiles, objectName, targetLabel string, policy uiProxyPolicy) {
	forceNoStore := policy.publicRoute || policy.isPost
	var bodyTracker *trackingBody
	if policy.isPost && r.Body != nil && r.ContentLength != 0 {
		bodyTracker = &trackingBody{ReadCloser: http.MaxBytesReader(w, r.Body, virtualworkspace.MaxUIRouteBodyBytes)}
		r = r.Clone(r.Context())
		r.Body = bodyTracker
	}

	proxy := &httputil.ReverseProxy{
		Transport: upstream.Transport,
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL = upstream.URL.JoinPath(objectName)
			// Dynamic handlers read their query string (e.g. OAuth state/code).
			p.Out.URL.RawQuery = p.In.URL.RawQuery
			p.Out.Host = upstream.URL.Host
			if p.In.Method == http.MethodGet || p.In.Method == http.MethodHead || p.In.ContentLength == 0 {
				p.Out.Body = http.NoBody
				p.Out.ContentLength = 0
			}
			// Header forwarding contract:
			// - For /public/ and POST /addons/ dynamic routes, forward all
			//   non-sensitive request headers (preserving webhook signature,
			//   delivery, and idempotency headers such as Stripe-Signature,
			//   X-Hub-Signature-256, X-Slack-Signature, Svix-*, X-GitHub-Event,
			//   Idempotency-Key, Content-Type, and X-Railgrid-Share-Token)
			//   while strictly denying Cookie, Authorization, Proxy-Authorization,
			//   X-Remote-*, Impersonate-*, X-Forwarded-*, X-Kcp-*, X-Kubernetes-*,
			//   all X-Railgrid-* except X-Railgrid-Share-Token, X-Real-IP,
			//   Forwarded, Host, hop-by-hop headers, Accept-Encoding, and
			//   cache/range validators.
			// - For GET/HEAD /addons/ static assets and legacy handlers, keep
			//   the strict allowlist (including Accept-Encoding and cache/range
			//   validators for main.js).
			// - Always stamp hub-resolved X-Railgrid-Client-IP (when valid) so
			//   core add-on GET/HEAD PublicRoutes also get per-IP rate-limit
			//   isolation over kcp mTLS.
			p.Out.Header = http.Header{}
			if forceNoStore {
				connTokens := connectionHeaderTokens(p.In.Header)
				for name, values := range p.In.Header {
					if isDeniedPublicForwardHeader(name, connTokens) {
						continue
					}
					for _, value := range values {
						p.Out.Header.Add(name, value)
					}
				}
				if policy.publicRoute {
					p.Out.Header.Set(virtualworkspace.PublicRouteHeader, "true")
				}
			} else {
				for _, header := range []string{"Accept", "Accept-Encoding", "If-None-Match", "If-Modified-Since", "Range", "Content-Type", ShareTokenHeader} {
					if value := p.In.Header.Get(header); value != "" {
						p.Out.Header.Set(header, value)
					}
				}
			}
			if addr, err := netip.ParseAddr(strings.TrimSpace(policy.clientIP)); err == nil {
				p.Out.Header.Set(virtualworkspace.ClientIPHeader, addr.Unmap().String())
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			// Let WithSecurityHeaders own these headers so ReverseProxy does
			// not duplicate upstream values onto the response.
			resp.Header.Del("X-Content-Type-Options")
			resp.Header.Del("Content-Security-Policy")
			resp.Header.Del("Referrer-Policy")

			// Never serve JavaScript responses from /public/.
			if policy.publicRoute && hasJavaScriptContentType(resp.Header) {
				rewriteSanitizedError(resp, http.StatusNotFound, policy, true)
				return nil
			}

			// A redirect the add-on answers (such as an OAuth start) goes to
			// the browser as it is, with public cache/robots hardening applied.
			if resp.StatusCode == http.StatusFound || resp.StatusCode == http.StatusSeeOther {
				applySuccessCacheHeaders(resp, policy, false)
				return nil
			}

			isSuccess := resp.StatusCode == http.StatusOK ||
				resp.StatusCode == http.StatusNotModified ||
				resp.StatusCode == http.StatusPartialContent ||
				((policy.publicRoute || policy.isPost) && (resp.StatusCode == http.StatusCreated ||
					resp.StatusCode == http.StatusAccepted ||
					resp.StatusCode == http.StatusNoContent))
			if isSuccess {
				applySuccessCacheHeaders(resp, policy, true)
				return nil
			}

			// Preserve genuine add-on error status codes for POST and /public/
			// handlers (plus 405 on GET to POST-only handlers and 429 on
			// rate-limited GET PublicRoutes) without leaking raw Kubernetes/kcp
			// Status JSON.
			if isPreservedAddonErrorStatus(resp.StatusCode) && (policy.publicRoute || policy.isPost ||
				resp.StatusCode == http.StatusMethodNotAllowed ||
				resp.StatusCode == http.StatusTooManyRequests) {
				isStatus, err := isKubeStatusResponse(resp, maxErrorInspectBytes)
				if err != nil {
					return err
				}
				if !isStatus {
					if forceNoStore {
						stampPublicResponseHeaders(resp.Header)
					} else {
						if !hasCacheDirective(resp.Header.Values("Cache-Control"), "no-store") {
							resp.Header.Set("Cache-Control", "no-store")
						}
						if resp.Header.Get("X-Robots-Tag") == "" {
							resp.Header.Set("X-Robots-Tag", "noindex, nofollow")
						}
					}
					return nil
				}
			}

			// What kcp says about anything else (a Status JSON, 5xx, or
			// non-allowlisted 4xx) is never exposed to the browser.
			status := http.StatusNotFound
			switch {
			case resp.StatusCode == http.StatusMethodNotAllowed:
				status = http.StatusMethodNotAllowed
			case resp.StatusCode == http.StatusRequestEntityTooLarge:
				status = http.StatusRequestEntityTooLarge
			case resp.StatusCode == http.StatusTooManyRequests:
				status = http.StatusTooManyRequests
			case resp.StatusCode == http.StatusServiceUnavailable:
				status = http.StatusServiceUnavailable
			case resp.StatusCode >= http.StatusInternalServerError:
				status = http.StatusBadGateway
			}
			rewriteSanitizedError(resp, status, policy, forceNoStore)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			var maxErr *http.MaxBytesError
			if (bodyTracker != nil && bodyTracker.exceeded.Load()) || errors.As(err, &maxErr) {
				stampPublicResponseHeaders(w.Header())
				http.Error(w, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
				return
			}
			if forceNoStore || policy.hasShareToken {
				stampPublicResponseHeaders(w.Header())
			}
			klog.FromContext(r.Context()).Error(err, "Fetching an add-on's UI", "addon", targetLabel)
			http.Error(w, "the add-on's UI is unavailable", http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r)
}

func applySuccessCacheHeaders(resp *http.Response, policy uiProxyPolicy, defaultNoCache bool) {
	if policy.publicRoute || policy.isPost {
		stampPublicResponseHeaders(resp.Header)
		return
	}
	if policy.hasShareToken {
		if !hasCacheDirective(resp.Header.Values("Cache-Control"), "no-store") {
			resp.Header.Set("Cache-Control", "no-store")
		}
		if resp.Header.Get("X-Robots-Tag") == "" {
			resp.Header.Set("X-Robots-Tag", "noindex, nofollow")
		}
		return
	}
	if defaultNoCache && !hasCacheDirective(resp.Header.Values("Cache-Control"), "no-store") {
		resp.Header.Set("Cache-Control", "no-cache")
	}
}

func rewriteSanitizedError(resp *http.Response, status int, policy uiProxyPolicy, forceNoStore bool) {
	prevCache := resp.Header.Values("Cache-Control")
	prevRobots := resp.Header.Get("X-Robots-Tag")
	prevRetryAfter := resp.Header.Get("Retry-After")
	prevAllow := resp.Header.Get("Allow")
	_ = resp.Body.Close()
	resp.StatusCode = status
	resp.Status = http.StatusText(status)
	resp.Header = http.Header{"Content-Type": {"text/plain; charset=utf-8"}}
	if forceNoStore {
		stampPublicResponseHeaders(resp.Header)
	} else {
		if policy.hasShareToken || hasCacheDirective(prevCache, "no-store") {
			resp.Header.Set("Cache-Control", "no-store")
		}
		if prevRobots != "" {
			resp.Header.Set("X-Robots-Tag", prevRobots)
		} else if policy.hasShareToken {
			resp.Header.Set("X-Robots-Tag", "noindex, nofollow")
		}
	}
	if (status == http.StatusServiceUnavailable || status == http.StatusTooManyRequests) && prevRetryAfter != "" {
		resp.Header.Set("Retry-After", prevRetryAfter)
	}
	if status == http.StatusMethodNotAllowed && prevAllow != "" {
		resp.Header.Set("Allow", prevAllow)
	}
	resp.Body = io.NopCloser(strings.NewReader(http.StatusText(status) + "\n"))
	resp.ContentLength = -1
}

func hasCacheDirective(values []string, directive string) bool {
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), directive) {
				return true
			}
		}
	}
	return false
}
