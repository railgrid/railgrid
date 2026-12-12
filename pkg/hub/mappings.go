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
	"fmt"
	"net"
	"os"
	"path/filepath"

	"github.com/railgrid/railgrid/pkg/hub/metering"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/authentication"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/extensions"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/management"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/mcp"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/tenancy"

	"sigs.k8s.io/yaml"
)

// virtualWorkspacePrefixes are the paths kcp must forward to the hub: one per
// virtual workspace it serves on Options.ListenAddr, the app sign-in routes
// the access gate finds on kcp's origin (authentication.WithRootAppPaths),
// and the payment provider's webhook (metering.WithWebhook). Every /services
// path is kcp's; the one thing that is not is the console, which the hub
// serves itself on Options.WebListenAddr.
var virtualWorkspacePrefixes = []string{authentication.PathPrefix, tenancy.PathPrefix, extensions.PathPrefix, management.PathPrefix, mcp.PathPrefix, authentication.RootAppPathPrefix, metering.WebhookPathPrefix}

// pathMapping is one entry of kcp's proxy mapping file (the front-proxy's
// --mapping-file and standalone kcp's --miniproxy-mapping-file).
type pathMapping struct {
	Path            string `json:"path"`
	Backend         string `json:"backend"`
	BackendServerCA string `json:"backend_server_ca,omitempty"`
	ProxyClientCert string `json:"proxy_client_cert,omitempty"`
	ProxyClientKey  string `json:"proxy_client_key,omitempty"`
}

// Mappings renders the kcp proxy mapping entries that mount the hub's virtual
// workspaces on kcp's address, forwarding each prefix to backendURL (where
// kcp reaches this hub).
func Mappings(backendURL string) ([]byte, error) {
	mappings := make([]pathMapping, 0, len(virtualWorkspacePrefixes))
	for _, prefix := range virtualWorkspacePrefixes {
		mappings = append(mappings, pathMapping{Path: prefix, Backend: backendURL})
	}
	return yaml.Marshal(mappings)
}

// writeMappings writes Mappings(backendURL) to path.
func writeMappings(path, backendURL string) error {
	data, err := Mappings(backendURL)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// Mappings renders the mapping entries for these options.
func (o *Options) Mappings() ([]byte, error) {
	backend, err := o.backendURL()
	if err != nil {
		return nil, err
	}
	return Mappings(backend)
}

// backendURL is where kcp reaches the hub: Options.BackendURL when set,
// otherwise the listen address, on loopback when it names no host.
func (o *Options) backendURL() (string, error) {
	if o.BackendURL != "" {
		return o.BackendURL, nil
	}
	host, port, err := net.SplitHostPort(o.ListenAddr)
	if err != nil {
		return "", fmt.Errorf("deriving the backend URL from --listen-addr %q: %w", o.ListenAddr, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "https://" + net.JoinHostPort(host, port), nil
}
