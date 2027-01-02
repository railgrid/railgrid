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
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/klog/v2"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
	"github.com/railgrid/railgrid/pkg/addons/sdk/turnauth"
)

// mcpResultMax is the largest result an MCP tool passes to the model inline.
// Larger results are truncated to a head+tail preview (and optionally spilled
// to durable storage via OutputSpiller) rather than discarded outright.
const (
	mcpResultMax        = 64 << 10
	mcpPreviewHeadBytes = 12 << 10
	mcpPreviewTailBytes = 12 << 10
	mcpSnapWindowBytes  = 1 << 10
)

// OutputSpiller persists an oversized MCP text result and returns its readable
// handle (e.g. a toolout-... attachment ID) and the number of bytes stored.
type OutputSpiller func(ctx context.Context, turn TurnInfo, prefix, toolName string, data []byte) (handle string, storedBytes int, err error)

// A session's HTTP client has no timeout of its own: an http.Client timeout
// covers reading the response body too, so it cut every tool call whose
// answer streams for longer, and would cut a stream the session keeps open.
// What bounds a request is its context instead.
const (
	// mcpOpenTimeout bounds connecting to a server and listing its tools.
	mcpOpenTimeout = 60 * time.Second
	// mcpDeleteTimeout bounds HTTP DELETE session-teardown requests issued by
	// go-sdk's StreamableClientTransport.Close() so a blackholed TCP connection
	// cannot leak goroutines or block close indefinitely.
	mcpDeleteTimeout = 5 * time.Second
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
	// SpillOutput optionally persists oversized text results (> mcpResultMax)
	// so the model receives a head+tail preview plus a handle to read slices
	// with read_chat_attachment.
	SpillOutput OutputSpiller
	// Deferrable marks the server's tools and initialize instructions as
	// eligible for prefix-stable deferred loading via PartitionDeferred.
	Deferrable bool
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
	// TurnAssertion, when set, mints or returns a cached signed Ed25519 turn
	// assertion JWT sent per HTTP request in X-Railgrid-Turn-Assertion.
	TurnAssertion func(context.Context) (string, error)
	// CatalogCache optionally caches listed tool catalogs and initialize
	// instructions across turns so cache hits open with zero network calls and
	// dial the server lazily on the first tool call.
	CatalogCache MCPCatalogCache
	// CatalogKey identifies this server's entry in CatalogCache (for example,
	// cluster, API group, version, and token hash).
	CatalogKey string
}

// MCPCatalogTool is the cacheable metadata of one MCP tool.
type MCPCatalogTool struct {
	Name        string
	Description string
	ReadOnly    bool
	InputSchema json.RawMessage
	AppResource string
}

// MCPCatalog is the cacheable result of connecting to an MCP server and
// listing its tools.
type MCPCatalog struct {
	Instructions string
	Tools        []MCPCatalogTool
	Forbidden    bool
}

// MCPCatalogCache stores MCPCatalog entries across turns. Implementations must
// be safe for concurrent use.
type MCPCatalogCache interface {
	Get(key string) (MCPCatalog, bool)
	Set(key string, catalog MCPCatalog)
	Delete(key string)
}

func cloneMCPCatalog(cat MCPCatalog) MCPCatalog {
	out := MCPCatalog{
		Instructions: cat.Instructions,
		Forbidden:    cat.Forbidden,
	}
	if len(cat.Tools) > 0 {
		out.Tools = make([]MCPCatalogTool, len(cat.Tools))
		for i, t := range cat.Tools {
			t.InputSchema = slices.Clone(t.InputSchema)
			out.Tools[i] = t
		}
	}
	return out
}

var errMCPSessionClosed = errors.New("MCP session is closed")

type lazyMCPSession struct {
	dialMu      sync.Mutex
	mu          sync.Mutex
	session     *mcp.ClientSession
	closed      bool
	dialEvicted bool
	dialCancel  context.CancelFunc
	connect     func(context.Context) (*mcp.ClientSession, error)
}

func (l *lazyMCPSession) get(ctx context.Context) (*mcp.ClientSession, error) {
	sess, _, err := l.getWithEvict(ctx)
	return sess, err
}

