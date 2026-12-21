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
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace/vwtest"

	authenticationv1 "k8s.io/api/authentication/v1"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/utils/clustertest"

	authorizationv1 "k8s.io/api/authorization/v1"

	"github.com/railgrid/railgrid/pkg/addons/edges/tunnel"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// The identities and coordinates the data-plane tests share. The cluster is a
// kcp logical-cluster ID: the grammar refuses a workspace path.
const (
	testCluster = "11tcw27t4rdtnacy"
	testUser    = "alice@railgrid.test"
	// strangerUser is authenticated and may see nothing.
	strangerUser = "mallory@railgrid.test"
	testGroup    = "edges.railgrid.ai"
	testVersion  = "v1alpha1"
)

// verbPath renders the kube path the shard forwards for a verb on an edge in
// the test cluster.
func verbPath(resource, name, verb, tail string) string {
	p := "/clusters/" + testCluster + "/apis/" + testGroup + "/" + testVersion + "/" + resource + "/" + name + "/" + verb
	if tail != "" {
		p += "/" + tail
	}
	return p
}

// edgeObject is an edge in the workspace.
func edgeObject(resource, _ string, name string) client.Object {
	kind, _ := edgesv1alpha1.ConnectableFor(resource)
	edge := kind.New()
	edge.SetName(name)
	edge.SetUID(testUID(name))
	return edge
}

// testUID is the UID of the test edge called name.
func testUID(name string) types.UID { return types.UID("uid-" + name) }

// kcpToken is no token: verbRequest makes such a request one kcp forwarded,
// over its client certificate.
const kcpToken = "kcp-itself"

// kcp is the certificates the tested server knows kcp by.
var kcp = sync.OnceValue(func() *vwtest.Certificates {
	dir, err := os.MkdirTemp("", "vwtest")
	if err != nil {
		panic(err)
	}
	certs, err := vwtest.Generate(dir)
	if err != nil {
		panic(err)
	}
	return certs
})

// newFakeTenant is the workspace the handler under test asks: a token is the
// name of who holds it, and testUser may use every verb on every edge and see
// them all.
func newFakeTenant(objects ...client.Object) *clustertest.Workspace {
	return clustertest.New(testCluster, clustertest.Reviews{
		Token: func(token string) (authenticationv1.UserInfo, bool) {
			return authenticationv1.UserInfo{Username: token, Groups: []string{"system:authenticated"}}, token != "nobody"
		},
		Access: func(spec authorizationv1.SubjectAccessReviewSpec) bool {
			attrs := spec.ResourceAttributes
			return spec.User == testUser && attrs != nil && attrs.Group == testGroup
		},
	}, objects...)
}

// testedServer is the verbs' Server behind the add-on's server: what a request
// reaches is the whole chain, authentication and authorization included.
type testedServer struct {
	*Server
	handler http.Handler
}

func (s testedServer) Handler() http.Handler { return s.handler }

// testServer serves the verbs over one workspace and no tunnels.
func testServer(tenant *clustertest.Workspace) testedServer {
	verbs := New(Options{Conns: tunnel.NewConnManager(), Clusters: tenant, HubExternalURL: "https://kcp.example.com"})
	server, err := virtualworkspace.New(virtualworkspace.Options{
		Name:              "edges",
		ClientCAFile:      kcp().CAFile,
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{verbs.VirtualWorkspace(nil)},
	})
	if err != nil {
		panic(err)
	}
	return testedServer{Server: verbs, handler: server.Handler()}
}

// verbRequest is a request from user as someone reaching the add-on directly
// makes one, with a bearer of their own; kcpToken makes it one kcp forwarded,
// whose caller goes in its X-Remote-* headers. An empty user is a request
// with no credential.
func verbRequest(t *testing.T, method, path, user string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	switch user {
	case "":
	case kcpToken:
		kcp().Vouch(r)
	default:
		r.Header.Set("Authorization", "Bearer "+user)
	}
	return r
}

// okDialer is a tunnel Dialer whose far end answers every request with 200
// "ok" and records the last request it saw, standing in for an edge agent.
type okDialer struct {
	dialed atomic.Int32
	last   atomic.Pointer[http.Request]
}

