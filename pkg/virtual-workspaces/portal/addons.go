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
	"context"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"time"

	utilcache "k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/util/ratelimit"
)

// AddonsPrefix is where the console loads the core add-ons'
// micro-frontends from: AddonsPrefix + "<add-on>/main.js". An
// organization's own add-on is served elsewhere, to a grant
// (OrganizationAddonsPrefix). It is part of the console's own origin
// and path, so the console's Content-Security-Policy ('self') covers it and
// no other address ever has to be allowed to run script there.
const AddonsPrefix = "/addons/"

// ShareTokenHeader carries an opaque public-share capability token from a
// public viewer page to an add-on's ui handler without exposing the token in
// request URLs or reverse-proxy access logs.
const ShareTokenHeader = "X-Railgrid-Share-Token"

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

// addonsHandler serves AddonsPrefix: the static files of each add-on's
// micro-frontend, read from kcp. The files are public, like the console's
// own, so nothing about the caller goes upstream: they are read as the hub.
func addonsHandler(resolve AddonUI, shareLimiter func(string) bool, clientIP func(*http.Request) string) http.Handler {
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
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name, file, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, AddonsPrefix), "/")
		// The file is one object of the add-on's ui resource, named by one
		// path segment, and nothing else the add-on serves.
		if len(validation.IsDNS1123Label(name)) > 0 || file == "" || strings.Contains(file, "/") || path.Clean("/"+file) != "/"+file {
			http.NotFound(w, r)
			return
		}
		hasShareToken := r.Header.Get(ShareTokenHeader) != ""
		if shareLimiter != nil && (hasShareToken || !strings.Contains(file, ".")) {
			ip := ""
			if clientIP != nil {
				ip = clientIP(r)
			} else {
				ip = ratelimit.ClientIP(r, nil)
			}
			if !shareLimiter(ip) {
				w.Header().Set("Cache-Control", "no-store")
				if hasShareToken {
					w.Header().Set("X-Robots-Tag", "noindex, nofollow")
				}
				w.Header().Set("Retry-After", "1")
				http.Error(w, "too many requests", http.StatusTooManyRequests)
				return
			}
		}
		upstream, err := lookup(r.Context(), name)
		if err != nil {
			if hasShareToken {
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("X-Robots-Tag", "noindex, nofollow")
			}
			klog.FromContext(r.Context()).Error(err, "Resolving an add-on's UI", "addon", name)
			http.Error(w, "the add-on's UI is unavailable", http.StatusBadGateway)
			return
		}
		if upstream == nil {
			if hasShareToken {
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("X-Robots-Tag", "noindex, nofollow")
			}
			http.NotFound(w, r)
			return
		}
		proxy := &httputil.ReverseProxy{
			Transport: upstream.Transport,
			Rewrite: func(p *httputil.ProxyRequest) {
				p.Out.URL = upstream.URL.JoinPath(file)
				// An object that is not a file reads its query (the GitHub
				// sign-in's state and code).
				p.Out.URL.RawQuery = p.In.URL.RawQuery
				p.Out.Host = upstream.URL.Host
				if p.In.ContentLength == 0 {
					p.Out.Body = http.NoBody
				}
				p.Out.Header = http.Header{}
				for _, header := range []string{"Accept", "Accept-Encoding", "If-None-Match", "If-Modified-Since", "Range", ShareTokenHeader} {
					if value := p.In.Header.Get(header); value != "" {
						p.Out.Header.Set(header, value)
					}
				}
			},
			ModifyResponse: func(resp *http.Response) error {
				resp.Header.Del("Set-Cookie")
				// A redirect the add-on answers (the GitHub sign-in's start)
				// goes to the browser as it is.
				if resp.StatusCode == http.StatusFound || resp.StatusCode == http.StatusSeeOther {
					return nil
				}
				// What kcp says about anything but a file (a Status) is not
				// the browser's to read.
				if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNotModified && resp.StatusCode != http.StatusPartialContent {
					status := http.StatusNotFound
					if resp.StatusCode == http.StatusServiceUnavailable {
						status = http.StatusServiceUnavailable
					} else if resp.StatusCode >= http.StatusInternalServerError {
						status = http.StatusBadGateway
					}
					prevCache := resp.Header.Values("Cache-Control")
					prevRobots := resp.Header.Get("X-Robots-Tag")
					prevRetryAfter := resp.Header.Get("Retry-After")
					_ = resp.Body.Close()
					resp.StatusCode = status
					resp.Status = http.StatusText(status)
					resp.Header = http.Header{"Content-Type": {"text/plain; charset=utf-8"}}
					if hasShareToken || hasCacheDirective(prevCache, "no-store") {
						resp.Header.Set("Cache-Control", "no-store")
					}
					if prevRobots != "" {
						resp.Header.Set("X-Robots-Tag", prevRobots)
					} else if hasShareToken {
						resp.Header.Set("X-Robots-Tag", "noindex, nofollow")
					}
					if status == http.StatusServiceUnavailable && prevRetryAfter != "" {
						resp.Header.Set("Retry-After", prevRetryAfter)
					}
					resp.Body = io.NopCloser(strings.NewReader(http.StatusText(status) + "\n"))
					resp.ContentLength = -1
					return nil
				}
				// Let WithSecurityHeaders own these headers so ReverseProxy does
				// not duplicate upstream values onto the response.
				resp.Header.Del("X-Content-Type-Options")
				resp.Header.Del("Content-Security-Policy")
				resp.Header.Del("Referrer-Policy")
				// A rebuilt bundle keeps its name; the browser asks each time.
				// An answer the add-on says not to store (the sign-in's
				// result) is not stored.
				if hasShareToken {
					if !hasCacheDirective(resp.Header.Values("Cache-Control"), "no-store") {
						resp.Header.Set("Cache-Control", "no-store")
					}
					if resp.Header.Get("X-Robots-Tag") == "" {
						resp.Header.Set("X-Robots-Tag", "noindex, nofollow")
					}
				} else if !hasCacheDirective(resp.Header.Values("Cache-Control"), "no-store") {
					resp.Header.Set("Cache-Control", "no-cache")
				}
				return nil
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				if hasShareToken {
					w.Header().Set("Cache-Control", "no-store")
					w.Header().Set("X-Robots-Tag", "noindex, nofollow")
				}
				klog.FromContext(r.Context()).Error(err, "Fetching an add-on's UI", "addon", name)
				http.Error(w, "the add-on's UI is unavailable", http.StatusBadGateway)
			},
		}
		proxy.ServeHTTP(w, r)
	})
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
