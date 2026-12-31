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
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	sdkaddon "github.com/railgrid/railgrid/pkg/addons/sdk/addon"
	sdkedges "github.com/railgrid/railgrid/pkg/addons/sdk/edges"
	"github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
)

var (
	clusterRolesGVR        = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"}
	clusterRoleBindingsGVR = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings"}
)

// edgeStatsGroup is the API of the add-on that uses edges.
const edgeStatsGroup = "edgestats.e2e.railgrid.ai"

// edgeStatsAddon is an organization's add-on that uses the edges add-on, as
// one the Apps add-on builds to track a workspace's edges: Widgets, with a verb,
// namespaces, that lists the namespaces of the edge cluster its input names,
// through the edges add-on's k8s verb, as the add-on.
func edgeStatsAddon(use sdkaddon.Use) sdkaddon.Addon {
	return sdkaddon.Addon{
		Name:    "edgestats",
		Group:   edgeStatsGroup,
		Version: "v1alpha1",
		CRDs:    widgetsCRD(edgeStatsGroup),
		Spec:    extensionsv1alpha1.AddonSpec{Description: "Reads the clusters of its workspace's edges."},
		Uses:    []sdkaddon.Use{use},
		Verbs: []sdkaddon.Verb{{Resource: "widgets", Name: "namespaces", Handle: func(w http.ResponseWriter, r *http.Request, call sdkaddon.Call) {
			var in struct {
				Edge string `json:"edge"`
			}
			if err := sdkaddon.Input(r, &in); err != nil {
				sdkaddon.Fail(w, http.StatusBadRequest, "BadInput", err.Error())
				return
			}
			config, err := sdkedges.KubernetesConfig(call.Config, in.Edge)
			if err != nil {
				sdkaddon.Fail(w, http.StatusBadRequest, "BadInput", err.Error())
				return
			}
			client, err := kubernetes.NewForConfig(config)
			if err != nil {
				sdkaddon.Fail(w, http.StatusInternalServerError, "Internal", err.Error())
				return
			}
			list, err := client.CoreV1().Namespaces().List(r.Context(), metav1.ListOptions{})
			if err != nil {
				sdkaddon.Fail(w, http.StatusBadGateway, "EdgeUnreachable", err.Error())
				return
			}
			var names []string
			for _, ns := range list.Items {
				names = append(names, ns.Name)
			}
			sdkaddon.Result(w, map[string]any{"namespaces": names})
		}}},
	}
}

// serveEdges installs the edges core add-on, the way TestEdgesAddon does, and
// runs its server until the test ends. init is idempotent: a hub that has it
// already gets it again, pointed at this server.
func serveEdges(t *testing.T) {
	t.Helper()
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
	dir := t.TempDir()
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
	init := exec.CommandContext(t.Context(), binary, "init", "--url", addonURL(ports[0]), "--write-kubeconfig", serveKubeconfig)
	init.Env = append(os.Environ(), "KUBECONFIG="+authorKubeconfig)
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("edges init: %v\n%s", err, out)
	}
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
	serve.Env = append(serve.Env, addonServing("edges")...)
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
}

