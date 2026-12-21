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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
)

// mcpPath is the workspace's MCP endpoint in the test cluster.
var mcpPath = "/clusters/" + testCluster + "/apis/" + testGroup + "/" + testVersion + "/" + ResourceMCP

// initialize is the first request of any MCP client.
const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"0"}}}`

func mcpRequest(t *testing.T, path, user string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(initialize))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	if user != "" {
		r.Header.Set("Authorization", "Bearer "+user)
	}
	return r
}

// connectedCluster is a KubernetesCluster edge whose agent is connected.
func connectedCluster(name string) client.Object {
	return &edgesv1alpha1.KubernetesCluster{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: testUID(name)},
		Status: edgesv1alpha1.KubernetesClusterStatus{ConnectionStatus: edgesv1alpha1.ConnectionStatus{
			Connected: true, Phase: edgesv1alpha1.ConnectionPhaseReady, AgentVersion: "v0.1.0",
		}},
	}
}

// The mcp resource is gated like a verb: a resource nobody serves, or a path
// below it, is not the add-on's, a request with no credential is a 401, a
// caller who may not use it is refused, and the workspace's member gets the
// server.
func TestMCPResourceIsGated(t *testing.T) {
	base := "/clusters/" + testCluster + "/apis/" + testGroup + "/" + testVersion
	t.Run("unserved resource", func(t *testing.T) {
		tenant := newFakeTenant()
		rr := httptest.NewRecorder()
		testServer(tenant).Handler().ServeHTTP(rr, mcpRequest(t, base+"/widgets", testUser))
		if rr.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 (%s)", rr.Code, rr.Body.String())
		}
	})
	t.Run("a path below the resource", func(t *testing.T) {
		rr := httptest.NewRecorder()
		testServer(newFakeTenant()).Handler().ServeHTTP(rr, mcpRequest(t, mcpPath+"/more", testUser))
		if rr.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 (%s)", rr.Code, rr.Body.String())
		}
	})
	for name, tc := range map[string]struct {
		user string
		want int
	}{
		"no credential": {"", http.StatusUnauthorized},
		"a stranger":    {strangerUser, http.StatusForbidden},
		"a member":      {testUser, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			rr := httptest.NewRecorder()
			testServer(newFakeTenant()).Handler().ServeHTTP(rr, mcpRequest(t, mcpPath, tc.user))
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d (%s)", rr.Code, tc.want, rr.Body.String())
			}
		})
	}
}

// bearer sends every request as user.
type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

// connect is an MCP client on the server's workspace endpoint, as user.
func connect(t *testing.T, s testedServer, user string) *mcp.ClientSession {
	t.Helper()
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	transport := &mcp.StreamableClientTransport{Endpoint: ts.URL + mcpPath, HTTPClient: &http.Client{Transport: bearer(user)}, MaxRetries: -1}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(t.Context(), transport, nil)
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func toolNames(t *testing.T, session *mcp.ClientSession) []string {
	t.Helper()
	var names []string
	for tool, err := range session.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatalf("listing tools: %v", err)
		}
		names = append(names, tool.Name)
	}
	return names
}

// The endpoint's inventory is the edges the caller may get, of both kinds,
// read as they are now. Without a connected Kubernetes cluster there are no
// kube tools, and the instructions say so.
func TestMCPListsTheCallersEdges(t *testing.T) {
	s := testServer(newFakeTenant(
		connectedCluster("prod"),
		edgeObject(linuxServerResource, "LinuxServer", "edge-1"),
		edgeObject(macOSServerResource, "MacOSServer", "mac-1"),
		edgeObject(windowsServerResource, "WindowsServer", "win-1"),
	))
	session := connect(t, s, testUser)

	names := toolNames(t, session)
	if !slices.Contains(names, "list_edges") || !slices.Contains(names, "get_edge_status") {
		t.Fatalf("tools = %v, want the inventory tools", names)
	}
	if slices.Contains(names, "pods_list") {
		t.Fatalf("tools = %v: kube tools with no connected Kubernetes cluster", names)
	}
	if instructions := session.InitializeResult().Instructions; !strings.Contains(instructions, "No Kubernetes cluster edge is connected") {
		t.Fatalf("instructions = %q", instructions)
	}

	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_edges"})
	if err != nil || result.IsError {
		t.Fatalf("list_edges: %v %+v", err, result)
	}
	var out listEdgesOutput
	if err := json.Unmarshal(mustJSON(t, result.StructuredContent), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Edges) != 4 || out.Edges[0].Kind != "KubernetesCluster" || out.Edges[0].Name != "prod" || !out.Edges[0].Connected ||
		out.Edges[1].Kind != "LinuxServer" || out.Edges[1].Name != "edge-1" || out.Edges[1].Connected ||
		out.Edges[2].Kind != "MacOSServer" || out.Edges[2].Name != "mac-1" || out.Edges[2].Connected ||
		out.Edges[3].Kind != "WindowsServer" || out.Edges[3].Name != "win-1" || out.Edges[3].Connected {
		t.Fatalf("list_edges = %+v", out.Edges)
	}
	srcs, err := mcpsources.FromMeta(result.Meta)
	if err != nil || len(srcs) != 4 {
		t.Fatalf("list_edges sources = %+v, err=%v", srcs, err)
	}
	if srcs[0].Object.Resource != kubernetesClusterResource || srcs[0].Object.UID != string(testUID("prod")) ||
		srcs[1].Object.Resource != linuxServerResource || srcs[1].Object.UID != string(testUID("edge-1")) ||
		srcs[2].Object.Resource != macOSServerResource || srcs[2].Object.UID != string(testUID("mac-1")) ||
		srcs[3].Object.Resource != windowsServerResource || srcs[3].Object.UID != string(testUID("win-1")) {
		t.Fatalf("list_edges source objects = %+v", srcs)
	}

	result, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_edge_status", Arguments: map[string]any{"name": "prod"}})
	if err != nil || result.IsError {
		t.Fatalf("get_edge_status: %v %+v", err, result)
	}
	var status edgeStatusOutput
	if err := json.Unmarshal(mustJSON(t, result.StructuredContent), &status); err != nil {
		t.Fatal(err)
	}
	if len(status.Edges) != 1 || status.Edges[0].AgentVersion != "v0.1.0" {
		t.Fatalf("get_edge_status = %+v", status.Edges)
	}
	statusSrcs, err := mcpsources.FromMeta(result.Meta)
	if err != nil || len(statusSrcs) != 1 || statusSrcs[0].Object.UID != string(testUID("prod")) {
		t.Fatalf("get_edge_status sources = %+v, err=%v", statusSrcs, err)
	}
	if result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_edge_status", Arguments: map[string]any{"name": "nope"}}); err != nil || !result.IsError {
		t.Fatalf("get_edge_status of an edge that is not there: %v %+v", err, result)
	}
}

// With a Kubernetes cluster edge connected, the kube toolset is there too,
// aimed at it, and the instructions name it.
func TestMCPServesKubeToolsForConnectedClusters(t *testing.T) {
	s := testServer(newFakeTenant(connectedCluster("prod"), connectedCluster("offline")))
	s.conns.StoreDialer(tunnel.EdgeConnKey(kubernetesClusterResource, testCluster, "prod", testUID("prod")), &okDialer{})
	session := connect(t, s, testUser)

	names := toolNames(t, session)
	for _, want := range []string{"list_edges", "pods_list", "namespaces_list"} {
		if !slices.Contains(names, want) {
			t.Fatalf("tools = %v, want %s", names, want)
		}
	}
	instructions := session.InitializeResult().Instructions
	if !strings.Contains(instructions, `"prod"`) || strings.Contains(instructions, "offline") {
		t.Fatalf("instructions = %q, want the connected cluster named and the disconnected one not", instructions)
	}
}

// A caller who may see the workspace but no edge gets an empty inventory and
// no kube tools: what the tools show is kcp's answer per object.
func TestMCPShowsNothingTheCallerMayNotGet(t *testing.T) {
	tenant := newFakeTenant(connectedCluster("prod"))
	s := testServer(tenant)
	s.conns.StoreDialer(tunnel.EdgeConnKey(kubernetesClusterResource, testCluster, "prod", testUID("prod")), &okDialer{})
	// A member whose only grant is the mcp resource itself.
	const viewer = "viewer@railgrid.test"
	tenant.AllowAlso(func(spec authorizationv1.SubjectAccessReviewSpec) bool {
		attrs := spec.ResourceAttributes
		return spec.User == viewer && attrs != nil && attrs.Resource == ResourceMCP
	})
	session := connect(t, s, viewer)

	names := toolNames(t, session)
	if slices.Contains(names, "pods_list") {
		t.Fatalf("tools = %v: kube tools for a caller who may use no cluster", names)
	}
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_edges"})
	if err != nil || result.IsError {
		t.Fatalf("list_edges: %v %+v", err, result)
	}
	var out listEdgesOutput
	if err := json.Unmarshal(mustJSON(t, result.StructuredContent), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Edges) != 0 {
		t.Fatalf("list_edges = %+v, want none", out.Edges)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
