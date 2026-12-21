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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"

	mcpapi "github.com/containers/kubernetes-mcp-server/pkg/api"
	mcpconfig "github.com/containers/kubernetes-mcp-server/pkg/config"
	mcpkubernetes "github.com/containers/kubernetes-mcp-server/pkg/kubernetes"
	mcpserver "github.com/containers/kubernetes-mcp-server/pkg/mcp"
	_ "github.com/containers/kubernetes-mcp-server/pkg/toolsets/config"
	_ "github.com/containers/kubernetes-mcp-server/pkg/toolsets/core"
	_ "github.com/containers/kubernetes-mcp-server/pkg/toolsets/helm"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
	"github.com/railgrid/railgrid/pkg/addons/sdk/readtools"
)

// The workspace's MCP endpoint: the mcp resource,
//
//	POST /clusters/{cluster}/apis/edges.railgrid.ai/v1alpha1/mcp
//
// kcp authorized the caller for the resource and said who they are; the gate
// in serveResource checked both. What the endpoint then serves is decided per
// caller, by asking kcp again about each edge: the tools see the edges the
// caller may get, and the kube tools act on the Kubernetes clusters whose k8s
// verb the caller may use, as kubectl through that verb would. The caller's
// credential never crosses a tunnel: the kube tools dial the edge as the
// add-on, which the caller's grant on the verb is what permits.
//
// The server is built fresh for every request and holds no session: an MCP
// client's requests may land on any replica.

// mcpImplementation is what the endpoint says it is on initialize.
var mcpImplementation = &mcp.Implementation{Name: "railgrid-edges", Title: "Railgrid edges", Version: edgesv1alpha1.Version}

// serveMCP serves one MCP request for caller in the workspace cluster.
func (p *Server) serveMCP(w http.ResponseWriter, r *http.Request, cluster string, caller user.Info, reader client.Reader, workspace client.Client) {
	ctx := r.Context()
	view := &workspaceView{server: p, cluster: cluster, caller: caller, reader: reader, workspace: workspace}

	// The kube tools are for the Kubernetes clusters the caller may reach
	// now; with none, the endpoint has the inventory tools alone.
	targets, err := view.kubeTargets(ctx)
	if err != nil {
		p.logger.Error(err, "listing the kube targets of an MCP request", "cluster", cluster, "caller", caller.GetName())
		http.Error(w, "listing edges failed", http.StatusBadGateway)
		return
	}
	srv := mcp.NewServer(mcpImplementation, &mcp.ServerOptions{Instructions: mcpInstructions(targets)})
	p.registerReads(srv, cluster, caller)
	view.registerListEdges(srv)
	view.registerEdgeStatus(srv)
	if len(targets) > 0 {
		kube, err := view.kubeTools(ctx, targets)
		if err != nil {
			// The inventory still answers; the kube tools are what is missing.
			p.logger.Error(err, "the kube tools are unavailable for this MCP request", "cluster", cluster, "caller", caller.GetName())
		} else {
			defer kube.close()
			kube.register(srv)
		}
	}

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless: true,
		// The guard against DNS rebinding is for servers on a developer's
		// loopback. This one is reached through kcp, which authenticated and
		// authorized the caller, under whatever host name the deployment gave
		// it.
		DisableLocalhostProtection: true,
	})
	handler.ServeHTTP(w, r)
}

// registerReads adds the read tools of the add-on's kinds (list_linuxservers,
// get_kubernetescluster, ...): they read as the add-on, so each asks kcp
// first whether the caller may list or get what it is about to.
func (p *Server) registerReads(srv *mcp.Server, cluster string, caller user.Info) {
	readtools.Register(srv, p.kinds, func(ctx context.Context) (readtools.Reader, error) {
		ws, err := p.clusters.GetCluster(ctx, multicluster.ClusterName(cluster))
		if err != nil {
			return readtools.Reader{}, fmt.Errorf("workspace %s: %w", cluster, err)
		}
		dyn, err := dynamic.NewForConfig(ws.GetConfig())
		if err != nil {
			return readtools.Reader{}, err
		}
		return readtools.Reader{Client: dyn, Allowed: func(ctx context.Context, attrs authorizationv1.ResourceAttributes) (bool, error) {
			return p.reviewer.Allowed(ctx, cluster, caller, attrs)
		}}, nil
	})
}

