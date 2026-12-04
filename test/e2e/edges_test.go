//go:build e2e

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

package e2e

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/gorilla/websocket"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

const (
	// edgesBinaryEnv names the edges add-on binary under test.
	edgesBinaryEnv     = "RAILGRID_EDGES_BIN"
	defaultEdgesBinary = "../../bin/railgrid-edges"
	edgesExport        = "edges.providers.railgrid.ai"

	// edgesAddon is the core add-on the hub under test is started with, and
	// edgesWorkspace where the hub keeps it.
	edgesAddon     = "edges"
	edgesWorkspace = "root:railgrid:system:addons:" + edgesAddon
)

var kubernetesClustersGVR = schema.GroupVersionResource{Group: "edges.railgrid.ai", Version: "v1alpha1", Resource: "kubernetesclusters"}

// TestEdgesAddon installs edges as a core add-on, the way whoever operates
// the platform does, and takes one edge as far as it goes without an agent:
// `init` into the workspace the hub keeps for it, a workspace binding it from
// the catalog, the server reconciling an edge there, an agent enrolling with
// the edge's join token, and a verb on the edge reaching the server through
// kcp. It is one add-on for every organization: a second one binds the same
// export and is served by the same server.
func TestEdgesAddon(t *testing.T) {
	binary := os.Getenv(edgesBinaryEnv)
	if binary == "" {
		binary = defaultEdgesBinary
	}
	binary, err := filepath.Abs(binary)
	if err == nil {
		_, err = os.Stat(binary)
	}
	if err != nil {
		t.Fatalf("no edges binary (%v). Run `make e2e`, or build it and set %s.", err, edgesBinaryEnv)
	}

	alice := as(t, "e2e-alice")
	ctx := t.Context()
	dir := t.TempDir()

	org := createOrganization(t, alice, "Edges")
	team, teamCluster := firstWorkspace(t, alice, org)
	scope := org + ":" + team
	// The hub made the add-on's workspace when it started. Until init has
	// run there the add-on is a draft, offered to nobody.
	equal(t, "the catalog before init", catalog(t, alice, scope), nil)

	// init, as the platform's operator: kcp's admin kubeconfig, pointed at
	// the add-on's workspace.
	authorKubeconfig := filepath.Join(dir, "author.kubeconfig")
	serveKubeconfig := filepath.Join(dir, "serve.kubeconfig")
	kubeconfig, err := clientcmd.LoadFromFile(hub.adminKubeconfig)
	if err != nil {
		t.Fatalf("loading kcp's admin kubeconfig: %v", err)
	}
	current := kubeconfig.Contexts[kubeconfig.CurrentContext]
	admin := kubeconfig.Clusters[current.Cluster].DeepCopy()
	admin.Server = hub.url + "/clusters/" + edgesWorkspace
	kubeconfig.Clusters["addon"] = admin
	kubeconfig.Contexts["addon"] = &clientcmdapi.Context{Cluster: "addon", AuthInfo: current.AuthInfo}
	kubeconfig.CurrentContext = "addon"
	if err := clientcmd.WriteToFile(*kubeconfig, authorKubeconfig); err != nil {
		t.Fatal(err)
	}
	ports, err := freePorts(2)
	if err != nil {
		t.Fatal(err)
	}
	server := fmt.Sprintf("http://127.0.0.1:%d", ports[0])
	init := exec.CommandContext(ctx, binary, "init", "--url", server, "--write-kubeconfig", serveKubeconfig)
	init.Env = append(os.Environ(), "KUBECONFIG="+authorKubeconfig)
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("edges init: %v\n%s", err, out)
	}

	// init published the add-on; binding it accepts what it claims.
	equal(t, "the catalog after init", catalog(t, alice, scope), []string{"Edges"})
	apiBindings := schema.GroupVersionResource{Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apibindings"}
	bind := func(who *caller, scope, cluster string) {
		t.Helper()
		if _, err := who.addonBindings(t, scope).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", edgesAddon, nil), metav1.CreateOptions{}); err != nil {
			t.Fatalf("binding the edges add-on in %s: %v", scope, err)
		}
		wait(t, "the permission claims of the binding in "+scope+" to apply", func(ctx context.Context) (bool, error) {
			binding, err := kcpAdmin(t, cluster).Resource(apiBindings).Get(ctx, edgesAddon, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			if path, _, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "path"); path != edgesWorkspace {
				t.Fatalf("the binding in %s is to an export in %q, want the one in %s", scope, path, edgesWorkspace)
			}
			applied, _, _ := unstructured.NestedSlice(binding.Object, "status", "appliedPermissionClaims")
			export, err := kcpAdmin(t, edgesWorkspace).Resource(apiExportsGVR).Get(ctx, edgesExport, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			declared, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
			return len(declared) > 0 && len(applied) == len(declared), nil
		})
	}
	bind(alice, scope, teamCluster)
	// The add-on's workspace is the platform's: using the add-on gives a
	// tenant no way into it.
	entry(t, alice, edgesWorkspace, false)

	// The server, as the identity init created for it.
	logFile, err := os.Create(filepath.Join(dir, "edges.log"))
	if err != nil {
		t.Fatal(err)
	}
	serve := exec.Command(binary, "serve")
	serve.Env = append(os.Environ(),
		fmt.Sprintf("PORT=%d", ports[0]),
		fmt.Sprintf("RAILGRID_METRICS_LISTEN=127.0.0.1:%d", ports[1]),
		"RAILGRID_PROVIDER_KUBECONFIG="+serveKubeconfig,
		"RAILGRID_HUB_EXTERNAL_URL="+hub.url,
	)
	serve.Stdout, serve.Stderr = logFile, logFile
	if err := serve.Start(); err != nil {
		t.Fatalf("starting the edges server: %v", err)
	}
	t.Cleanup(func() {
		_ = serve.Process.Signal(syscall.SIGTERM)
		_ = serve.Wait()
		_ = logFile.Close()
		if t.Failed() {
			t.Logf("the end of the edges server log:\n%s", tail(logFile.Name(), 40))
		}
	})

	// init also said where the add-on's micro-frontend is, which is what makes
	// the console show its pages, and the server serves it there.
	offered, err := alice.extensions(t, scope).Addons().Get(ctx, edgesAddon, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("reading the add-on from the catalog: %v", err)
	}
	if offered.Spec.UI == nil || offered.Spec.UI.URL != server+"/ui" {
		t.Fatalf("the add-on's UI is %+v, want %s/ui", offered.Spec.UI, server)
	}
	wait(t, "the server to serve its micro-frontend", func(ctx context.Context) (bool, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, offered.Spec.UI.URL+"/main.js", nil)
		if err != nil {
			return false, err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false, err
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK, fmt.Errorf("GET %s: %d (was the binary built with `make build-edges`?)", req.URL, resp.StatusCode)
	})

	// An edge in the team workspace gets its join token from the server.
	edges := alice.cluster(t, teamCluster).Resource(kubernetesClustersGVR)
	if _, err := edges.Create(ctx, object("edges.railgrid.ai/v1alpha1", "KubernetesCluster", "demo", map[string]any{}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating an edge: %v", err)
	}
	var joinToken string
	wait(t, "the edge's join token", func(ctx context.Context) (bool, error) {
		edge, err := edges.Get(ctx, "demo", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		joinToken, _, _ = unstructured.NestedString(edge.Object, "status", "joinToken")
		return joinToken != "", nil
	})

	// Another organization is offered the same add-on, binds the same export,
	// and its edges are reconciled by the same server.
	bob := as(t, "e2e-bob")
	bobOrg := createOrganization(t, bob, "Edges too")
	bobTeam, bobCluster := firstWorkspace(t, bob, bobOrg)
	equal(t, "another organization's catalog", catalog(t, bob, bobOrg+":"+bobTeam), []string{"Edges"})
	bind(bob, bobOrg+":"+bobTeam, bobCluster)
	bobEdges := bob.cluster(t, bobCluster).Resource(kubernetesClustersGVR)
	if _, err := bobEdges.Create(ctx, object("edges.railgrid.ai/v1alpha1", "KubernetesCluster", "demo", map[string]any{}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating an edge in another organization: %v", err)
	}
	var bobJoinToken string
	wait(t, "the join token of another organization's edge", func(ctx context.Context) (bool, error) {
		edge, err := bobEdges.Get(ctx, "demo", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		bobJoinToken, _, _ = unstructured.NestedString(edge.Object, "status", "joinToken")
		return bobJoinToken != "" && bobJoinToken != joinToken, nil
	})
	if _, err := bob.cluster(t, teamCluster).Resource(kubernetesClustersGVR).Get(ctx, "demo", metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("one organization reading another's edge: got %v, want Forbidden", err)
	}

	// An agent enrols with the join token and is handed the identity the
	// server keeps for its edge: one of the team workspace that reaches that
	// edge and nothing else. Until the identity has its token there is nothing
	// to hand out, and the agent joins again.
	tunnel := fmt.Sprintf("ws://127.0.0.1:%d/agent/clusters/%s/kubernetesclusters/demo/proxy", ports[0], teamCluster)
	var credential struct {
		Token string `json:"token"`
	}
	wait(t, "the tunnel to hand out the agent's credential", func(ctx context.Context) (bool, error) {
		conn, resp, err := websocket.DefaultDialer.DialContext(ctx, tunnel, http.Header{"Authorization": {"Bearer " + joinToken}})
		if err != nil {
			return false, fmt.Errorf("enrolling with the join token: %w", err)
		}
		_ = conn.Close()
		raw, err := base64.StdEncoding.DecodeString(resp.Header.Get("X-Railgrid-Agent-Credential"))
		if err != nil || len(raw) == 0 {
			return false, err
		}
		if err := json.Unmarshal(raw, &credential); err != nil {
			return false, err
		}
		return credential.Token != "", nil
	})
	agent := &caller{token: credential.Token}
	if _, err := agent.cluster(t, teamCluster).Resource(kubernetesClustersGVR).Get(ctx, "demo", metav1.GetOptions{}); err != nil {
		t.Fatalf("the agent reading its own edge: %v", err)
	}
	if _, err := agent.kube(t, teamCluster).CoreV1().Secrets("default").List(ctx, metav1.ListOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("the agent listing secrets: got %v, want Forbidden", err)
	}

	// A verb on the edge is a request to kcp, which forwards it to the server
	// and says who asked. A person's kubectl gets as far as the tunnel, and
	// none is open; the agent may call the verbs of its own edge too.
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the hub under test serves a self-signed certificate
	verb := func(method, path, token string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, hub.url+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := insecure.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	k8s := "/clusters/" + teamCluster + "/apis/edges.railgrid.ai/v1alpha1/kubernetesclusters/demo/k8s/version"
	wait(t, "kcp to forward the edge's verbs to the server", func(context.Context) (bool, error) {
		code := verb(http.MethodGet, k8s, alice.token)
		return code == http.StatusBadGateway, fmt.Errorf("kubectl through an edge with no tunnel answered %d, want 502 from the server", code)
	})
	if code := verb(http.MethodPost, k8s, credential.Token); code != http.StatusBadGateway {
		t.Fatalf("the agent on its own edge's k8s verb: got %d, want 502 from the server", code)
	}

	// The server believes kcp about who is asking, and nobody else. Reached
	// directly, a request that only names alice is nobody's, and one from bob
	// naming alice is bob's, who cannot see the edge.
	direct := func(token string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, server+k8s, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Remote-User", "railgrid:e2e-alice")
		req.Header.Set("X-Remote-Group", "system:masters")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := direct(""); code != http.StatusUnauthorized {
		t.Fatalf("a request naming alice with no credential, straight to the server: got %d, want 401", code)
	}
	if code := direct(bob.token); code != http.StatusNotFound {
		t.Fatalf("bob naming alice, straight to the server: got %d, want 404", code)
	}
	if code := direct(alice.token); code != http.StatusBadGateway {
		t.Fatalf("alice herself, straight to the server: got %d, want 502", code)
	}

	// A browser cannot set Authorization on a WebSocket: it hands its token to
	// kcp as a subprotocol, kcp consumes it, and kcp names the caller to the
	// server with its own credential.
	browser := websocket.Dialer{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the hub under test serves a self-signed certificate
		Subprotocols: []string{
			"base64url.bearer.authorization.k8s.io." + base64.RawURLEncoding.EncodeToString([]byte(alice.token)), "v4.channel.k8s.io",
		},
	}
	_, upgrade, err := browser.DialContext(ctx, "wss"+strings.TrimPrefix(hub.url, "https")+k8s, nil)
	if err == nil || upgrade == nil || upgrade.StatusCode != http.StatusBadGateway {
		status := 0
		if upgrade != nil {
			status = upgrade.StatusCode
		}
		t.Fatalf("alice's browser on the k8s verb: got %d (%v), want 502 from the server", status, err)
	}

	// With real agents the edges are reached: see agents below. They use the
	// other organization's workspace, whose edge still has its join token.
	t.Run("agents", func(t *testing.T) {
		edgeAgents(t, server, bob, alice, bobCluster, bobJoinToken)
	})

	// The edge owns its agent's identity. Deleting the edge is all it takes
	// for kcp to collect the identity, and with it the agent's token.
	identity := func(ctx context.Context) (int, error) {
		owned := metav1.ListOptions{LabelSelector: "railgrid.ai/owner=edges"}
		admin := kcpAdmin(t, teamCluster)
		count := 0
		for _, gvr := range []schema.GroupVersionResource{
			{Version: "v1", Resource: "serviceaccounts"},
			{Version: "v1", Resource: "secrets"},
			{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"},
			{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings"},
		} {
			list, err := admin.Resource(gvr).List(ctx, owned)
			if err != nil {
				return 0, err
			}
			count += len(list.Items)
		}
		return count, nil
	}
	if count, err := identity(ctx); err != nil || count != 4 {
		t.Fatalf("the edge's agent identity is %d objects (%v), want 4", count, err)
	}
	if err := edges.Delete(ctx, "demo", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("deleting the edge: %v", err)
	}
	wait(t, "the deleted edge's agent identity to be collected", func(ctx context.Context) (bool, error) {
		count, err := identity(ctx)
		return count == 0, fmt.Errorf("%d objects left (%v)", count, err)
	})
	wait(t, "the deleted edge's agent token to stop working", func(ctx context.Context) (bool, error) {
		_, err := agent.cluster(t, teamCluster).Resource(kubernetesClustersGVR).List(ctx, metav1.ListOptions{})
		return apierrors.IsUnauthorized(err), fmt.Errorf("the token still answers: %v", err)
	})
}
