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

// MCP Apps (the io.modelcontextprotocol/ui extension): a tool may name, in
// its _meta.ui.resourceUri, a ui:// resource of HTML that shows its result.
// A call of such a tool on a ToolConnection keeps an AppReceipt on its tool
// item: which connection and resource, and the digest of the result the
// model was handed. It never keeps the HTML. Whoever shows the view reads
// the resource again, now (ReadMCPApp), and decides whether its exact bytes
// are ones an operator reviewed; nothing here trusts them.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

const (
	// MCPAppMIMEType is the media type of an MCP App's HTML resource.
	MCPAppMIMEType = "text/html;profile=mcp-app"
	// MaxMCPAppHTMLBytes bounds an app's HTML.
	MaxMCPAppHTMLBytes = 1 << 20
	// maxMCPAppURI bounds a ui:// resource URI.
	maxMCPAppURI = 2048
	// mcpAppReadTimeout bounds connecting to the server, listing its tools
	// and reading the resource.
	mcpAppReadTimeout = 20 * time.Second
	// mcpAppRequestPeek is how much of a request is read to see whether it
	// is a resources/read.
	mcpAppRequestPeek = 8 << 10
	// mcpAppResponseMax bounds a resources/read answer before the SDK
	// buffers it: the HTML, JSON-escaped, and its envelope.
	mcpAppResponseMax = 2 << 20
)

// AppReceipt is what a call of a tool with an MCP App keeps on its tool
// item: the ToolConnection and the resource the server named, and the size
// and SHA-256 of the result text the model was handed (the item's content
// begins with it; citation guidance may follow). It is provenance: it
// names no HTML and grants nothing.
type AppReceipt struct {
	Connection   string `json:"connection"`
	ResourceURI  string `json:"resourceUri"`
	ResultSize   int    `json:"resultSize"`
	ResultSHA256 string `json:"resultSha256"`
}

// MCPApp is an app's HTML as the server answered it just now, with its
// SHA-256 over exactly these bytes.
type MCPApp struct {
	ResourceURI string
	MIMEType    string
	HTML        string
	SHA256      string
}

// Why ReadMCPApp found no app. Each is a distinct refusal.
var (
	// ErrMCPAppConnection is a connection the owner's identity may no
	// longer use, or that is gone or of another type.
	ErrMCPAppConnection = errors.New("the tool connection is not one the agent may use now")
	// ErrMCPAppNotAdvertised is a resource no tool of the server names now.
	ErrMCPAppNotAdvertised = errors.New("no tool of the server names this app now")
	// ErrMCPAppUnavailable is a server that did not answer the read.
	ErrMCPAppUnavailable = errors.New("the app could not be read from the server")
	// ErrMCPAppInvalid is an answer that is not one bounded UTF-8 HTML
	// resource of the app media type with a supported security profile.
	ErrMCPAppInvalid = errors.New("the server's answer is not a supported MCP App resource")
)

// MCPAppResourceURI is the ui:// resource a tool's _meta names, when it is
// a well-formed one.
func MCPAppResourceURI(meta mcp.Meta) (string, bool) {
	ui, ok := meta["ui"].(map[string]any)
	if !ok {
		return "", false
	}
	value, ok := ui["resourceUri"].(string)
	if !ok || !ValidMCPAppResourceURI(value) {
		return "", false
	}
	return value, true
}

// ValidMCPAppResourceURI accepts a bounded ui://host/path URI with no user,
// whitespace or fragment. It is a name the server is asked about, never a
// network address.
func ValidMCPAppResourceURI(value string) bool {
	if value == "" || len(value) > maxMCPAppURI || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n\t ") {
		return false
	}
	u, err := url.Parse(value)
	return err == nil && u.Scheme == "ui" && u.Host != "" && u.User == nil && u.Opaque == "" && u.Fragment == ""
}

// appReceipt is the receipt of a call of a tool with an app: the result
// text as the model got it, before anything is added to it.
func appReceipt(connection, resourceURI, result string) *AppReceipt {
	if connection == "" || resourceURI == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(result))
	return &AppReceipt{Connection: connection, ResourceURI: resourceURI, ResultSize: len(result), ResultSHA256: hex.EncodeToString(sum[:])}
}

