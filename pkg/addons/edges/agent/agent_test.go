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

package agent

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
)

func encoded(t *testing.T, credential agentapi.Credential) string {
	t.Helper()
	out, err := credential.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// An agent runs with one thing, its edge's credential: everything it needs to
// know about the edge and kcp comes from it.
func TestOptions(t *testing.T) {
	good := Options{
		Credential: encoded(t, agentapi.Credential{Token: "t", HubURL: "https://kcp.example/", ClusterID: "c1", Resource: agentapi.ResourceLinuxServers, Name: "box"}),
		StateDir:   t.TempDir(),
	}
	credential, err := good.complete()
	if err != nil {
		t.Fatal(err)
	}
	if credential.HubURL != "https://kcp.example" || credential.Name != "box" || good.SSHPort != 22 {
		t.Fatalf("completed as %+v, %+v", credential, good)
	}
	for name, bad := range map[string]agentapi.Credential{
		"no token":     {HubURL: "https://kcp", ClusterID: "c1", Resource: agentapi.ResourceLinuxServers, Name: "box"},
		"not a URL":    {Token: "t", HubURL: "kcp.example", ClusterID: "c1", Resource: agentapi.ResourceLinuxServers, Name: "box"},
		"unknown kind": {Token: "t", HubURL: "https://kcp", ClusterID: "c1", Resource: "services", Name: "box"},
		"no cluster":   {Token: "t", HubURL: "https://kcp", Resource: agentapi.ResourceLinuxServers, Name: "box"},
		"no edge name": {Token: "t", HubURL: "https://kcp", ClusterID: "c1", Resource: agentapi.ResourceLinuxServers},
	} {
		opts := Options{Credential: encoded(t, bad), StateDir: t.TempDir()}
		if _, err := opts.complete(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := (&Options{}).complete(); err == nil {
		t.Error("no credential: accepted")
	}

	// A Mac and a Windows host are servers like a Linux one: sshd on 22.
	mac := Options{
		Credential: encoded(t, agentapi.Credential{Token: "t", HubURL: "https://kcp.example", ClusterID: "c1", Resource: agentapi.ResourceMacOSServers, Name: "mac"}),
		StateDir:   t.TempDir(),
	}
	if credential, err := mac.complete(); err != nil || credential.Resource != agentapi.ResourceMacOSServers || mac.SSHPort != 22 {
		t.Fatalf("a Mac's credential completed as %+v, %+v: %v", credential, mac, err)
	}
	win := Options{
		Credential: encoded(t, agentapi.Credential{Token: "t", HubURL: "https://kcp.example", ClusterID: "c1", Resource: agentapi.ResourceWindowsServers, Name: "win"}),
		StateDir:   t.TempDir(),
	}
	if credential, err := win.complete(); err != nil || credential.Resource != agentapi.ResourceWindowsServers || win.SSHPort != 22 {
		t.Fatalf("a Windows credential completed as %+v, %+v: %v", credential, win, err)
	}
}

// A Mac whose Remote Login is off is a harness edge only: its agent hands no
// SSH credentials over, and so writes no key into authorized_keys. A Linux
// server's agent always does; a Kubernetes cluster's never.
func TestOffersSSH(t *testing.T) {
	// A port nothing listens on.
	listener := httptest.NewServer(http.NotFoundHandler())
	port := listener.Listener.Addr().(*net.TCPAddr).Port
	listener.Close()

	for _, tc := range []struct {
		resource string
		want     bool
	}{
		{agentapi.ResourceLinuxServers, true},
		{agentapi.ResourceMacOSServers, false},
		{agentapi.ResourceWindowsServers, false},
		{agentapi.ResourceKubernetesClusters, false},
	} {
		a := &agent{opts: Options{SSHPort: port}, log: klog.Background()}
		credential := agentapi.Credential{Resource: tc.resource, SSHCredentialsPath: "/somewhere"}
		if got := a.offersSSH(credential); got != tc.want {
			t.Errorf("%s with nothing on its SSH port offers SSH: %v, want %v", tc.resource, got, tc.want)
		}
	}
	a := &agent{opts: Options{SSHPort: port}, log: klog.Background()}
	if a.offersSSH(agentapi.Credential{Resource: agentapi.ResourceLinuxServers}) {
		t.Error("a credential with nowhere to hand SSH credentials to offers SSH")
	}
}

// Only a Mac's agent reports its machine's OS and architecture, and only on a
// Mac.
func TestHostLabels(t *testing.T) {
	for _, resource := range []string{agentapi.ResourceLinuxServers, agentapi.ResourceKubernetesClusters} {
		if labels := hostLabels(resource); labels != nil {
			t.Errorf("%s reports host labels %v", resource, labels)
		}
	}
	labels := hostLabels(agentapi.ResourceMacOSServers)
	if runtime.GOOS != "darwin" {
		if labels != nil {
			t.Fatalf("an agent on %s reports a Mac's labels %v", runtime.GOOS, labels)
		}
	} else if labels["kubernetes.io/os"] != "darwin" || labels["kubernetes.io/arch"] != runtime.GOARCH {
		t.Fatalf("a Mac's labels = %v", labels)
	}

	winLabels := hostLabels(agentapi.ResourceWindowsServers)
	if runtime.GOOS != "windows" {
		if winLabels != nil {
			t.Fatalf("an agent on %s reports a Windows host's labels %v", runtime.GOOS, winLabels)
		}
	} else if winLabels["kubernetes.io/os"] != "windows" || winLabels["kubernetes.io/arch"] != runtime.GOARCH {
		t.Fatalf("a Windows host's labels = %v", winLabels)
	}
}

func TestNormalizeWindowsSSHUsername(t *testing.T) {
	if got := normalizeWindowsSSHUsername(`WINBOX\alice`, "winbox"); got != "alice" {
		t.Fatalf("local machine prefix not stripped: %q", got)
	}
	if got := normalizeWindowsSSHUsername(`CORP\alice`, "winbox"); got != `CORP\alice` {
		t.Fatalf("AD domain prefix altered: %q", got)
	}
	if got := normalizeWindowsSSHUsername("alice", "winbox"); got != "alice" {
		t.Fatalf("plain username altered: %q", got)
	}
}

// The tunnel and every pick-up connection go to kcp, as the edge's identity.
func TestTunnelGoesThroughKCP(t *testing.T) {
	if got, want := agentapi.TunnelPath("c1", agentapi.ResourceLinuxServers, "box"), "/clusters/c1/apis/edges.railgrid.ai/v1alpha1/linuxservers/box/proxy"; got != want {
		t.Fatalf("tunnel path = %q, want %q", got, want)
	}
	seen := make(chan *http.Request, 1)
	kcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r
		http.Error(w, "no", http.StatusForbidden)
	}))
	defer kcp.Close()
	a := &agent{credential: agentapi.Credential{Token: "edge-token", HubURL: kcp.URL}, log: klog.Background()}
	_, _, err := a.dial(t.Context(), "/clusters/c1/apis/edges.railgrid.ai/v1alpha1/linuxservers/box/proxy/pickup?revdial.dialer=x", http.Header{})
	var no *refused
	if !errors.As(err, &no) || no.status != http.StatusForbidden {
		t.Fatalf("dial: %v", err)
	}
	r := <-seen
	if r.Header.Get("Authorization") != "Bearer edge-token" || r.URL.Path != "/clusters/c1/apis/edges.railgrid.ai/v1alpha1/linuxservers/box/proxy/pickup" || r.URL.Query().Get("revdial.dialer") != "x" {
		t.Fatalf("kcp saw %s %s with Authorization %q", r.Method, r.URL, r.Header.Get("Authorization"))
	}
}

