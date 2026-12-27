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

// Package mcpproxy provides the single runner-local loopback HTTP reverse proxy
// shared by the runner server and ACP session pools. It keeps real upstream MCP
// bearer tokens out of harness subprocesses and ACP payloads while allowing
// in-place token rotation mid-turn and server-table swaps between turns.
package mcpproxy

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// ServerNamePattern matches valid remote MCP server names accepted by Railgrid runners.
var ServerNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// MaxTokenBytes bounds a remote MCP server bearer token.
const MaxTokenBytes = 4096

// ValidateToken validates a single upstream MCP bearer token.
func ValidateToken(name, token string) error {
	if token == "" {
		return fmt.Errorf("harnessCredential mcpServers %s token is empty", name)
	}
	if len(token) > MaxTokenBytes {
		return fmt.Errorf("harnessCredential mcpServers %s token is oversized", name)
	}
	for _, r := range token {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("harnessCredential mcpServers %s token contains invalid whitespace", name)
		}
	}
	return nil
}

type upstream struct {
	target *url.URL
	token  string
}

type session struct {
	secret     string
	servers    map[string]upstream
	cleared    bool
	sawCleared atomic.Bool
}

// Proxy is a runner-local loopback HTTP reverse proxy exposing stable local MCP
// URLs and per-session secrets to long-lived ACP child processes.
type Proxy struct {
	listener      net.Listener
	server        *http.Server
	baseURL       string
	transport     http.RoundTripper
	ownsTransport bool

	mu       sync.RWMutex
	sessions map[string]*session
	closed   bool
}

// New binds a loopback listener on an ephemeral port and starts serving
// streamable-HTTP / SSE MCP requests. When transport is nil, a cloned
// *http.Transport is used and closed on shutdown.
func New(transport http.RoundTripper) (*Proxy, error) {
	ownsTransport := false
	if transport == nil {
		if dt, ok := http.DefaultTransport.(*http.Transport); ok {
			transport = dt.Clone()
			ownsTransport = true
		} else {
			transport = http.DefaultTransport
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("binding MCP proxy: %w", err)
	}
	p := &Proxy{
		listener:      ln,
		baseURL:       "http://" + ln.Addr().String(),
		transport:     transport,
		ownsTransport: ownsTransport,
		sessions:      make(map[string]*session),
	}
	p.server = &http.Server{
		Handler:           http.HandlerFunc(p.serveHTTP),
		ReadHeaderTimeout: 10 * time.Second,
		// No WriteTimeout so SSE / streaming MCP responses stay open.
	}
	go func() {
		err := p.server.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			_ = ln.Close()
		}
	}()
	return p, nil
}

// BaseURL returns the proxy's loopback base URL (e.g. "http://127.0.0.1:12345").
func (p *Proxy) BaseURL() string {
	return p.baseURL
}

