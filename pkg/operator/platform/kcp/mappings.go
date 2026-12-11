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

package kcp

import (
	"sigs.k8s.io/yaml"
)

// hubPathPrefixes are the paths kcp forwards to the hub: one per virtual
// workspace the hub serves, the app sign-in routes and the payment
// provider's webhook. They repeat virtualWorkspacePrefixes of package
// hub, which cannot be imported here: it links kcp's server and its etcd
// into whatever imports it, and the packages that declare the PathPrefix
// constants link the API server library. A test keeps the two lists equal.
var hubPathPrefixes = []string{
	"/services/authentication",
	"/services/tenancy",
	"/services/extensions",
	"/services/management",
	"/services/mcp",
	"/services/portal",
	"/auth/apps",
	"/services/billing",
}

// portalPath is where a browser at the platform's bare address is sent: the
// hub's portal, as kcp's mappings forward it.
const portalPath = "/services/portal/"

// hubUnauthenticatedPathPrefixes are those of hubPathPrefixes whose callers
// the hub authenticates itself, so that kcp's front proxy must forward
// requests below them without authenticating them (its
// --unauthenticated-paths): the sign-in and the portal, which people reach
// before they have a credential; the app sign-in routes the access gate
// sends browsers to; the MCP endpoints, which relay the caller's bearer to
// kcp and act on its answer; and the payment provider's webhook, which
// carries the provider's signature and no credential of kcp's. The other
// hub paths are APIs for signed-in callers and stay authenticated by the
// proxy.
var hubUnauthenticatedPathPrefixes = []string{
	"/services/authentication",
	"/services/mcp",
	"/services/portal",
	"/auth/apps",
	"/services/billing",
}

// pathMapping is one entry of kcp's proxy mapping file: the front proxy's
// --mapping-file and a standalone kcp's --miniproxy-mapping-file.
type pathMapping struct {
	Path            string `json:"path"`
	Backend         string `json:"backend"`
	BackendServerCA string `json:"backend_server_ca,omitempty"`
	ProxyClientCert string `json:"proxy_client_cert,omitempty"`
	ProxyClientKey  string `json:"proxy_client_key,omitempty"`
}

// hubMappings are the entries that mount the hub's virtual workspaces on
// kcp's address. caFile, clientCertFile and clientKeyFile are paths in the
// file system of the process that reads the entries.
//
// The hub asks for no client certificate and reads no identity header: it
// takes the caller's bearer token, which kcp's proxy passes on untouched,
// and has kcp review it. The client certificate is there because the front
// proxy does not start without one on every mapping.
func hubMappings(backendURL, caFile, clientCertFile, clientKeyFile string) []pathMapping {
	mappings := make([]pathMapping, 0, len(hubPathPrefixes))
	for _, prefix := range hubPathPrefixes {
		mappings = append(mappings, pathMapping{
			Path:            prefix,
			Backend:         backendURL,
			BackendServerCA: caFile,
			ProxyClientCert: clientCertFile,
			ProxyClientKey:  clientKeyFile,
		})
	}
	return mappings
}

// renderMappings is the mapping file with those entries.
func renderMappings(mappings []pathMapping) (string, error) {
	data, err := yaml.Marshal(mappings)
	return string(data), err
}
