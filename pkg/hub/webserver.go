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
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	genericapiserver "k8s.io/apiserver/pkg/server"
	genericoptions "k8s.io/apiserver/pkg/server/options"

	"github.com/railgrid/railgrid/pkg/hub/metering"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/authentication"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/builder"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/mcp"
)

// webHandlers is what the hub serves on its public address, besides the
// console.
type webHandlers struct {
	// authentication serves the sign-in under authentication.PathPrefix and
	// the app sign-in under authentication.RootAppPathPrefix.
	authentication http.Handler
	// mcp serves the workspaces' MCP endpoints under mcp.PathPrefix.
	mcp http.Handler
	// console serves everything else: the web console at the root, with the
	// add-ons' micro-frontends and the MCP App sandbox under it. nil when
	// the hub has no console to serve, and those paths are not found.
	console http.Handler
}

// webHandler is the hub's public address: Options.ExternalURL routes here.
// Nothing on it asks kcp who the caller is before serving. The sign-in and
// the console are what a person uses before they have a credential; the
// payment provider's webhook carries the provider's signature and no
// credential of kcp's; the MCP endpoints and the app sign-in's grant hand
// the caller's bearer to kcp and act on its answer. Health is for whatever
// fronts the hub.
func webHandler(billing *metering.Billing, handlers webHandlers) http.Handler {
	console := handlers.console
	if console == nil {
		console = http.NotFoundHandler()
	}
	mux := http.NewServeMux()
	for _, path := range []string{"/healthz", "/readyz", "/livez"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte("ok"))
		})
	}
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case builder.HasPathPrefix(p, authentication.PathPrefix), builder.HasPathPrefix(p, authentication.RootAppPathPrefix):
			handlers.authentication.ServeHTTP(w, r)
		case builder.HasPathPrefix(p, mcp.PathPrefix):
			handlers.mcp.ServeHTTP(w, r)
		default:
			console.ServeHTTP(w, r)
		}
	}))
	// The webhook's prefix is answered before anything else: whatever is
	// under it that is not the webhook is not found.
	return withoutImpersonation(metering.WithWebhook(billing, mux))
}

// withoutImpersonation refuses a request that carries Impersonate-* headers.
// Nobody acts as somebody else on the hub: the MCP endpoints and the app
// sign-in hand the caller's bearer to kcp, which would honour the headers of
// a caller allowed to impersonate, and the rest has no use for them.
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
// There is no request deadline: an MCP tool call streams its answer for as
// long as the add-on serving it takes, and a client holds a GET open for the
// server's notifications.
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
	if s.opts.ServingCertFile != "" && s.opts.ServingKeyFile != "" {
		serving.ServerCert.CertKey.CertFile = s.opts.ServingCertFile
		serving.ServerCert.CertKey.KeyFile = s.opts.ServingKeyFile
		return serving, nil
	}
	serving.ServerCert.CertDirectory = filepath.Join(s.opts.DataDir, "serving-certs")
	serving.ServerCert.PairName = "railgrid-hub"
	if err := serving.MaybeDefaultWithSelfSignedCerts("localhost", nil, []net.IP{net.ParseIP("127.0.0.1")}); err != nil {
		return nil, fmt.Errorf("creating a self-signed serving certificate: %w", err)
	}
	return serving, nil
}