func (d *okDialer) Dial(context.Context) (net.Conn, error) {
	d.dialed.Add(1)
	local, remote := net.Pipe()
	go func() {
		defer remote.Close() //nolint:errcheck
		req, err := http.ReadRequest(bufio.NewReader(remote))
		if err != nil {
			return
		}
		// Drain the body: net.Pipe is unbuffered, so a proxy still writing a
		// request body would otherwise deadlock against this response.
		_, _ = io.Copy(io.Discard, req.Body)
		d.last.Store(req)
		_, _ = io.WriteString(remote, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
	}()
	return local, nil
}

// What is not a verb of this API is refused: a path that is not clean (the
// root API server routes none of those to a virtual workspace), the object
// itself, a workspace path where a cluster belongs, another group, and
// a verb nobody serves.
func TestEdgesProxyHandlerRefusesWhatIsNotAVerb(t *testing.T) {
	base := "/clusters/" + testCluster + "/apis/" + testGroup + "/" + testVersion
	cases := map[string]int{
		base + "/linuxservers/../k8s": http.StatusForbidden,
		base + "/linuxservers/edge-1": http.StatusForbidden,
		"/clusters/root:railgrid:tenants:a/apis/" + testGroup + "/" + testVersion + "/linuxservers/edge-1/k8s": http.StatusForbidden,
		"/clusters/" + testCluster + "/apis/other.example.dev/v1/linuxservers/edge-1/k8s":                      http.StatusForbidden,
		verbPath(linuxServerResource, "edge-1", "teleport", ""):                                                http.StatusNotFound,
		verbPath(linuxServerResource, "edge-1", "status", ""):                                                  http.StatusNotFound,
	}
	for path, want := range cases {
		t.Run(path, func(t *testing.T) {
			tenant := newFakeTenant(edgeObject(linuxServerResource, "LinuxServer", "edge-1"))
			s := testServer(tenant)
			rr := httptest.NewRecorder()
			s.Handler().ServeHTTP(rr, verbRequest(t, http.MethodGet, path, testUser))
			if rr.Code != want {
				t.Fatalf("status = %d, want %d (body %q)", rr.Code, want, rr.Body.String())
			}
		})
	}
}

// A verb in a workspace the add-on cannot reach has nobody there to say who
// the caller is.
func TestEdgesProxyHandlerRefusesAForeignCluster(t *testing.T) {
	s := testServer(newFakeTenant(edgeObject(linuxServerResource, "LinuxServer", "edge-1")))
	path := "/clusters/2foreigncluster00/apis/" + testGroup + "/" + testVersion + "/linuxservers/edge-1/ssh"
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, verbRequest(t, http.MethodGet, path, testUser))
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (body %q)", rr.Code, rr.Body.String())
	}
}

// The k8s verb forwards the route's tail (and the query) to the agent under
// /k8s/, with nothing about the caller attached: the identity kcp stamped
// means nothing to the edge's API server.
func TestK8sVerbForwardsTheTailToTheAgent(t *testing.T) {
	s := testServer(newFakeTenant(edgeObject(kubernetesClusterResource, "KubernetesCluster", "prod")))
	dialer := &okDialer{}
	s.conns.StoreDialer(tunnel.EdgeConnKey(kubernetesClusterResource, testCluster, "prod", testUID("prod")), dialer)

	req := verbRequest(t, http.MethodGet, verbPath(kubernetesClusterResource, "prod", VerbK8s, "api/v1/namespaces/k8s/pods")+"?limit=5", testUser)
	req.Header.Set("X-Remote-User", testUser)
	req.Header.Set("X-Remote-Group", "system:authenticated")
	req.Header.Set("X-Remote-Extra-Warrant", "secret")
	rr := httptest.NewRecorder()
	s.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusOK || rr.Body.String() != "ok" {
		t.Fatalf("k8s verb = %d %q, want 200 ok", rr.Code, rr.Body.String())
	}
	seen := dialer.last.Load()
	if seen == nil {
		t.Fatal("the agent saw no request")
	}
	if got, want := seen.URL.Path, "/k8s/api/v1/namespaces/k8s/pods"; got != want {
		t.Errorf("agent path = %q, want %q", got, want)
	}
	if got, want := seen.URL.RawQuery, "limit=5"; got != want {
		t.Errorf("agent query = %q, want %q", got, want)
	}
	for _, header := range []string{"X-Remote-User", "X-Remote-Group", "X-Remote-Extra-Warrant", "Authorization"} {
		if v := seen.Header.Get(header); v != "" {
			t.Errorf("%s = %q reached the agent; nothing about the caller may cross the tunnel", header, v)
		}
	}
}

