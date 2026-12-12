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
// workspace the hub serves, every one an API for callers kcp has
// authenticated. They repeat virtualWorkspacePrefixes of package hub, which
// cannot be imported here: it links kcp's server and its etcd into whatever
// imports it, and the packages that declare the PathPrefix constants link
// the API server library. A test keeps the two lists equal. What a browser
// reaches before it has a credential (the console, the sign-in, the billing
// webhook) is the hub's own address, spec.externalURL, and no concern of
// kcp's.
var hubPathPrefixes = []string{
	"/services/tenancy",
	"/services/extensions",
	"/services/management",
	"/services/mcp",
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
