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
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
	"time"

	utilcache "k8s.io/apimachinery/pkg/util/cache"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/klog/v2"
)

// AddonsPrefix is where the console loads add-ons' micro-frontends from:
// AddonsPrefix + "<add-on>/main.js". It is part of the console's own origin
// and path, so the console's Content-Security-Policy ('self') covers it and
// no other address ever has to be allowed to run script there.
const AddonsPrefix = PathPrefix + "/addons/"

// AddonUI says where an add-on serves its micro-frontend. ok is false for a
// name that is no add-on with a UI the console may load.
type AddonUI func(ctx context.Context, name string) (address string, ok bool, err error)

// addonUITTL is how long an add-on's address is remembered: every file of a
// bundle is a request, and each would otherwise be a read in kcp.
const addonUITTL = 30 * time.Second

// addonsHandler serves AddonsPrefix: the static files of each add-on's
// micro-frontend, fetched from the add-on. The files are public, like the
// console's own, so nothing about the caller goes upstream.
func addonsHandler(resolve AddonUI) http.Handler {
	type target struct {
		url *url.URL
	}
	known := utilcache.NewLRUExpireCache(256)
	lookup := func(ctx context.Context, name string) (*url.URL, error) {
		if cached, ok := known.Get(name); ok {
			return cached.(target).url, nil
		}
		address, ok, err := resolve(ctx, name)
		if err != nil {
			return nil, err
		}
		var parsed *url.URL
		if ok {
			if parsed, err = url.Parse(address); err != nil || parsed.Host == "" {
				klog.FromContext(ctx).Info("Add-on names an unusable UI address", "addon", name, "url", address)
				parsed = nil
			}
		}
		known.Add(name, target{url: parsed}, addonUITTL)
		return parsed, nil
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name, file, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, AddonsPrefix), "/")
		// The file is one the add-on's server holds below its UI address, and
		// nothing else it serves.
		if len(validation.IsDNS1123Label(name)) > 0 || file == "" || path.Clean("/"+file) != "/"+file {
			http.NotFound(w, r)
			return
		}
		upstream, err := lookup(r.Context(), name)
		if err != nil {
			klog.FromContext(r.Context()).Error(err, "Resolving an add-on's UI", "addon", name)
			http.Error(w, "the add-on's UI is unavailable", http.StatusBadGateway)
			return
		}
		if upstream == nil {
			http.NotFound(w, r)
			return
		}
		proxy := &httputil.ReverseProxy{
			Rewrite: func(p *httputil.ProxyRequest) {
				p.Out.URL = upstream.JoinPath(file)
				p.Out.Host = upstream.Host
				p.Out.Header = http.Header{}
				for _, header := range []string{"Accept", "Accept-Encoding", "If-None-Match", "If-Modified-Since", "Range"} {
					if value := p.In.Header.Get(header); value != "" {
						p.Out.Header.Set(header, value)
					}
				}
			},
			ModifyResponse: func(resp *http.Response) error {
				// A rebuilt bundle keeps its name; the browser asks each time.
				resp.Header.Set("Cache-Control", "no-cache")
				resp.Header.Del("Set-Cookie")
				return nil
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				klog.FromContext(r.Context()).Error(err, "Fetching an add-on's UI", "addon", name)
				http.Error(w, "the add-on's UI is unavailable", http.StatusBadGateway)
			},
		}
		proxy.ServeHTTP(w, r)
	})
}