// ReadMCPApp reads, now, the app resource a ToolConnection of type mcp
// serves: as the owner's identity (Workspace.Connection checks it may still
// use the connection, and gives its credential), only when a tool of the
// server still names the resource, and only an answer that is one bounded
// UTF-8 HTML resource of the app media type. It does not decide whether
// the HTML may be shown: the caller compares SHA256 to what an operator
// reviewed. httpClient carries the requests; nil is http.DefaultTransport.
func ReadMCPApp(ctx context.Context, w Workspace, actor, connection, resourceURI string, httpClient *http.Client) (MCPApp, error) {
	if !ValidMCPAppResourceURI(resourceURI) {
		return MCPApp{}, ErrMCPAppNotAdvertised
	}
	resolved, err := w.ResolveConnection(ctx, connection, aiv1alpha1.ToolConnectionMCP, actor)
	if err != nil {
		return MCPApp{}, fmt.Errorf("%w: %w", ErrMCPAppConnection, err)
	}
	conn := resolved.Conn
	client := guardedStreamClient(true)
	if httpClient != nil {
		copied := *httpClient
		client = &copied
	}
	client.Timeout = 0
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var endpointScheme, endpointHost string
	if parsed, perr := url.Parse(conn.Spec.URL); perr == nil {
		endpointScheme, endpointHost = parsed.Scheme, parsed.Host
	}
	base := transport(client)
	if resolved.Token != "" || len(resolved.Headers) > 0 {
		base = headerTransport{headers: resolved.Headers, token: resolved.Token, scheme: endpointScheme, host: endpointHost, base: base}
	}
	var unauth *statusWatcher
	if conn.Spec.IsOAuth() {
		unauth = &statusWatcher{code: http.StatusUnauthorized, base: base}
		base = unauth
	}
	client.Transport = &mcpAppResponseLimit{base: base}

	ctx, cancel := context.WithTimeout(ctx, mcpAppReadTimeout)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "railgrid-assistant", Version: "v1"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: conn.Spec.URL, HTTPClient: client, DisableStandaloneSSE: true}, nil)
	if err != nil {
		if unauth != nil && unauth.seen.Load() {
			return MCPApp{}, fmt.Errorf("%w: OAuth token rejected (401 Unauthorized); reconnect in AI → Tool connections: %w", ErrMCPAppConnection, err)
		}
		return MCPApp{}, fmt.Errorf("%w: connecting: %w", ErrMCPAppUnavailable, err)
	}
	defer func() { _ = session.Close() }()
	advertised := false
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			if unauth != nil && unauth.seen.Load() {
				return MCPApp{}, fmt.Errorf("%w: OAuth token rejected (401 Unauthorized); reconnect in AI → Tool connections: %w", ErrMCPAppConnection, err)
			}
			return MCPApp{}, fmt.Errorf("%w: listing tools: %w", ErrMCPAppUnavailable, err)
		}
		if uri, ok := MCPAppResourceURI(tool.Meta); ok && uri == resourceURI {
			advertised = true
			break
		}
	}
	if !advertised {
		return MCPApp{}, ErrMCPAppNotAdvertised
	}
	result, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURI})
	if err != nil {
		if unauth != nil && unauth.seen.Load() {
			return MCPApp{}, fmt.Errorf("%w: OAuth token rejected (401 Unauthorized); reconnect in AI → Tool connections: %w", ErrMCPAppConnection, err)
		}
		return MCPApp{}, fmt.Errorf("%w: reading: %w", ErrMCPAppUnavailable, err)
	}
	return mcpAppOf(resourceURI, result)
}

