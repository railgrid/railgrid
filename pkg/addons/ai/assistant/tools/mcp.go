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
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/klog/v2"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
)

// mcpResultMax is the largest result an MCP tool may hand the model. A
// larger one is refused whole rather than cut: a truncated page reads as a
// complete one.
const mcpResultMax = 64 << 10

// A session's HTTP client has no timeout of its own: an http.Client timeout
// covers reading the response body too, so it cut every tool call whose
// answer streams for longer, and would cut a stream the session keeps open.
// What bounds a request is its context instead.
const (
	// mcpOpenTimeout bounds connecting to a server and listing its tools.
	mcpOpenTimeout = 60 * time.Second
	// DefaultMCPCallTimeout bounds one tool call when MCP.CallTimeout does
	// not say otherwise. The turn's own deadline, which the call's context
	// carries, ends it sooner.
	DefaultMCPCallTimeout = 10 * time.Minute
	// MaxMCPCallTimeout caps whatever MCP.CallTimeout asks for.
	MaxMCPCallTimeout = 30 * time.Minute
)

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
	// Headers attaches static/secret-backed custom HTTP headers to every
	// request against the MCP server.
	Headers http.Header
	// OAuth marks that the connection authenticates via OAuth 2.1 so 401
	// failures surface a reconnect instruction.
	OAuth bool
	// HTTPClient carries the requests; nil is http.DefaultTransport. Its
	// Timeout is not used: connecting is bounded by mcpOpenTimeout and each
	// call by CallTimeout, within the turn's deadline.
	HTTPClient *http.Client
	// CallTimeout is the deadline of one call of a tool (its name on the
	// server) with these arguments; nil, or a non-positive answer, is
	// DefaultMCPCallTimeout. It is capped at MaxMCPCallTimeout.
	CallTimeout func(tool string, args map[string]any) time.Duration
	// ForbiddenIsNone opens no tools, and says nothing, when the server
	// refuses the connection as Forbidden: an add-on's mcp resource the
	// owner's identity was not granted is a person's choice, not a failure.
	ForbiddenIsNone bool
	// AppConnection is the ToolConnection the server is: a call of a tool
	// that names an MCP App (_meta.ui.resourceUri) keeps an AppReceipt
	// naming it (mcpapp.go). Empty keeps none.
	AppConnection string
	// AllowedSourceGroups lists the API groups whose objects this MCP server
	// may record in `_meta.railgrid.sources` receipts. Only Railgrid workspace
	// add-on endpoints should populate this; external ToolConnection MCP
	// servers leave it empty so they cannot inject workspace resource citations.
	AllowedSourceGroups []string
	// ShowImages passes `*mcp.ImageContent` blocks to the model via Show even
	// when AllowedSourceGroups is empty (for platform MCP servers like Studio's
	// browser that do not emit workspace source citations).
	ShowImages bool
	// PersistImage optionally stores returned images (up to MaxShownImages per
	// call) so the chat UI can display them inline to the user.
	PersistImage func(ctx context.Context, turn TurnInfo, filename, mediaType string, data []byte) (*ImageReceipt, error)
	// NoRoots leaves out the client's roots capability. Playwright MCP asks
	// a client that offers roots for them on its first tool call, which
	// stalls without the standalone SSE stream this client does not open.
	NoRoots bool
	// NameTurn adds the turn's id to the endpoint (?turn=<id>), for a
	// Railgrid add-on that checks what the turn is before it acts in it.
	// Only set it for a workspace add-on endpoint: a turn id is no secret,
	// but an external server has no use for it.
	NameTurn bool
	// TurnToken, when set alongside NameTurn, sends X-Railgrid-Turn-Token so a
	// bound add-on can cryptographically verify the invoking turn via resolve-turn
	// without exposing the token in URL query strings or transport errors.
	TurnToken string
}

const turnTokenHeader = "X-Railgrid-Turn-Token"

