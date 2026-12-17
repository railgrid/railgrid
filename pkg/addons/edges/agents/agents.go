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

// Package agents serves the two verbs of an edge that are about its agent:
//
//	{resource}/{name}/proxy              the agent's tunnel, and below it
//	{resource}/{name}/proxy/pickup[/r]   the connections it opens back
//	{resource}/{name}/agent-credential   what the agent runs with
//
// Both are custom subresources of the add-on's APIExport, reached through kcp
// like every other verb and gated by the add-on's server before they get
// here (sdk/virtualworkspace): the agent authenticates to kcp as its edge's
// own identity, and the person connecting an edge fetches its credential as
// themselves. The tunnel is held open, wrapped in a revdial.Dialer, and the
// edges' other verbs are served through it (see virtual-workspaces/edges).
// What the agent and the add-on say to each other is package agentapi; the
// agent itself is package agent.
package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/function61/holepunch-server/pkg/wsconnadapter"
	"github.com/gorilla/websocket"
	"k8s.io/apiserver/pkg/authentication/serviceaccount"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/controllers/identity"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
	utilhttp "github.com/railgrid/railgrid/pkg/addons/edges/utils/wsutil"
	edgesvw "github.com/railgrid/railgrid/pkg/addons/edges/virtual-workspaces/edges"
	"github.com/railgrid/railgrid/pkg/addons/sdk/revdial"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/version"
)

// Clusters is the add-on's reach into the workspaces it is bound in: the
// multicluster manager, which engages each of them through the add-on's
// export.
type Clusters interface {
	GetCluster(ctx context.Context, name multicluster.ClusterName) (cluster.Cluster, error)
}

// Server serves the agent's verbs.
type Server struct {
	conns    *tunnel.ConnManager
	clusters Clusters
	// hubExternalURL and hubCAData are kcp's public address and the CA to
	// verify it with, which an agent's credential carries.
	hubExternalURL string
	hubCAData      []byte
	upgrader       websocket.Upgrader
	pickup         http.Handler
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

// New builds the agent's verbs.
func New(opts Options) *Server {
	upgrader := websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			return utilhttp.CheckSameOrAllowedOrigin(r, []url.URL{})
		},
	}
	return &Server{
		conns:          opts.Conns,
		clusters:       opts.Clusters,
		hubExternalURL: strings.TrimRight(opts.HubExternalURL, "/"),
		hubCAData:      opts.HubCAData,
		upgrader:       upgrader,
		pickup:         revdial.ConnHandler(upgrader),
		logger:         klog.Background().WithName("agents"),
	}
}

// Handler serves agentapi.Verb and agentapi.CredentialVerb on an edge, as the
// add-on's server hands them on.
func (p *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, ok := virtualworkspace.RequestFrom(r.Context())
		caller, signedIn := virtualworkspace.CallerFrom(r.Context())
		kind, known := edgesv1alpha1.ConnectableFor(req.Resource)
		if !ok || !signedIn || !known {
			http.NotFound(w, r)
			return
		}
		edge, err := p.edge(r.Context(), kind, req.Cluster, req.Name)
		if err != nil {
			p.logger.V(2).Info("agent verb refused", "cluster", req.Cluster, "edge", req.Name, "verb", req.Verb, "err", err.Error())
			http.NotFound(w, r)
			return
		}
		switch req.Verb {
		case agentapi.CredentialVerb:
			p.serveCredential(w, r, kind, edge)
		case agentapi.Verb:
			// Only this edge's own identity holds its tunnel: an operator who
			// may use the verb is still not the edge's agent.
			if caller.GetName() != serviceaccount.MakeUsername(identity.Namespace, identity.Name(kind.GVR, req.Name, edge.GetUID())) {
				p.logger.Info("Refused an edge tunnel from someone other than the edge's agent", "cluster", req.Cluster, "edge", req.Name, "caller", caller.GetName())
				http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
				return
			}
			switch tail := req.Tail; {
			case tail == "":
				p.serveTunnel(w, r, req, edge)
			case tail == agentapi.PickupPath:
				p.pickup.ServeHTTP(w, r)
			case strings.HasPrefix(tail, agentapi.PickupPath+"/"):
				p.conns.ServePickup(w, r, strings.TrimPrefix(tail, agentapi.PickupPath+"/"), p.pickup)
			default:
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	})
}