// A server's agent carries bytes to sshd and nothing else: there is no other
// path, and a machine with no sshd says so instead of hanging.
func TestServerHandler(t *testing.T) {
	handler := serverHandler(1, nil) // nothing listens on port 1
	for path, want := range map[string]int{
		"/ssh":          http.StatusBadGateway,
		"/k8s/api":      http.StatusNotFound,
		"/":             http.StatusNotFound,
		"/ssh/anything": http.StatusNotFound,
		// No harness plane, no runners.
		"/harness/claude/runner/v1/capabilities": http.StatusNotFound,
	} {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != want {
			t.Errorf("GET %s = %d, want %d (%s)", path, recorder.Code, want, strings.TrimSpace(recorder.Body.String()))
		}
	}
}

// A Kubernetes cluster's agent serves the cluster's API below /k8s, as the
// identity of its kubeconfig and nobody else's, wherever the cluster's
// address puts that API.
func TestKubernetesHandler(t *testing.T) {
	for _, prefix := range []string{"", "/clusters/abc"} {
		var seen *http.Request
		// TLS, as a cluster is: a kubeconfig's credentials are not sent in the clear.
		cluster := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = r.Clone(r.Context())
			_, _ = w.Write([]byte("ok"))
		}))
		kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
		if err := os.WriteFile(kubeconfig, []byte(`apiVersion: v1
kind: Config
current-context: c
clusters: [{name: c, cluster: {server: "`+cluster.URL+prefix+`", insecure-skip-tls-verify: true}}]
users: [{name: u, user: {token: the-agents-own}}]
contexts: [{name: c, context: {cluster: c, user: u}}]
`), 0o600); err != nil {
			t.Fatal(err)
		}
		handler, err := kubernetesHandler(kubeconfig)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodGet, "/k8s/api/v1/pods?limit=1", nil)
		request.Header.Set("Authorization", "Bearer a-callers")
		request.Header.Set("Impersonate-User", "someone")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK || seen == nil {
			t.Fatalf("with prefix %q: %d %s (Location %q)", prefix, recorder.Code, recorder.Body, recorder.Header().Get("Location"))
		}
		if seen.URL.Path != prefix+"/api/v1/pods" || seen.URL.RawQuery != "limit=1" {
			t.Errorf("with prefix %q the cluster was asked for %s?%s", prefix, seen.URL.Path, seen.URL.RawQuery)
		}
		if got := seen.Header.Get("Authorization"); got != "Bearer the-agents-own" || seen.Header.Get("Impersonate-User") != "" {
			t.Errorf("the cluster was asked as %q, impersonating %q", got, seen.Header.Get("Impersonate-User"))
		}
		// Nothing but the cluster's API is served.
		recorder = httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/ssh", nil))
		if recorder.Code != http.StatusNotFound {
			t.Errorf("GET /ssh on a cluster's agent = %d, want 404", recorder.Code)
		}
		cluster.Close()
	}
}
