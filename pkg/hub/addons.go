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
	"net/http"
	"slices"
	"strings"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apiserver/pkg/server/healthz"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/sdk/module"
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
func (s *Server) startHostedAddons(ctx context.Context) (hostedAddons, error) {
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
		prefix := module.HostedPrefix(name)
		klog.FromContext(ctx).Info("Starting hosted add-on", "addon", name, "path", prefix)
		// TODO(module): an add-on that fails or waits for kcp blocks the
		// hub's start here; start them concurrently and mount each when it
		// is ready, its readyz failing until then.
		mount, err := m.Start(ctx, module.Options{Config: config, KubeconfigPath: s.opts.HostedAddonKubeconfigs[name], PathPrefix: prefix})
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

// servesHostedAddon reports whether path is one of a hosted add-on's.
func (h hostedAddons) servesHostedAddon(r *http.Request) bool {
	for _, prefix := range h.prefixes {
		if isUnderPath(r.URL.Path, prefix) {
			return true
		}
	}
	return false
}

// isUnderPath reports whether p is prefix or a path below it, segment by
// segment, as kcp's front proxy matches its mappings.
func isUnderPath(p, prefix string) bool {
	return p == prefix || strings.HasPrefix(p, prefix+"/")
}