// mcpAppOf is the one resource of a resources/read answer, when it is an
// app's HTML the host can show as the extension's restricted profile.
func mcpAppOf(resourceURI string, result *mcp.ReadResourceResult) (MCPApp, error) {
	if result == nil || len(result.Contents) != 1 || result.Contents[0] == nil {
		return MCPApp{}, fmt.Errorf("%w: not exactly one resource", ErrMCPAppInvalid)
	}
	content := result.Contents[0]
	if content.URI != resourceURI || content.MIMEType != MCPAppMIMEType {
		return MCPApp{}, fmt.Errorf("%w: another resource or media type", ErrMCPAppInvalid)
	}
	if !mcpAppSecuritySupported(content.Meta) {
		return MCPApp{}, fmt.Errorf("%w: it asks for network origins or permissions", ErrMCPAppInvalid)
	}
	var html []byte
	switch {
	case content.Text != "" && len(content.Blob) == 0:
		html = []byte(content.Text)
	case content.Text == "" && len(content.Blob) > 0:
		html = content.Blob
	default:
		return MCPApp{}, fmt.Errorf("%w: no single text or blob", ErrMCPAppInvalid)
	}
	if len(html) == 0 || len(html) > MaxMCPAppHTMLBytes || !utf8.Valid(html) {
		return MCPApp{}, fmt.Errorf("%w: not UTF-8 of at most %d bytes", ErrMCPAppInvalid, MaxMCPAppHTMLBytes)
	}
	sum := sha256.Sum256(html)
	return MCPApp{ResourceURI: resourceURI, MIMEType: MCPAppMIMEType, HTML: string(html), SHA256: hex.EncodeToString(sum[:])}, nil
}

// mcpAppSecuritySupported accepts only the zero-origin subset of a
// resource's _meta.ui: no connect, resource, frame or base-uri domains, no
// permissions, no dedicated domain. It narrows what an app asks for; it
// does not claim the app's script cannot navigate its own frame.
func mcpAppSecuritySupported(meta mcp.Meta) bool {
	raw, found := meta["ui"]
	if !found {
		return true
	}
	ui, ok := raw.(map[string]any)
	if !ok {
		return false
	}
	for key, value := range ui {
		switch key {
		case "csp":
			csp, ok := value.(map[string]any)
			if !ok {
				return false
			}
			for directive, rawDomains := range csp {
				if directive != "connectDomains" && directive != "resourceDomains" && directive != "frameDomains" && directive != "baseUriDomains" {
					return false
				}
				domains, ok := rawDomains.([]any)
				if !ok || len(domains) != 0 {
					return false
				}
			}
		case "permissions":
			permissions, ok := value.(map[string]any)
			if !ok || len(permissions) != 0 {
				return false
			}
		case "domain":
			if domain, ok := value.(string); !ok || domain != "" {
				return false
			}
		case "prefersBorder":
			if _, ok := value.(bool); !ok {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// mcpAppResponseLimit reads a resources/read answer whole, up to
// mcpAppResponseMax, before the SDK can buffer an unbounded one. Other
// methods pass as they are.
type mcpAppResponseLimit struct {
	base http.RoundTripper
}

type replayBody struct {
	io.Reader
	closer io.Closer
}

func (b *replayBody) Close() error { return b.closer.Close() }

func (t *mcpAppResponseLimit) RoundTrip(req *http.Request) (*http.Response, error) {
	if req == nil || req.Body == nil || req.Method != http.MethodPost {
		return t.base.RoundTrip(req)
	}
	original := req.Body
	prefix, err := io.ReadAll(io.LimitReader(original, mcpAppRequestPeek))
	if err != nil {
		_ = original.Close()
		return nil, fmt.Errorf("reading the MCP request: %w", err)
	}
	clone := req.Clone(req.Context())
	clone.Body = &replayBody{Reader: io.MultiReader(bytes.NewReader(prefix), original), closer: original}
	var rpc struct {
		Method string `json:"method"`
	}
	bounded := json.Unmarshal(prefix, &rpc) == nil && rpc.Method == "resources/read"
	resp, err := t.base.RoundTrip(clone)
	if err != nil || resp == nil || resp.Body == nil || !bounded {
		return resp, err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, mcpAppResponseMax+1))
	closeErr := resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("reading the app resource: %w", err)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("closing the app resource: %w", closeErr)
	}
	if len(body) > mcpAppResponseMax {
		return nil, fmt.Errorf("the app resource's answer is larger than %d bytes", mcpAppResponseMax)
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Del("Content-Encoding")
	resp.Header.Set("Content-Length", fmt.Sprintf("%d", len(body)))
	return resp, nil
}