// serveCredential answers agentapi.CredentialVerb: the edge's agent
// credential, encoded, for the command that starts the agent. It is
// identity.ErrNotReady, answered 503, until the edge's identity exists and
// kcp has issued its token; the page asks again.
func (p *Server) serveCredential(w http.ResponseWriter, r *http.Request, kind edgesv1alpha1.ConnectableKind, edge client.Object) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	req, _ := virtualworkspace.RequestFrom(r.Context())
	credential, err := p.agentCredential(r.Context(), kind.GVR, req.Cluster, edge.GetName(), edge.GetUID())
	var encoded string
	if err == nil {
		encoded, err = credential.Encode()
	}
	if err != nil {
		p.logger.Info("No agent credential to hand out yet", "cluster", req.Cluster, "edge", edge.GetName(), "err", err.Error())
		w.Header().Set("Retry-After", "2")
		http.Error(w, "the edge's identity is not ready yet", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(agentapi.CredentialResponse{Credential: encoded, Release: release(version.Version)})
}

// releaseVersion is a release tag: vX.Y.Z with an optional pre-release
// (v0.4.0-rc.1). gitDescribe is what `git describe` appends to a tag on a
// commit after it, which is no release.
var (
	releaseVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?$`)
	gitDescribe    = regexp.MustCompile(`-[0-9]+-g[0-9a-f]+(-dirty)?$|-dirty$`)
)

// release is v when this build is a release, whose edge agent chart and image
// are published under it, and empty otherwise.
func release(v string) string {
	if !releaseVersion.MatchString(v) || gitDescribe.MatchString(v) {
		return ""
	}
	return v
}

// serveTunnel upgrades the agent's connection, wraps it in a revdial.Dialer
// and keeps it in the ConnManager under "{resource}/{cluster}/{name}/{uid}" until
// it closes. A verb looks that dialer up to open connections back to the
// agent.
//
// Nothing is written to the edge here. Store claims the edge's registry
// Lease, which carries the hostname the agent reported and is renewed while
// the tunnel lives; the lifecycle reconciler derives the edge's status from
// it (connected, phase, last heartbeat, Registered, hostname, URL).
func (p *Server) serveTunnel(w http.ResponseWriter, r *http.Request, req virtualworkspace.Request, edge client.Object) {
	wsConn, err := p.upgrader.Upgrade(w, r, nil)
	if err != nil {
		p.logger.Error(err, "failed to upgrade the agent's WebSocket connection", "cluster", req.Cluster, "name", req.Name)
		return
	}
	key := tunnel.EdgeConnKey(req.Resource, req.Cluster, req.Name, edge.GetUID())
	conn := wsconnadapter.New(wsConn)
	// The agent dials its pick-ups through kcp too, on its own proxy verb;
	// with replica routing the path also names this replica, so a pick-up
	// reaches the process holding the dialer whichever replica it lands on.
	dialer := p.conns.NewDialer(conn, edgesvw.VerbPath(req.Cluster, req.Resource, req.Name, agentapi.Verb)+"/"+agentapi.PickupPath, req.Cluster, req.Resource, req.Name)
	p.conns.Store(key, dialer, agentHostnameFromHeader(r))
	p.logger.Info("Edge agent tunnel established", "key", key)

	// Until the tunnel closes; then the entry goes, so stale look-ups fail.
	// The key is stable across reconnects: if the agent has dialled a
	// replacement already, that one owns the entry and the edge's status.
	<-dialer.Done()
	if !p.conns.DeleteIf(key, dialer) {
		p.logger.Info("Superseded edge agent tunnel closed; a newer tunnel owns this edge", "key", key)
		return
	}
	p.logger.Info("Edge agent tunnel closed", "key", key)
}

// edge reads the edge a verb is on, as it is now.
func (p *Server) edge(ctx context.Context, kind edgesv1alpha1.ConnectableKind, cluster, name string) (client.Object, error) {
	reader, _, err := p.workspace(ctx, cluster)
	if err != nil {
		return nil, err
	}
	edge := kind.New()
	if err := reader.Get(ctx, client.ObjectKey{Name: name}, edge); err != nil {
		return nil, err
	}
	if edge.GetDeletionTimestamp() != nil {
		return nil, fmt.Errorf("%s/%s is being deleted", kind.GVR.Resource, name)
	}
	return edge, nil
}

// maxAgentHostnameLen bounds the agent-asserted value stored in status: a
// hostname is at most 253 characters (RFC 1035), and anything longer is not
// one.
const maxAgentHostnameLen = 253

// agentHostnameFromHeader reads the agent's reported hostname, or "" when it
// did not send one or sent something that is not a hostname.
func agentHostnameFromHeader(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get(agentapi.HostnameHeader))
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
// writes to it. Nothing here reads through the manager's cache: an edge and
// its identity have to be as they are now, and the add-on may not list or
// watch everything it may get.
func (p *Server) workspace(ctx context.Context, name string) (client.Reader, client.Client, error) {
	ws, err := p.clusters.GetCluster(ctx, multicluster.ClusterName(name))
	if err != nil {
		return nil, nil, fmt.Errorf("workspace %s: %w", name, err)
	}
	return ws.GetAPIReader(), ws.GetClient(), nil
}
