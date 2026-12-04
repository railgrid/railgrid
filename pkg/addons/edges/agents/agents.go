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

// Package agents is the endpoint an edge's agent dials. It is the one thing
// the add-on serves that does not come through kcp: an agent connects
// straight to the add-on, proves which edge it is, and leaves a reverse tunnel
// open that the edges' verbs are served through (see virtual-workspaces/edges).
//
//	/agent/clusters/{cluster}/{resource}/{name}/proxy   the tunnel
//	/agent/proxy[/{replica}]                            pick-up connections
//
// An agent that has never connected presents its edge's join token and is
// handed the token of the edge's own identity (see controllers/identity).
// From then on it presents that.
package agents

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	"github.com/function61/holepunch-server/pkg/wsconnadapter"
	"github.com/gorilla/websocket"
	"k8s.io/klog/v2"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
	utilhttp "github.com/railgrid/railgrid/pkg/addons/edges/utils/wsutil"
	edgesvw "github.com/railgrid/railgrid/pkg/addons/edges/virtual-workspaces/edges"
	"github.com/railgrid/railgrid/pkg/addons/sdk/revdial"
)

const (
	// Root is the first path segment of everything served here.
	Root = "agent"
	// Verb is what an agent does to its edge: hold its tunnel open. kcp does
	// not forward it. It names the RBAC rule an agent's identity needs,
	// "create" on {resource}/proxy for its own edge, which the add-on asks
	// kcp about when the agent reconnects.
	Verb = "proxy"
)

// Clusters is the add-on's reach into the workspaces it is bound in: the
// multicluster manager, which engages each of them through the add-on's
// export.
type Clusters interface {
	GetCluster(ctx context.Context, name multicluster.ClusterName) (cluster.Cluster, error)
}

// Server serves the agent endpoint.
type Server struct {
	conns    *tunnel.ConnManager
	clusters Clusters
	// hubExternalURL and hubCAData are kcp's public address and the CA to
	// verify it with, which an agent is told when it joins.
	hubExternalURL string
	hubCAData      []byte
	logger         klog.Logger
}

// Options configures a Server.
type Options struct {
	// Conns is where an agent's tunnel is registered.
	Conns *tunnel.ConnManager
	// Clusters reaches the workspaces the add-on is bound in.
	Clusters Clusters
	// HubExternalURL is kcp's public address, which agents are told to use.
	HubExternalURL string
	// HubCAData is the CA (PEM) agents verify that address with. Empty means
	// the system pool.
	HubCAData []byte
}

// New builds the agent endpoint.
func New(opts Options) *Server {
	return &Server{
		conns:          opts.Conns,
		clusters:       opts.Clusters,
		hubExternalURL: opts.HubExternalURL,
		hubCAData:      opts.HubCAData,
		logger:         klog.Background().WithName("agents"),
	}
}

// Handler serves the agent endpoint. It is given the path as sent.
//
// Agents connect by WebSocket to
//
//	/agent/clusters/{cluster}/{resource}/{name}/proxy
//
// This is the one route that carries a bearer: an agent's connection does not
// pass through kcp, so the add-on has kcp review the credential itself.
//
// The connection is upgraded, wrapped in a revdial.Dialer and stored in the
// ConnManager under "{resource}/{cluster}/{name}". A verb looks that dialer up
// to open back-connections to the agent.
//
// Two further routes carry the pick-up connections the agent opens when it is
// dialled. They never name an object: the dialer id in the query is the
// capability.
//
//	/agent/proxy                 pickup
//	/agent/proxy/{replica}       replica-addressed pickup
func (p *Server) Handler() http.Handler {
	upgrader := websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			return utilhttp.CheckSameOrAllowedOrigin(r, []url.URL{})
		},
	}

	// Dispatched on the RAW path, never through an http.ServeMux: ServeMux
	// cleans the path and answers a non-clean one with a redirect, and ".."
	// and "//" are exactly what the grammar must refuse rather than rewrite.
	pickup := revdial.ConnHandler(upgrader)
	routedPickup := p.conns.PickupRouter(agentPickupRoute, pickup)
	tunnelHandler := p.tunnelHandler(upgrader)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == agentPickupRoute:
			pickup.ServeHTTP(w, r)
		case strings.HasPrefix(r.URL.Path, agentPickupRoute+"/"):
			routedPickup.ServeHTTP(w, r)
		default:
			tunnelHandler.ServeHTTP(w, r)
		}
	})
}

