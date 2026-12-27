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

package acp

import (
	"fmt"
	"slices"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/mcpproxy"
)

// MCPServerNamePattern matches valid remote MCP server names accepted by Railgrid runners.
var MCPServerNamePattern = mcpproxy.ServerNamePattern

// EncodeMCPServers converts runner MCP server declarations into ACP v1 HTTP
// mcpServers entries.
func EncodeMCPServers(servers []harness.MCPServer) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(servers))
	seen := make(map[string]struct{}, len(servers))
	for _, server := range servers {
		if !MCPServerNamePattern.MatchString(server.Name) {
			return nil, fmt.Errorf("remote MCP server name %q is not a valid server name", server.Name)
		}
		if _, dup := seen[server.Name]; dup {
			return nil, fmt.Errorf("remote MCP server %q is named twice", server.Name)
		}
		seen[server.Name] = struct{}{}
		if server.URL == "" || server.Token == "" || strings.ContainsAny(server.Token, "\r\n\x00") {
			return nil, fmt.Errorf("remote MCP server %q has no usable url or token", server.Name)
		}
		out = append(out, map[string]any{
			"name": server.Name,
			"type": "http",
			"url":  server.URL,
			"headers": []map[string]string{{
				"name":  "Authorization",
				"value": "Bearer " + server.Token,
			}},
		})
	}
	return out, nil
}

// MCPSecrets returns every bearer rendering that redaction must scrub.
func MCPSecrets(servers []harness.MCPServer) []string {
	out := make([]string, 0, 2*len(servers))
	for _, server := range servers {
		if server.Token != "" {
			out = append(out, "Bearer "+server.Token, server.Token)
		}
	}
	return out
}

// MCPServerNames returns a canonical fingerprint string of attached MCP server names.
func MCPServerNames(servers []harness.MCPServer) string {
	if len(servers) == 0 {
		return ""
	}
	names := make([]string, 0, len(servers))
	for _, s := range servers {
		names = append(names, s.Name)
	}
	slices.Sort(names)
	return strings.Join(names, "\x00")
}
