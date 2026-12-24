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

package server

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
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// mcpAuthProxy is a per-attempt loopback HTTP reverse proxy that keeps real
// upstream MCP bearer tokens out of the harness subprocess and ACP payloads.
// The harness receives http://127.0.0.1:<port>/mcp/<name> and an attempt-local
// random nonce; the proxy verifies the nonce, strips it, and injects the latest
// upstream bearer token on every forwarded request.
type mcpAuthProxy struct {
	listener  net.Listener
	server    *http.Server
	transport *http.Transport
	nonce     string
	addr      string
	servers   []harness.MCPServer // metadata only (Name, AllowedTools); never holds upstream tokens

	mu      sync.RWMutex
	targets map[string]*url.URL
	tokens  map[string]string

	closeOnce sync.Once
}

func validateMCPServerToken(name, token string) error {
	if token == "" {
		return fmt.Errorf("harnessCredential mcpServers %s token is empty", name)
	}
	if len(token) > maxMCPServerTokenBytes {
		return fmt.Errorf("harnessCredential mcpServers %s token is oversized", name)
	}
	for _, r := range token {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("harnessCredential mcpServers %s token contains invalid whitespace", name)
		}
	}
	return nil
}

func startMCPAuthProxy(servers []harness.MCPServer) (*mcpAuthProxy, error) {
	if len(servers) == 0 {
		return nil, nil
	}
	nonceBytes := make([]byte, 32)
	if _, err := rand.Read(nonceBytes); err != nil {
		return nil, fmt.Errorf("generate mcp proxy nonce: %w", err)
	}
	targets := make(map[string]*url.URL, len(servers))
	tokens := make(map[string]string, len(servers))
	meta := make([]harness.MCPServer, 0, len(servers))
	for _, s := range servers {
		if err := validateMCPServerURL(s.URL); err != nil {
			return nil, fmt.Errorf("mcp proxy server %s url: %w", s.Name, err)
		}
		if err := validateMCPServerToken(s.Name, s.Token); err != nil {
			return nil, err
		}
		u, err := url.Parse(s.URL)
		if err != nil {
			return nil, fmt.Errorf("mcp proxy server %s url: %w", s.Name, err)
		}
		targets[s.Name] = u
		tokens[s.Name] = s.Token
		meta = append(meta, harness.MCPServer{
			Name:         s.Name,
			AllowedTools: append([]string(nil), s.AllowedTools...),
		})
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen mcp auth proxy: %w", err)
	}
	var tr *http.Transport
	if def, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = def.Clone()
	} else {
		tr = &http.Transport{}
	}

	p := &mcpAuthProxy{
		listener:  ln,
		transport: tr,
		nonce:     hex.EncodeToString(nonceBytes),
		addr:      ln.Addr().String(),
		servers:   meta,
		targets:   targets,
		tokens:    tokens,
	}
	p.server = &http.Server{
		Handler:           p.handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = p.server.Serve(ln)
	}()
	return p, nil
}

func (p *mcpAuthProxy) proxiedServers() []harness.MCPServer {
	out := make([]harness.MCPServer, len(p.servers))
	for i, s := range p.servers {
		out[i] = harness.MCPServer{
			Name:         s.Name,
			URL:          "http://" + p.addr + "/mcp/" + s.Name,
			Token:        p.nonce,
			AllowedTools: append([]string(nil), s.AllowedTools...),
		}
	}
	return out
}

func (p *mcpAuthProxy) updateTokens(updates map[string]string) error {
	if len(updates) == 0 {
		return errors.New("tokens map must not be empty")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for name, token := range updates {
		if _, ok := p.targets[name]; !ok {
			return fmt.Errorf("unknown mcp server %q", name)
		}
		if err := validateMCPServerToken(name, token); err != nil {
			return err
		}
	}
	for name, token := range updates {
		p.tokens[name] = token
	}
	return nil
}

func (p *mcpAuthProxy) close() {
	p.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := p.server.Shutdown(ctx); err != nil {
			_ = p.server.Close()
		}
		_ = p.listener.Close()
		p.transport.CloseIdleConnections()
	})
}

func (p *mcpAuthProxy) authorize(r *http.Request) bool {
	scheme, token, ok := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	presented := strings.TrimSpace(token)
	return subtle.ConstantTimeCompare([]byte(presented), []byte(p.nonce)) == 1
}

