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

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

// mcpResultMax is the largest result an MCP tool may hand the model. A
// larger one is refused whole rather than cut: a truncated page reads as a
// complete one.
const mcpResultMax = 64 << 10

// MCP is a Source of the tools of one MCP server, reached over streamable
// HTTP with a bearer token. Each tool is named <Prefix>__<tool>. A read-only
// tool (its readOnlyHint) is a read; any other is a write, and asks for
// approval under DefaultApprover.
type MCP struct {
	// Prefix names the server's tools; it is sanitized to a tool name.
	Prefix   string
	Endpoint string
	// Token is the bearer for each connection, or "" for none.
	Token func(ctx context.Context) (string, error)
	// HTTPClient carries the requests; nil is a client with a 60s timeout.
	HTTPClient *http.Client
	// ForbiddenIsNone opens no tools, and says nothing, when the server
	// refuses the connection as Forbidden: an add-on's mcp resource the
	// owner's identity was not granted is a person's choice, not a failure.
	ForbiddenIsNone bool
}

// WorkspaceMCPEndpoint is the URL of an add-on's workspace mcp resource,
// which a turn reaches with the owner's minted ServiceAccount token.
func WorkspaceMCPEndpoint(kcpURL, cluster, group, version string) string {
	return fmt.Sprintf("%s/clusters/%s/apis/%s/%s/mcp", strings.TrimRight(kcpURL, "/"), cluster, group, version)
}

// ConnectionMCP is a Source of the tools of a ToolConnection of type mcp,
// opened only if the owner's identity may use it.
func ConnectionMCP(w Workspace, connection string, httpClient *http.Client) Source {
	return SourceFunc(func(ctx context.Context, turn TurnInfo) (Set, error) {
		conn, credential, err := w.Connection(ctx, connection, aiv1alpha1.ToolConnectionMCP)
		if err != nil {
			return Set{}, err
		}
		return MCP{
			Prefix:     connection,
			Endpoint:   conn.Spec.URL,
			Token:      func(context.Context) (string, error) { return credential, nil },
			HTTPClient: httpClient,
		}.Open(ctx, turn)
	})
}

// Open connects, lists the server's tools, and keeps the session for the
// turn; Close ends it. The server's instructions become the set's.
func (m MCP) Open(ctx context.Context, _ TurnInfo) (Set, error) {
	httpClient := m.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 60 * time.Second}
	}
	if m.Token != nil {
		token, err := m.Token(ctx)
		if err != nil {
			return Set{}, fmt.Errorf("token for MCP server %s: %w", m.Prefix, err)
		}
		if token != "" {
			authed := *httpClient
			authed.Transport = bearer{token: token, base: transport(httpClient)}
			httpClient = &authed
		}
	}
	var refused *forbidden
	if m.ForbiddenIsNone {
		refused = &forbidden{base: transport(httpClient)}
		watched := *httpClient
		watched.Transport = refused
		httpClient = &watched
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "railgrid-assistant", Version: "v1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: m.Endpoint, HTTPClient: httpClient, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		if refused != nil && refused.seen.Load() {
			return Set{}, nil
		}
		return Set{}, fmt.Errorf("connecting to MCP server %s: %w", m.Prefix, err)
	}
	listed, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		_ = session.Close()
		return Set{}, fmt.Errorf("listing the tools of MCP server %s: %w", m.Prefix, err)
	}
	prefix := sanitize(m.Prefix)
	set := Set{Close: session.Close}
	if result := session.InitializeResult(); result != nil && strings.TrimSpace(result.Instructions) != "" {
		set.Instructions = append(set.Instructions, fmt.Sprintf("Instructions of the %s tools:\n%s", prefix, strings.TrimSpace(result.Instructions)))
	}
	for _, t := range listed.Tools {
		name := t.Name
		tool := Tool{
			Name:        clipName(prefix + "__" + sanitize(name)),
			Description: clip(t.Description, 1000),
			Effect:      assistant.ToolWrite,
			Approval:    ApprovalOnRequest,
			Exec: func(ctx context.Context, args json.RawMessage) (string, error) {
				return callMCP(ctx, session, name, args)
			},
		}
		if t.Annotations != nil && t.Annotations.ReadOnlyHint {
			tool.Effect = assistant.ToolRead
		}
		if t.InputSchema != nil {
			if schema, err := json.Marshal(t.InputSchema); err == nil {
				tool.Schema = schema
			}
		}
		set.Tools = append(set.Tools, tool)
	}
	return set, nil
}

func callMCP(ctx context.Context, session *mcp.ClientSession, name string, raw json.RawMessage) (string, error) {
	args, err := objectArgs(raw)
	if err != nil {
		return "", err
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, c := range result.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			b.WriteString(text.Text)
			b.WriteString("\n")
		}
	}
	text := strings.TrimSpace(b.String())
	if result.IsError {
		return "", errors.New(clip(text, 2000))
	}
	if len(text) > mcpResultMax {
		return "", fmt.Errorf("the tool returned %d bytes, more than the %d a result may have; nothing was passed on. It has run, so do not repeat a call that changes something; narrow a read instead", len(text), mcpResultMax)
	}
	return text, nil
}

// objectArgs decodes the arguments as one JSON object, keeping numbers as
// written: decoding through float64 would round a large id.
func objectArgs(raw json.RawMessage) (map[string]any, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return map[string]any{}, nil
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	var args map[string]any
	if err := decoder.Decode(&args); err != nil {
		return nil, fmt.Errorf("arguments are not one JSON object: %w", err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("arguments are not one JSON object")
	}
	if args == nil {
		args = map[string]any{}
	}
	return args, nil
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

func sanitize(s string) string { return unsafeName.ReplaceAllString(s, "_") }

func clipName(s string) string {
	if len(s) > 64 {
		return s[:64]
	}
	return s
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// forbidden notes whether the server answered 403 Forbidden.
type forbidden struct {
	base http.RoundTripper
	seen atomic.Bool
}

func (f *forbidden) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := f.base.RoundTrip(r)
	if err == nil && resp.StatusCode == http.StatusForbidden {
		f.seen.Store(true)
	}
	return resp, err
}

type bearer struct {
	token string
	base  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.Header.Set("Authorization", "Bearer "+b.token)
	return b.base.RoundTrip(clone)
}

func transport(c *http.Client) http.RoundTripper {
	if c.Transport != nil {
		return c.Transport
	}
	return http.DefaultTransport
}