// agentPickupRoute is the revdial pick-up path under the agent mount.
const agentPickupRoute = "/" + Root + "/proxy"

// tunnelHandler serves /agent/clusters/{cluster}/{resource}/{name}/proxy.
func (p *Server) tunnelHandler(upgrader websocket.Upgrader) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 0. Parse the route, exactly as sent: a malformed or
		// traversal-carrying path is refused rather than cleaned, a workspace
		// path is not a cluster ID, and the verb is pinned to "proxy" because
		// the agent tunnel has one. A percent-encoded path (URL.RawPath set) is
		// refused outright so an encoded separator cannot shift a segment.
		cluster, resource, name, ok := parseAgentPath(r.URL.Path)
		if !ok || r.URL.RawPath != "" {
			http.Error(w, "invalid path: expected /"+Root+"/clusters/{cluster}/{resource}/{name}/"+Verb, http.StatusBadRequest)
			return
		}
		connectable, known := edgesv1alpha1.ConnectableFor(resource)
		if !known {
			http.Error(w, "invalid path: unknown resource", http.StatusBadRequest)
			return
		}
		gvr := connectable.GVR

		// 1. Authenticate: require a valid bearer token.
		token := tunnel.BearerToken(r)
		if token == "" {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}

		// 2. Authenticate. An agent that has enrolled presents the token of
		//    its edge's ServiceAccount, which kcp reviews. One that has not
		//    presents the edge's join token.
		authenticatedByJoinToken := false
		if isJWT(token) {
			if err := p.authorizeByIssuedToken(r.Context(), gvr, cluster, name, token); err != nil {
				p.logger.Info("Rejected edge agent tunnel: its token is not this edge's",
					"cluster", cluster, "name", name, "err", err)
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
		} else {
			if err := p.authorizeByJoinToken(r.Context(), connectable, token, cluster, name); err != nil {
				p.logger.Info("Rejected edge agent tunnel: invalid join token",
					"cluster", cluster, "name", name, "err", err)
				http.Error(w, "Unauthorized", http.StatusUnauthorized)
				return
			}
			authenticatedByJoinToken = true
		}

		// 3. Upgrade to WebSocket.
		//
		// An agent that authenticated with its join token is enrolling: it
		// has no credential of its own yet, so it is handed the token of the
		// edge's identity on the upgrade response, with where to use it.
		var upgradeHeaders http.Header
		credentialDelivered := false
		if authenticatedByJoinToken {
			upgradeHeaders = http.Header{}
			if header, cerr := p.enrolmentHeader(r.Context(), connectable, cluster, name); cerr != nil {
				// Not fatal: the tunnel is up and useful, and the join token
				// stays valid (see clearJoinToken) so the next attempt can
				// enrol. An agent with no credential simply cannot reconnect
				// on its own yet.
				p.logger.Error(cerr, "no agent credential to hand out on join; the join token stays valid for the next attempt",
					"cluster", cluster, "name", name)
			} else {
				upgradeHeaders.Set(AgentCredentialHeader, header)
				credentialDelivered = true
			}
		}
		wsConn, err := upgrader.Upgrade(w, r, upgradeHeaders)
		if err != nil {
			p.logger.Error(err, "failed to upgrade WebSocket connection",
				"cluster", cluster, "name", name)
			return
		}

		// 4. Register the revdial tunnel.
		// The pick-up path must match the absolute path at which the /proxy
		// endpoint is reachable (i.e. the mount point + /proxy).
		key := tunnel.EdgeConnKey(resource, cluster, name)
		p.logger.Info("Edge agent connecting", "key", key)

		conn := wsconnadapter.New(wsConn)
		// With replica routing enabled the pickup path is replica-addressed so
		// pickups reach THIS process (the dialer closes over the socket) no
		// matter which replica the Service hands them to.
		dialer := p.conns.NewDialer(conn, agentPickupRoute, cluster, resource, name)
		p.conns.Store(key, dialer)
		p.logger.Info("Edge agent tunnel established", "key", key)

		// Connectivity (status.connected, phase, lastHeartbeatTime,
		// Registered) is not written here. Store above claimed the edge's
		// registry Lease, renewed while the tunnel lives; the lifecycle
		// reconciler derives those fields from the Lease. The handler records
		// only what it alone sees on tunnel open: the join token being used,
		// the hostname and the URL.
		//
		// The join token is cleared only if the agent received a credential.
		// Without one it needs the join token for its next attempt.
		clearJoinToken := !authenticatedByJoinToken || credentialDelivered
		go p.recordJoin(context.Background(), connectable, cluster, name, agentHostnameFromHeader(r), clearJoinToken)

		// Block until the tunnel closes, then clean up the entry so stale
		// look-ups don't succeed. revdial's keep-alive/pong loop detects a dead
		// tunnel within ~60s; DeleteIf then releases the Lease and the lifecycle
		// reconciler flips the edge to Disconnected. If this process dies
		// instead, the Lease simply stops being renewed and expires after
		// RegistryLeaseTTL — no server-side status write is needed either way.
		<-dialer.Done()

		// Identity-checked: the key is stable across reconnects, so if the agent
		// has already dialled a replacement tunnel it — not us — owns this entry
		// and the edge's status. Deleting unconditionally here erased a live
		// registration and left a healthy agent unroutable until it restarted.
		if !p.conns.DeleteIf(key, dialer) {
			p.logger.Info("Superseded edge agent tunnel closed; a newer tunnel owns this edge", "key", key)
			return
		}
		p.logger.Info("Edge agent tunnel closed", "key", key)
	})
}

