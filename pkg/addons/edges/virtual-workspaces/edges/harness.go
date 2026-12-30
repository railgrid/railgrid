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
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"

	"k8s.io/klog/v2"
)

// agentHarnessPath is where an agent serves its harnesses' runners through
// the tunnel: /harness/{harness}/{the runner's path} (agent.harnessHandler).
const agentHarnessPath = "/harness/"

// serveHarness forwards a request to the runner of one coding harness on a
// server, a LinuxServer or a MacOSServer, through the edge's tunnel. tail is the route's remainder after
// the harness verb: {harness}/{the runner's own path}, e.g.
// "claude/runner/v1/capabilities"; the query travels unchanged.
//
// The caller's credential stays here. The runner knows only the bearer the
// agent injects, which never leaves the machine; who may use the runner was
// decided in the workspace, on the verb and on the edge, before this runs.
// Event streams are flushed as they come, and an upgrade is carried through.
func (p *Server) serveHarness(ctx context.Context, w http.ResponseWriter, r *http.Request, key string, dialer interface {
	Dial(context.Context) (net.Conn, error)
}, tail string) {
	logger := klog.FromContext(ctx)
	harness, path, _ := strings.Cut(strings.TrimPrefix(tail, "/"), "/")
	if harness == "" {
		http.NotFound(w, r)
		return
	}
	for header := range r.Header {
		if header == "Authorization" || strings.HasPrefix(header, "Impersonate-") || strings.HasPrefix(header, "X-Remote-") {
			r.Header.Del(header)
		}
	}
	agentPath := agentHarnessPath + harness + "/" + path

	deviceConn, err := dialer.Dial(ctx)
	if err != nil {
		logger.Error(err, "failed to dial edge agent for a harness", "key", key, "harness", harness)
		http.Error(w, "failed to connect to edge agent", http.StatusBadGateway)
		return
	}
	if isUpgradeRequest(r) {
		p.upgradeThrough(ctx, w, r, deviceConn, agentPath)
		return
	}
	// One request/response per dialed conn, as for k8s.
	defer deviceConn.Close() //nolint:errcheck
	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = "http"
			req.URL.Host = "edge-agent"
			req.URL.Path, req.URL.RawPath = agentPath, ""
		},
		Transport:     &tunnelConnTransport{conn: deviceConn},
		FlushInterval: -1,
		ErrorHandler:  tunnelProxyError(logger.WithValues("key", key, "harness", harness)),
	}
	proxy.ServeHTTP(w, r)
}
