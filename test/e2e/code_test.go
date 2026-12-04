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
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

const (
	// codeBinaryEnv names the code add-on binary under test.
	codeBinaryEnv     = "RAILGRID_CODE_BIN"
	defaultCodeBinary = "../../bin/railgrid-code"
	codeExport        = "code.providers.railgrid.ai"

	// codeAddon is the core add-on the hub under test is started with, and
	// codeWorkspace where the hub keeps it.
	codeAddon     = "code"
	codeWorkspace = "root:railgrid:system:addons:" + codeAddon
	codeAPI       = "/apis/code.railgrid.ai/v1alpha1"
)

var (
	connectionsGVR  = schema.GroupVersionResource{Group: "code.railgrid.ai", Version: "v1alpha1", Resource: "connections"}
	repositoriesGVR = schema.GroupVersionResource{Group: "code.railgrid.ai", Version: "v1alpha1", Resource: "repositories"}
)

// fakeGitHub is the slice of GitHub's REST API the add-on touches for one
// account with one repository: enough to validate a Connection, ensure a
// Repository and list its branches. go-github addresses an enterprise host
// under /api/v3/, which is how a Connection's baseURL reaches it.
type fakeGitHub struct {
	mu      sync.Mutex
	created map[string]bool
}

func (g *fakeGitHub) repo(owner, name string) map[string]any {
	return map[string]any{
		"id": 4242, "name": name, "full_name": owner + "/" + name, "private": true,
		"html_url":       "https://github.example/" + owner + "/" + name,
		"clone_url":      "https://github.example/" + owner + "/" + name + ".git",
		"ssh_url":        "git@github.example:" + owner + "/" + name + ".git",
		"default_branch": "main",
		"owner":          map[string]any{"login": owner, "type": "Organization"},
	}
}

