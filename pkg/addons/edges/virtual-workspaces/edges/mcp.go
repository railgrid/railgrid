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
	"fmt"
	"net"
	"net/http"

	mcpapi "github.com/containers/kubernetes-mcp-server/pkg/api"
	mcpconfig "github.com/containers/kubernetes-mcp-server/pkg/config"
	mcpkubernetes "github.com/containers/kubernetes-mcp-server/pkg/kubernetes"
	mcpserver "github.com/containers/kubernetes-mcp-server/pkg/mcp"
	_ "github.com/containers/kubernetes-mcp-server/pkg/toolsets/config"
	_ "github.com/containers/kubernetes-mcp-server/pkg/toolsets/core"
	_ "github.com/containers/kubernetes-mcp-server/pkg/toolsets/helm"
	_ "github.com/containers/kubernetes-mcp-server/pkg/toolsets/kcp"
	_ "github.com/containers/kubernetes-mcp-server/pkg/toolsets/kiali"
	_ "github.com/containers/kubernetes-mcp-server/pkg/toolsets/kubevirt"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/klog/v2"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
)

// ensureUserAgent guarantees a non-empty User-Agent header on an MCP request.
//
// kubernetes-mcp-server's userAgentPropagationMiddleware falls back to the MCP
// session's clientInfo when the header is absent, and dereferences it without a
// nil check. In stateless mode the go-sdk synthesizes InitializeParams with a
// nil ClientInfo (there is no initialize handshake to fill it), so that fallback
// panics on every request. Our handlers are always stateless, and a
// reverse proxy blanks User-Agent when the original request carries none, so the
// panic path is reachable in normal traffic. Keeping the header populated means
// the middleware returns before it can dereference clientInfo.
func ensureUserAgent(r *http.Request) {
	if r.Header.Get("User-Agent") == "" {
		r.Header.Set("User-Agent", "railgrid-edges-provider")
	}
}

// mcpHandler creates the HTTP handler for the per-edge MCP endpoint: the
// "mcp" verb on a KubernetesCluster,
//
//	/clusters/{cluster}/apis/edges.railgrid.ai/v1alpha1/kubernetesclusters/{name}/mcp
//
// reached as a kcp custom subresource and dispatched here by
// buildEdgesProxyHandler after the gate. cluster, resource and edgeName come
// from the parsed route. Kube MCP tools only apply to KubernetesCluster edges;
// server edges have no Kubernetes API, so they are rejected.
//
// kcp authenticated the caller and authorized the verb for this edge, so the
// kube tools drive the edge's Kubernetes API straight down its reverse tunnel,
// as the add-on.
//
// On each request the handler:
//  1. Builds a single-edge edgeProvider for (cluster, resource, edgeName)
//     that dials the tunnel directly.
//  2. Spins up a fresh stateless MCP server.
//  3. Serves via the streamable-HTTP transport (ServeHTTP).
func (p *Server) mcpHandler(cluster, resource, edgeName string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logger := klog.FromContext(r.Context()).WithName("mcp-handler")

		// Kube MCP tools require a Kubernetes API. Server edges (linuxservers)
		// don't have one — reject rather than build a k8s client that 404s on
		// every tool call.
		if resource != "kubernetesclusters" {
			http.Error(w, "per-edge MCP is only available for KubernetesCluster edges", http.StatusBadRequest)
			return
		}

		// 1. Build the per-request single-edge MCP provider.
		provider := &edgeProvider{
			cluster:  cluster,
			resource: resource,
			group:    edgesv1alpha1.GroupName,
			version:  edgesv1alpha1.Version,
			edgeName: edgeName,
			conns:    p.conns,
		}

		// 2. Create a stateless MCP server for this request. Use the default
		//    toolset configuration (core, config, helm) so tools/list returns the
		//    expected tools. ServerInstructions seeds the LLM with railgrid-specific
		//    context the moment it connects.
		staticCfg := mcpconfig.Default()
		staticCfg.Stateless = true
		staticCfg.ServerInstructions = fmt.Sprintf(
			"You are connected to a railgrid per-edge Kubernetes MCP endpoint for edge %q in tenant workspace %q. "+
				"All kube tools route to this single edge — there is no \"cluster\" selection to make here. "+
				"For multi-cluster operation, point your MCP client at the railgrid aggregate endpoint instead.",
			edgeName, cluster,
		)
		srv, err := mcpserver.NewServer(mcpserver.Configuration{StaticConfig: staticCfg}, provider)
		if err != nil {
			logger.Error(err, "failed to create MCP server", "cluster", cluster, "edge", edgeName)
			http.Error(w, fmt.Sprintf("failed to initialize MCP server: %v", err), http.StatusInternalServerError)
			return
		}
		defer srv.Close()

		// 3. Serve via streamable HTTP transport.
		//
		// The MCP SDK's streamable handler has DNS-rebinding protection that 403s
		// ("invalid Host header") when the server's local address is loopback but
		// the request Host isn't. Behind kcp's reverse proxy the add-on sees
		// Host "host.docker.internal:8088" (or the pod address) on a loopback
		// connection, which trips it. That guard is meant for browser-facing
		// localhost servers; this endpoint is reached only through kcp, which
		// authenticated and authorized the caller, so normalize Host to
		// loopback to satisfy the check.
		r.Host = "localhost"
		ensureUserAgent(r)
		srv.ServeHTTP().ServeHTTP(w, r)
	})
}