// parseAgentPath parses the agent tunnel's route,
//
//	/agent/clusters/{cluster}/{resource}/{name}/proxy
//
// and refuses anything else: a missing or extra segment, an empty or dotted
// one, a cluster that is not a kcp logical-cluster ID (a workspace path never
// is), or a verb other than Verb. The path is matched exactly as sent —
// never cleaned — so ".." and "//" are refused rather than reinterpreted.
func parseAgentPath(path string) (cluster, resource, name string, ok bool) {
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(segments) != 6 || segments[0] != Root || segments[1] != "clusters" || segments[5] != Verb {
		return "", "", "", false
	}
	cluster, resource, name = segments[2], segments[3], segments[4]
	if !edgesvw.IsClusterID(cluster) {
		return "", "", "", false
	}
	for _, segment := range []string{resource, name} {
		if segment == "" || segment == "." || segment == ".." || len(segment) > 253 {
			return "", "", "", false
		}
	}
	return cluster, resource, name, true
}

// AgentHostnameHeader is the WebSocket upgrade header on which the agent
// reports the hostname of the machine it runs on; the add-on records it in
// status.hostname (edgesv1alpha1.ConnectionStatus.Hostname) on every tunnel open.
// Absent or empty leaves the recorded value untouched.
const AgentHostnameHeader = "X-Railgrid-Agent-Hostname"

// maxAgentHostnameLen bounds the agent-asserted value stored in status: a
// hostname is at most 253 characters (RFC 1035), and anything longer is not
// one.
const maxAgentHostnameLen = 253

// agentHostnameFromHeader reads the agent's reported hostname, or "" when it
// did not send one (older agents) or sent something that is not a hostname.
func agentHostnameFromHeader(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get(AgentHostnameHeader))
	if h == "" || len(h) > maxAgentHostnameLen {
		return ""
	}
	for _, c := range h {
		if c > 0x7e || c < 0x21 { // printable ASCII only, no whitespace
			return ""
		}
	}
	return h
}

// workspace is the edge's workspace: reader reads it directly, and writer
// writes to it. Nothing here reads through the manager's cache: an agent's
// join token and identity have to be as they are now, and the add-on may not
// list or watch everything it may get.
func (p *Server) workspace(ctx context.Context, name string) (client.Reader, client.Client, error) {
	ws, err := p.clusters.GetCluster(ctx, multicluster.ClusterName(name))
	if err != nil {
		return nil, nil, fmt.Errorf("workspace %s: %w", name, err)
	}
	return ws.GetAPIReader(), ws.GetClient(), nil
}