// mcpInstructions seeds a client with what this endpoint is.
func mcpInstructions(targets []string) string {
	var b strings.Builder
	b.WriteString("This is the edges add-on of one railgrid workspace: the Kubernetes clusters, Linux servers, Macs and Windows hosts connected to it through their agents. " +
		"list_edges shows them, with whether each is connected; get_edge_status reads one. ")
	switch len(targets) {
	case 0:
		b.WriteString("No Kubernetes cluster edge is connected right now, so there are no kube tools.")
	case 1:
		fmt.Fprintf(&b, "The kube tools act on the one connected Kubernetes cluster edge, %q.", targets[0])
	default:
		fmt.Fprintf(&b, "The kube tools act on one connected Kubernetes cluster edge, chosen with the \"cluster\" parameter by edge name; connected now: %s.", strings.Join(targets, ", "))
	}
	return b.String()
}

// workspaceView is the workspace as one caller sees it, for the length of one
// request.
type workspaceView struct {
	server    *Server
	cluster   string
	caller    user.Info
	reader    client.Reader
	workspace client.Client
	// targetUIDs is the UID of each kube target as kubeTargets read it: the
	// incarnation whose tunnel the kube tools dial.
	targetUIDs map[string]types.UID
}

// edgeSummary is what the inventory tools say about one edge.
type edgeSummary struct {
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	Connected     bool   `json:"connected"`
	Phase         string `json:"phase,omitempty"`
	Hostname      string `json:"hostname,omitempty"`
	AgentVersion  string `json:"agentVersion,omitempty"`
	LastHeartbeat string `json:"lastHeartbeat,omitempty"`
}

func summarize(kind edgesv1alpha1.ConnectableKind, edge edgesv1alpha1.Connectable) edgeSummary {
	status := edge.GetConnectionStatus()
	out := edgeSummary{
		Name: edge.GetName(), Kind: kind.Kind, Connected: status.Connected, Phase: string(status.Phase),
		Hostname: status.Hostname, AgentVersion: status.AgentVersion,
	}
	if status.LastHeartbeatTime != nil {
		out.LastHeartbeat = status.LastHeartbeatTime.UTC().Format("2006-01-02T15:04:05Z")
	}
	return out
}

type edgeEntry struct {
	summary edgeSummary
	source  mcpsources.Reference
}

// edges lists the edges of every connectable kind the caller may get. The
// list is read as the add-on; what the caller may see of it is kcp's answer
// per object.
func (v *workspaceView) edges(ctx context.Context) ([]edgeEntry, error) {
	var out []edgeEntry
	for _, kind := range edgesv1alpha1.Connectables {
		items, err := v.list(ctx, kind)
		if err != nil {
			return nil, fmt.Errorf("listing %s: %w", kind.GVR.Resource, err)
		}
		for _, edge := range items {
			ok, err := v.server.mayGetEdge(ctx, v.cluster, v.caller, kind, edge.GetName())
			if err != nil {
				return nil, err
			}
			if ok && edge.GetDeletionTimestamp() == nil {
				out = append(out, edgeEntry{
					summary: summarize(kind, edge),
					source: mcpsources.Get(mcpsources.Object{
						Group:    kind.GVR.Group,
						Version:  kind.GVR.Version,
						Resource: kind.GVR.Resource,
						Name:     edge.GetName(),
						UID:      string(edge.GetUID()),
					}),
				})
			}
		}
	}
	slices.SortFunc(out, func(a, b edgeEntry) int {
		if a.summary.Kind != b.summary.Kind {
			return strings.Compare(a.summary.Kind, b.summary.Kind)
		}
		return strings.Compare(a.summary.Name, b.summary.Name)
	})
	return out, nil
}

