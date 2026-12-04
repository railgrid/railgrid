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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
)

// What an agent was handed at enrolment is a secret it keeps for itself, and
// the agents of two edges never read each other's.
func TestStateIsPrivateAndPerEdge(t *testing.T) {
	dir := t.TempDir()
	one := stateFile(dir, "c1", agentapi.ResourceLinuxServers, "box")
	if got, err := one.load(); got != nil || err != nil {
		t.Fatalf("before enrolment: %v, %v", got, err)
	}
	if err := one.save(agentapi.Credential{Token: "t1", HubURL: "https://kcp", ClusterID: "c1", Name: "box"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(one.path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the credential file is %v (%v), want 0600", info.Mode().Perm(), err)
	}
	if got, err := one.load(); err != nil || got.Token != "t1" {
		t.Fatalf("loading it back: %+v, %v", got, err)
	}
	for _, other := range []state{
		stateFile(dir, "c2", agentapi.ResourceLinuxServers, "box"),
		stateFile(dir, "c1", agentapi.ResourceKubernetesClusters, "box"),
		stateFile(dir, "c1", agentapi.ResourceLinuxServers, "box2"),
	} {
		if got, _ := other.load(); got != nil {
			t.Fatalf("%s read another edge's credential", filepath.Base(other.path))
		}
	}
	if err := os.WriteFile(one.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := one.load(); err == nil {
		t.Fatal("a damaged credential was not reported")
	}
	if err := one.forget(); err != nil {
		t.Fatal(err)
	}
	if err := one.forget(); err != nil {
		t.Fatalf("forgetting twice: %v", err)
	}
}

// A saved credential dies with its edge. Refused, the agent goes back to the
// join token when it has one, and otherwise keeps what it has: a refusal can
// also be the add-on restarting, and the credential is all it would have.
func TestRefusedCredential(t *testing.T) {
	credential := &agentapi.Credential{Token: "old"}
	withToken := &agent{opts: Options{JoinToken: "join"}, credential: credential, state: stateFile(t.TempDir(), "c", "r", "n"), log: klog.Background()}
	withToken.unauthorized()
	if withToken.credential != nil || withToken.bearer() != "join" {
		t.Fatalf("with a join token the agent kept presenting %q", withToken.bearer())
	}
	without := &agent{credential: credential, state: stateFile(t.TempDir(), "c", "r", "n"), log: klog.Background()}
	without.unauthorized()
	if without.bearer() != "old" {
		t.Fatalf("without a join token the agent dropped its only credential")
	}
}

func TestOptions(t *testing.T) {
	good := Options{Server: "https://edges.example/", Cluster: "c1", Kind: KindServer, Name: "box", StateDir: t.TempDir()}
	if err := good.complete(); err != nil {
		t.Fatal(err)
	}
	if good.Server != "https://edges.example" || good.SSHPort != 22 {
		t.Fatalf("completed as %+v", good)
	}
	for name, bad := range map[string]Options{
		"no server":    {Cluster: "c1", Kind: KindServer, Name: "box"},
		"not a URL":    {Server: "edges.example", Cluster: "c1", Kind: KindServer, Name: "box"},
		"unknown kind": {Server: "https://e", Cluster: "c1", Kind: "macos", Name: "box"},
		"no cluster":   {Server: "https://e", Kind: KindServer, Name: "box"},
		"no edge name": {Server: "https://e", Cluster: "c1", Kind: KindServer},
	} {
		if err := bad.complete(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A server's agent carries bytes to sshd and nothing else: there is no other
// path, and a machine with no sshd says so instead of hanging.
func TestServerHandler(t *testing.T) {
	handler := serverHandler(1) // nothing listens on port 1
	for path, want := range map[string]int{
		"/ssh":          http.StatusBadGateway,
		"/k8s/api":      http.StatusNotFound,
		"/":             http.StatusNotFound,
		"/ssh/anything": http.StatusNotFound,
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
