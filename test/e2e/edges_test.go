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
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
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
	if slices.Contains(catalog(t, alice, scope), "Edges") {
		t.Fatal("the catalog offers Edges before init")
	}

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
	if !slices.Contains(catalog(t, alice, scope), "Edges") {
		t.Fatalf("the catalog after init is %v, want Edges in it", catalog(t, alice, scope))
	}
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
	if !slices.Contains(catalog(t, bob, bobOrg+":"+bobTeam), "Edges") {
		t.Fatalf("another organization's catalog is %v, want Edges in it", catalog(t, bob, bobOrg+":"+bobTeam))
	}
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

	// The workspace's MCP endpoint is a resource of the add-on's API, reached
	// through kcp the way a verb is: kcp authorizes it as create on mcp and
	// forwards it, and the server answers with the tools of the edges the
	// caller may see. With no agent connected those are the inventory tools
	// alone, and the inventory is the edge.
	edgesMCP := "/clusters/" + teamCluster + "/apis/edges.railgrid.ai/v1alpha1/mcp"
	var session *mcp.ClientSession
	wait(t, "kcp to forward the workspace's MCP endpoint to the server", func(ctx context.Context) (bool, error) {
		s, err := mcpConnect(ctx, alice, edgesMCP)
		if err != nil {
			return false, err
		}
		session = s
		return true, nil
	})
	defer session.Close() //nolint:errcheck
	tools := mcpTools(t, session)
	if !slices.Contains(tools, "list_edges") || slices.Contains(tools, "pods_list") {
		t.Fatalf("the workspace's MCP tools are %v, want the inventory tools and no kube tools", tools)
	}
	inventory, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_edges"})
	if err != nil || inventory.IsError {
		t.Fatalf("list_edges: %v %+v", err, inventory)
	}
	if text := mcpText(inventory); !strings.Contains(text, `"demo"`) || !strings.Contains(text, `"connected":false`) {
		t.Fatalf("list_edges = %s, want the disconnected edge demo", text)
	}
	// kcp refuses a caller with no access to the workspace before anything
	// reaches the server.
	if s, err := mcpConnect(ctx, bob, edgesMCP); err == nil {
		_ = s.Close()
		t.Fatal("bob connected to the MCP endpoint of alice's workspace")
	}

	// The hub's own MCP endpoint for the workspace folds the add-on's in,
	// under the add-on's name, by asking kcp as the caller: alice sees the
	// edges tools and the workspace resource, bob is refused by kcp.
	hubMCP := "/services/mcp/clusters/" + teamCluster + "/mcp"
	aggregate, err := mcpConnect(ctx, alice, hubMCP)
	if err != nil {
		t.Fatalf("connecting to the workspace's MCP endpoint on the hub: %v", err)
	}
	defer aggregate.Close() //nolint:errcheck
	if tools := mcpTools(t, aggregate); !slices.Contains(tools, "edges__list_edges") {
		t.Fatalf("the hub's MCP tools are %v, want the edges add-on's under its name", tools)
	}
	inventory, err = aggregate.CallTool(ctx, &mcp.CallToolParams{Name: "edges__list_edges"})
	if err != nil || inventory.IsError {
		t.Fatalf("edges__list_edges through the hub: %v %+v", err, inventory)
	}
	if text := mcpText(inventory); !strings.Contains(text, `"demo"`) {
		t.Fatalf("edges__list_edges through the hub = %s, want the edge demo", text)
	}
	workspaceResource, err := aggregate.ReadResource(ctx, &mcp.ReadResourceParams{URI: "railgrid://workspace"})
	if err != nil || len(workspaceResource.Contents) != 1 || !strings.Contains(workspaceResource.Contents[0].Text, `"name": "edges"`) {
		t.Fatalf("railgrid://workspace: %v %+v", err, workspaceResource)
	}
	if s, err := mcpConnect(ctx, bob, hubMCP); err == nil {
		_ = s.Close()
		t.Fatal("bob connected to the hub's MCP endpoint of alice's workspace")
	}

	// A long-lived token for an automation is a ServiceAccount of the
	// workspace, which its members may make themselves. kcp scopes the token
	// to the workspace: it works on this workspace's endpoint as alice's own
	// does, and nowhere else.
	kube := alice.kube(t, teamCluster)
	if _, err := kube.CoreV1().ServiceAccounts("default").Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "ci-bot"}}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a ServiceAccount: %v", err)
	}
	if _, err := kube.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "ci-bot"},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: "ci-bot", Namespace: "default"}},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "railgrid:tenant-admin"},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("binding the ServiceAccount: %v", err)
	}
	if _, err := kube.CoreV1().Secrets("default").Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "ci-bot-token", Annotations: map[string]string{corev1.ServiceAccountNameKey: "ci-bot"}},
		Type:       corev1.SecretTypeServiceAccountToken,
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating the token Secret: %v", err)
	}
	var serviceAccountToken string
	wait(t, "kcp to fill the ServiceAccount's token", func(ctx context.Context) (bool, error) {
		secret, err := kube.CoreV1().Secrets("default").Get(ctx, "ci-bot-token", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		serviceAccountToken = string(secret.Data[corev1.ServiceAccountTokenKey])
		return serviceAccountToken != "", nil
	})
	robot := &caller{token: serviceAccountToken}
	var robotSession *mcp.ClientSession
	wait(t, "the ServiceAccount's grant to apply", func(ctx context.Context) (bool, error) {
		s, err := mcpConnect(ctx, robot, hubMCP)
		if err != nil {
			return false, err
		}
		robotSession = s
		return true, nil
	})
	defer robotSession.Close() //nolint:errcheck
	if tools := mcpTools(t, robotSession); !slices.Contains(tools, "edges__list_edges") {
		t.Fatalf("the ServiceAccount's MCP tools are %v, want the edges add-on's", tools)
	}
	if inventory, err := robotSession.CallTool(ctx, &mcp.CallToolParams{Name: "edges__list_edges"}); err != nil || inventory.IsError || !strings.Contains(mcpText(inventory), `"demo"`) {
		t.Fatalf("edges__list_edges as the ServiceAccount: %v %+v", err, inventory)
	}
	if s, err := mcpConnect(ctx, robot, "/services/mcp/clusters/"+bobCluster+"/mcp"); err == nil {
		_ = s.Close()
		t.Fatal("a workspace's ServiceAccount token reached another workspace's MCP endpoint")
	}

	// The roles follow the add-on after the bind too: the hub watches a core
	// add-on's export and brings every workspace's roles to it on a change.
	// The tools role is removed behind the hub's back and the export touched;
	// the role comes back.
	clusterRoles := schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"}
	if err := kcpAdmin(t, teamCluster).Resource(clusterRoles).Delete(ctx, "railgrid:workspace-tools", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("removing the tools role: %v", err)
	}
	touched, err := kcpAdmin(t, edgesWorkspace).Resource(apiExportsGVR).Patch(ctx, "edges.providers.railgrid.ai", types.MergePatchType,
		[]byte(`{"metadata":{"annotations":{"e2e.railgrid.ai/touched":"1"}}}`), metav1.PatchOptions{})
	if err != nil || touched.GetAnnotations()["e2e.railgrid.ai/touched"] != "1" {
		t.Fatalf("touching the export: %v", err)
	}
	wait(t, "the hub to put the tools role back", func(ctx context.Context) (bool, error) {
		_, err := kcpAdmin(t, teamCluster).Resource(clusterRoles).Get(ctx, "railgrid:workspace-tools", metav1.GetOptions{})
		return err == nil, err
	})

	// The tenancy API does the same in one step: a Token is a ServiceAccount
	// bound to the workspace's tools role, with the bearer in the answer to
	// creating it and never again. Deleting it revokes the bearer.
	tokens := alice.tokens(t, scope)
	created, err := tokens.Create(ctx, object(tenancyv1alpha1.SchemeGroupVersion.String(), "Token", "claude", map[string]any{"description": "Claude Code on my laptop"}), metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("creating a Token: %v", err)
	}
	minted, _, _ := unstructured.NestedString(created.Object, "status", "token")
	tokenIdentity, _, _ := unstructured.NestedString(created.Object, "status", "identity")
	if minted == "" || tokenIdentity != "system:serviceaccount:default:claude" {
		t.Fatalf("the created Token carries token=%t identity=%q, want the bearer and the ServiceAccount's identity", minted != "", tokenIdentity)
	}
	listed, err := tokens.Get(ctx, "claude", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("reading the Token back: %v", err)
	}
	if again, _, _ := unstructured.NestedString(listed.Object, "status", "token"); again != "" {
		t.Fatal("the bearer is readable after the Token was created")
	}
	if description, _, _ := unstructured.NestedString(listed.Object, "spec", "description"); description != "Claude Code on my laptop" {
		t.Fatalf("the Token's description is %q", description)
	}
	if _, err := tokens.Create(ctx, object(tenancyv1alpha1.SchemeGroupVersion.String(), "Token", "claude", nil), metav1.CreateOptions{}); !apierrors.IsAlreadyExists(err) {
		t.Fatalf("creating a Token twice: got %v, want AlreadyExists", err)
	}
	claude := &caller{token: minted}
	var claudeSession *mcp.ClientSession
	wait(t, "the Token's grant to apply", func(ctx context.Context) (bool, error) {
		s, err := mcpConnect(ctx, claude, hubMCP)
		if err != nil {
			return false, err
		}
		claudeSession = s
		return true, nil
	})
	if tools := mcpTools(t, claudeSession); !slices.Contains(tools, "edges__list_edges") {
		t.Fatalf("the Token's MCP tools are %v, want the edges add-on's", tools)
	}
	if inventory, err := claudeSession.CallTool(ctx, &mcp.CallToolParams{Name: "edges__list_edges"}); err != nil || inventory.IsError || !strings.Contains(mcpText(inventory), `"demo"`) {
		t.Fatalf("edges__list_edges with a Token: %v %+v", err, inventory)
	}
	_ = claudeSession.Close()
	// The Token holds the tools role, not the member's: it may not read the
	// workspace's Secrets.
	if _, err := claude.kube(t, teamCluster).CoreV1().Secrets("default").List(ctx, metav1.ListOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("a Token listing Secrets: got %v, want Forbidden", err)
	}
	// Bob is no member of alice's workspace and sees no Tokens there.
	if _, err := bob.tokens(t, scope).List(ctx, metav1.ListOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("bob listing alice's workspace's Tokens: got %v, want Forbidden", err)
	}
	if err := tokens.Delete(ctx, "claude", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("deleting the Token: %v", err)
	}
	wait(t, "the deleted Token to stop working", func(ctx context.Context) (bool, error) {
		s, err := mcpConnect(ctx, claude, hubMCP)
		if err == nil {
			_ = s.Close()
		}
		return err != nil, fmt.Errorf("the deleted Token still connects")
	})
	if _, err := tokens.Get(ctx, "claude", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("reading the deleted Token: got %v, want NotFound", err)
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
	if code := direct(bob.token); code != http.StatusForbidden {
		t.Fatalf("bob naming alice, straight to the server: got %d, want 403", code)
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