// endpointFor is the endpoint for turn: Endpoint, with ?turn=<id> when NameTurn
// says so.
func (m MCP) endpointFor(turn TurnInfo) string {
	if !m.NameTurn || turn.TurnID == "" {
		return m.Endpoint
	}
	u, err := url.Parse(m.Endpoint)
	if err != nil {
		return m.Endpoint
	}
	q := u.Query()
	q.Set("turn", turn.TurnID)
	u.RawQuery = q.Encode()
	return u.String()
}

// redactTurnTokenError strips any turnToken query parameter from URL errors.
func redactTurnTokenError(err error) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		if parsed, perr := url.Parse(ue.URL); perr == nil {
			q := parsed.Query()
			if q.Has("turnToken") {
				q.Set("turnToken", "[redacted]")
				parsed.RawQuery = q.Encode()
				copied := *ue
				copied.URL = parsed.String()
				return &copied
			}
		}
	}
	return err
}

// WorkspaceMCPEndpoint is the URL of an add-on's workspace mcp resource,
// which a turn reaches with the owner's minted ServiceAccount token.
func WorkspaceMCPEndpoint(kcpURL, cluster, group, version string) string {
	return fmt.Sprintf("%s/clusters/%s/apis/%s/%s/mcp", strings.TrimRight(kcpURL, "/"), cluster, group, version)
}

func staticToken(token string) func(context.Context) (string, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil
	}
	return func(context.Context) (string, error) { return token, nil }
}

// ConnectionMCP is a Source of the tools of a ToolConnection of type mcp,
// opened only if the owner's identity may use it.
func ConnectionMCP(w Workspace, connection string, httpClient *http.Client) Source {
	return SourceFunc(func(ctx context.Context, turn TurnInfo) (Set, error) {
		resolved, err := w.ResolveConnection(ctx, connection, aiv1alpha1.ToolConnectionMCP, turn.Actor)
		if err != nil {
			return Set{}, err
		}
		client := httpClient
		if client == nil {
			client = guardedStreamClient(true)
		}
		return MCP{
			Prefix:     connection,
			Endpoint:   resolved.Conn.Spec.URL,
			Token:      staticToken(resolved.Token),
			Headers:    resolved.Headers,
			OAuth:      resolved.Conn.Spec.IsOAuth(),
			HTTPClient: client,
			// A call of a tool with an MCP App keeps which app; the agents
			// add-on reads it again when someone opens the view.
			AppConnection: connection,
		}.Open(ctx, turn)
	})
}

