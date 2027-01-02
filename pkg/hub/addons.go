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
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apiserver/pkg/server/healthz"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/sdk/module"
	"github.com/railgrid/railgrid/pkg/addons/sdk/turnauth"
)

// hostedAddons is what the hub serves of the add-ons it hosts.
type hostedAddons struct {
	virtualWorkspaces []rootapiserver.NamedVirtualWorkspace
	readyChecks       []healthz.HealthChecker
	prefixes          []string
}

// validateHostedAddons checks --hosted-addons against what the binary
// carries and what the hub serves itself.
func (o *Options) validateHostedAddons() error {
	if len(o.HostedAddons) == 0 {
		return nil
	}
	if o.AddonKCPClientCAFile == "" {
		return errors.New("--hosted-addons needs --addon-kcp-client-ca-file: without it nothing kcp forwards to a hosted add-on is believed")
	}
	var errs []error
	for _, name := range o.HostedAddons {
		if err := module.ValidateHostedName(name); err != nil {
			errs = append(errs, err)
			continue
		}
		if !slices.ContainsFunc(o.AddonModules, func(m module.Module) bool { return m.Name() == name }) {
			errs = append(errs, fmt.Errorf("--hosted-addons: this binary carries no add-on %q", name))
		}
		if o.HostedAddonKubeconfigs[name] == "" {
			errs = append(errs, fmt.Errorf("--hosted-addons: add-on %q has no --hosted-addon-kubeconfig", name))
		}
		// The front proxy routes these to the hub from anywhere; a hosted
		// add-on's path must never be one of them.
		for _, prefix := range virtualWorkspacePrefixes {
			if isUnderPath(module.HostedPrefix(name), prefix) {
				errs = append(errs, fmt.Errorf("--hosted-addons: add-on %q would be served under %s, which kcp's front proxy routes to the hub", name, prefix))
			}
		}
	}
	return errors.Join(errs...)
}

// startHostedAddons starts every hosted add-on, as itself, and returns what
// to mount. The add-ons run until ctx ends.
func (s *Server) startHostedAddons(ctx context.Context, turnSigner turnauth.Signer) (hostedAddons, error) {
	var out hostedAddons
	if err := s.opts.validateHostedAddons(); err != nil {
		return out, err
	}
	for _, name := range s.opts.HostedAddons {
		i := slices.IndexFunc(s.opts.AddonModules, func(m module.Module) bool { return m.Name() == name })
		m := s.opts.AddonModules[i]
		config, err := clientcmd.BuildConfigFromFlags("", s.opts.HostedAddonKubeconfigs[name])
		if err != nil {
			return out, fmt.Errorf("the kubeconfig of hosted add-on %s: %w", name, err)
		}
		if loopback := s.opts.embeddedKCPLoopback(); loopback != "" {
			if config, err = loopbackConfig(config, loopback); err != nil {
				return out, fmt.Errorf("the kubeconfig of hosted add-on %s: %w", name, err)
			}
		}
		prefix := module.HostedPrefix(name)
		klog.FromContext(ctx).Info("Starting hosted add-on", "addon", name, "path", prefix, "kcp", config.Host, "dialing", s.opts.embeddedKCPLoopback())
		// TODO(module): an add-on that fails or waits for kcp blocks the
		// hub's start here; start them concurrently and mount each when it
		// is ready, its readyz failing until then.
		var signer turnauth.Signer
		if name == "agents" {
			signer = turnSigner
		}
		mount, err := m.Start(ctx, module.Options{Config: config, KubeconfigPath: s.opts.HostedAddonKubeconfigs[name], PathPrefix: prefix, TurnSigner: signer})
		if err != nil {
			return out, fmt.Errorf("starting hosted add-on %s: %w", name, err)
		}
		// What the add-on serves beside kcp (agents' public listener, edges'
		// peer relay) keeps a port of its own in the hub's pod.
		// TODO(module): mount public listeners on one hub listener by path.
		module.RunListeners(ctx, name, mount.Listeners)
		out.virtualWorkspaces = append(out.virtualWorkspaces, mount.VirtualWorkspaces...)
		out.readyChecks = append(out.readyChecks, mount.ReadyChecks...)
		out.prefixes = append(out.prefixes, prefix)
	}
	return out, nil
}

// embeddedKCPLoopback is the address this process reaches its embedded kcp
// at, host:port; empty without embedded kcp.
func (o *Options) embeddedKCPLoopback() string {
	if !o.EmbeddedKCP {
		return ""
	}
	host := o.KCPBindAddress
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, strconv.Itoa(o.KCPSecurePort))
}

// loopbackConfig is a hosted add-on's config whose connections to the kcp
// its kubeconfig names go to embedded kcp at loopback (host:port) instead.
// That address is the hub's Service, whose endpoints are the hub's ready
// pods: the hub is not ready before its hosted add-ons are, and they are not
// before they reach kcp, at the address of their workspace and at the
// virtual workspace URLs kcp hands out under the same address
// (/services/apiexport/...). So the dial is redirected, not the URL: every
// request keeps its URL, its credentials, and TLS verified for the name the
// URL carries.
func loopbackConfig(config *rest.Config, loopback string) (*rest.Config, error) {
	u, err := url.Parse(config.Host)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("server %q is not a URL", config.Host)
	}
	target := u.Host
	if u.Port() == "" {
		port := "443"
		if u.Scheme == "http" {
			port = "80"
		}
		target = net.JoinHostPort(u.Hostname(), port)
	}
	out := rest.CopyConfig(config)
	dial := config.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	out.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == target {
			addr = loopback
		}
		return dial(ctx, network, addr)
	}
	return out, nil
}

// servesHostedAddon reports whether path is one of a hosted add-on's.
func (h hostedAddons) servesHostedAddon(r *http.Request) bool {
	for _, prefix := range h.prefixes {
		if isUnderPath(r.URL.Path, prefix) {
			return true
		}
	}
	return false
}

// withoutOrigin drops the Origin header of a request for a hosted add-on
// before the handler chain sees it. Such a request is kcp's: a browser asks
// kcp for the add-on's resource or verb, kcp answers the cross-origin request
// and forwards it here with the browser's Origin still on it. With embedded
// kcp this server allows the console's origin too (runRootAPIServer), and
// would mark the response a second time; a response that carries
// Access-Control-Allow-Origin twice is refused by the browser. The add-on's
// own server, where it is not hosted, marks nothing either.
func (h hostedAddons) withoutOrigin(next http.Handler) http.Handler {
	if len(h.prefixes) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.servesHostedAddon(r) {
			r.Header.Del("Origin")
		}
		next.ServeHTTP(w, r)
	})
}

// isUnderPath reports whether p is prefix or a path below it, segment by
// segment, as kcp's front proxy matches its mappings.
func isUnderPath(p, prefix string) bool {
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}