// UpdateSession validates and atomically replaces the upstream MCP server table
// for sessionKey, returning rewritten harness.MCPServer entries pointing at the
// loopback proxy with a stable per-session local bearer secret.
func (p *Proxy) UpdateSession(sessionKey string, servers []harness.MCPServer) ([]harness.MCPServer, string, error) {
	if strings.TrimSpace(sessionKey) == "" || sessionKey == "." || sessionKey == ".." || strings.ContainsAny(sessionKey, "/\\\r\n\x00") {
		return nil, "", fmt.Errorf("invalid MCP proxy session key %q", sessionKey)
	}
	if len(servers) == 0 {
		p.ClearSessionServers(sessionKey)
		return nil, "", nil
	}
	upstreams := make(map[string]upstream, len(servers))
	for _, s := range servers {
		if !ServerNamePattern.MatchString(s.Name) {
			return nil, "", fmt.Errorf("remote MCP server name %q is not a valid server name", s.Name)
		}
		if _, dup := upstreams[s.Name]; dup {
			return nil, "", fmt.Errorf("remote MCP server %q is named twice", s.Name)
		}
		if s.URL == "" {
			return nil, "", fmt.Errorf("remote MCP server %q has no usable url or token", s.Name)
		}
		if err := ValidateToken(s.Name, s.Token); err != nil {
			return nil, "", err
		}
		if strings.Contains(s.URL, "#") {
			return nil, "", fmt.Errorf("remote MCP server %q url must not contain fragment", s.Name)
		}
		parsed, err := url.Parse(s.URL)
		if err != nil || parsed.Host == "" {
			return nil, "", fmt.Errorf("remote MCP server %q has an invalid url", s.Name)
		}
		if parsed.User != nil || parsed.Fragment != "" {
			return nil, "", fmt.Errorf("remote MCP server %q url must not contain userinfo or fragment", s.Name)
		}
		switch parsed.Scheme {
		case "https":
		case "http":
			host := parsed.Hostname()
			ip := net.ParseIP(host)
			if !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
				return nil, "", fmt.Errorf("remote MCP server %q plain http url must target loopback", s.Name)
			}
		default:
			return nil, "", fmt.Errorf("remote MCP server %q has an invalid url scheme", s.Name)
		}
		upstreams[s.Name] = upstream{
			target: parsed,
			token:  s.Token,
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, "", errors.New("MCP proxy is closed")
	}
	sess := p.sessions[sessionKey]
	if sess == nil {
		secret, err := randomHexSecret(32)
		if err != nil {
			return nil, "", err
		}
		sess = &session{secret: secret}
		p.sessions[sessionKey] = sess
	}
	sess.servers = upstreams
	sess.cleared = false
	sess.sawCleared.Store(false)

	proxied := make([]harness.MCPServer, 0, len(servers))
	escapedKey := url.PathEscape(sessionKey)
	for _, s := range servers {
		proxied = append(proxied, harness.MCPServer{
			Name:         s.Name,
			URL:          fmt.Sprintf("%s/mcp/%s/%s", p.baseURL, escapedKey, url.PathEscape(s.Name)),
			Token:        sess.secret,
			AllowedTools: append([]string(nil), s.AllowedTools...),
		})
	}
	return proxied, sess.secret, nil
}

// UpdateTokens atomically swaps upstream bearer tokens for named servers on an
// existing sessionKey without changing local URLs or the local session secret.
func (p *Proxy) UpdateTokens(sessionKey string, tokens map[string]string) error {
	if len(tokens) == 0 {
		return errors.New("tokens map must not be empty")
	}
	for name, token := range tokens {
		if err := ValidateToken(name, token); err != nil {
			return err
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("MCP proxy is closed")
	}
	sess := p.sessions[sessionKey]
	if sess == nil || len(sess.servers) == 0 {
		return fmt.Errorf("mcp proxy session %q has no active servers", sessionKey)
	}
	for name := range tokens {
		if _, ok := sess.servers[name]; !ok {
			return fmt.Errorf("unknown mcp server %q", name)
		}
	}
	for name, token := range tokens {
		u := sess.servers[name]
		u.token = token
		sess.servers[name] = u
	}
	return nil
}

// ClearSessionServers clears upstream MCP routes for sessionKey while keeping
// its local secret registered so stray idle calls receive 404 instead of
// hitting a closed port.
func (p *Proxy) ClearSessionServers(sessionKey string) {
	p.mu.Lock()
	if sess := p.sessions[sessionKey]; sess != nil {
		sess.servers = nil
		sess.cleared = true
		sess.sawCleared.Store(false)
	}
	p.mu.Unlock()
}

// SawClearedRequest reports whether sessionKey received a request for a cleared
// MCP route while idle since its last UpdateSession or ClearSessionServers call.
// Pooled ACP harnesses that latch an MCP server as failed after seeing 404
// should be recycled rather than reused.
func (p *Proxy) SawClearedRequest(sessionKey string) bool {
	p.mu.RLock()
	sess := p.sessions[sessionKey]
	p.mu.RUnlock()
	return sess != nil && sess.sawCleared.Load()
}

// RemoveSession drops all upstream MCP routes and revokes the local secret for
// sessionKey. Subsequent requests to its URLs immediately receive 401.
func (p *Proxy) RemoveSession(sessionKey string) {
	p.mu.Lock()
	delete(p.sessions, sessionKey)
	p.mu.Unlock()
}

// Close shuts down the loopback server and clears all registered sessions.
func (p *Proxy) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.sessions = make(map[string]*session)
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := p.server.Shutdown(ctx)
	if err != nil {
		err = errors.Join(err, p.server.Close())
		_ = p.listener.Close()
	}
	if p.ownsTransport {
		if ht, ok := p.transport.(*http.Transport); ok {
			ht.CloseIdleConnections()
		}
	}
	return err
}

