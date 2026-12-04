//go:build e2e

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

package e2e

import (
	"context"
	"crypto/tls"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// bearerTransport sends every request with one token, to the hub under test.
type bearerTransport struct {
	token string
}

func (b *bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return (&http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}).RoundTrip(r) //nolint:gosec // the hub under test serves a self-signed certificate
}

// mcpConnect connects an MCP client to path on kcp's address, as who. The
// error is kcp's or the server's answer to initialize: a caller kcp refuses
// never gets a session.
func mcpConnect(ctx context.Context, who *caller, path string) (*mcp.ClientSession, error) {
	transport := &mcp.StreamableClientTransport{
		Endpoint:   hub.url + path,
		HTTPClient: &http.Client{Transport: &bearerTransport{token: who.token}},
		MaxRetries: -1,
	}
	return mcp.NewClient(&mcp.Implementation{Name: "railgrid-e2e", Version: "0"}, nil).Connect(ctx, transport, nil)
}

// mcpTools is the names of the session's tools.
func mcpTools(t *testing.T, session *mcp.ClientSession) []string {
	t.Helper()
	var names []string
	for tool, err := range session.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatalf("listing tools: %v", err)
		}
		names = append(names, tool.Name)
	}
	return names
}

// mcpText is the text content of a tool result, joined.
func mcpText(result *mcp.CallToolResult) string {
	var parts []string
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, "\n")
}