// edgeProvider implements the kubernetes-mcp-server Provider interface so
// the MCP server can route Kubernetes API calls to a specific edge's tunnel.
//
// It is single-edge: cluster, resource and edgeName are fixed at construction.
// GetTargets returns edgeName only while the edge's reverse tunnel is
// registered in the ConnManager. The edge's Kubernetes API is dialled straight
// down that tunnel, as the add-on: this serves the per-edge "mcp" verb, whose
// caller kcp already authorized for this edge.
type edgeProvider struct {
	cluster  string              // kcp logical-cluster ID, e.g. "11tcw27t4rdtnacy"
	resource string              // GVR resource, e.g. "kubernetesclusters"
	group    string              // API group, e.g. "edges.railgrid.ai"
	version  string              // API version, e.g. "v1alpha1"
	edgeName string              // fixed edge name, e.g. "my-cluster"
	conns    *tunnel.ConnManager // shared dialer registry (tunnel liveness)
}

// Ensure edgeProvider implements mcpkubernetes.Provider.
var _ mcpkubernetes.Provider = (*edgeProvider)(nil)

// IsOpenShift always returns false — railgrid edges are vanilla Kubernetes clusters.
func (p *edgeProvider) IsOpenShift(_ context.Context) bool { return false }

// GetTargets returns the single fixed edgeName if its reverse tunnel is
// registered in ConnManager, or an empty slice if the edge is not connected.
func (p *edgeProvider) GetTargets(_ context.Context) ([]string, error) {
	key := tunnel.EdgeConnKey(p.resource, p.cluster, p.edgeName)
	if _, ok := p.conns.Load(key); ok {
		return []string{p.edgeName}, nil
	}
	return []string{}, nil
}

// agentK8sBase is the base URL of the edge agent's Kubernetes API as the
// agent's own mux serves it, for a client whose transport dials the tunnel.
// The host is a placeholder the transport ignores; the path prefix is what the
// agent routes on (see agentK8sPath).
const agentK8sBase = "http://edge-agent/k8s"

// tunnelTransport is an http.RoundTripper that opens one tunnel stream per
// request to the edge agent. Keep-alives are off because a revdial stream is
// not a pooled TCP connection: each Dial is a fresh back-connection the agent
// answers once, exactly as tunnelConnTransport does for the k8s verb.
func tunnelTransport(dialer interface {
	Dial(context.Context) (net.Conn, error)
}) http.RoundTripper {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.Dial(ctx)
		},
		DisableKeepAlives: true,
	}
}

