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

package edges

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"

	"k8s.io/klog/v2"
)

// serveK8s reverse-proxies HTTP to the edge agent's local K8s API.
// It dials the agent via the revdial.Dialer obtained from edgeConnManager.
// tail is the route's remainder after the k8s verb (the Kubernetes API path
// the caller addressed, e.g. "api/v1/pods"); the query travels unchanged.
func (p *Server) serveK8s(ctx context.Context, w http.ResponseWriter, r *http.Request, key string, dialer interface {
	Dial(context.Context) (net.Conn, error)
}, tail string) {
	logger := klog.FromContext(ctx)

	deviceConn, err := dialer.Dial(ctx)
	if err != nil {
		logger.Error(err, "failed to dial edge agent for k8s", "key", key)
		http.Error(w, "failed to connect to edge agent", http.StatusBadGateway)
		return
	}

	// Handle upgrade requests (exec, port-forward) via raw hijacking.
	if isUpgradeRequest(r) {
		// Rewrite the URL path to the /k8s/... form the agent's mux expects.
		// Without this the agent router sees the full kube path and returns 404.
		p.upgradeThrough(ctx, w, r, deviceConn, agentK8sPath(tail))
		return
	}

	// One request/response per dialed conn, with no pooling to return it to —
	// closing the response body leaves it open. See the same note in
	// serviceHTTPProxy.
	defer deviceConn.Close() //nolint:errcheck

	// Reverse-proxy to the agent's Kubernetes API server.
	transport := &tunnelConnTransport{conn: deviceConn}
	path := agentK8sPath(tail)
	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = "http"
			req.URL.Host = "edge-agent"
			req.URL.Path = path
		},
		Transport:    transport,
		ErrorHandler: tunnelProxyError(logger.WithValues("key", key)),
	}
	proxy.ServeHTTP(w, r)
}

// upgradeThrough handles an upgrade request (exec, port-forward) to an edge
// agent by hijacking the client connection and doing a bidirectional copy.
// path is where the agent's mux serves it.
func (p *Server) upgradeThrough(ctx context.Context, w http.ResponseWriter, r *http.Request, deviceConn net.Conn, path string) {
	logger := klog.FromContext(ctx)

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return
	}

	clientConn, _, err := hijacker.Hijack()
	if err != nil {
		logger.Error(err, "failed to hijack client connection for an edge upgrade")
		return
	}
	defer clientConn.Close() //nolint:errcheck
	defer deviceConn.Close() //nolint:errcheck

	r.URL.Path, r.URL.RawPath = path, ""
	r.RequestURI = r.URL.RequestURI()

	if err := r.Write(deviceConn); err != nil {
		logger.Error(err, "failed to forward upgrade request to edge agent")
		return
	}

	// Bidirectional pipe.
	errc := make(chan error, 2)
	go func() { _, err := io.Copy(deviceConn, clientConn); errc <- err }()
	go func() { _, err := io.Copy(clientConn, deviceConn); errc <- err }()
	<-errc
}

// tunnelProxyError answers a request that failed inside an edge's tunnel. The
// default handler answers 502 with an empty body and logs no edge, which
// leaves neither the caller nor the operator anything to go by.
func tunnelProxyError(logger klog.Logger) func(http.ResponseWriter, *http.Request, error) {
	return func(w http.ResponseWriter, r *http.Request, err error) {
		if r.Context().Err() != nil {
			// The caller left; nothing is wrong with the tunnel.
			logger.V(4).Info("request to the edge agent was canceled", "err", err.Error())
		} else {
			logger.Error(err, "request through the edge tunnel failed")
		}
		http.Error(w, "the request through the edge tunnel failed: "+err.Error(), http.StatusBadGateway)
	}
}

// tunnelConnTransport implements http.RoundTripper using an already-opened
// connection to the edge agent.
type tunnelConnTransport struct {
	conn net.Conn
}

func (t *tunnelConnTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := req.Write(t.conn); err != nil {
		return nil, err
	}
	return http.ReadResponse(bufio.NewReader(t.conn), req)
}

// agentK8sPath renders the path the agent's mux serves the edge's Kubernetes
// API on, from the route's tail — the remainder of the kube path after the
// k8s verb, which is the Kubernetes API path the caller addressed.
//
// Tail "api/v1/pods" → /k8s/api/v1/pods; an empty tail → /k8s/ (the API root).
// Deriving it from the parsed route rather than by searching the URL for
// "/k8s/" means an object or resource name containing "k8s" cannot shift where
// the agent path begins.
func agentK8sPath(tail string) string {
	return "/k8s/" + strings.TrimPrefix(tail, "/")
}

// isUpgradeRequest checks if the request is a protocol upgrade.
func isUpgradeRequest(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Connection"), "Upgrade")
}