// list reads the edges of one kind, directly from the workspace.
func (v *workspaceView) list(ctx context.Context, kind edgesv1alpha1.ConnectableKind) ([]edgesv1alpha1.Connectable, error) {
	var out []edgesv1alpha1.Connectable
	switch kind.GVR.Resource {
	case kubernetesClusterResource:
		list := &edgesv1alpha1.KubernetesClusterList{}
		if err := v.reader.List(ctx, list); err != nil {
			return nil, err
		}
		for i := range list.Items {
			out = append(out, &list.Items[i])
		}
	case linuxServerResource:
		list := &edgesv1alpha1.LinuxServerList{}
		if err := v.reader.List(ctx, list); err != nil {
			return nil, err
		}
		for i := range list.Items {
			out = append(out, &list.Items[i])
		}
	case macOSServerResource:
		list := &edgesv1alpha1.MacOSServerList{}
		if err := v.reader.List(ctx, list); err != nil {
			return nil, err
		}
		for i := range list.Items {
			out = append(out, &list.Items[i])
		}
	case windowsServerResource:
		list := &edgesv1alpha1.WindowsServerList{}
		if err := v.reader.List(ctx, list); err != nil {
			return nil, err
		}
		for i := range list.Items {
			out = append(out, &list.Items[i])
		}
	default:
		return nil, fmt.Errorf("%s is not an edge kind", kind.GVR.Resource)
	}
	return out, nil
}

type listEdgesOutput struct {
	Edges []edgeSummary `json:"edges"`
}

func (v *workspaceView) registerListEdges(srv *mcp.Server) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_edges",
		Title:       "List edges",
		Description: "List the Kubernetes cluster, Linux server, Mac and Windows host edges of this workspace that you may see, with whether each one's agent is connected.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, listEdgesOutput, error) {
		entries, err := v.edges(ctx)
		if err != nil {
			return nil, listEdgesOutput{}, err
		}
		edges := make([]edgeSummary, 0, len(entries))
		refs := make([]mcpsources.Reference, 0, len(entries))
		for _, entry := range entries {
			edges = append(edges, entry.summary)
			refs = append(refs, entry.source)
		}
		return &mcp.CallToolResult{Meta: mcpsources.Attach(nil, refs...)}, listEdgesOutput{Edges: edges}, nil
	})
}

type edgeStatusInput struct {
	Name string `json:"name" jsonschema:"the edge's name, as list_edges shows it"`
}

type edgeStatusOutput struct {
	Edges []edgeSummary `json:"edges"`
}

func (v *workspaceView) registerEdgeStatus(srv *mcp.Server) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_edge_status",
		Title:       "Get edge status",
		Description: "Read the connection state, agent version and last heartbeat of one edge by name. A name shared by edges of different kinds returns each.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in edgeStatusInput) (*mcp.CallToolResult, edgeStatusOutput, error) {
		if in.Name == "" {
			return nil, edgeStatusOutput{}, fmt.Errorf("name is required")
		}
		entries, err := v.edges(ctx)
		if err != nil {
			return nil, edgeStatusOutput{}, err
		}
		out := edgeStatusOutput{Edges: []edgeSummary{}}
		refs := make([]mcpsources.Reference, 0, len(entries))
		for _, entry := range entries {
			if entry.summary.Name == in.Name {
				out.Edges = append(out.Edges, entry.summary)
				refs = append(refs, entry.source)
			}
		}
		if len(out.Edges) == 0 {
			return nil, edgeStatusOutput{}, fmt.Errorf("edge %q was not found", in.Name)
		}
		return &mcp.CallToolResult{Meta: mcpsources.Attach(nil, refs...)}, out, nil
	})
}

// kubeTargets is the Kubernetes cluster edges the kube tools may act on for
// this caller: those whose k8s verb they may use and whose tunnel is open, by
// name, sorted.
func (v *workspaceView) kubeTargets(ctx context.Context) ([]string, error) {
	kind, _ := edgesv1alpha1.ConnectableFor(kubernetesClusterResource)
	items, err := v.list(ctx, kind)
	if err != nil {
		return nil, err
	}
	var targets []string
	v.targetUIDs = map[string]types.UID{}
	for _, edge := range items {
		if edge.GetDeletionTimestamp() != nil || !v.server.conns.HasConnection(tunnel.EdgeConnKey(kubernetesClusterResource, v.cluster, edge.GetName(), edge.GetUID())) {
			continue
		}
		ok, err := v.server.mayUseVerb(ctx, v.cluster, v.caller, kind, edge.GetName(), VerbK8s)
		if err != nil {
			return nil, err
		}
		if ok {
			targets = append(targets, edge.GetName())
			v.targetUIDs[edge.GetName()] = edge.GetUID()
		}
	}
	slices.Sort(targets)
	return targets, nil
}