func (g *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/v3")
	segments := strings.Split(strings.Trim(path, "/"), "/")
	answer := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	switch {
	case r.Method == http.MethodGet && path == "/user":
		w.Header().Set("X-OAuth-Scopes", "repo, read:org")
		answer(http.StatusOK, map[string]any{"login": "acme", "id": 1, "type": "Organization"})
	case r.Method == http.MethodGet && len(segments) == 2 && segments[0] == "users":
		answer(http.StatusOK, map[string]any{"login": segments[1], "id": 1, "type": "Organization"})
	case r.Method == http.MethodPost && len(segments) == 3 && segments[0] == "orgs" && segments[2] == "repos":
		var in struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		g.created[segments[1]+"/"+in.Name] = true
		answer(http.StatusCreated, g.repo(segments[1], in.Name))
	case r.Method == http.MethodGet && len(segments) == 3 && segments[0] == "repos":
		if !g.created[segments[1]+"/"+segments[2]] {
			answer(http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		answer(http.StatusOK, g.repo(segments[1], segments[2]))
	case r.Method == http.MethodGet && len(segments) == 4 && segments[0] == "repos" && segments[3] == "branches":
		if !g.created[segments[1]+"/"+segments[2]] {
			answer(http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		answer(http.StatusOK, []map[string]any{{"name": "main", "commit": map[string]any{"sha": strings.Repeat("a", 40)}}})
	default:
		answer(http.StatusNotFound, map[string]any{"message": "Not Found: " + r.Method + " " + path})
	}
}

// TestCodeAddon installs code as a core add-on, the way whoever operates the
// platform does, and takes a repository as far as it goes against a fake
// GitHub: `init` into the workspace the hub keeps for it, a workspace binding
// it from the catalog, a Connection validated by the server, a Repository
// created on the host, a verb on it reaching the server through kcp, and the
// workspace's MCP endpoint listing it. It is one add-on for every
// organization: a second one binds the same export and is served by the same
// server, and sees nothing of the first.
func TestCodeAddon(t *testing.T) {
	binary := os.Getenv(codeBinaryEnv)
	if binary == "" {
		binary = defaultCodeBinary
	}
	binary, err := filepath.Abs(binary)
	if err == nil {
		_, err = os.Stat(binary)
	}
	if err != nil {
		t.Fatalf("no code binary (%v). Run `make e2e`, or build it and set %s.", err, codeBinaryEnv)
	}

	alice := as(t, "e2e-alice")
	ctx := t.Context()
	dir := t.TempDir()

	org := createOrganization(t, alice, "Code")
	team, teamCluster := firstWorkspace(t, alice, org)
	scope := org + ":" + team
	// The hub made the add-on's workspace when it started. Until init has
	// run there the add-on is a draft, offered to nobody.
	if slices.Contains(catalog(t, alice, scope), "Code") {
		t.Fatal("the catalog offers Code before init")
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
	admin.Server = hub.url + "/clusters/" + codeWorkspace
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
		t.Fatalf("code init: %v\n%s", err, out)
	}

	// init published the add-on; binding it accepts what it claims.
	if !slices.Contains(catalog(t, alice, scope), "Code") {
		t.Fatalf("the catalog after init is %v, want Code in it", catalog(t, alice, scope))
	}
	apiBindings := schema.GroupVersionResource{Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apibindings"}
	bind := func(who *caller, scope, cluster string) {
		t.Helper()
		if _, err := who.addonBindings(t, scope).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", codeAddon, nil), metav1.CreateOptions{}); err != nil {
			t.Fatalf("binding the code add-on in %s: %v", scope, err)
		}
		wait(t, "the permission claims of the binding in "+scope+" to apply", func(ctx context.Context) (bool, error) {
			binding, err := kcpAdmin(t, cluster).Resource(apiBindings).Get(ctx, codeAddon, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			if path, _, _ := unstructured.NestedString(binding.Object, "spec", "reference", "export", "path"); path != codeWorkspace {
				t.Fatalf("the binding in %s is to an export in %q, want the one in %s", scope, path, codeWorkspace)
			}
			applied, _, _ := unstructured.NestedSlice(binding.Object, "status", "appliedPermissionClaims")
			export, err := kcpAdmin(t, codeWorkspace).Resource(apiExportsGVR).Get(ctx, codeExport, metav1.GetOptions{})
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
	entry(t, alice, codeWorkspace, false)

	// The git host the Connections of this test point at.
	github := httptest.NewServer(&fakeGitHub{created: map[string]bool{}})
	t.Cleanup(github.Close)

	// The server, as the identity init created for it.
	logFile, err := os.Create(filepath.Join(dir, "code.log"))
	if err != nil {
		t.Fatal(err)
	}
	serve := exec.Command(binary, "serve")
	serve.Env = append(os.Environ(),
		fmt.Sprintf("PORT=%d", ports[0]),
		fmt.Sprintf("RAILGRID_METRICS_LISTEN=127.0.0.1:%d", ports[1]),
		"RAILGRID_PROVIDER_KUBECONFIG="+serveKubeconfig,
		"RAILGRID_HUB_EXTERNAL_URL="+hub.url,
		"CODE_COMMIT_BUNDLE_DIR="+filepath.Join(dir, "bundles"),
	)
	serve.Stdout, serve.Stderr = logFile, logFile
	if err := serve.Start(); err != nil {
		t.Fatalf("starting the code server: %v", err)
	}
	t.Cleanup(func() {
		_ = serve.Process.Signal(syscall.SIGTERM)
		_ = serve.Wait()
		_ = logFile.Close()
		if t.Failed() {
			t.Logf("the end of the code server log:\n%s", tail(logFile.Name(), 40))
		}
	})

	// init also said where the add-on's micro-frontend is, which is what makes
	// the console show its pages, and the server serves it there, with the
	// installation's config.json next to it.
	offered, err := alice.extensions(t, scope).Addons().Get(ctx, codeAddon, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("reading the add-on from the catalog: %v", err)
	}
	if offered.Spec.UI == nil || offered.Spec.UI.URL != server+"/ui" {
		t.Fatalf("the add-on's UI is %+v, want %s/ui", offered.Spec.UI, server)
	}
	wait(t, "the server to serve its micro-frontend", func(ctx context.Context) (bool, error) {
		for _, file := range []string{"/main.js", "/config.json"} {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, offered.Spec.UI.URL+file, nil)
			if err != nil {
				return false, err
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return false, err
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return false, fmt.Errorf("GET %s: %d (was the binary built with `make build-code`?)", req.URL, resp.StatusCode)
			}
		}
		return true, nil
	})

	// A Connection is a credential for one account: a Secret the add-on may
	// read (its claim is scoped to the label), and the object pointing at it.
	connect := func(who *caller, cluster, name string) *unstructured.Unstructured {
		t.Helper()
		if _, err := who.kube(t, cluster).CoreV1().Secrets("default").Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name + "-token", Labels: map[string]string{"railgrid.ai/owner": "code"}},
			StringData: map[string]string{"token": "ghp_" + name},
		}, metav1.CreateOptions{}); err != nil {
			t.Fatalf("creating the credential Secret in %s: %v", cluster, err)
		}
		connections := who.cluster(t, cluster).Resource(connectionsGVR)
		if _, err := connections.Create(ctx, object("code.railgrid.ai/v1alpha1", "Connection", name, map[string]any{
			"provider": "github", "type": "pat", "owner": "acme", "baseURL": github.URL,
			"secretRef": map[string]any{"name": name + "-token"},
		}), metav1.CreateOptions{}); err != nil {
			t.Fatalf("creating a Connection in %s: %v", cluster, err)
		}
		var connection *unstructured.Unstructured
		wait(t, "the server to validate the Connection in "+cluster, func(ctx context.Context) (bool, error) {
			connection, err = connections.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			return conditionTrue(connection, "Validated"), fmt.Errorf("conditions: %v", conditions(connection))
		})
		return connection
	}
	connection := connect(alice, teamCluster, "acme")

	// A Repository under it is created on the host and gets its addresses.
	repositories := alice.cluster(t, teamCluster).Resource(repositoriesGVR)
	if _, err := repositories.Create(ctx, object("code.railgrid.ai/v1alpha1", "Repository", "demo", map[string]any{
		"connectionRef": "acme", "name": "demo", "visibility": "private",
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a Repository: %v", err)
	}
	var repository *unstructured.Unstructured
	wait(t, "the server to create the repository on the host", func(ctx context.Context) (bool, error) {
		repository, err = repositories.Get(ctx, "demo", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		htmlURL, _, _ := unstructured.NestedString(repository.Object, "status", "htmlURL")
		return htmlURL != "" && conditionTrue(repository, "Ready"), fmt.Errorf("status: %v", repository.Object["status"])
	})

	// Another organization is offered the same add-on, binds the same export,
	// and its Connections are reconciled by the same server; it sees nothing of
	// the first.
	bob := as(t, "e2e-bob")
	bobOrg := createOrganization(t, bob, "Code too")
	bobTeam, bobCluster := firstWorkspace(t, bob, bobOrg)
	if !slices.Contains(catalog(t, bob, bobOrg+":"+bobTeam), "Code") {
		t.Fatalf("another organization's catalog is %v, want Code in it", catalog(t, bob, bobOrg+":"+bobTeam))
	}
	bind(bob, bobOrg+":"+bobTeam, bobCluster)
	connect(bob, bobCluster, "acme")
	if _, err := bob.cluster(t, teamCluster).Resource(repositoriesGVR).Get(ctx, "demo", metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("one organization reading another's repository: got %v, want Forbidden", err)
	}

	// A verb on the repository is a request to kcp, which forwards it to the
	// server and says who asked; the server then acts on the host as the
	// Connection. The input pins the objects the caller looked at.
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the hub under test serves a self-signed certificate
	verb := func(path, token string, input map[string]any) (int, map[string]any) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"input": input})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, hub.url+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := insecure.Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer resp.Body.Close() //nolint:errcheck
		raw, _ := io.ReadAll(resp.Body)
		var envelope map[string]any
		_ = json.Unmarshal(raw, &envelope)
		return resp.StatusCode, envelope
	}
	branches := "/clusters/" + teamCluster + codeAPI + "/repositories/demo/branches"
	input := map[string]any{
		"repository": "acme/demo", "repositoryUID": string(repository.GetUID()), "connectionUID": string(connection.GetUID()), "page": 1,
	}
	var envelope map[string]any
	wait(t, "kcp to forward the repository's verbs to the server", func(context.Context) (bool, error) {
		code, got := verb(branches, alice.token, input)
		envelope = got
		return code == http.StatusOK, fmt.Errorf("branches answered %d: %v", code, got)
	})
	if result, _ := envelope["result"].(map[string]any); fmt.Sprint(result["branches"]) != "[main]" {
		t.Fatalf("branches = %v, want the host's one branch", envelope)
	}
	// A caller the input does not describe is refused before any host call.
	if code, _ := verb(branches, alice.token, map[string]any{"repository": "acme/demo", "repositoryUID": "stale", "connectionUID": string(connection.GetUID()), "page": 1}); code == http.StatusOK {
		t.Fatal("a verb with a stale repository UID was served")
	}
	// kcp refuses a caller with no access to the workspace before anything
	// reaches the server.
	if code, _ := verb(branches, bob.token, input); code == http.StatusOK {
		t.Fatal("bob used a verb in alice's workspace")
	}

	// The workspace's MCP endpoint is a resource of the add-on's API, reached
	// through kcp the way a verb is, and its tools act as the caller.
	codeMCP := "/clusters/" + teamCluster + codeAPI + "/mcp"
	var session *mcp.ClientSession
	wait(t, "kcp to forward the workspace's MCP endpoint to the server", func(ctx context.Context) (bool, error) {
		s, err := mcpConnect(ctx, alice, codeMCP)
		if err != nil {
			return false, err
		}
		session = s
		return true, nil
	})
	defer session.Close() //nolint:errcheck
	tools := mcpTools(t, session)
	for _, want := range []string{"list_connections", "list_repositories", "commit_files"} {
		if !slices.Contains(tools, want) {
			t.Fatalf("the workspace's MCP tools are %v, want %s among them", tools, want)
		}
	}
	listed, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_repositories", Arguments: map[string]any{}})
	if err != nil || listed.IsError {
		t.Fatalf("list_repositories: %v %+v", err, listed)
	}
	if text := mcpText(listed); !strings.Contains(text, "demo") {
		t.Fatalf("list_repositories = %s, want the repository demo", text)
	}
	if s, err := mcpConnect(ctx, bob, codeMCP); err == nil {
		_ = s.Close()
		t.Fatal("bob connected to the MCP endpoint of alice's workspace")
	}
}

// conditions is an object's status.conditions, as type=status/reason pairs.
func conditions(obj *unstructured.Unstructured) []string {
	raw, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	var out []string
	for _, c := range raw {
		condition, _ := c.(map[string]any)
		out = append(out, fmt.Sprintf("%v=%v/%v", condition["type"], condition["status"], condition["reason"]))
	}
	return out
}

// conditionTrue reports whether the condition of that type is True.
func conditionTrue(obj *unstructured.Unstructured, conditionType string) bool {
	raw, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, c := range raw {
		condition, _ := c.(map[string]any)
		if condition["type"] == conditionType {
			return condition["status"] == "True"
		}
	}
	return false
}
