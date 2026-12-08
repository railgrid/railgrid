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
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	quickstartv1alpha1 "github.com/railgrid/railgrid/pkg/addons/quickstart/apis/v1alpha1"
	sdkaddon "github.com/railgrid/railgrid/pkg/addons/sdk/addon"
	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
	"github.com/railgrid/railgrid/pkg/util/identity"
)

const (
	// quickstartBinaryEnv names the quickstart add-on binary under test.
	quickstartBinaryEnv     = "RAILGRID_QUICKSTART_BIN"
	defaultQuickstartBinary = "../../bin/railgrid-quickstart"
)

var greetingsGVR = quickstartv1alpha1.SchemeGroupVersion.WithResource("greetings")

// TestQuickstartAddon is an organization's own add-on with a server of its
// own, from nothing: a member asks for an add-on, runs the quickstart binary
// with a credential of the add-on's workspace, and a workspace of the
// organization binds what it published. Nobody of the platform takes part:
// no admin credential, no file but the binary.
func TestQuickstartAddon(t *testing.T) {
	binary := os.Getenv(quickstartBinaryEnv)
	if binary == "" {
		binary = defaultQuickstartBinary
	}
	binary, err := filepath.Abs(binary)
	if err == nil {
		_, err = os.Stat(binary)
	}
	if err != nil {
		t.Fatalf("no quickstart binary (%v). Run `make e2e`, or build it and set %s.", err, quickstartBinaryEnv)
	}

	alice, bob := as(t, "e2e-alice"), as(t, "e2e-bob")
	ctx := t.Context()
	dir := t.TempDir()

	org := createOrganization(t, alice, "Greeters")
	team, teamCluster := firstWorkspace(t, alice, org)
	scope := org + ":" + team

	request, err := alice.extensions(t, org).Requests().Create(ctx, &extensionsv1alpha1.Request{
		Spec: extensionsv1alpha1.RequestSpec{DisplayName: "Greetings"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("asking for an add-on: %v", err)
	}
	addon, addonCluster := request.Name, request.Status.ClusterName
	entry(t, alice, addonCluster, true)

	// The author's own credential, addressed at the add-on's workspace.
	authorKubeconfig := filepath.Join(dir, "author.kubeconfig")
	serverKubeconfig := filepath.Join(dir, "server.kubeconfig")
	kubeconfig := clientcmdapi.NewConfig()
	kubeconfig.Clusters["addon"] = &clientcmdapi.Cluster{Server: hub.url + "/clusters/" + addonCluster, InsecureSkipTLSVerify: true}
	kubeconfig.AuthInfos["author"] = &clientcmdapi.AuthInfo{Token: alice.token}
	kubeconfig.Contexts["addon"] = &clientcmdapi.Context{Cluster: "addon", AuthInfo: "author"}
	kubeconfig.CurrentContext = "addon"
	if err := clientcmd.WriteToFile(*kubeconfig, authorKubeconfig); err != nil {
		t.Fatal(err)
	}
	ports, err := freePorts(2)
	if err != nil {
		t.Fatal(err)
	}
	server := addonURL(ports[0])

	// init as the author, once, for the identity the server runs as.
	init := exec.CommandContext(ctx, binary, "init", "--url", server, "--write-kubeconfig", serverKubeconfig)
	init.Env = append(os.Environ(), sdkaddon.EnvKubeconfig+"="+authorKubeconfig)
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("quickstart init: %v\n%s", err, out)
	}
	// Other add-ons may be on offer too: the platform's own, once installed.
	if offered := catalog(t, alice, scope); !slices.Contains(offered, "Greetings") {
		t.Fatalf("the catalog once the add-on is installed is %v, want Greetings in it", offered)
	}

	// run, as that identity: what a container holding its kubeconfig does
	// every time it starts. It installs again, then serves.
	logFile, err := os.Create(filepath.Join(dir, "quickstart.log"))
	if err != nil {
		t.Fatal(err)
	}
	run := exec.Command(binary, "run", "--url", server)
	run.Env = append(os.Environ(),
		sdkaddon.EnvKubeconfig+"="+serverKubeconfig,
		fmt.Sprintf("%s=%d", sdkaddon.EnvPort, ports[0]),
		fmt.Sprintf("RAILGRID_METRICS_LISTEN=127.0.0.1:%d", ports[1]),
		sdkaddon.EnvTLSCertFile+"="+hub.addons.ServingCertFile,
		sdkaddon.EnvTLSKeyFile+"="+hub.addons.ServingKeyFile,
		sdkaddon.EnvKCPClientCAFile+"="+hub.addons.CAFile,
	)
	run.Stdout, run.Stderr = logFile, logFile
	if err := run.Start(); err != nil {
		t.Fatalf("starting the quickstart add-on: %v", err)
	}
	t.Cleanup(func() {
		_ = run.Process.Signal(syscall.SIGTERM)
		_ = run.Wait()
		_ = logFile.Close()
		if t.Failed() {
			t.Logf("the end of the quickstart log:\n%s", tail(logFile.Name(), 40))
		}
	})

	if _, err := alice.addonBindings(t, scope).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", addon, nil), metav1.CreateOptions{}); err != nil {
		t.Fatalf("binding the add-on: %v", err)
	}

	// The reconciler, over a workspace bound after it started.
	greetings := alice.cluster(t, teamCluster).Resource(greetingsGVR)
	wait(t, "the add-on's API being served in the team workspace", func(ctx context.Context) (bool, error) {
		_, err := greetings.Create(ctx, object(quickstartv1alpha1.SchemeGroupVersion.String(), "Greeting", "world", map[string]any{"name": "World"}), metav1.CreateOptions{})
		return err == nil || apierrors.IsAlreadyExists(err), err
	})
	wait(t, "the add-on greeting the world", func(ctx context.Context) (bool, error) {
		greeting, err := greetings.Get(ctx, "world", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		message, _, _ := unstructured.NestedString(greeting.Object, "status", "message")
		return message == "Hello, World!" && conditionTrue(greeting, quickstartv1alpha1.ConditionReady), fmt.Errorf("status is %v", greeting.Object["status"])
	})

	// The verb, through kcp, which names the caller to the add-on.
	caller := identity.NewStaticToken(alice.token).RBACIdentity
	wait(t, "the add-on answering its verb", func(ctx context.Context) (bool, error) {
		var out struct{ Message, To string }
		if err := verbcall.Call(ctx, alice.config("/clusters/"+teamCluster), greetingsGVR, "world", "greet", map[string]any{}, &out); err != nil {
			return false, err
		}
		if out.Message != "Hello, World!" || out.To != caller {
			return false, fmt.Errorf("greet answered %+v, want the greeting, to %s", out, caller)
		}
		return true, nil
	})
	// Somebody the workspace does not know gets nowhere near the add-on.
	if err := verbcall.Call(ctx, bob.config("/clusters/"+teamCluster), greetingsGVR, "world", "greet", map[string]any{}, nil); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("a stranger calling the verb: got %v, want HTTP 403", err)
	}

	quickstartUI(t, alice, bob, addon, addonCluster)

	// The server's identity is the add-on's, in the add-on's workspace: it
	// is nobody in the workspace that bound it.
	if !slices.Contains(catalog(t, alice, scope), "Greetings=bound") {
		t.Fatalf("the catalog once bound is %v", catalog(t, alice, scope))
	}

	quickstartTools(t, alice, bob, addon, teamCluster)
}