func (p *mcpAuthProxy) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !p.authorize(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		rest, ok := strings.CutPrefix(r.URL.Path, "/mcp/")
		if !ok || rest == "" {
			http.NotFound(w, r)
			return
		}
		name, suffix, hasSlash := strings.Cut(rest, "/")
		p.mu.RLock()
		target := p.targets[name]
		upstreamToken := p.tokens[name]
		p.mu.RUnlock()
		if target == nil || upstreamToken == "" {
			http.NotFound(w, r)
			return
		}
		proxy := &httputil.ReverseProxy{
			// Flush immediately so Streamable HTTP / SSE responses are never buffered.
			FlushInterval: -1,
			// http.Transport.RoundTrip does not follow redirects, so upstream
			// bearer tokens are never forwarded to a redirect target.
			Transport: p.transport,
			Rewrite: func(pr *httputil.ProxyRequest) {
				out := pr.Out
				out.URL.Scheme = target.Scheme
				out.URL.Host = target.Host
				out.Host = target.Host
				out.URL.Path = joinMCPProxyPath(target.Path, suffix, hasSlash)
				out.URL.RawPath = ""
				out.URL.RawQuery = mergeMCPProxyQuery(target.RawQuery, pr.In.URL.RawQuery)
				out.Header.Del("Authorization")
				out.Header.Set("Authorization", "Bearer "+upstreamToken)
			},
			ErrorHandler: func(rw http.ResponseWriter, _ *http.Request, _ error) {
				http.Error(rw, "upstream mcp request failed", http.StatusBadGateway)
			},
		}
		proxy.ServeHTTP(w, r)
	})
}

func joinMCPProxyPath(targetPath, suffix string, hasSlash bool) string {
	if !hasSlash || suffix == "" {
		if hasSlash && !strings.HasSuffix(targetPath, "/") {
			return targetPath + "/"
		}
		return targetPath
	}
	return strings.TrimSuffix(targetPath, "/") + "/" + suffix
}

func mergeMCPProxyQuery(targetQuery, incomingQuery string) string {
	if targetQuery == "" {
		return incomingQuery
	}
	if incomingQuery == "" {
		return targetQuery
	}
	targetVals, err1 := url.ParseQuery(targetQuery)
	incomingVals, err2 := url.ParseQuery(incomingQuery)
	if err1 != nil || err2 != nil {
		return targetQuery + "&" + incomingQuery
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

// RefreshMCPTokens updates the in-memory upstream bearer tokens for a live
// attempt's local MCP auth proxy without restarting the harness subprocess.
func (r *Runner) RefreshMCPTokens(_ context.Context, request runner.RefreshMCPTokensRequest) (runner.Receipt, error) {
	if err := validateMutationIdentity(request.TaskID, request.AttemptID, request.AttemptEpoch, request.RequestID); err != nil {
		return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
	}
	if request.ProtocolVersion != runner.ProtocolVersion {
		return runner.Receipt{}, protocolError(runner.ErrorUnsupportedVersion, false, "unsupported protocol version", nil)
	}
	if len(request.Tokens) == 0 {
		return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, "tokens map must not be empty", nil)
	}
	for name, token := range request.Tokens {
		if err := validateMCPServerToken(name, token); err != nil {
			return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil)
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	attempt, err := r.attemptForMutationLocked(request.TaskID, request.AttemptID, request.AttemptEpoch)
	if err != nil {
		return runner.Receipt{}, err
	}
	receipt := receiptForResponse(attempt.Receipt)
	if attempt.Receipt.Phase.IsTerminal() || attempt.Receipt.Phase == runner.PhaseCancelling || attempt.CancelPending {
		return runner.Receipt{}, protocolError(runner.ErrorStaleAttempt, false, "attempt is no longer running", &receipt)
	}
	cred, ok := r.credentials[request.AttemptID]
	if !ok || len(cred.MCPServers) == 0 {
		return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, "attempt has no remote mcp servers", &receipt)
	}
	known := make(map[string]int, len(cred.MCPServers))
	for i, s := range cred.MCPServers {
		known[s.Name] = i
	}
	for name := range request.Tokens {
		if _, exists := known[name]; !exists {
			return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("unknown mcp server %q", name), &receipt)
		}
	}
	if proxy := r.mcpProxies[request.AttemptID]; proxy != nil {
		if err := proxy.updateTokens(request.Tokens); err != nil {
			return runner.Receipt{}, protocolError(runner.ErrorInvalidRequest, false, err.Error(), &receipt)
		}
	}
	updated := append([]harness.MCPServer(nil), cred.MCPServers...)
	for name, token := range request.Tokens {
		idx := known[name]
		updated[idx].Token = token
	}
	cred.MCPServers = updated
	r.credentials[request.AttemptID] = cred
	return receipt, nil
}
