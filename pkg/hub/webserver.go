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

package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	genericapiserver "k8s.io/apiserver/pkg/server"
	genericoptions "k8s.io/apiserver/pkg/server/options"
)

// consoleConfigPath is where the console reads what it cannot know by
// itself: where kcp's API is, and which release the hub is.
const consoleConfigPath = "/config.json"

// consoleConfig is the answer at consoleConfigPath.
type consoleConfig struct {
	// APIURL is kcp's public address.
	APIURL string `json:"apiUrl"`
	// Release is the hub's release, empty for a build that is none. The
	// console puts it in the address it loads an add-on's main.js from: the
	// file keeps its name from one release to the next, and a proxy in
	// front of the hub may tell the browser to keep it (Cloudflare's
	// Browser Cache TTL replaces the hub's no-cache), so a new release has
	// to be a new address.
	Release string `json:"release,omitempty"`
	// Telemetry reports whether the hub's telemetry relay is active.
	Telemetry bool `json:"telemetry,omitempty"`
}

// devRelease is pkg/version.Version of a build that is no release.
const devRelease = "dev"

// apiPathPrefixes are kcp's paths, which the console's address never serves.
var apiPathPrefixes = []string{"/services", "/clusters", "/apis", "/api"}

// webHandler is the hub's public address: Options.ExternalURL routes here.
// It is the console and nothing else: static files, the add-ons'
// micro-frontends and the MCP App sandbox under it, its configuration, and
// health for whatever fronts the hub. Every API, the sign-in included, is
// kcp's address: the console calls it across origins. release is the hub's
// version (pkg/version.Version). console is nil when the hub has no console
// to serve, and its paths are not found.
func webHandler(apiURL, release string, telemetryEnabled bool, console http.Handler) http.Handler {
	if console == nil {
		console = http.NotFoundHandler()
	}
	if release == devRelease {
		release = ""
	}
	config, err := json.Marshal(consoleConfig{APIURL: strings.TrimRight(apiURL, "/"), Release: release, Telemetry: telemetryEnabled})
	if err != nil {
		panic(err) // a struct of two strings
	}
	mux := http.NewServeMux()
	for _, path := range []string{"/healthz", "/readyz", "/livez"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte("ok"))
		})
	}
	mux.HandleFunc(consoleConfigPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(config)
	})
	mux.Handle("/", withoutAPIPaths(console))
	return withoutImpersonation(mux)
}

// withoutAPIPaths answers kcp's paths with a plain not-found instead of the
// console's page: an API request on the console's address is a client that
// did not learn where the API is, and a 200 with HTML would hide that.
func withoutAPIPaths(console http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, prefix := range apiPathPrefixes {
			if r.URL.Path == prefix || strings.HasPrefix(r.URL.Path, prefix+"/") {
				http.NotFound(w, r)
				return
			}
		}
		console.ServeHTTP(w, r)
	})
}

// withoutImpersonation refuses a request that carries Impersonate-* headers,
// as the root API server does: nothing on the console has a use for them.
func withoutImpersonation(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for name := range r.Header {
			if strings.HasPrefix(http.CanonicalHeaderKey(name), "Impersonate-") {
				http.Error(w, "the hub does not let a caller impersonate anyone", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// runWebServer serves handler on Options.WebListenAddr over TLS, with the
// serving certificate the virtual workspace listener uses, until ctx ends.
// There is no request deadline: the console's dev server keeps a WebSocket
// open for hot reload, and nothing here is an API call to bound.
func (s *Server) runWebServer(ctx context.Context, handler http.Handler) error {
	serving, err := s.webServingOptions()
	if err != nil {
		return err
	}
	var servingInfo *genericapiserver.SecureServingInfo
	if err := serving.ApplyTo(&servingInfo); err != nil {
		return fmt.Errorf("configuring the public listener: %w", err)
	}
	stopped, listenerStopped, err := servingInfo.Serve(handler, 10*time.Second, ctx.Done())
	if err != nil {
		return fmt.Errorf("serving the public listener on %s: %w", s.opts.WebListenAddr, err)
	}
	<-listenerStopped
	<-stopped
	return nil
}

// configureServingCert configures the serving certificate on serving,
// serializing self-signed certificate generation because runRootAPIServer
// and runWebServer start concurrently against the same PairName in DataDir.
func (s *Server) configureServingCert(serving *genericoptions.SecureServingOptions) error {
	if s.opts.ServingCertFile != "" && s.opts.ServingKeyFile != "" {
		serving.ServerCert.CertKey.CertFile = s.opts.ServingCertFile
		serving.ServerCert.CertKey.KeyFile = s.opts.ServingKeyFile
		return nil
	}
	s.servingCertMu.Lock()
	defer s.servingCertMu.Unlock()
	serving.ServerCert.CertDirectory = filepath.Join(s.opts.DataDir, "serving-certs")
	serving.ServerCert.PairName = "railgrid-hub"
	if err := serving.MaybeDefaultWithSelfSignedCerts("localhost", nil, []net.IP{net.ParseIP("127.0.0.1")}); err != nil {
		return fmt.Errorf("creating a self-signed serving certificate: %w", err)
	}
	return nil
}

// webServingOptions turns Options.WebListenAddr and the serving certificate
// flags into the public listener. Without a certificate it serves the same
// self-signed one the virtual workspace listener keeps under the data
// directory.
func (s *Server) webServingOptions() (*genericoptions.SecureServingOptions, error) {
	host, portText, err := net.SplitHostPort(s.opts.WebListenAddr)
	if err != nil {
		return nil, fmt.Errorf("--web-listen-addr %q: %w", s.opts.WebListenAddr, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return nil, fmt.Errorf("--web-listen-addr %q: %w", s.opts.WebListenAddr, err)
	}
	serving := genericoptions.NewSecureServingOptions()
	serving.BindPort = port
	if host != "" {
		serving.BindAddress = net.ParseIP(host)
		if serving.BindAddress == nil {
			return nil, fmt.Errorf("--web-listen-addr %q: host must be an IP address", s.opts.WebListenAddr)
		}
	}
	if err := s.configureServingCert(serving); err != nil {
		return nil, err
	}
	return serving, nil
}