func (l *lazyMCPSession) getWithEvict(ctx context.Context) (*mcp.ClientSession, bool, error) {
	l.dialMu.Lock()
	defer l.dialMu.Unlock()
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, false, errMCPSessionClosed
	}
	if l.session != nil {
		sess := l.session
		l.mu.Unlock()
		return sess, false, nil
	}
	dialCtx, cancel := context.WithTimeout(ctx, mcpOpenTimeout)
	l.dialCancel = cancel
	l.mu.Unlock()
	defer cancel()

	sess, err := l.connect(dialCtx)

	l.mu.Lock()
	l.dialCancel = nil
	closed := l.closed
	shouldEvict := false
	if err == nil && !closed {
		l.session = sess
		l.dialEvicted = false
	} else if err != nil && !closed && ctx.Err() == nil && l.session == nil && !l.dialEvicted {
		l.dialEvicted = true
		shouldEvict = true
	}
	l.mu.Unlock()

	if closed {
		if err == nil && sess != nil {
			_ = sess.Close()
		}
		return nil, false, errMCPSessionClosed
	}
	if err != nil {
		return nil, shouldEvict, err
	}
	return sess, false, nil
}

func (l *lazyMCPSession) hasSession() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.session != nil
}

func (l *lazyMCPSession) isClosed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.closed
}

func (l *lazyMCPSession) reset(failed *mcp.ClientSession) (cleared, closed bool) {
	if failed == nil {
		l.mu.Lock()
		closed = l.closed
		l.mu.Unlock()
		return false, closed
	}
	l.mu.Lock()
	closed = l.closed
	cleared = !closed && l.session == failed
	if cleared {
		l.session = nil
		l.dialEvicted = true
	}
	l.mu.Unlock()
	if cleared {
		// Close asynchronously so a hung HTTP DELETE on a dead connection
		// cannot block error return or read retry indefinitely.
		go func() { _ = failed.Close() }()
	}
	return cleared, closed
}

var brokenMCPSessionSubstrings = []string{
	"session not found",
	"session expired",
	"unknown session",
	"connection reset",
	"broken pipe",
	"connection closed",
	"unexpected eof",
	": eof",
	// Streamable HTTP SSE/stream drop strings from go-sdk/mcp/streamable.go.
	"request terminated without response",
	"failed to reconnect",
	"retries without progress",
	// %v-wrapped net.ErrClosed and HTTP/2 transport teardown strings.
	"use of closed network connection",
	"http2: server sent goaway",
	"http2: client connection lost",
	"http2: client conn is closed",
	"http2: response body closed",
	"stream error:",
	"closed idle connection",
	// HTTP 410 Gone from go-sdk/mcp/streamable.go (permanently kills session).
	": gone",
}

// isJSONRPCServerError reports whether err carries a genuine JSON-RPC error
// payload returned over a healthy session. go-sdk wraps transport-level
// http.Client.Do errors with its synthetic jsonrpc2.ErrRejected sentinel
// (code -32005, "rejected by transport"), which is excluded here so transport
// failures are still inspected.
func isJSONRPCServerError(err error) bool {
	var rpcErr *jsonrpc.Error
	return errors.As(err, &rpcErr) && (rpcErr.Code != -32005 || rpcErr.Message != "rejected by transport")
}

func isMCPSessionBroken(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errMCPSessionClosed) {
		return false
	}
	// Never run transport or auth substring checks against JSON-RPC error
	// payloads returned over a healthy session.
	if isJSONRPCServerError(err) {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "unauthorized") || strings.Contains(msg, "forbidden") {
		return false
	}
	if errors.Is(err, mcp.ErrSessionMissing) ||
		errors.Is(err, mcp.ErrConnectionClosed) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, net.ErrClosed) {
		return true
	}
	for _, s := range brokenMCPSessionSubstrings {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

func (l *lazyMCPSession) close() error {
	l.mu.Lock()
	l.closed = true
	cancel := l.dialCancel
	l.dialCancel = nil
	sess := l.session
	l.session = nil
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if sess == nil {
		return nil
	}
	return sess.Close()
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
	return ConnectionMCPWithSpill(w, connection, httpClient, nil, false)
}

// ConnectionMCPWithSpill is ConnectionMCP with an optional OutputSpiller for
// oversized text results and deferrable tool-loading flag.
func ConnectionMCPWithSpill(w Workspace, connection string, httpClient *http.Client, spill OutputSpiller, deferrable bool) Source {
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
			SpillOutput:   spill,
			Deferrable:    deferrable,
		}.Open(ctx, turn)
	})
}

