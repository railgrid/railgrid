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

// Package edges serves the verbs of the edges API: what you do to an edge
// through the tunnel its agent holds open.
//
// A verb (kubernetesclusters/k8s, linuxservers/ssh, ...) is a custom
// subresource of the add-on's APIExport. A caller addresses it in kcp like any
// other kube path,
//
//	/clusters/{cluster}/apis/edges.railgrid.ai/v1alpha1/{resource}/{name}/{verb}[/{tail}]
//
// kcp authenticates them, authorizes the request on {resource}/{verb} with
// the workspace's RBAC, and forwards it here unchanged. To kcp this package
// is the virtual storage of those subresources.
//
// The add-on does not take kcp's word for it by where a request comes from:
// it asks kcp who the request's bearer is and whether they may (auth.go).
package edges

import (
	"context"
	"fmt"
	"net/http"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/klog/v2"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
)

// Clusters is the add-on's reach into the workspaces it is bound in: the
// multicluster manager, which engages each of them through the add-on's
// export.
type Clusters interface {
	GetCluster(ctx context.Context, name multicluster.ClusterName) (cluster.Cluster, error)
}

// Server serves the verbs.
type Server struct {
	conns    *tunnel.ConnManager
	clusters Clusters
	// hubExternalURL is kcp's public address: the origin a browser's SSH
	// session comes from.
	hubExternalURL string
	// allowUnverifiedSSHHostKey lets an SSH session to an edge with no known
	// host key proceed unverified.
	allowUnverifiedSSHHostKey bool
	reviews                   *reviews
	logger                    klog.Logger
}

// Options configures a Server.
type Options struct {
	// Conns is where the edges' tunnels are found.
	Conns *tunnel.ConnManager
	// Clusters reaches the workspaces the add-on is bound in.
	Clusters Clusters
	// HubExternalURL is kcp's public address.
	HubExternalURL string
	// AllowUnverifiedSSHHostKey opens SSH sessions to edges with no known
	// host key without verifying the server. An edge whose key is known or
	// pinned is always verified.
	AllowUnverifiedSSHHostKey bool
}

// New builds the server of the verbs.
func New(opts Options) *Server {
	return &Server{
		conns:                     opts.Conns,
		clusters:                  opts.Clusters,
		hubExternalURL:            opts.HubExternalURL,
		allowUnverifiedSSHHostKey: opts.AllowUnverifiedSSHHostKey,
		reviews:                   newReviews(),
		logger:                    klog.Background().WithName("edges"),
	}
}

// Handler serves every verb of the edges API, and its workspace resource, as
// kcp forwards them:
//
//	/clusters/{clusterID}/apis/edges.railgrid.ai/v1alpha1/{resource}/{name}/{verb}[/{tail}]
//	/clusters/{clusterID}/apis/edges.railgrid.ai/v1alpha1/mcp
//
// Who is asking and whether they may is decided here, by asking kcp (see
// auth.go). After that the add-on acts as itself.
func (p *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, err := Parse(r, edgesv1alpha1.GroupName, edgesv1alpha1.Version)
		if err != nil {
			WriteError(w, err)
			return
		}
		if req.IsResource() {
			p.serveResource(w, r, req)
			return
		}
		// A verb the add-on does not serve is a 404 before anything else
		// happens, so it cannot be used to probe whether an object exists.
		if !Serves(req.Resource, req.Verb) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}

		verb := kubeVerb(r)
		reader, workspace, err := p.workspace(r.Context(), req.ClusterID)
		if err != nil {
			WriteError(w, err)
			return
		}
		caller, err := p.authenticate(r, workspace, req.ClusterID)
		if err == nil {
			err = p.authorize(r.Context(), reader, workspace, caller, verb, req)
		}
		if err != nil {
			p.logger.Error(err, "verb refused",
				"cluster", req.ClusterID, "resource", req.Resource, "name", req.Name, "verb", req.Verb)
			WriteError(w, err)
			return
		}
		r.Header.Del(hopsHeader)
		r = r.WithContext(genericapirequest.WithUser(r.Context(), caller))

		// This verb answers here, before any tunnel lookup: it acts on the
		// object, not through the tunnel, and has to work while the edge is
		// disconnected.
		if req.Verb == VerbSSHCredentials {
			p.serveSSHCredentials(w, r, req)
			return
		}

		// Look up the dialer registered by the agent-ingress handler.
		key := tunnel.EdgeConnKey(req.Resource, req.ClusterID, req.Name)
		dialer, found := p.conns.Load(key)
		if !found {
			p.logger.Info("no active tunnel found for edge", "cluster", req.ClusterID, "name", req.Name)
			http.Error(w, "upstream unavailable", http.StatusBadGateway)
			return
		}

		switch req.Verb {
		case VerbK8s:
			p.serveK8s(r.Context(), w, r, key, dialer, req.Tail)
		case VerbSSH:
			// The caller is who an identity-mode SSH user is mapped from, and
			// who the session's audit line names.
			p.serveSSH(r.Context(), w, r, key, dialer, caller.GetName())
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	})
}

// serveResource serves a resource of the workspace: the same gate as a verb,
// on the resource itself rather than on an object of it, then the MCP
// endpoint.
func (p *Server) serveResource(w http.ResponseWriter, r *http.Request, req Request) {
	if !ServesResource(req.Resource) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	reader, workspace, err := p.workspace(r.Context(), req.ClusterID)
	if err != nil {
		WriteError(w, err)
		return
	}
	caller, err := p.authenticate(r, workspace, req.ClusterID)
	if err == nil {
		err = p.authorizeResource(r.Context(), workspace, caller, kubeVerb(r), req)
	}
	if err != nil {
		p.logger.Error(err, "resource refused", "cluster", req.ClusterID, "resource", req.Resource)
		WriteError(w, err)
		return
	}
	r.Header.Del(hopsHeader)
	r = r.WithContext(genericapirequest.WithUser(r.Context(), caller))
	p.serveMCP(w, r, req.ClusterID, caller, reader, workspace)
}

// workspace is the workspace a verb is in: reader reads it directly, and
// writer writes to it. Nothing here reads through the manager's cache: a
// verb is decided on the object as it is now, and the add-on may not list or
// watch everything it may get.
func (p *Server) workspace(ctx context.Context, name string) (client.Reader, client.Client, error) {
	ws, err := p.clusters.GetCluster(ctx, multicluster.ClusterName(name))
	if err != nil {
		return nil, nil, fmt.Errorf("%w: workspace %s: %w", ErrDenied, name, err)
	}
	return ws.GetAPIReader(), ws.GetClient(), nil
}

// hopsHeader is how kcp counts the times it forwarded a request. It means
// nothing past this point.
const hopsHeader = "X-Kcp-Internal-Proxy-Hops"
