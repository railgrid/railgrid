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
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

const (
	// infrastructureBinaryEnv names the infrastructure add-on binary under test.
	infrastructureBinaryEnv     = "RAILGRID_INFRASTRUCTURE_BIN"
	defaultInfrastructureBinary = "../../bin/railgrid-infrastructure"
	infrastructureExport        = "infrastructure.providers.railgrid.ai"

	// infrastructureAddon is the core add-on the hub under test is started
	// with, and infrastructureWorkspace where the hub keeps it.
	infrastructureAddon     = "infrastructure"
	infrastructureWorkspace = "root:railgrid:system:addons:" + infrastructureAddon
	infrastructureAPI       = "/apis/infrastructure.railgrid.ai/v1alpha1"
)

var (
	templatesGVR = schema.GroupVersionResource{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "templates"}
	instancesGVR = schema.GroupVersionResource{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "instances"}
)

// TestInfrastructureAddon installs infrastructure as a core add-on, the way
// whoever operates the platform does, and takes it as far as it goes without
// a kro runtime cluster: `init` into the workspace the hub keeps for it
// publishes the catalog, a workspace binding it from the catalog reads the
// Templates read-only through kcp's cache, the server reconciles a Template
// with the stub backend, an Instance is a kind of the workspace that binds
// it, its verbs reach the server through kcp, and so do the workspace's MCP
// endpoint and the add-on's pages. It is one add-on for every organization: a second one binds the
// same export, reads the same catalog, and sees nothing of the first.
func TestInfrastructureAddon(t *testing.T) {
	binary := os.Getenv(infrastructureBinaryEnv)
	if binary == "" {
		binary = defaultInfrastructureBinary
	}
	binary, err := filepath.Abs(binary)
	if err == nil {
		_, err = os.Stat(binary)
	}
	if err != nil {
		t.Fatalf("no infrastructure binary (%v). Run `make e2e`, or build it and set %s.", err, infrastructureBinaryEnv)
	}

	alice := as(t, "e2e-alice")
	ctx := t.Context()
	dir := t.TempDir()

	org := createOrganization(t, alice, "Infrastructure")
	team, teamCluster := firstWorkspace(t, alice, org)
	scope := org + ":" + team
	// The hub made the add-on's workspace when it started. Until init has
	// run there the add-on is a draft, offered to nobody.
	if slices.Contains(catalog(t, alice, scope), "Infrastructure") {
		t.Fatal("the catalog offers Infrastructure before init")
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
	admin.Server = hub.url + "/clusters/" + infrastructureWorkspace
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
	server := addonURL(ports[0])
	init := exec.CommandContext(ctx, binary, "init", "--url", server, "--write-kubeconfig", serveKubeconfig)
	init.Env = append(os.Environ(), "KUBECONFIG="+authorKubeconfig)
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("infrastructure init: %v\n%s", err, out)
	}
	// A second run is an upgrade: it changes nothing and fails on nothing.
	again := exec.CommandContext(ctx, binary, "init", "--url", server)
	again.Env = append(os.Environ(), "KUBECONFIG="+authorKubeconfig)
	if out, err := again.CombinedOutput(); err != nil {
		t.Fatalf("infrastructure init, again: %v\n%s", err, out)
	}

	// init seeded the catalog in the add-on's workspace.
	addonTemplates := kcpAdmin(t, infrastructureWorkspace).Resource(templatesGVR)
	seeded, err := addonTemplates.List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatalf("listing the seeded Templates: %v", err)
	}
	for _, want := range []string{"simple-webapp", "addon"} {
		if !slices.ContainsFunc(seeded.Items, func(t unstructured.Unstructured) bool { return t.GetName() == want }) {
			t.Fatalf("init seeded %d Templates, want %s among them", len(seeded.Items), want)
		}
	}

	// init published the add-on; binding it accepts what it claims.
	if !slices.Contains(catalog(t, alice, scope), "Infrastructure") {
		t.Fatalf("the catalog after init is %v, want Infrastructure in it", catalog(t, alice, scope))
	}
	apiBindings := schema.GroupVersionResource{Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apibindings"}
	bind := func(who *caller, scope, cluster string) {
		t.Helper()
		if _, err := who.addonBindings(t, scope).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", infrastructureAddon, nil), metav1.CreateOptions{}); err != nil {
			t.Fatalf("binding the infrastructure add-on in %s: %v", scope, err)
		}
		wait(t, "the permission claims of the binding in "+scope+" to apply", func(ctx context.Context) (bool, error) {
			binding, err := kcpAdmin(t, cluster).Resource(apiBindings).Get(ctx, infrastructureAddon, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			applied, _, _ := unstructured.NestedSlice(binding.Object, "status", "appliedPermissionClaims")
			export, err := kcpAdmin(t, infrastructureWorkspace).Resource(apiExportsGVR).Get(ctx, infrastructureExport, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			declared, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
			return len(declared) > 0 && len(applied) == len(declared), fmt.Errorf("binding status: %v", binding.Object["status"])
		})
	}
	bind(alice, scope, teamCluster)
	// The add-on's workspace is the platform's: using the add-on gives a
	// tenant no way into it.
	entry(t, alice, infrastructureWorkspace, false)

	// The catalog, in the workspace that bound the add-on: the add-on's
	// Templates, read through kcp's cache, and not the workspace's to change.
	templates := alice.cluster(t, teamCluster).Resource(templatesGVR)
	wait(t, "the catalog to reach the workspace that bound the add-on", func(ctx context.Context) (bool, error) {
		list, err := templates.List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, err
		}
		return slices.ContainsFunc(list.Items, func(t unstructured.Unstructured) bool { return t.GetName() == "simple-webapp" }),
			fmt.Errorf("%d Templates", len(list.Items))
	})
	if _, err := templates.Create(ctx, object("infrastructure.railgrid.ai/v1alpha1", "Template", "mine", map[string]any{
		"displayName": "Mine", "backend": "stub",
	}), metav1.CreateOptions{}); err == nil {
		t.Fatal("a workspace that bound the add-on wrote a Template into the catalog")
	}

	// The server, as the identity init created for it. There is no kro
	// runtime cluster here: the Templates reconcile with the stub backend.
	logFile, err := os.Create(filepath.Join(dir, "infrastructure.log"))
	if err != nil {
		t.Fatal(err)
	}
	serve := exec.Command(binary, "serve")
	serve.Env = append(os.Environ(),
		fmt.Sprintf("PORT=%d", ports[0]),
		fmt.Sprintf("RAILGRID_METRICS_LISTEN=127.0.0.1:%d", ports[1]),
		"RAILGRID_PROVIDER_KUBECONFIG="+serveKubeconfig,
		"KRO_KUBECONFIG=",
	)
	serve.Env = append(serve.Env, addonServing("infrastructure")...)
	serve.Stdout, serve.Stderr = logFile, logFile
	if err := serve.Start(); err != nil {
		t.Fatalf("starting the infrastructure server: %v", err)
	}
	t.Cleanup(func() {
		_ = serve.Process.Signal(syscall.SIGTERM)
		_ = serve.Wait()
		_ = logFile.Close()
		if t.Failed() {
			t.Logf("the end of the infrastructure server log:\n%s", tail(logFile.Name(), 40))
		}
	})

	// init also said which API serves the add-on's micro-frontend, which is
	// what makes the console show its pages, read through kcp.
	offered, err := alice.extensions(t, scope).Addons().Get(ctx, infrastructureAddon, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("reading the add-on from the catalog: %v", err)
	}
	if ui := offered.Spec.UI; ui == nil || ui.Group != "infrastructure.railgrid.ai" || ui.Version != "v1alpha1" {
		t.Fatalf("the add-on's UI is %+v, want the ui resource of infrastructure.railgrid.ai/v1alpha1", offered.Spec.UI)
	}
	addonUIServedThroughKCP(t, infrastructureAddon, infrastructureWorkspace, "infrastructure.railgrid.ai", server)

	// A Template of the stub backend, added to the catalog by its operator,
	// is reconciled by the server and reaches every bound workspace.
	if _, err := addonTemplates.Create(ctx, object("infrastructure.railgrid.ai/v1alpha1", "Template", "e2e-widget", map[string]any{
		"displayName": "E2E widget",
		"description": "a Template the stub backend reconciles",
		"version":     "0.0.1",
		"backend":     "stub",
		"instanceCRD": map[string]any{
			"group": "infrastructure.railgrid.ai", "version": "v1alpha1", "resource": "e2ewidgets", "kind": "E2EWidget",
		},
		"schema": map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}},
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("adding a Template to the catalog: %v", err)
	}
	wait(t, "the server to reconcile the stub Template", func(ctx context.Context) (bool, error) {
		widget, err := addonTemplates.Get(ctx, "e2e-widget", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return conditionTrue(widget, "Ready"), fmt.Errorf("conditions: %v", conditions(widget))
	})
	wait(t, "the reconciled Template to reach the bound workspace", func(ctx context.Context) (bool, error) {
		widget, err := templates.Get(ctx, "e2e-widget", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return conditionTrue(widget, "Ready"), fmt.Errorf("conditions: %v", conditions(widget))
	})

	// An Instance is the workspace's own.
	instances := alice.cluster(t, teamCluster).Resource(instancesGVR)
	if _, err := instances.Create(ctx, object("infrastructure.railgrid.ai/v1alpha1", "Instance", "widget", map[string]any{
		"template": "e2e-widget", "values": map[string]any{"name": "w"},
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating an Instance: %v", err)
	}

	// A verb on the Instance is a request to kcp, which forwards it to the
	// server once the caller may use it. With no runtime cluster the server
	// has nowhere to send it on, and says so.
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the hub under test serves a self-signed certificate
	verb := func(who *caller, cluster, verb string) int {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, hub.url+"/clusters/"+cluster+infrastructureAPI+"/instances/widget/"+verb, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+who.token)
		resp, err := insecure.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", verb, err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	wait(t, "kcp to forward the Instance's verbs to the server", func(context.Context) (bool, error) {
		code := verb(alice, teamCluster, "runtime-status")
		return code == http.StatusServiceUnavailable, fmt.Errorf("runtime-status answered %d", code)
	})
	// A verb the export does not have is no grant of anyone's, and kcp refuses
	// it before routing.
	if code := verb(alice, teamCluster, "no-such-verb"); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("a verb the add-on does not have answered %d, want 403 or 404", code)
	}

	// The workspace's MCP endpoint is a resource of the add-on's API, reached
	// through kcp the way a verb is, and its tools act as the caller.
	infrastructureMCP := "/clusters/" + teamCluster + infrastructureAPI + "/mcp"
	var session *mcp.ClientSession
	wait(t, "kcp to forward the workspace's MCP endpoint to the server", func(ctx context.Context) (bool, error) {
		s, err := mcpConnect(ctx, alice, infrastructureMCP)
		if err != nil {
			return false, err
		}
		session = s
		return true, nil
	})
	defer session.Close() //nolint:errcheck
	tools := mcpTools(t, session)
	for _, want := range []string{"list_templates", "provision", "list_instances", "dev_exec"} {
		if !slices.Contains(tools, want) {
			t.Fatalf("the workspace's MCP tools are %v, want %s among them", tools, want)
		}
	}
	for tool, want := range map[string]string{"list_templates": "e2e-widget", "list_instances": "widget"} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: map[string]any{}})
		if err != nil || result.IsError {
			t.Fatalf("%s: %v %+v", tool, err, result)
		}
		if text := mcpText(result); !strings.Contains(text, want) {
			t.Fatalf("%s = %s, want %s in it", tool, text, want)
		}
	}

	// Another organization is offered the same add-on, binds the same export
	// and reads the same catalog; it sees nothing of the first.
	bob := as(t, "e2e-bob")
	bobOrg := createOrganization(t, bob, "Infrastructure too")
	bobTeam, bobCluster := firstWorkspace(t, bob, bobOrg)
	if !slices.Contains(catalog(t, bob, bobOrg+":"+bobTeam), "Infrastructure") {
		t.Fatalf("another organization's catalog is %v, want Infrastructure in it", catalog(t, bob, bobOrg+":"+bobTeam))
	}
	bind(bob, bobOrg+":"+bobTeam, bobCluster)
	wait(t, "the catalog to reach the second organization", func(ctx context.Context) (bool, error) {
		_, err := bob.cluster(t, bobCluster).Resource(templatesGVR).Get(ctx, "e2e-widget", metav1.GetOptions{})
		return err == nil, err
	})
	if _, err := bob.cluster(t, teamCluster).Resource(instancesGVR).Get(ctx, "widget", metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("one organization reading another's Instance: got %v, want Forbidden", err)
	}
	// kcp refuses a caller with no access to the workspace before anything
	// reaches the server.
	if code := verb(bob, teamCluster, "runtime-status"); code != http.StatusForbidden {
		t.Fatalf("bob used a verb in alice's workspace: %d, want 403", code)
	}
	if s, err := mcpConnect(ctx, bob, infrastructureMCP); err == nil {
		_ = s.Close()
		t.Fatal("bob connected to the MCP endpoint of alice's workspace")
	}
	list, err := bob.cluster(t, bobCluster).Resource(instancesGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatalf("listing Instances in the second organization: %v", err)
	}
	if len(list.Items) != 0 {
		t.Fatalf("the second organization lists %d Instances, want none", len(list.Items))
	}
}