func (p *Proxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	gotToken, ok := bearerToken(r.Header.Get("Authorization"))
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// Expected path: /mcp/{sessionKey}/{serverName} (no trailing path suffix).
	escaped := r.URL.EscapedPath()
	trimmed, ok := strings.CutPrefix(escaped, "/mcp/")
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	rawKey, rawServer, ok := strings.Cut(trimmed, "/")
	if !ok || rawKey == "" || rawServer == "" || strings.Contains(rawServer, "/") {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	sessionKey, err := url.PathUnescape(rawKey)
	if err != nil || sessionKey == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	serverName, err := url.PathUnescape(rawServer)
	if err != nil || serverName == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	p.mu.RLock()
	sess := p.sessions[sessionKey]
	var (
		secret  string
		up      upstream
		found   bool
		cleared bool
	)
	if sess != nil {
		secret = sess.secret
		up, found = sess.servers[serverName]
		cleared = sess.cleared
	}
	if sess == nil || subtle.ConstantTimeCompare([]byte(gotToken), []byte(secret)) != 1 {
		p.mu.RUnlock()
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.URL.Path != "/mcp/"+sessionKey+"/"+serverName || !found {
		if cleared && r.URL.Path == "/mcp/"+sessionKey+"/"+serverName {
			sess.sawCleared.Store(true)
		}
		p.mu.RUnlock()
		http.NotFound(w, r)
		return
	}
	p.mu.RUnlock()

	target := *up.target

	// httputil.ReverseProxy invokes Transport.RoundTrip directly and never
	// follows HTTP redirects, ensuring upstream bearer tokens are never leaked.
	proxy := &httputil.ReverseProxy{
		Transport:     p.transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = target.Scheme
			pr.Out.URL.Host = target.Host
			pr.Out.URL.Path = target.Path
			pr.Out.URL.RawPath = target.RawPath
			pr.Out.URL.RawQuery = mergeQuery(target.RawQuery, pr.In.URL.RawQuery)
			pr.Out.Host = target.Host
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Set("Authorization", "Bearer "+up.token)
		},
		ErrorHandler: func(rw http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(rw, "upstream mcp request failed", http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r)
}

func mergeQuery(targetQuery, incomingQuery string) string {
	if targetQuery == "" {
		return incomingQuery
	}
	if incomingQuery == "" {
		return targetQuery
	}
	targetVals, err1 := url.ParseQuery(targetQuery)
	incomingVals, err2 := url.ParseQuery(incomingQuery)
	if err1 != nil {
		return targetQuery
	}
	if err2 != nil {
		return targetVals.Encode()
	}
	merged := make(url.Values, len(targetVals)+len(incomingVals))
	for k, v := range incomingVals {
		merged[k] = append([]string(nil), v...)
	}
	// Preserve target-configured query parameters (e.g. tools=workspace&turn=<id>).
	for k, v := range targetVals {
		merged[k] = append([]string(nil), v...)
	}
	return merged.Encode()
}

func bearerToken(header string) (string, bool) {
	scheme, token, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok || !strings.EqualFold(scheme, "bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}

func randomHexSecret(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generating MCP proxy secret: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