// quickstartUI is the add-on's micro-frontend as the hub reads it: the
// object main.js of the "ui" resource of its API, through kcp, in the
// add-on's own workspace, which binds its export for that. The hub reads it
// with kcp's own credential (pkg/hub/kcp/addonui.go); so does this. init
// named it in the workspace's Addon. The binary is built with its portal
// (make build-quickstart), so main.js is the bundle, which defines the
// element the console names.
func quickstartUI(t *testing.T, alice, bob *caller, addon, addonCluster string) {
	ctx := t.Context()
	path := "/clusters/" + addonCluster + "/apis/" + quickstartv1alpha1.GroupName + "/" + quickstartv1alpha1.Version + "/ui/" + sdkaddon.UIScript
	get := func(config *rest.Config) (int, string, error) {
		client, err := rest.HTTPClientFor(config)
		if err != nil {
			return 0, "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, hub.url+path, nil)
		if err != nil {
			return 0, "", err
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body), err
	}
	admin, err := clientcmd.BuildConfigFromFlags("", hub.adminKubeconfig)
	if err != nil {
		t.Fatalf("loading kcp's admin kubeconfig: %v", err)
	}
	wait(t, "the add-on's main.js through kcp in its own workspace", func(context.Context) (bool, error) {
		code, body, err := get(admin)
		if err != nil {
			return false, err
		}
		if code != http.StatusOK || !strings.Contains(body, "data-railgrid-element") || !strings.Contains(body, "customElements") {
			return false, fmt.Errorf("GET %s: %d, %.300s: want the built bundle (was the binary built with its portal?)", path, code, body)
		}
		return true, nil
	})
	if code, _, err := get(bob.config("")); err == nil && code == http.StatusOK {
		t.Fatalf("a stranger read the add-on's main.js")
	}

	current, err := alice.cluster(t, addonCluster).Resource(extensionsv1alpha1.SchemeGroupVersion.WithResource("addons")).Get(ctx, addon, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("reading the add-on's Addon: %v", err)
	}
	group, _, _ := unstructured.NestedString(current.Object, "spec", "ui", "group")
	version, _, _ := unstructured.NestedString(current.Object, "spec", "ui", "version")
	pages, _, _ := unstructured.NestedSlice(current.Object, "spec", "ui", "pages")
	routes, _, _ := unstructured.NestedSlice(current.Object, "spec", "ui", "resourceRoutes")
	if group != quickstartv1alpha1.GroupName || version != quickstartv1alpha1.Version || len(pages) != 1 || len(routes) != 1 {
		t.Fatalf("the Addon's spec.ui is %v, want the add-on's API, its page and its route", current.Object["spec"])
	}
}

// quickstartTools is the add-on's MCP tools, as a workspace's MCP client
// reaches them: through the hub's endpoint for the workspace, which folds in
// the add-on's own as <binding>__<tool>. The tools act as the add-on, so
// each asks kcp about its caller: a member may create a Greeting through
// one, and somebody kcp lets reach the endpoint and read Greetings, but not
// create them, may not.
func quickstartTools(t *testing.T, alice, bob *caller, addon, teamCluster string) {
	ctx := t.Context()
	hubMCP := "/services/mcp/clusters/" + teamCluster + "/mcp"
	list, create := addon+"__list_greetings", addon+"__create_greeting"
	connectWithTools := func(who *caller, what string) *mcp.ClientSession {
		t.Helper()
		var session *mcp.ClientSession
		wait(t, what, func(ctx context.Context) (bool, error) {
			s, err := mcpConnect(ctx, who, hubMCP)
			if err != nil {
				return false, err
			}
			if tools := mcpTools(t, s); !slices.Contains(tools, list) || !slices.Contains(tools, create) {
				_ = s.Close()
				return false, fmt.Errorf("the tools are %v", tools)
			}
			session = s
			return true, nil
		})
		t.Cleanup(func() { _ = session.Close() })
		return session
	}
	session := connectWithTools(alice, "the add-on's tools in the workspace's MCP endpoint")

	created, err := session.CallTool(ctx, &mcp.CallToolParams{Name: create, Arguments: map[string]any{"name": "by-mcp", "greetee": "MCP"}})
	if err != nil || created.IsError {
		t.Fatalf("%s: %v %s", create, err, mcpResultText(created))
	}
	greeting, err := alice.cluster(t, teamCluster).Resource(greetingsGVR).Get(ctx, "by-mcp", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("the Greeting the tool created: %v", err)
	}
	if name, _, _ := unstructured.NestedString(greeting.Object, "spec", "name"); name != "MCP" {
		t.Fatalf("the Greeting the tool created greets %q, want MCP", name)
	}
	listed, err := session.CallTool(ctx, &mcp.CallToolParams{Name: list})
	if err != nil || listed.IsError || !strings.Contains(mcpText(listed), `"by-mcp"`) || !strings.Contains(mcpText(listed), `"world"`) {
		t.Fatalf("%s: %v %s", list, err, mcpResultText(listed))
	}

	// A ServiceAccount of the workspace that may use the add-on's MCP
	// endpoint and read Greetings, and nothing more.
	kube := alice.kube(t, teamCluster)
	const reader = "greetings-reader"
	if _, err := kube.CoreV1().ServiceAccounts("default").Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: reader}}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a ServiceAccount: %v", err)
	}
	if _, err := kube.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: reader},
		Rules: []rbacv1.PolicyRule{
			{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}},
			{NonResourceURLs: []string{"/apis", "/apis/*"}, Verbs: []string{"get"}},
			{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apibindings"}, Verbs: []string{"get", "list"}},
			{APIGroups: []string{quickstartv1alpha1.GroupName}, Resources: []string{"mcp"}, Verbs: []string{"create"}},
			{APIGroups: []string{quickstartv1alpha1.GroupName}, Resources: []string{"greetings"}, Verbs: []string{"get", "list"}},
		},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating the reader's role: %v", err)
	}
	if _, err := kube.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: reader},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: reader, Namespace: "default"}},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: reader},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("binding the reader's role: %v", err)
	}
	if _, err := kube.CoreV1().Secrets("default").Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: reader + "-token", Annotations: map[string]string{corev1.ServiceAccountNameKey: reader}},
		Type:       corev1.SecretTypeServiceAccountToken,
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating the reader's token Secret: %v", err)
	}
	robot := &caller{}
	wait(t, "kcp to fill the reader's token", func(ctx context.Context) (bool, error) {
		secret, err := kube.CoreV1().Secrets("default").Get(ctx, reader+"-token", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		robot.token = string(secret.Data[corev1.ServiceAccountTokenKey])
		return robot.token != "", nil
	})
	readerSession := connectWithTools(robot, "the reader reaching the add-on's tools")
	if listed, err := readerSession.CallTool(ctx, &mcp.CallToolParams{Name: list}); err != nil || listed.IsError || !strings.Contains(mcpText(listed), `"by-mcp"`) {
		t.Fatalf("%s as the reader: %v %s", list, err, mcpResultText(listed))
	}
	refused, err := readerSession.CallTool(ctx, &mcp.CallToolParams{Name: create, Arguments: map[string]any{"name": "by-reader", "greetee": "Nobody"}})
	if err != nil || !refused.IsError || !strings.Contains(mcpText(refused), "may not create greetings") {
		t.Fatalf("%s as the reader: %v %s, want the add-on's refusal", create, err, mcpResultText(refused))
	}
	if _, err := alice.cluster(t, teamCluster).Resource(greetingsGVR).Get(ctx, "by-reader", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the reader's Greeting: got %v, want none", err)
	}

	// Somebody the workspace does not know reaches neither the hub's
	// endpoint nor the add-on's own.
	for _, path := range []string{hubMCP, "/clusters/" + teamCluster + "/apis/" + quickstartv1alpha1.GroupName + "/" + quickstartv1alpha1.Version + "/mcp"} {
		if s, err := mcpConnect(ctx, bob, path); err == nil {
			_ = s.Close()
			t.Fatalf("a stranger connected to %s", path)
		}
	}
}

// mcpResultText is a tool result's text, for a failure message; a nil
// result is none.
func mcpResultText(result *mcp.CallToolResult) string {
	if result == nil {
		return "(no result)"
	}
	return mcpText(result)
}