// A verb the kind does not serve is a 404 whether or not the object exists:
// such a verb must not be usable to probe for one.
func TestUnservedVerbIsRefused(t *testing.T) {
	for _, path := range []string{
		verbPath(kubernetesClusterResource, "prod", VerbSSHCredentials, ""),
		verbPath(kubernetesClusterResource, "prod", VerbSSH, ""),
		// mcp is a resource of the workspace, not a verb on an edge.
		verbPath(kubernetesClusterResource, "prod", ResourceMCP, ""),
		verbPath(linuxServerResource, "edge-1", ResourceMCP, ""),
		verbPath(linuxServerResource, "edge-1", VerbProxy, ""),
		verbPath("services", "svc-1", VerbProxy, ""),
		// A Mac has no Kubernetes API.
		verbPath(macOSServerResource, "edge-1", VerbK8s, ""),
	} {
		t.Run(path, func(t *testing.T) {
			tenant := newFakeTenant(edgeObject(linuxServerResource, "LinuxServer", "edge-1"))
			s := testServer(tenant)
			rr := httptest.NewRecorder()
			s.Handler().ServeHTTP(rr, verbRequest(t, http.MethodGet, path, testUser))
			if rr.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404 (body %q)", rr.Code, rr.Body.String())
			}
		})
	}
}

// Every verb is gated on who kcp says asked, and only that: a caller RBAC
// does not allow is refused with 403, decided without looking at the object,
// so it discloses nothing; an object that is not there is a 404 for a caller
// who may; a request that does not say who asked is 401; and a granted caller
// gets past the gate to the tunnel lookup.
func TestEdgesProxyHandlerGatesOnTheCaller(t *testing.T) {
	objects := []client.Object{
		edgeObject(linuxServerResource, "LinuxServer", "edge-1"),
		edgeObject(kubernetesClusterResource, "KubernetesCluster", "prod"),
	}
	cases := []struct {
		name string
		path string
		user string
		want int
	}{
		{name: "granted caller reaches the tunnel lookup on ssh", path: verbPath(linuxServerResource, "edge-1", VerbSSH, ""), user: testUser, want: http.StatusBadGateway},
		{name: "granted caller reaches the tunnel lookup on k8s", path: verbPath(kubernetesClusterResource, "prod", VerbK8s, "version"), user: testUser, want: http.StatusBadGateway},
		{name: "a stranger is denied without disclosure", path: verbPath(linuxServerResource, "edge-1", VerbSSH, ""), user: strangerUser, want: http.StatusForbidden},
		{name: "a stranger is denied on k8s", path: verbPath(kubernetesClusterResource, "prod", VerbK8s, "version"), user: strangerUser, want: http.StatusForbidden},
		{name: "a stranger is denied identically on an object that does not exist", path: verbPath(linuxServerResource, "ghost", VerbSSH, ""), user: strangerUser, want: http.StatusForbidden},
		{name: "an object that does not exist is denied identically", path: verbPath(linuxServerResource, "ghost", VerbSSH, ""), user: testUser, want: http.StatusNotFound},
		{name: "no credential is unauthorized", path: verbPath(linuxServerResource, "edge-1", VerbSSH, ""), user: "", want: http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := testServer(newFakeTenant(objects...))
			rr := httptest.NewRecorder()
			s.Handler().ServeHTTP(rr, verbRequest(t, http.MethodGet, tc.path, tc.user))
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %q)", rr.Code, tc.want, rr.Body.String())
			}
		})
	}
}

// Who a request is from is who kcp names, over its client certificate. The
// headers that name a caller are believed from nobody else: anyone can reach
// the add-on and write them, and the bearer kcp used to present is anyone's
// who was ever sent it.
func TestWhoARequestIsFrom(t *testing.T) {
	ssh := verbPath(linuxServerResource, "edge-1", VerbSSH, "")
	for name, tc := range map[string]struct {
		token, claims string
		want          int
	}{
		"the caller's own bearer":                       {token: testUser, want: http.StatusBadGateway},
		"a stranger naming someone else in the headers": {token: strangerUser, claims: testUser, want: http.StatusForbidden},
		"kcp naming the caller":                         {token: kcpToken, claims: testUser, want: http.StatusBadGateway},
		"kcp naming a stranger":                         {token: kcpToken, claims: strangerUser, want: http.StatusForbidden},
		"kcp naming nobody":                             {token: kcpToken, want: http.StatusUnauthorized},
		"a bearer kcp does not know":                    {token: "nobody", claims: testUser, want: http.StatusUnauthorized},
		"kcp's own bearer naming the caller":            {token: "system:apiserver", claims: testUser, want: http.StatusForbidden},
		"the headers alone":                             {claims: testUser, want: http.StatusUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			s := testServer(newFakeTenant(edgeObject(linuxServerResource, "LinuxServer", "edge-1")))
			req := verbRequest(t, http.MethodGet, ssh, tc.token)
			if tc.claims != "" {
				req.Header.Set("X-Remote-User", tc.claims)
				req.Header.Set("X-Remote-Group", "system:masters")
			}
			rr := httptest.NewRecorder()
			s.Handler().ServeHTTP(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %q)", rr.Code, tc.want, rr.Body.String())
			}
		})
	}
}