// Open connects, lists the server's tools, and keeps the session for the
// turn; Close ends it. The server's instructions become the set's.
func (m MCP) Open(ctx context.Context, turn TurnInfo) (Set, error) {
	m.Endpoint = m.endpointFor(turn)
	httpClient := &http.Client{}
	if m.HTTPClient != nil {
		copied := *m.HTTPClient
		httpClient = &copied
	}
	httpClient.Timeout = 0
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var endpointScheme, endpointHost string
	if parsed, perr := url.Parse(m.Endpoint); perr == nil {
		endpointScheme, endpointHost = parsed.Scheme, parsed.Host
	}
	if m.Token != nil {
		tok, err := m.Token(ctx)
		if err != nil {
			return Set{}, fmt.Errorf("token for MCP server %s: %w", m.Prefix, err)
		}
		if strings.TrimSpace(tok) == "" {
			return Set{}, fmt.Errorf("token for MCP server %s: empty token", m.Prefix)
		}
	}
	var headers http.Header
	if len(m.Headers) > 0 {
		headers = m.Headers.Clone()
	}
	if m.NameTurn && turn.TurnID != "" && m.TurnToken != "" {
		if headers == nil {
			headers = make(http.Header, 1)
		}
		headers.Set(turnTokenHeader, m.TurnToken)
	}
	if m.Token != nil || len(headers) > 0 {
		authed := *httpClient
		authed.Transport = headerTransport{prefix: m.Prefix, headers: headers, tokenFn: m.Token, scheme: endpointScheme, host: endpointHost, base: transport(httpClient)}
		httpClient = &authed
	}
	var unauth *statusWatcher
	if m.OAuth {
		unauth = &statusWatcher{code: http.StatusUnauthorized, base: transport(httpClient)}
		watched := *httpClient
		watched.Transport = unauth
		httpClient = &watched
	}
	var refused *statusWatcher
	if m.ForbiddenIsNone {
		refused = &statusWatcher{code: http.StatusForbidden, base: transport(httpClient)}
		watched := *httpClient
		watched.Transport = refused
		httpClient = &watched
	}
	var clientOptions *mcp.ClientOptions
	if m.NoRoots {
		clientOptions = &mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "railgrid-assistant", Version: "v1"}, clientOptions)
	// The session outlives openCtx: the SDK detaches its connection from the
	// context it connects with.
	openCtx, cancel := context.WithTimeout(ctx, mcpOpenTimeout)
	defer cancel()
	session, err := client.Connect(openCtx, &mcp.StreamableClientTransport{
		Endpoint: m.Endpoint, HTTPClient: httpClient, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		err = redactTurnTokenError(err)
		if refused != nil && refused.seen.Load() {
			return Set{}, nil
		}
		if unauth != nil && unauth.seen.Load() {
			return Set{}, fmt.Errorf("OAuth token for MCP server %s was rejected (401 Unauthorized); reconnect it in AI → Tool connections: %w", m.Prefix, err)
		}
		return Set{}, fmt.Errorf("connecting to MCP server %s: %w", m.Prefix, err)
	}
	listed, err := session.ListTools(openCtx, &mcp.ListToolsParams{})
	if err != nil {
		err = redactTurnTokenError(err)
		_ = session.Close()
		if unauth != nil && unauth.seen.Load() {
			return Set{}, fmt.Errorf("OAuth token for MCP server %s was rejected (401 Unauthorized); reconnect it in AI → Tool connections: %w", m.Prefix, err)
		}
		return Set{}, fmt.Errorf("listing the tools of MCP server %s: %w", m.Prefix, err)
	}
	prefix := sanitize(m.Prefix)
	set := Set{Close: session.Close}
	if result := session.InitializeResult(); result != nil && strings.TrimSpace(result.Instructions) != "" {
		set.Instructions = append(set.Instructions, fmt.Sprintf("Instructions of the %s tools:\n%s", prefix, strings.TrimSpace(result.Instructions)))
	}
	allowedGroups := slices.Clone(m.AllowedSourceGroups)
	showImages := m.ShowImages || len(allowedGroups) > 0
	persistImage := m.PersistImage
	for _, t := range listed.Tools {
		name := t.Name
		// The MCP App the tool names, kept on each call's receipt.
		var app func(result string) *AppReceipt
		if uri, ok := MCPAppResourceURI(t.Meta); ok && m.AppConnection != "" {
			app = func(result string) *AppReceipt { return appReceipt(m.AppConnection, uri, result) }
		}
		tool := Tool{
			Name:        clipName(prefix + "__" + sanitize(name)),
			Description: clip(t.Description, 1000),
			Effect:      assistant.ToolWrite,
			Approval:    ApprovalOnRequest,
			Exec: func(ctx context.Context, args json.RawMessage) (string, error) {
				return callMCP(ctx, session, turn, m.Prefix, name, args, m.callTimeout, app, allowedGroups, showImages, persistImage, unauth)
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

// callTimeout is the deadline of one call: CallTimeout's, or the default,
// capped.
func (m MCP) callTimeout(tool string, args map[string]any) time.Duration {
	timeout := DefaultMCPCallTimeout
	if m.CallTimeout != nil {
		if asked := m.CallTimeout(tool, args); asked > 0 {
			timeout = asked
		}
	}
	return min(timeout, MaxMCPCallTimeout)
}

func callMCP(ctx context.Context, session *mcp.ClientSession, turn TurnInfo, prefix, name string, raw json.RawMessage, timeout func(string, map[string]any) time.Duration, app func(string) *AppReceipt, allowedGroups []string, showImages bool, persistImage func(ctx context.Context, turn TurnInfo, filename, mediaType string, data []byte) (*ImageReceipt, error), unauth *statusWatcher) (string, error) {
	args, err := objectArgs(raw)
	if err != nil {
		return "", err
	}
	// ctx carries the turn's deadline; the call's own can only be sooner.
	ctx, cancel := context.WithTimeout(ctx, timeout(name, args))
	defer cancel()
	var callUnauth atomic.Bool
	if unauth != nil {
		ctx = context.WithValue(ctx, statusSeenKey{}, &callUnauth)
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		if callUnauth.Load() {
			return "", fmt.Errorf("OAuth token for MCP server %s was rejected (401 Unauthorized); reconnect it in AI → Tool connections: %w", prefix, err)
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("the tool %s did not answer before its deadline: %w", name, err)
		}
		return "", err
	}
	var b strings.Builder
	var images []*mcp.ImageContent
	for _, c := range result.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			b.WriteString(c.Text)
			b.WriteString("\n")
		case *mcp.ImageContent:
			images = append(images, c)
		}
	}
	text := strings.TrimSpace(b.String())
	if result.IsError {
		return "", errors.New(clip(text, 2000))
	}
	// Pictures are passed on from an add-on's or platform server only: what a
	// server a person connected returns is text, as it always was.
	var persisted []ImageReceipt
	if showImages && len(images) > 0 {
		shown := 0
		for _, image := range images {
			if Show(ctx, Image{MediaType: image.MIMEType, Data: image.Data}) {
				shown++
			}
		}
		if persistImage != nil {
			for i, image := range images {
				if i >= MaxShownImages {
					break
				}
				filename := imageFilename(args, i, len(images), image.MIMEType)
				rec, err := persistImage(ctx, turn, filename, image.MIMEType, image.Data)
				if err != nil {
					klog.FromContext(ctx).V(2).Info("could not persist tool image", "server", prefix, "tool", name, "filename", filename, "err", err)
					continue
				}
				if rec != nil {
					persisted = append(persisted, *rec)
				}
			}
		}
		switch {
		case len(persisted) > 0:
			var note strings.Builder
			if shown > 0 {
				fmt.Fprintf(&note, "[%d image(s) from the tool are shown to you during this turn and %d image(s) will appear inline below your reply for the user to view directly in chat.]", shown, len(persisted))
			} else {
				fmt.Fprintf(&note, "[%d image(s) from the tool will appear inline below your reply for the user to view directly in chat.]", len(persisted))
			}
			text = strings.TrimSpace(text + "\n\n" + note.String())
		case shown == 0 && !CanShow(ctx):
			text = strings.TrimSpace(text + fmt.Sprintf("\n\n[The tool returned %d image(s). This assistant cannot be shown images from a tool, so none was passed on.]", len(images)))
		case shown < len(images):
			text = strings.TrimSpace(text + fmt.Sprintf("\n\n[The tool returned %d image(s); %d shown with this result. At most %d are passed on, each up to %d MiB. They are visible during this turn only.]", len(images), shown, MaxShownImages, MaxShownImageBytes>>20))
		default:
			text = strings.TrimSpace(text + fmt.Sprintf("\n\n[%d image(s) from the tool are shown with this result. They are visible during this turn only.]", shown))
		}
	}
	if len(text) > mcpResultMax {
		return "", fmt.Errorf("the tool returned %d bytes, more than the %d a result may have; nothing was passed on. It has run, so do not repeat a call that changes something; narrow a read instead", len(text), mcpResultMax)
	}
	// The tool's MCP App, with the digest of the result as the model gets
	// it before anything is added to it.
	var receipt Receipt
	if app != nil {
		receipt.App = app(text)
	}
	if len(persisted) > 0 {
		receipt.Images = persisted
	}
	// The objects the call read: recorded on its tool item for the reader,
	// and listed for the model so a reply can cite them. Only MCP servers
	// explicitly scoped to add-on API groups may emit sources, and only for
	// those groups. Sources a result carries malformed or too many of are left
	// out, never the result.
	if len(allowedGroups) > 0 {
		if rawSources, err := mcpsources.FromMeta(result.Meta); err == nil && len(rawSources) > 0 {
			sources := make([]mcpsources.Reference, 0, len(rawSources))
			for _, src := range rawSources {
				if slices.Contains(allowedGroups, src.Object.Group) {
					sources = append(sources, src)
				}
			}
			if len(sources) > 0 {
				receipt.Sources = sources
				if guidance := mcpsources.CitationGuidance("Workspace objects this call read:", sources); guidance != "" {
					text += "\n\n" + guidance
				}
			}
		}
	}
	Record(ctx, receipt)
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
var unsafeFilename = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func sanitize(s string) string { return unsafeName.ReplaceAllString(s, "_") }

func imageExtForMIME(mediaType string) string {
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ".png"
	}
}

func imageFilename(args map[string]any, index, total int, mediaType string) string {
	ext := imageExtForMIME(mediaType)
	if total == 1 && args != nil {
		if raw, ok := args["filename"].(string); ok {
			base := path.Base(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"))
			base = strings.Trim(unsafeFilename.ReplaceAllString(base, "-"), ".-")
			if base != "" && base != "." && base != ".." {
				if lower := strings.ToLower(base); strings.HasSuffix(lower, ".png") || strings.HasSuffix(lower, ".jpg") || strings.HasSuffix(lower, ".jpeg") || strings.HasSuffix(lower, ".webp") || strings.HasSuffix(lower, ".gif") {
					return base
				}
				return base + ext
			}
		}
	}
	if total == 1 {
		return "screenshot" + ext
	}
	return fmt.Sprintf("screenshot-%d%s", index+1, ext)
}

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

type statusSeenKey struct{}

// statusWatcher notes whether the server answered a specific HTTP status.
type statusWatcher struct {
	code int
	base http.RoundTripper
	seen atomic.Bool
}

func (s *statusWatcher) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := s.base.RoundTrip(r)
	if err == nil && resp.StatusCode == s.code {
		s.seen.Store(true)
		if flag, ok := r.Context().Value(statusSeenKey{}).(*atomic.Bool); ok && flag != nil {
			flag.Store(true)
		}
	}
	return resp, err
}

type headerTransport struct {
	prefix  string
	headers http.Header
	token   string
	tokenFn func(context.Context) (string, error)
	scheme  string
	host    string
	base    http.RoundTripper
}

func (h headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	if h.scheme != "" && (!strings.EqualFold(clone.URL.Scheme, h.scheme) || !strings.EqualFold(clone.URL.Host, h.host)) {
		return h.base.RoundTrip(clone)
	}
	for k, vals := range h.headers {
		if aiv1alpha1.IsForbiddenHeader(k) {
			continue
		}
		for i, v := range vals {
			if i == 0 {
				clone.Header.Set(k, v)
			} else {
				clone.Header.Add(k, v)
			}
		}
	}
	if clone.Header.Get("Authorization") == "" {
		token := h.token
		if h.tokenFn != nil {
			var err error
			token, err = h.tokenFn(r.Context())
			if err != nil {
				if r.Body != nil {
					_ = r.Body.Close()
				}
				if h.prefix != "" {
					return nil, fmt.Errorf("token for MCP server %s: %w", h.prefix, err)
				}
				return nil, fmt.Errorf("token for MCP server: %w", err)
			}
			token = strings.TrimSpace(token)
			if token == "" {
				if r.Body != nil {
					_ = r.Body.Close()
				}
				if h.prefix != "" {
					return nil, fmt.Errorf("token for MCP server %s: empty token", h.prefix)
				}
				return nil, errors.New("token for MCP server: empty token")
			}
		}
		if token != "" {
			clone.Header.Set("Authorization", "Bearer "+token)
		}
	}
	return h.base.RoundTrip(clone)
}

func transport(c *http.Client) http.RoundTripper {
	if c.Transport != nil {
		return c.Transport
	}
	return http.DefaultTransport
}