// TestAddonUsesEdges is an organization's add-on built on the SDK that uses
// the edges core add-on, run with nothing but the identity the hub mints for
// its server:
//
//   - its init succeeds with that identity alone: the hub binds edges in the
//     add-on's workspace for it, because its Addon requires edges;
//   - a workspace binds it only next to edges;
//   - in a workspace that bound both, it lists the edges and calls the k8s
//     verb on one, as itself, and the edges server lets it because the hub
//     granted its server what it claimed there; without that grant the edges
//     server refuses it;
//   - a claim it adds later applies without the workspace binding it again;
//   - in a workspace that bound edges and not the add-on it reaches nothing,
//     and unbinding it takes the grant away.
func TestAddonUsesEdges(t *testing.T) {
	serveEdges(t)
	alice := as(t, "e2e-alice")
	ctx := t.Context()

	org := createOrganization(t, alice, "Edge stats")
	team, teamCluster := firstWorkspace(t, alice, org)
	scope := org + ":" + team
	other, otherCluster := createWorkspace(t, alice, org, "Edges only")
	otherScope := org + ":" + other

	// The add-on's server identity, minted by the hub into the team workspace
	// the server runs in. No author's credential is used from here on.
	request, err := alice.extensions(t, org).Requests().Create(ctx, &extensionsv1alpha1.Request{
		Spec: extensionsv1alpha1.RequestSpec{DisplayName: "Edge stats", Server: &extensionsv1alpha1.RequestServer{Workspace: team}},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("asking for the add-on: %v", err)
	}
	addon, addonCluster := request.Name, request.Status.ClusterName
	if request.Status.Server == nil {
		t.Fatalf("the request has no server kubeconfig: %q", request.Status.Message)
	}
	secret, err := alice.kube(t, teamCluster).CoreV1().Secrets(extensionsv1alpha1.ServerKubeconfigNamespace).Get(ctx, request.Status.Server.SecretName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("reading the server's kubeconfig: %v", err)
	}
	serverConfig, err := clientcmd.RESTConfigFromKubeConfig(secret.Data[extensionsv1alpha1.ServerKubeconfigKey])
	if err != nil {
		t.Fatal(err)
	}
	ports, err := freePorts(1)
	if err != nil {
		t.Fatal(err)
	}
	url := addonURL(ports[0])

	// It starts out reading the edges and calling none of their verbs.
	readEdges := sdkaddon.Use{Addon: sdkedges.Addon, Group: sdkedges.Group, Resources: []sdkaddon.UsedResource{
		{Resource: sdkedges.KubernetesClusters.Resource, Verbs: []string{"get", "list", "watch"}},
	}}
	if err := edgeStatsAddon(readEdges).Init(ctx, serverConfig, url); err != nil {
		t.Fatalf("init with the hub's server identity: %v", err)
	}
	required, err := kcpAdmin(t, addonCluster).Resource(apiBindingsGVR).Get(ctx, sdkedges.Addon, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("the binding of edges in the add-on's workspace: %v", err)
	}
	if path, _, _ := unstructured.NestedString(required.Object, "spec", "reference", "export", "path"); path != edgesWorkspace || required.GetLabels()[extensionsv1alpha1.RequiredAddonLabel] != sdkedges.Addon {
		t.Fatalf("the binding of edges in the add-on's workspace is to %q, labelled %v", path, required.GetLabels())
	}

	// A workspace binds it only next to edges.
	bind := func(scope, name string) error {
		_, err := alice.addonBindings(t, scope).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", name, nil), metav1.CreateOptions{})
		return err
	}
	if err := bind(scope, addon); !apierrors.IsConflict(err) || !strings.Contains(err.Error(), "requires Edges") {
		t.Fatalf("binding the add-on without edges: got %v, want Conflict saying it requires Edges", err)
	}
	for _, s := range []string{scope, otherScope} {
		if err := bind(s, sdkedges.Addon); err != nil {
			t.Fatalf("binding edges in %s: %v", s, err)
		}
	}
	if err := bind(scope, addon); err != nil {
		t.Fatalf("binding the add-on next to edges: %v", err)
	}
	for cluster, name := range map[string]string{teamCluster: "demo", otherCluster: "elsewhere"} {
		edges := alice.cluster(t, cluster).Resource(kubernetesClustersGVR)
		wait(t, "an edge in "+cluster, func(ctx context.Context) (bool, error) {
			_, err := edges.Create(ctx, object(sdkedges.Group+"/"+sdkedges.Version, "KubernetesCluster", name, map[string]any{}), metav1.CreateOptions{})
			return err == nil || apierrors.IsAlreadyExists(err), err
		})
	}

	// The add-on as itself, through its export's virtual workspace.
	var vw string
	wait(t, "the virtual workspace of the add-on", func(ctx context.Context) (bool, error) {
		slice := getObject(t, kcpAdmin(t, addonCluster).Resource(endpointSlicesGVR), edgeStatsGroup)
		endpoints, _, _ := unstructured.NestedSlice(slice.Object, "status", "endpoints")
		if len(endpoints) == 0 {
			return false, nil
		}
		vw, _ = endpoints[0].(map[string]any)["url"].(string)
		return vw != "", nil
	})
	asAddon := func(cluster string) *rest.Config {
		return &rest.Config{Host: vw + "/clusters/" + cluster, BearerToken: serverConfig.BearerToken, TLSClientConfig: rest.TLSClientConfig{Insecure: true}}
	}
	inTeam, err := dynamic.NewForConfig(asAddon(teamCluster))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, "the add-on listing the team workspace's edges", func(ctx context.Context) (bool, error) {
		list, err := inTeam.Resource(sdkedges.KubernetesClusters).List(ctx, metav1.ListOptions{})
		return err == nil && len(list.Items) == 1 && list.Items[0].GetName() == "demo", err
	})

	// Where it is not bound it reaches nothing: not through its export, and
	// not straight to kcp.
	inOther, err := dynamic.NewForConfig(asAddon(otherCluster))
	if err != nil {
		t.Fatal(err)
	}
	if list, err := inOther.Resource(sdkedges.KubernetesClusters).List(ctx, metav1.ListOptions{}); err == nil {
		t.Fatalf("the add-on listed %d edges of a workspace that did not bind it", len(list.Items))
	}
	direct := rest.CopyConfig(serverConfig)
	direct.Host = hub.url + "/clusters/" + otherCluster
	directly, err := dynamic.NewForConfig(direct)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := directly.Resource(sdkedges.KubernetesClusters).List(ctx, metav1.ListOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("the add-on's server straight to kcp in a workspace that did not bind it: got %v, want Forbidden", err)
	}

	// The role the hub keeps for the add-on's server in the team workspace:
	// what it claims of edges, and nothing of the k8s verb it has not claimed.
	role := kcp.AddonUsesRolePrefix + addon
	server := fmt.Sprintf("system:kcp:serviceaccount:%s:default:%s", addonCluster, extensionsv1alpha1.ServerServiceAccount)
	usesRole := func(ctx context.Context) (rules []rbacv1.PolicyRule, subjects []rbacv1.Subject, err error) {
		admin := kcpAdmin(t, teamCluster)
		object, err := admin.Resource(clusterRolesGVR).Get(ctx, role, metav1.GetOptions{})
		if err != nil {
			return nil, nil, err
		}
		var cr rbacv1.ClusterRole
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &cr); err != nil {
			return nil, nil, err
		}
		object, err = admin.Resource(clusterRoleBindingsGVR).Get(ctx, role, metav1.GetOptions{})
		if err != nil {
			return nil, nil, err
		}
		var crb rbacv1.ClusterRoleBinding
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &crb); err != nil {
			return nil, nil, err
		}
		return cr.Rules, crb.Subjects, nil
	}
	grants := func(rules []rbacv1.PolicyRule, resource string) bool {
		return slices.ContainsFunc(rules, func(r rbacv1.PolicyRule) bool { return slices.Contains(r.Resources, resource) })
	}
	wait(t, "the role of the add-on's server in the team workspace", func(ctx context.Context) (bool, error) {
		rules, subjects, err := usesRole(ctx)
		if err != nil {
			return false, err
		}
		if len(subjects) != 1 || subjects[0].Kind != rbacv1.UserKind || subjects[0].Name != server {
			t.Fatalf("the role is bound to %+v, want %s", subjects, server)
		}
		return grants(rules, "kubernetesclusters") && !grants(rules, "kubernetesclusters/k8s"), fmt.Errorf("rules %+v", rules)
	})
	if _, err := kcpAdmin(t, otherCluster).Resource(clusterRolesGVR).Get(ctx, role, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the role in a workspace that did not bind the add-on: %v", err)
	}

	httpClient, err := rest.HTTPClientFor(asAddon(teamCluster))
	if err != nil {
		t.Fatal(err)
	}
	k8s := func(ctx context.Context, path string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, vw+"/clusters/"+teamCluster+"/apis/edges.railgrid.ai/v1alpha1/kubernetesclusters/demo/k8s"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "application/json")
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatalf("GET k8s%s as the add-on: %v", path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return resp.StatusCode, string(body)
	}
	// kcp refuses a verb the add-on has not claimed before it is forwarded.
	if code, body := k8s(ctx, "/version"); code == http.StatusBadGateway || code == http.StatusOK {
		t.Fatalf("the k8s verb the add-on does not claim: %d %s", code, body)
	}

	// The add-on claims the verb too, in a later init. The workspace that
	// bound it accepts the claim, the hub grants it, and the edges server
	// takes the call: with no agent connected it answers 502 itself.
	if err := edgeStatsAddon(sdkedges.UseKubernetesClusters()).Init(ctx, serverConfig, url); err != nil {
		t.Fatalf("init claiming the k8s verb: %v", err)
	}
	wait(t, "the k8s verb granted to the add-on's server", func(ctx context.Context) (bool, error) {
		rules, _, err := usesRole(ctx)
		return err == nil && grants(rules, "kubernetesclusters/k8s"), fmt.Errorf("rules %+v (%v)", rules, err)
	})
	wait(t, "the edges server taking the add-on's call", func(ctx context.Context) (bool, error) {
		code, body := k8s(ctx, "/version")
		return code == http.StatusBadGateway, fmt.Errorf("GET k8s/version: %d %s", code, body)
	})

	// The negative control: without the hub's grant the edges server refuses
	// the add-on, naming the identity kcp forwarded it with. Any change to a
	// binding in the workspace has the hub put the grant back.
	if err := kcpAdmin(t, teamCluster).Resource(clusterRoleBindingsGVR).Delete(ctx, role, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("removing the grant: %v", err)
	}
	wait(t, "the edges server refusing the add-on without the grant", func(ctx context.Context) (bool, error) {
		code, body := k8s(ctx, "/version")
		if code == http.StatusForbidden && strings.Contains(body, "cannot get kubernetesclusters/k8s demo") {
			t.Logf("the edges server without the grant: %d %s", code, body)
			return true, nil
		}
		return false, fmt.Errorf("GET k8s/version: %d %s", code, body)
	})
	if _, err := kcpAdmin(t, teamCluster).Resource(apiBindingsGVR).Patch(ctx, addon, types.MergePatchType,
		[]byte(`{"metadata":{"annotations":{"e2e.railgrid.ai/touched":"1"}}}`), metav1.PatchOptions{}); err != nil {
		t.Fatalf("touching the add-on's binding: %v", err)
	}
	wait(t, "the hub putting the grant back", func(ctx context.Context) (bool, error) {
		code, body := k8s(ctx, "/version")
		return code == http.StatusBadGateway, fmt.Errorf("GET k8s/version: %d %s", code, body)
	})

	// With an agent connected, the add-on reads the edge cluster's
	// Kubernetes API through the verb: here kcp's own root workspace, which
	// the agent serves with kcp's admin kubeconfig.
	credential := agentCredential(t, alice, teamCluster, "kubernetesclusters", "demo")
	startAgent(t, "edgestats", "--credential", credential.encoded, "--kubeconfig", hub.adminKubeconfig,
		"--state-dir", t.TempDir(), "--insecure-skip-tls-verify")
	wait(t, "the add-on reaching the edge cluster", func(ctx context.Context) (bool, error) {
		code, body := k8s(ctx, "/version")
		return code == http.StatusOK && strings.Contains(body, "gitVersion"), fmt.Errorf("GET k8s/version: %d %s", code, body)
	})
	edgeConfig, err := sdkedges.KubernetesConfig(asAddon(teamCluster), "demo")
	if err != nil {
		t.Fatal(err)
	}
	edgeClient, err := kubernetes.NewForConfig(edgeConfig)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := edgeClient.Discovery().ServerVersion(); err != nil {
		t.Fatalf("the edge cluster's version through the SDK's client: %v", err)
	}
	namespaces, err := edgeClient.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil || !slices.ContainsFunc(namespaces.Items, func(ns corev1.Namespace) bool { return ns.Name == "default" }) {
		t.Fatalf("the edge cluster's namespaces through the SDK's client: %v", err)
	}

	// The same from a verb of the add-on, served: a member calls it, and the
	// add-on reaches the edge with the workspace's client configuration it
	// is handed.
	t.Setenv(sdkaddon.EnvPort, strconv.Itoa(ports[0]))
	t.Setenv(metrics.ListenEnv, "")
	t.Setenv(sdkaddon.EnvTLSCertFile, hub.addons.ServingCertFile)
	t.Setenv(sdkaddon.EnvTLSKeyFile, hub.addons.ServingKeyFile)
	t.Setenv(sdkaddon.EnvKCPClientCAFile, hub.addons.CAFile)
	serving, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- edgeStatsAddon(sdkedges.UseKubernetesClusters()).Serve(serving, serverConfig) }()
	t.Cleanup(func() {
		stop()
		if err := <-served; err != nil && serving.Err() == nil {
			t.Errorf("the add-on's server: %v", err)
		}
	})
	widgets := alice.cluster(t, teamCluster).Resource(edgeStatsGroupVersion.WithResource("widgets"))
	wait(t, "a Widget in the team workspace", func(ctx context.Context) (bool, error) {
		_, err := widgets.Create(ctx, object(edgeStatsGroupVersion.String(), "Widget", "w", map[string]any{}), metav1.CreateOptions{})
		return err == nil || apierrors.IsAlreadyExists(err), err
	})
	verb := "/clusters/" + teamCluster + "/apis/" + edgeStatsGroupVersion.String() + "/widgets/w/namespaces"
	wait(t, "the add-on's verb reading the edge cluster", func(ctx context.Context) (bool, error) {
		code, body, err := endpointRequest(ctx, alice, http.MethodPost, verb, `{"input":{"edge":"demo"}}`)
		if err != nil {
			return false, err
		}
		var out struct {
			Result struct {
				Namespaces []string `json:"namespaces"`
			} `json:"result"`
		}
		_ = json.Unmarshal([]byte(body), &out)
		return code == http.StatusOK && slices.Contains(out.Result.Namespaces, "default"), fmt.Errorf("POST %s: %d %s", verb, code, body)
	})

	// Unbound, the add-on keeps nothing of the workspace.
	if err := alice.addonBindings(t, scope).Delete(ctx, addon, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("unbinding the add-on: %v", err)
	}
	wait(t, "the grant leaving with the binding", func(ctx context.Context) (bool, error) {
		_, roleErr := kcpAdmin(t, teamCluster).Resource(clusterRolesGVR).Get(ctx, role, metav1.GetOptions{})
		_, bindingErr := kcpAdmin(t, teamCluster).Resource(clusterRoleBindingsGVR).Get(ctx, role, metav1.GetOptions{})
		return apierrors.IsNotFound(roleErr) && apierrors.IsNotFound(bindingErr), fmt.Errorf("role: %v, binding: %v", roleErr, bindingErr)
	})
	wait(t, "the add-on losing the team workspace's edges", func(ctx context.Context) (bool, error) {
		_, err := inTeam.Resource(sdkedges.KubernetesClusters).List(ctx, metav1.ListOptions{})
		return err != nil, nil
	})
}

var edgeStatsGroupVersion = schema.GroupVersion{Group: edgeStatsGroup, Version: "v1alpha1"}