// kubeTools is the kube toolset of kubernetes-mcp-server, run in-process over
// the caller's targets and folded into the endpoint's server tool by tool.
// kubernetes-mcp-server's server cannot take tools of ours, so it is the one
// that is wrapped: an MCP client in this process talks to it over its own
// HTTP handler, with no network in between.
type kubeTools struct {
	server  *mcpserver.Server
	session *mcp.ClientSession
	tools   []*mcp.Tool
}

func (v *workspaceView) kubeTools(ctx context.Context, targets []string) (*kubeTools, error) {
	provider := &edgeProvider{view: v, targets: targets}
	cfg := mcpconfig.Default()
	cfg.Stateless = true
	server, err := mcpserver.NewServer(mcpserver.Configuration{StaticConfig: cfg}, provider)
	if err != nil {
		return nil, fmt.Errorf("creating the kube MCP server: %w", err)
	}
	transport := &mcp.StreamableClientTransport{
		Endpoint:   "http://localhost/mcp",
		HTTPClient: &http.Client{Transport: inProcess{handler: server.ServeHTTP()}},
		MaxRetries: -1,
	}
	session, err := mcp.NewClient(mcpImplementation, nil).Connect(ctx, transport, nil)
	if err != nil {
		server.Close()
		return nil, fmt.Errorf("connecting to the kube MCP server: %w", err)
	}
	kube := &kubeTools{server: server, session: session}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			kube.close()
			return nil, fmt.Errorf("listing the kube tools: %w", err)
		}
		kube.tools = append(kube.tools, tool)
	}
	return kube, nil
}

// register adds every kube tool to srv under its own name, forwarding calls.
func (k *kubeTools) register(srv *mcp.Server) {
	for _, tool := range k.tools {
		name := tool.Name
		srv.AddTool(&mcp.Tool{
			Name: name, Title: tool.Title, Description: tool.Description,
			Annotations: tool.Annotations, InputSchema: tool.InputSchema, OutputSchema: tool.OutputSchema,
		}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			params := &mcp.CallToolParams{Name: name}
			if len(req.Params.Arguments) > 0 {
				params.Arguments = json.RawMessage(req.Params.Arguments)
			}
			return k.session.CallTool(ctx, params)
		})
	}
}

func (k *kubeTools) close() {
	_ = k.session.Close()
	k.server.Close()
}

// inProcess is an HTTP transport that hands each request to a handler in this
// process. The handler is a stateless MCP server, which answers every request
// in full before returning, so the response is complete when it is read.
type inProcess struct {
	handler http.Handler
}

func (t inProcess) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	// kubernetes-mcp-server's handler guards against DNS rebinding by
	// requiring a loopback Host, and dereferences the session's client info
	// when User-Agent is empty (a stateless session has none).
	req.Host = "localhost"
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "railgrid-edges")
	}
	w := &bufferedResponse{header: http.Header{}, status: http.StatusOK}
	t.handler.ServeHTTP(w, req)
	return &http.Response{
		StatusCode: w.status, Status: http.StatusText(w.status), Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: w.header, Body: io.NopCloser(bytes.NewReader(w.body.Bytes())), ContentLength: int64(w.body.Len()), Request: req,
	}, nil
}

// bufferedResponse is an http.ResponseWriter that keeps the response.
type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (w *bufferedResponse) Header() http.Header         { return w.header }
func (w *bufferedResponse) Write(b []byte) (int, error) { return w.body.Write(b) }
func (w *bufferedResponse) WriteHeader(status int)      { w.status = status }
func (w *bufferedResponse) Flush()                      {}

// edgeProvider is how kubernetes-mcp-server reaches the caller's Kubernetes
// cluster edges: each target is an edge by name, and its Kubernetes API is
// dialled down the edge's tunnel, as the add-on.
type edgeProvider struct {
	view    *workspaceView
	targets []string
}

var _ mcpkubernetes.Provider = (*edgeProvider)(nil)

// IsOpenShift is false: edges are Kubernetes clusters.
func (p *edgeProvider) IsOpenShift(context.Context) bool { return false }