// Open connects, lists the server's tools, and keeps the session for the
// turn; Close ends it. The server's instructions become the set's. When
// CatalogCache and CatalogKey are set and hold a cached entry, Open returns
// tools with no network calls and dials lazily on the first tool call.
func (m MCP) Open(ctx context.Context, turn TurnInfo) (Set, error) {
	endpoint := m.endpointFor(turn)
	httpClient := &http.Client{}
	if m.HTTPClient != nil {
		copied := *m.HTTPClient
		httpClient = &copied
	}
	httpClient.Timeout = 0
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	var endpointScheme, endpointHost string
	if parsed, perr := url.Parse(endpoint); perr == nil {
		endpointScheme, endpointHost = parsed.Scheme, parsed.Host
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
	if m.Token != nil {
		authed := *httpClient
		authed.Transport = &RefreshingBearerTransport{
			Base:             transport(httpClient),
			Token:            m.Token,
			Scheme:           endpointScheme,
			Host:             endpointHost,
			PreserveExisting: true,
			ErrorPrefix:      fmt.Sprintf("token for MCP server %s", m.Prefix),
		}
		httpClient = &authed
	}
	if m.TurnAssertion != nil {
		authed := *httpClient
		authed.Transport = NewTurnAssertionTransport(endpoint, m.TurnAssertion, transport(httpClient))
		httpClient = &authed
	}
	if len(headers) > 0 {
		authed := *httpClient
		authed.Transport = headerTransport{headers: headers, scheme: endpointScheme, host: endpointHost, base: transport(httpClient)}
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
	bounded := *httpClient
	bounded.Transport = deleteTimeoutTransport{base: transport(httpClient), timeout: mcpDeleteTimeout}
	httpClient = &bounded
	var clientOptions *mcp.ClientOptions
	if m.NoRoots {
		clientOptions = &mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "railgrid-assistant", Version: "v1"}, clientOptions)
	connectFn := func(dialCtx context.Context) (*mcp.ClientSession, error) {
		dialStart := time.Now()
		if m.Token != nil {
			tok, err := m.Token(dialCtx)
			if err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(dialCtx.Err(), context.Canceled) {
					recordMCPDial("canceled", time.Since(dialStart))
				} else {
					recordMCPDial("error", time.Since(dialStart))
				}
				return nil, fmt.Errorf("token for MCP server %s: %w", m.Prefix, err)
			}
			if strings.TrimSpace(tok) == "" {
				recordMCPDial("error", time.Since(dialStart))
				return nil, fmt.Errorf("token for MCP server %s: empty token", m.Prefix)
			}
		}
		var dialUnauth atomic.Bool
		if unauth != nil {
			dialCtx = context.WithValue(dialCtx, statusSeenKey{code: http.StatusUnauthorized}, &dialUnauth)
		}
		var dialRefused atomic.Bool
		if refused != nil {
			dialCtx = context.WithValue(dialCtx, statusSeenKey{code: http.StatusForbidden}, &dialRefused)
		}
		// The session outlives dialCtx: the SDK detaches its connection from
		// the context it connects with.
		sess, err := client.Connect(dialCtx, &mcp.StreamableClientTransport{
			Endpoint: endpoint, HTTPClient: httpClient, DisableStandaloneSSE: true,
		}, nil)
		if err != nil {
			err = redactTurnTokenError(err)
			if dialUnauth.Load() {
				recordMCPDial("unauthorized", time.Since(dialStart))
				return nil, fmt.Errorf("OAuth token for MCP server %s was rejected (401 Unauthorized); reconnect it in AI → Tool connections: %w", m.Prefix, err)
			}
			if dialRefused.Load() {
				recordMCPDial("forbidden", time.Since(dialStart))
			} else if errors.Is(err, context.Canceled) || errors.Is(dialCtx.Err(), context.Canceled) {
				recordMCPDial("canceled", time.Since(dialStart))
			} else {
				recordMCPDial("error", time.Since(dialStart))
			}
			return nil, fmt.Errorf("connecting to MCP server %s: %w", m.Prefix, err)
		}
		recordMCPDial("ok", time.Since(dialStart))
		return sess, nil
	}

	prefix := sanitize(m.Prefix)
	allowedGroups := slices.Clone(m.AllowedSourceGroups)
	showImages := m.ShowImages || len(allowedGroups) > 0
	persistImage := m.PersistImage
	spillOutput := m.SpillOutput
	buildSet := func(cat MCPCatalog, lazy *lazyMCPSession) Set {
		set := Set{Close: lazy.close}
		if strings.TrimSpace(cat.Instructions) != "" {
			line := fmt.Sprintf("Instructions of the %s tools:\n%s", prefix, strings.TrimSpace(cat.Instructions))
			if m.Deferrable {
				if len(cat.Tools) > 0 {
					set.GroupInstructions = map[string][]string{prefix: {line}}
				}
			} else {
				set.Instructions = append(set.Instructions, line)
			}
		}
		for _, t := range cat.Tools {
			name := t.Name
			// The MCP App the tool names, kept on each call's receipt.
			var app func(result string) *AppReceipt
			if t.AppResource != "" && m.AppConnection != "" {
				uri := t.AppResource
				app = func(result string) *AppReceipt { return appReceipt(m.AppConnection, uri, result) }
			}
			readOnly := t.ReadOnly
			tool := Tool{
				Name:        clipName(prefix + "__" + sanitize(name)),
				Description: clip(t.Description, 1000),
				Effect:      assistant.ToolWrite,
				Approval:    ApprovalOnRequest,
				Exec: func(ctx context.Context, args json.RawMessage) (string, error) {
					sess, shouldEvict, err := lazy.getWithEvict(ctx)
					if err != nil {
						if shouldEvict && m.CatalogCache != nil && m.CatalogKey != "" && !lazy.hasSession() {
							m.CatalogCache.Delete(m.CatalogKey)
							recordMCPCatalogCache("evict")
						}
						return "", err
					}
					res, isAppErr, callUnauth, timedOut, err := callMCP(ctx, sess, turn, m.Prefix, name, args, m.callTimeout, app, allowedGroups, showImages, persistImage, spillOutput, unauth)
					if err == nil || isAppErr || callUnauth || timedOut || ctx.Err() != nil || !isMCPSessionBroken(err) {
						return res, err
					}
					cleared, closed := lazy.reset(sess)
					if closed {
						return "", errMCPSessionClosed
					}
					if cleared && m.CatalogCache != nil && m.CatalogKey != "" {
						m.CatalogCache.Delete(m.CatalogKey)
						recordMCPCatalogCache("evict")
					}
					if !readOnly {
						recordMCPReconnect("reset_write_no_retry")
						return "", fmt.Errorf("MCP session for %s was lost during write tool %s (not retried to avoid duplicate side effects; session reset for subsequent calls): %w", m.Prefix, name, err)
					}
					newSess, retryEvict, gerr := lazy.getWithEvict(ctx)
					if gerr != nil {
						if errors.Is(gerr, errMCPSessionClosed) {
							return "", gerr
						}
						if retryEvict && m.CatalogCache != nil && m.CatalogKey != "" && !lazy.hasSession() {
							m.CatalogCache.Delete(m.CatalogKey)
							recordMCPCatalogCache("evict")
						}
						if ctx.Err() == nil {
							recordMCPReconnect("retried_error")
						}
						return "", gerr
					}
					res, retryAppErr, retryUnauth, retryTimedOut, retryErr := callMCP(ctx, newSess, turn, m.Prefix, name, args, m.callTimeout, app, allowedGroups, showImages, persistImage, spillOutput, unauth)
					if retryErr != nil {
						if errors.Is(retryErr, errMCPSessionClosed) || lazy.isClosed() {
							return "", errMCPSessionClosed
						}
						if !retryAppErr && !retryUnauth && !retryTimedOut && ctx.Err() == nil && isMCPSessionBroken(retryErr) {
							retryCleared, retryClosed := lazy.reset(newSess)
							if retryClosed {
								return "", errMCPSessionClosed
							}
							if retryCleared && m.CatalogCache != nil && m.CatalogKey != "" {
								m.CatalogCache.Delete(m.CatalogKey)
								recordMCPCatalogCache("evict")
							}
						}
						// A tool-level application error (result.IsError) or caller
						// cancellation means the reconnect itself did not fail;
						// only record transport/auth/timeout/protocol retry failures.
						if !retryAppErr && ctx.Err() == nil {
							recordMCPReconnect("retried_error")
						}
						return "", retryErr
					}
					recordMCPReconnect("retried_ok")
					return res, nil
				},
			}
			if m.Deferrable {
				tool.DeferredGroup = prefix
			}
			if t.ReadOnly {
				tool.Effect = assistant.ToolRead
			}
			if len(t.InputSchema) > 0 {
				tool.Schema = slices.Clone(t.InputSchema)
			}
			set.Tools = append(set.Tools, tool)
		}
		return set
	}

	if m.CatalogCache != nil && m.CatalogKey != "" {
		if cat, ok := m.CatalogCache.Get(m.CatalogKey); ok {
			if cat.Forbidden {
				if m.ForbiddenIsNone {
					recordMCPCatalogCache("hit_forbidden")
					return Set{}, nil
				}
				recordMCPCatalogCache("miss")
			} else {
				recordMCPCatalogCache("hit")
				return buildSet(cat, &lazyMCPSession{connect: connectFn}), nil
			}
		} else {
			recordMCPCatalogCache("miss")
		}
	}

	openCtx, cancel := context.WithTimeout(ctx, mcpOpenTimeout)
	defer cancel()
	session, err := connectFn(openCtx)
	if err != nil {
		if refused != nil && refused.seen.Load() {
			klog.FromContext(ctx).V(2).Info("MCP server returned 403 Forbidden; omitting tools", "server", m.Prefix, "endpoint", endpoint)
			if m.CatalogCache != nil && m.CatalogKey != "" && ctx.Err() == nil {
				m.CatalogCache.Set(m.CatalogKey, MCPCatalog{Forbidden: true})
			}
			return Set{}, nil
		}
		return Set{}, err
	}
	listCtx := openCtx
	var listUnauth atomic.Bool
	if unauth != nil {
		listCtx = context.WithValue(listCtx, statusSeenKey{code: http.StatusUnauthorized}, &listUnauth)
	}
	var listRefused atomic.Bool
	if refused != nil {
		listCtx = context.WithValue(listCtx, statusSeenKey{code: http.StatusForbidden}, &listRefused)
	}
	listed, err := session.ListTools(listCtx, &mcp.ListToolsParams{})
	if err != nil {
		err = redactTurnTokenError(err)
		_ = session.Close()
		if listRefused.Load() {
			klog.FromContext(ctx).V(2).Info("MCP server returned 403 Forbidden listing tools; omitting tools", "server", m.Prefix, "endpoint", endpoint)
			if m.CatalogCache != nil && m.CatalogKey != "" && ctx.Err() == nil {
				m.CatalogCache.Set(m.CatalogKey, MCPCatalog{Forbidden: true})
			}
			return Set{}, nil
		}
		if listUnauth.Load() {
			return Set{}, fmt.Errorf("OAuth token for MCP server %s was rejected (401 Unauthorized); reconnect it in AI → Tool connections: %w", m.Prefix, err)
		}
		return Set{}, fmt.Errorf("listing the tools of MCP server %s: %w", m.Prefix, err)
	}
	cat := MCPCatalog{}
	if result := session.InitializeResult(); result != nil {
		cat.Instructions = result.Instructions
	}
	if len(listed.Tools) > 0 {
		cat.Tools = make([]MCPCatalogTool, 0, len(listed.Tools))
		for _, t := range listed.Tools {
			ct := MCPCatalogTool{
				Name:        t.Name,
				Description: t.Description,
				ReadOnly:    t.Annotations != nil && t.Annotations.ReadOnlyHint,
			}
			if uri, ok := MCPAppResourceURI(t.Meta); ok {
				ct.AppResource = uri
			}
			if t.InputSchema != nil {
				if schema, err := json.Marshal(t.InputSchema); err == nil {
					ct.InputSchema = schema
				}
			}
			cat.Tools = append(cat.Tools, ct)
		}
	}
	if m.CatalogCache != nil && m.CatalogKey != "" && ctx.Err() == nil {
		m.CatalogCache.Set(m.CatalogKey, cloneMCPCatalog(cat))
	}
	lazy := &lazyMCPSession{session: session, connect: connectFn}
	return buildSet(cat, lazy), nil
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

func callMCP(ctx context.Context, session *mcp.ClientSession, turn TurnInfo, prefix, name string, raw json.RawMessage, timeout func(string, map[string]any) time.Duration, app func(string) *AppReceipt, allowedGroups []string, showImages bool, persistImage func(ctx context.Context, turn TurnInfo, filename, mediaType string, data []byte) (*ImageReceipt, error), spillOutput OutputSpiller, unauth *statusWatcher) (string, bool, bool, bool, error) {
	args, err := objectArgs(raw)
	if err != nil {
		return "", true, false, false, err
	}
	// ctx carries the turn's deadline; the call's own can only be sooner.
	ctx, cancel := context.WithTimeout(ctx, timeout(name, args))
	defer cancel()
	var callUnauth atomic.Bool
	if unauth != nil {
		ctx = context.WithValue(ctx, statusSeenKey{code: http.StatusUnauthorized}, &callUnauth)
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		if callUnauth.Load() || (unauth != nil && !isJSONRPCServerError(err) && strings.Contains(strings.ToLower(err.Error()), "unauthorized")) {
			return "", false, true, false, fmt.Errorf("OAuth token for MCP server %s was rejected (401 Unauthorized); reconnect it in AI → Tool connections: %w", prefix, err)
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			if errors.Is(err, context.DeadlineExceeded) {
				return "", false, false, true, fmt.Errorf("the tool %s did not answer before its deadline: %w", name, err)
			}
			return "", false, false, true, fmt.Errorf("the tool %s did not answer before its deadline (%w): %w", name, context.DeadlineExceeded, err)
		}
		return "", false, false, false, err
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
		return "", true, false, false, errors.New(clip(text, 2000))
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
		text = strings.ToValidUTF8(text, "\uFFFD")
		var handle string
		var storedBytes int
		if spillOutput != nil {
			h, n, serr := spillOutput(ctx, turn, prefix, name, []byte(text))
			if serr != nil {
				recordMCPSpill("spill_error")
				klog.FromContext(ctx).V(2).Info("could not spill oversized MCP tool output", "server", prefix, "tool", name, "bytes", len(text), "err", serr)
			} else {
				recordMCPSpill("spilled")
				handle, storedBytes = h, n
			}
		} else {
			recordMCPSpill("truncated_no_spill")
		}
		text = truncateMCPResult(text, handle, storedBytes)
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
	return text, false, false, false, nil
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

func truncateMCPResult(text, handle string, storedBytes int) string {
	totalBytes := len(text)
	totalLines := strings.Count(text, "\n") + 1

	headEnd := min(mcpPreviewHeadBytes, totalBytes)
	for headEnd > 0 && !utf8.RuneStart(text[headEnd]) {
		headEnd--
	}
	if searchStart := max(headEnd-mcpSnapWindowBytes, 0); headEnd > searchStart {
		if nl := strings.LastIndexByte(text[searchStart:headEnd], '\n'); nl >= 0 {
			headEnd = searchStart + nl
		}
	}

	tailStart := max(totalBytes-mcpPreviewTailBytes, 0)
	for tailStart < totalBytes && !utf8.RuneStart(text[tailStart]) {
		tailStart++
	}
	if searchEnd := min(tailStart+mcpSnapWindowBytes, totalBytes); searchEnd > tailStart {
		if nl := strings.IndexByte(text[tailStart:searchEnd], '\n'); nl >= 0 {
			tailStart = tailStart + nl + 1
		}
	}

	if headEnd >= tailStart {
		return text
	}

	head := text[:headEnd]
	middle := text[headEnd:tailStart]
	tail := text[tailStart:]
	omittedBytes := len(middle)
	omittedLines := strings.Count(middle, "\n")

	var hint string
	if handle != "" {
		hint = fmt.Sprintf(
			"Full output (%d bytes) saved as attachmentID %q; call read_chat_attachment with attachmentID=%q, offset=%d, limit=65536 to inspect omitted sections.",
			storedBytes, handle, handle, len(head),
		)
		if storedBytes < totalBytes {
			hint += fmt.Sprintf(" (Note: stored output was capped at %d of %d bytes.)", storedBytes, totalBytes)
		}
	} else {
		hint = fmt.Sprintf("Output exceeded the %d-byte inline limit; narrow the query or command if you need the omitted middle.", mcpResultMax)
	}

	return fmt.Sprintf(
		"%s\n\n[... output truncated: omitted %d bytes (~%d lines) of %d bytes (%d lines) total. %s ...]\n\n%s",
		head, omittedBytes, omittedLines, totalBytes, totalLines, hint, tail,
	)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

type statusSeenKey struct{ code int }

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
		if flag, ok := r.Context().Value(statusSeenKey{code: s.code}).(*atomic.Bool); ok && flag != nil {
			flag.Store(true)
		}
	}
	return resp, err
}

type headerTransport struct {
	headers http.Header
	token   string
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
		if aiv1alpha1.IsForbiddenHeader(k) || strings.EqualFold(k, turnauth.HeaderTurnAssertion) {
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
	if h.token != "" && clone.Header.Get("Authorization") == "" {
		clone.Header.Set("Authorization", "Bearer "+h.token)
	}
	return h.base.RoundTrip(clone)
}

// NewTurnAssertionTransport returns a RoundTripper that attaches a signed
// X-Railgrid-Turn-Assertion header only on requests matching endpoint's
// normalized origin (scheme + host with default ports stripped).
func NewTurnAssertionTransport(endpoint string, assertion func(context.Context) (string, error), base http.RoundTripper) http.RoundTripper {
	var scheme, host string
	if parsed, err := url.Parse(strings.TrimSpace(endpoint)); err == nil {
		scheme, host = normalizeOrigin(parsed.Scheme, parsed.Host)
	}
	return turnAssertionTransport{
		assertion: assertion,
		scheme:    scheme,
		host:      host,
		base:      base,
	}
}

func normalizeOrigin(rawScheme, rawHost string) (string, string) {
	scheme := strings.ToLower(strings.TrimSpace(rawScheme))
	if scheme != "http" && scheme != "https" {
		return "", ""
	}
	u, err := url.Parse(scheme + "://" + strings.TrimSpace(rawHost))
	if err != nil || u.Hostname() == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return "", ""
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port != "" && (scheme != "https" || port != "443") && (scheme != "http" || port != "80") {
		return scheme, net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		return scheme, "[" + host + "]"
	}
	return scheme, host
}

type turnAssertionTransport struct {
	assertion func(context.Context) (string, error)
	scheme    string
	host      string
	base      http.RoundTripper
}

func (t turnAssertionTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	closeBody := func() {
		if r.Body != nil {
			_ = r.Body.Close()
		}
	}
	clone := r.Clone(r.Context())
	wantScheme, wantHost := normalizeOrigin(t.scheme, t.host)
	if wantScheme == "" || wantHost == "" || clone.URL == nil {
		clone.Header.Del(turnauth.HeaderTurnAssertion)
		closeBody()
		return nil, errors.New("signing turn assertion: invalid target origin")
	}
	reqScheme, reqHost := normalizeOrigin(clone.URL.Scheme, clone.URL.Host)
	if reqScheme == "" || reqHost == "" || reqScheme != wantScheme || reqHost != wantHost {
		clone.Header.Del(turnauth.HeaderTurnAssertion)
		return base.RoundTrip(clone)
	}
	if t.assertion == nil {
		clone.Header.Del(turnauth.HeaderTurnAssertion)
		closeBody()
		return nil, errors.New("signing turn assertion: no signer configured")
	}
	tok, err := t.assertion(clone.Context())
	if err != nil {
		clone.Header.Del(turnauth.HeaderTurnAssertion)
		closeBody()
		return nil, fmt.Errorf("signing turn assertion: %w", err)
	}
	if tok = strings.TrimSpace(tok); tok == "" {
		clone.Header.Del(turnauth.HeaderTurnAssertion)
		closeBody()
		return nil, errors.New("signing turn assertion: empty token")
	}
	clone.Header.Set(turnauth.HeaderTurnAssertion, tok)
	return base.RoundTrip(clone)
}

type deleteTimeoutTransport struct {
	base    http.RoundTripper
	timeout time.Duration
}

type cancelOnCloseBody struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (b *cancelOnCloseBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.cancel)
	return err
}

func (t deleteTimeoutTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodDelete || t.timeout <= 0 {
		return t.base.RoundTrip(r)
	}
	ctx, cancel := context.WithTimeout(r.Context(), t.timeout)
	resp, err := t.base.RoundTrip(r.WithContext(ctx))
	if err != nil {
		cancel()
		return nil, err
	}
	if resp == nil || resp.Body == nil {
		cancel()
		return resp, nil
	}
	resp.Body = &cancelOnCloseBody{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

func transport(c *http.Client) http.RoundTripper {
	if c.Transport != nil {
		return c.Transport
	}
	return http.DefaultTransport
}