// Being allowed to see an edge is not being allowed to use a verb on it: kcp
// checks the verb before it forwards, and the add-on checks it again, because
// not every request comes through kcp.
func TestVerbNeedsItsOwnGrant(t *testing.T) {
	tenant := clustertest.New(testCluster, clustertest.Reviews{
		Token: func(token string) (authenticationv1.UserInfo, bool) {
			return authenticationv1.UserInfo{Username: token}, true
		},
		Access: func(spec authorizationv1.SubjectAccessReviewSpec) bool {
			// May read every edge, and may only "create" on the ssh verb.
			attrs := spec.ResourceAttributes
			return attrs.Subresource == "" && attrs.Verb == "get" || attrs.Subresource == VerbSSH && attrs.Verb == "create"
		},
	}, edgeObject(linuxServerResource, "LinuxServer", "edge-1"))
	for method, want := range map[string]int{http.MethodPost: http.StatusBadGateway, http.MethodGet: http.StatusForbidden} {
		rr := httptest.NewRecorder()
		testServer(tenant).Handler().ServeHTTP(rr, verbRequest(t, method, verbPath(linuxServerResource, "edge-1", VerbSSH, ""), testUser))
		if rr.Code != want {
			t.Errorf("%s = %d, want %d (body %q)", method, rr.Code, want, rr.Body.String())
		}
	}
}

// An edge's status.URL is the path of its default verb, relative to kcp, and
// one the server serves.
func TestStatusPath(t *testing.T) {
	const base = "/clusters/11tcw27t4rdtnacy/apis/edges.railgrid.ai/v1alpha1"
	for _, tc := range []struct{ resource, cluster, name, want string }{
		{kubernetesClusterResource, "11tcw27t4rdtnacy", "dev-edge-kube-1", base + "/kubernetesclusters/dev-edge-kube-1/k8s"},
		{linuxServerResource, "11tcw27t4rdtnacy", "dev-edge-srv-1", base + "/linuxservers/dev-edge-srv-1/ssh"},
		{macOSServerResource, "11tcw27t4rdtnacy", "dev-mac-1", base + "/macosservers/dev-mac-1/ssh"},
		{windowsServerResource, "11tcw27t4rdtnacy", "dev-win-1", base + "/windowsservers/dev-win-1/ssh"},
		// A workspace path is not a cluster, and yields no path.
		{linuxServerResource, "root:railgrid:tenants:acme", "dev-edge-srv-1", ""},
	} {
		got := StatusPath(tc.resource, tc.cluster, tc.name)
		if got != tc.want {
			t.Fatalf("StatusPath(%s, %s, %s) = %q, want %q", tc.resource, tc.cluster, tc.name, got, tc.want)
		}
		if got == "" {
			continue
		}
		verb := got[strings.LastIndex(got, "/")+1:]
		if !Serves(tc.resource, verb) {
			t.Fatalf("%q is not a served verb", got)
		}
	}
}

// The k8s verb's upstream path comes from the parsed route's tail, never from
// searching the URL for "/k8s/": an object named after the verb cannot shift
// where the agent path begins.
func TestAgentK8sPath(t *testing.T) {
	for tail, want := range map[string]string{
		"":                   "/k8s/",
		"api":                "/k8s/api",
		"api/v1/pods":        "/k8s/api/v1/pods",
		"apis/apps/v1/k8s/x": "/k8s/apis/apps/v1/k8s/x",
	} {
		if got := agentK8sPath(tail); got != want {
			t.Errorf("agentK8sPath(%q) = %q, want %q", tail, got, want)
		}
	}
}

// ssh-credentials is served only where there is SSH to hold credentials for.
func TestCredentialVerbsAreServed(t *testing.T) {
	if !Serves(linuxServerResource, VerbSSHCredentials) {
		t.Error("linuxservers must serve ssh-credentials")
	}
	if !Serves(macOSServerResource, VerbSSHCredentials) {
		t.Error("macosservers must serve ssh-credentials")
	}
	if !Serves(windowsServerResource, VerbSSHCredentials) {
		t.Error("windowsservers must serve ssh-credentials")
	}
	if Serves(kubernetesClusterResource, VerbSSHCredentials) {
		t.Error("kubernetesclusters serves ssh-credentials")
	}
}