// GetDerivedKubernetes returns a *mcpkubernetes.Kubernetes pointing at the edge
// agent's Kubernetes API, down the tunnel.
func (p *edgeProvider) GetDerivedKubernetes(_ context.Context, edgeName string) (*mcpkubernetes.Kubernetes, error) {
	// Guard: if the caller passes an empty edge name (e.g. MCP client sends
	// cluster=""), fall back to the add-on's fixed edge name.
	if edgeName == "" {
		edgeName = p.edgeName
	}
	if edgeName == "" {
		return nil, fmt.Errorf("no edge name specified and no default available")
	}

	dialer, ok := p.conns.Load(tunnel.EdgeConnKey(p.resource, p.cluster, edgeName))
	if !ok {
		return nil, fmt.Errorf("edge %s has no active tunnel", edgeName)
	}
	restCfg := &rest.Config{Host: agentK8sBase, Transport: tunnelTransport(dialer)}

	// Build a minimal in-memory kubeconfig so NewKubernetes can construct its
	// clientcmd.ClientConfig.
	rawCfg := clientcmdapi.NewConfig()
	rawCfg.Clusters[edgeName] = &clientcmdapi.Cluster{Server: agentK8sBase}
	rawCfg.AuthInfos[edgeName] = &clientcmdapi.AuthInfo{}
	ctxName := edgeName + "-ctx"
	rawCfg.Contexts[ctxName] = &clientcmdapi.Context{
		Cluster:  edgeName,
		AuthInfo: edgeName,
	}
	rawCfg.CurrentContext = ctxName

	clientCmdConfig := clientcmd.NewDefaultClientConfig(*rawCfg, nil)

	k8s, err := mcpkubernetes.NewKubernetes(minimalBaseConfig{}, clientCmdConfig, restCfg)
	if err != nil {
		return nil, fmt.Errorf("creating kubernetes client for edge %s: %w", edgeName, err)
	}
	return k8s, nil
}

// GetDefaultTarget returns the fixed edge name so MCP tool calls that omit the
// "cluster" parameter automatically route to the only available edge.
func (p *edgeProvider) GetDefaultTarget() string { return p.edgeName }

// GetTargetParameterName returns "cluster" as the MCP target query parameter.
// "cluster" is used rather than "edge" because users think in terms of clusters.
func (p *edgeProvider) GetTargetParameterName() string { return "cluster" }

// WatchTargets is a no-op; dynamic target reloading is not implemented.
func (p *edgeProvider) WatchTargets(_ mcpkubernetes.McpReload) {}

// Close is a no-op.
func (p *edgeProvider) Close() {}

type minimalBaseConfig struct{}

var _ mcpapi.BaseConfig = minimalBaseConfig{}

func (minimalBaseConfig) IsRequireOAuth() bool { return false }

func (minimalBaseConfig) GetClusterProviderStrategy() string { return mcpapi.ClusterProviderDisabled }

func (minimalBaseConfig) GetKubeConfigPath() string { return "" }

func (minimalBaseConfig) GetDeniedResources() []mcpapi.GroupVersionKind {
	return nil
}

func (minimalBaseConfig) GetProviderConfig(_ string) (mcpapi.ExtendedConfig, bool) {
	return nil, false
}

func (minimalBaseConfig) GetToolsetConfig(_ string) (mcpapi.ExtendedConfig, bool) {
	return nil, false
}

func (minimalBaseConfig) GetStsClientId() string { return "" } //nolint:staticcheck // interface name from upstream library

func (minimalBaseConfig) GetStsClientSecret() string { return "" }

func (minimalBaseConfig) GetStsAudience() string { return "" }

func (minimalBaseConfig) GetStsScopes() []string { return nil }

func (minimalBaseConfig) IsValidationEnabled() bool { return false }