// GetTargets is the caller's targets, decided when the request began.
func (p *edgeProvider) GetTargets(context.Context) ([]string, error) { return p.targets, nil }

// GetDefaultTarget is the one target when there is exactly one, so a call
// that names no cluster goes there; otherwise a call has to say.
func (p *edgeProvider) GetDefaultTarget() string {
	if len(p.targets) == 1 {
		return p.targets[0]
	}
	return ""
}

// GetTargetParameterName is "cluster": the parameter a tool call picks an
// edge with.
func (p *edgeProvider) GetTargetParameterName() string { return "cluster" }

func (p *edgeProvider) WatchTargets(mcpkubernetes.McpReload) {}
func (p *edgeProvider) Close()                               {}

// agentK8sBase is the base URL of the edge agent's Kubernetes API as the
// agent's own mux serves it, for a client whose transport dials the tunnel.
// The host is a placeholder the transport ignores; the path prefix is what the
// agent routes on (see agentK8sPath).
const agentK8sBase = "http://edge-agent/k8s"

// GetDerivedKubernetes is a client for one edge's Kubernetes API, down its
// tunnel. The edge has to be one of the caller's targets: the kube tools are
// not a way to reach an edge the caller may not use.
func (p *edgeProvider) GetDerivedKubernetes(ctx context.Context, name string) (*mcpkubernetes.Kubernetes, error) {
	if name == "" {
		name = p.GetDefaultTarget()
	}
	if !slices.Contains(p.targets, name) {
		return nil, fmt.Errorf("edge %q is not a connected Kubernetes cluster you may use; list_edges shows which are", name)
	}
	kind, _ := edgesv1alpha1.ConnectableFor(kubernetesClusterResource)
	ok, err := p.view.server.mayUseVerb(ctx, p.view.cluster, p.view.caller, kind, name, VerbK8s)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("edge %q: not allowed", name)
	}
	dialer, found := p.view.server.conns.Load(tunnel.EdgeConnKey(kubernetesClusterResource, p.view.cluster, name, p.view.targetUIDs[name]))
	if !found {
		return nil, fmt.Errorf("edge %q has no open tunnel", name)
	}
	restCfg := &rest.Config{Host: agentK8sBase, Transport: tunnelTransport(dialer)}

	// kubernetes-mcp-server wants a kubeconfig to go with the rest config.
	raw := clientcmdapi.NewConfig()
	raw.Clusters[name] = &clientcmdapi.Cluster{Server: agentK8sBase}
	raw.AuthInfos[name] = &clientcmdapi.AuthInfo{}
	raw.Contexts[name] = &clientcmdapi.Context{Cluster: name, AuthInfo: name}
	raw.CurrentContext = name
	k8s, err := mcpkubernetes.NewKubernetes(minimalBaseConfig{}, clientcmd.NewDefaultClientConfig(*raw, nil), restCfg)
	if err != nil {
		return nil, fmt.Errorf("creating the Kubernetes client of edge %q: %w", name, err)
	}
	return k8s, nil
}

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

// minimalBaseConfig is the part of kubernetes-mcp-server's configuration its
// Kubernetes client reads: nothing of it applies here.
type minimalBaseConfig struct{}

var _ mcpapi.BaseConfig = minimalBaseConfig{}

func (minimalBaseConfig) IsRequireOAuth() bool                          { return false }
func (minimalBaseConfig) GetClusterProviderStrategy() string            { return mcpapi.ClusterProviderDisabled }
func (minimalBaseConfig) GetKubeConfigPath() string                     { return "" }
func (minimalBaseConfig) GetDeniedResources() []mcpapi.GroupVersionKind { return nil }
func (minimalBaseConfig) GetProviderConfig(string) (mcpapi.ExtendedConfig, bool) {
	return nil, false
}
func (minimalBaseConfig) GetToolsetConfig(string) (mcpapi.ExtendedConfig, bool) {
	return nil, false
}
func (minimalBaseConfig) GetStsClientId() string     { return "" } //nolint:staticcheck // interface name from upstream library
func (minimalBaseConfig) GetStsClientSecret() string { return "" }
func (minimalBaseConfig) GetStsAudience() string     { return "" }
func (minimalBaseConfig) GetStsScopes() []string     { return nil }
func (minimalBaseConfig) IsValidationEnabled() bool  { return false }
