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
	"syscall"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
)

const (
	// appsBinaryEnv names the apps add-on binary under test.
	appsBinaryEnv     = "RAILGRID_APPS_BIN"
	defaultAppsBinary = "../../bin/railgrid-apps"
	appsExport        = "apps.providers.railgrid.ai"

	// appsAddon is the core add-on the hub under test is started with, and
	// appsWorkspace where the hub keeps it.
	appsAddon     = "apps"
	appsWorkspace = "root:railgrid:system:addons:" + appsAddon
)

var (
	projectsGVR = schema.GroupVersionResource{Group: "apps.ai.railgrid.ai", Version: "v1alpha1", Resource: "projects"}
	addonsGVR   = extensionsv1alpha1.SchemeGroupVersion.WithResource("addons")
)

// appsInstalled is one core add-on installed for this test: its init run as
// the platform's operator, and the address its server is to listen at.
type appsInstalled struct {
	binary, server, serveKubeconfig string
	ports                           []int
}

// appsInstall runs the init of a core add-on, as kcp's admin, pointed at the
// workspace the hub keeps for it.
func appsInstall(t *testing.T, addon, binaryEnv, defaultBinary string) appsInstalled {
	t.Helper()
	binary := os.Getenv(binaryEnv)
	if binary == "" {
		binary = defaultBinary
	}
	binary, err := filepath.Abs(binary)
	if err == nil {
		_, err = os.Stat(binary)
	}
	if err != nil {
		t.Fatalf("no %s binary (%v). Run `make e2e`, or build it and set %s.", addon, err, binaryEnv)
	}
	dir := t.TempDir()
	authorKubeconfig := filepath.Join(dir, "author.kubeconfig")
	kubeconfig, err := clientcmd.LoadFromFile(hub.adminKubeconfig)
	if err != nil {
		t.Fatalf("loading kcp's admin kubeconfig: %v", err)
	}
	current := kubeconfig.Contexts[kubeconfig.CurrentContext]
	admin := kubeconfig.Clusters[current.Cluster].DeepCopy()
	admin.Server = hub.url + "/clusters/root:railgrid:system:addons:" + addon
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
	installed := appsInstalled{
		binary:          binary,
		server:          addonURL(ports[0]),
		serveKubeconfig: filepath.Join(dir, "serve.kubeconfig"),
		ports:           ports,
	}
	// The hub under test is shared, and the test of each core add-on starts
	// from one the catalog does not offer: when the test ends, the add-on is
	// unpublished the way the operator does it, its workspace kept.
	t.Cleanup(func() {
		addons := kcpAdmin(t, "root:railgrid:system:addons:"+addon).Resource(addonsGVR)
		if _, err := addons.Patch(context.Background(), addon, types.MergePatchType, []byte(`{"spec":{"export":null,"ui":null}}`), metav1.PatchOptions{}); err != nil {
			t.Errorf("unpublishing the %s add-on: %v", addon, err)
		}
	})
	init := exec.CommandContext(t.Context(), binary, "init", "--url", installed.server, "--write-kubeconfig", installed.serveKubeconfig)
	init.Env = append(os.Environ(), "KUBECONFIG="+authorKubeconfig)
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("%s init: %v\n%s", addon, err, out)
	}
	return installed
}

// serve runs the add-on's server, as the identity its init created, until
// the test ends.
func (a appsInstalled) serve(t *testing.T, name string, env ...string) {
	t.Helper()
	logFile, err := os.Create(filepath.Join(t.TempDir(), name+".log"))
	if err != nil {
		t.Fatal(err)
	}
	serve := exec.Command(a.binary, "serve")
	serve.Env = append(append(os.Environ(),
		fmt.Sprintf("PORT=%d", a.ports[0]),
		fmt.Sprintf("RAILGRID_METRICS_LISTEN=127.0.0.1:%d", a.ports[1]),
		"RAILGRID_PROVIDER_KUBECONFIG="+a.serveKubeconfig,
	), append(addonServing(name), env...)...)
	serve.Stdout, serve.Stderr = logFile, logFile
	if err := serve.Start(); err != nil {
		t.Fatalf("starting the %s server: %v", name, err)
	}
	t.Cleanup(func() {
		_ = serve.Process.Signal(syscall.SIGTERM)
		_ = serve.Wait()
		_ = logFile.Close()
		if t.Failed() {
			t.Logf("the end of the %s server log:\n%s", name, tail(logFile.Name(), 40))
		}
	})
}

// appsBind binds an add-on in a workspace and waits for kcp to apply every
// claim its export declares.
func appsBind(t *testing.T, who *caller, scope, cluster, addon, exportName string) {
	t.Helper()
	if _, err := who.addonBindings(t, scope).Create(t.Context(), object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", addon, nil), metav1.CreateOptions{}); err != nil {
		t.Fatalf("binding the %s add-on in %s: %v", addon, scope, err)
	}
	apiBindings := schema.GroupVersionResource{Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apibindings"}
	wait(t, "the permission claims of the "+addon+" binding in "+scope+" to apply", func(ctx context.Context) (bool, error) {
		binding, err := kcpAdmin(t, cluster).Resource(apiBindings).Get(ctx, addon, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		applied, _, _ := unstructured.NestedSlice(binding.Object, "status", "appliedPermissionClaims")
		export, err := kcpAdmin(t, "root:railgrid:system:addons:"+addon).Resource(apiExportsGVR).Get(ctx, exportName, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		declared, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
		return len(applied) == len(declared), fmt.Errorf("%d of %d claims applied: %v", len(applied), len(declared), binding.Object["status"])
	})
}

// TestAppsAddon installs App Studio as a core add-on on top of the three it
// requires, and takes a Project as far as it goes without a runtime cluster
// or a real git host: `init` binds ai, infrastructure and code in the
// add-on's workspace and names their exports' identities in its claims; a
// workspace binds apps only next to them; a Project gets a ServiceAccount of
// its own, an infrastructure Instance for its development sandbox (of a
// Template the stub backend reconciles) and a code Repository, created on a
// fake GitHub, both claimed for it; and deleting it deletes the Instance and
// releases the Repository.
func TestAppsAddon(t *testing.T) {
	alice := as(t, "e2e-alice")
	ctx := t.Context()

	org := createOrganization(t, alice, "Apps")
	team, teamCluster := firstWorkspace(t, alice, org)
	scope := org + ":" + team
	if slices.Contains(catalog(t, alice, scope), "App Studio") {
		t.Fatal("the catalog offers App Studio before init")
	}

	// The add-ons apps requires are installed first: its init binds them.
	ai := appsInstall(t, aiAddon, aiBinaryEnv, defaultAIBinary)
	infrastructure := appsInstall(t, infrastructureAddon, infrastructureBinaryEnv, defaultInfrastructureBinary)
	code := appsInstall(t, codeAddon, codeBinaryEnv, defaultCodeBinary)
	apps := appsInstall(t, appsAddon, appsBinaryEnv, defaultAppsBinary)

	// The claims of apps on the kinds of the add-ons it requires name their
	// exports by identity, which init learned from its bindings of them; its
	// claim on the hub's AddonRequests (the production add-on a promotion
	// asks for) names the hub's export, which its workspace binds.
	export, err := kcpAdmin(t, appsWorkspace).Resource(apiExportsGVR).Get(ctx, appsExport, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("the apps APIExport: %v", err)
	}
	claims, _, _ := unstructured.NestedSlice(export.Object, "spec", "permissionClaims")
	for _, raw := range claims {
		claim := raw.(map[string]any)
		group, _ := claim["group"].(string)
		identity, _ := claim["identityHash"].(string)
		switch group {
		case "ai.railgrid.ai", "infrastructure.railgrid.ai", "code.railgrid.ai", "extensions.railgrid.ai":
			if identity == "" {
				t.Errorf("the claim on %s/%s names no identity", group, claim["resource"])
			}
		}
	}

	// A workspace binds apps only where what it requires is bound.
	if _, err := alice.addonBindings(t, scope).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", appsAddon, nil), metav1.CreateOptions{}); err == nil {
		t.Fatal("apps was bound in a workspace that binds none of the add-ons it requires")
	}
	appsBind(t, alice, scope, teamCluster, aiAddon, "ai.providers.railgrid.ai")
	appsBind(t, alice, scope, teamCluster, infrastructureAddon, infrastructureExport)
	appsBind(t, alice, scope, teamCluster, codeAddon, codeExport)
	appsBind(t, alice, scope, teamCluster, appsAddon, appsExport)
	entry(t, alice, appsWorkspace, false)

	// The servers. infrastructure has no runtime cluster: its Templates
	// reconcile with the stub backend. code's Connections point at a fake
	// GitHub.
	github := httptest.NewServer(&fakeGitHub{created: map[string]bool{}})
	t.Cleanup(github.Close)
	// The model servers the providers point at are on this machine.
	ai.serve(t, aiAddon, "RAILGRID_AI_ALLOW_PRIVATE_ENDPOINTS=true")
	infrastructure.serve(t, infrastructureAddon, "KRO_KUBECONFIG=")
	code.serve(t, codeAddon, "RAILGRID_HUB_EXTERNAL_URL="+hub.url, "CODE_COMMIT_BUNDLE_DIR="+filepath.Join(t.TempDir(), "bundles"))
	apps.serve(t, appsAddon, "APPS_WORKSPACE_ROOT="+t.TempDir())

	// A Template of the stub backend, the project's development sandbox.
	addonTemplates := kcpAdmin(t, infrastructureWorkspace).Resource(templatesGVR)
	if _, err := addonTemplates.Create(ctx, object("infrastructure.railgrid.ai/v1alpha1", "Template", "e2e-app", map[string]any{
		"displayName": "E2E app",
		"description": "the development sandbox of an App Studio project",
		"version":     "0.0.1",
		"backend":     "stub",
		"instanceCRD": map[string]any{
			"group": "infrastructure.railgrid.ai", "version": "v1alpha1", "resource": "e2eapps", "kind": "E2EApp",
		},
		"schema": map[string]any{"type": "object", "properties": map[string]any{
			"railgridMode": map[string]any{"type": "string"},
			"access":       map[string]any{"type": "string", "enum": []any{"private", "public"}},
		}},
	}), metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatalf("adding a Template to the catalog: %v", err)
	}

	// The Connection the project's Repository is created with.
	if _, err := alice.kube(t, teamCluster).CoreV1().Secrets("default").Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "acme-token", Labels: map[string]string{"railgrid.ai/owner": "code"}},
		StringData: map[string]string{"token": "ghp_acme"},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating the credential Secret: %v", err)
	}
	connections := alice.cluster(t, teamCluster).Resource(connectionsGVR)
	if _, err := connections.Create(ctx, object("code.railgrid.ai/v1alpha1", "Connection", "acme", map[string]any{
		"provider": "github", "type": "pat", "owner": "acme", "baseURL": github.URL,
		"secretRef": map[string]any{"name": "acme-token"},
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a Connection: %v", err)
	}

	// The Project.
	projects := alice.cluster(t, teamCluster).Resource(projectsGVR)
	if _, err := projects.Create(ctx, object("apps.ai.railgrid.ai/v1alpha1", "Project", "shop", map[string]any{
		"displayName": "Shop",
		"template":    map[string]any{"name": "e2e-app"},
		"repository":  map[string]any{"repositoryRef": "shop", "name": "shop", "connectionRef": "acme"},
		"environments": []any{map[string]any{
			"name": "development", "mode": "live",
			"bindings": []any{map[string]any{
				"name": "dev", "provider": "apps", "kind": "providerResource",
				"resourceRef": map[string]any{"name": "shop-dev", "apiVersion": "infrastructure.railgrid.ai/v1alpha1", "kind": "Instance", "resource": "instances"},
				"values":      map[string]any{"railgridMode": "development"},
			}},
		}},
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a Project: %v", err)
	}
	project := func(ctx context.Context) (*unstructured.Unstructured, error) {
		return projects.Get(ctx, "shop", metav1.GetOptions{})
	}

	// Its identity: a ServiceAccount of the workspace, owned by the Project,
	// recorded on its status.
	var account string
	wait(t, "the Project's ServiceAccount", func(ctx context.Context) (bool, error) {
		p, err := project(ctx)
		if err != nil {
			return false, err
		}
		account, _, _ = unstructured.NestedString(p.Object, "status", "serviceAccount", "name")
		return account != "", fmt.Errorf("status: %v", p.Object["status"])
	})
	sa, err := alice.kube(t, teamCluster).CoreV1().ServiceAccounts("default").Get(ctx, account, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("the Project's ServiceAccount %s: %v", account, err)
	}
	if sa.Labels["railgrid.ai/owner"] != appsAddon || len(sa.OwnerReferences) != 1 || sa.OwnerReferences[0].Kind != "Project" {
		t.Fatalf("ServiceAccount %s: labels %v, owners %v", account, sa.Labels, sa.OwnerReferences)
	}

	// Its development sandbox: an Instance of the Template, claimed for it.
	instances := alice.cluster(t, teamCluster).Resource(instancesGVR)
	wait(t, "the Project's Instance", func(ctx context.Context) (bool, error) {
		inst, err := instances.Get(ctx, "shop-dev", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		template, _, _ := unstructured.NestedString(inst.Object, "spec", "template")
		owners := inst.GetOwnerReferences()
		return template == "e2e-app" && inst.GetLabels()["apps.ai.railgrid.ai/project"] == "shop" && len(owners) == 1 && owners[0].Kind == "Project",
			fmt.Errorf("Instance: %v", inst.Object)
	})

	// Its source: a Repository, claimed for it, created on the host.
	repositories := alice.cluster(t, teamCluster).Resource(repositoriesGVR)
	wait(t, "the Project's Repository, created on the host", func(ctx context.Context) (bool, error) {
		repo, err := repositories.Get(ctx, "shop", metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		htmlURL, _, _ := unstructured.NestedString(repo.Object, "status", "htmlURL")
		return repo.GetLabels()["apps.ai.railgrid.ai/project"] == "shop" && htmlURL != "", fmt.Errorf("Repository: %v", repo.Object)
	})

	// The status says what it saw.
	wait(t, "the Project's status", func(ctx context.Context) (bool, error) {
		p, err := project(ctx)
		if err != nil {
			return false, err
		}
		phase, _, _ := unstructured.NestedString(p.Object, "status", "phase")
		environments, _, _ := unstructured.NestedSlice(p.Object, "status", "environments")
		return phase == "Ready" && len(environments) == 1, fmt.Errorf("status: %v", p.Object["status"])
	})

	// Its working copy: a file written through the files-content verb, as
	// kcp forwards it, reads back, and is uncommitted on the Project's status
	// until the reconciler has asked the code add-on to commit it.
	insecure := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the hub under test serves a self-signed certificate
	filesContent := hub.url + "/clusters/" + teamCluster + "/apis/apps.ai.railgrid.ai/v1alpha1/projects/shop/files-content?path=index.html"
	verb := func(method, url string, header map[string]string, input any) (int, map[string]any) {
		t.Helper()
		var body io.Reader
		if input != nil {
			raw, _ := json.Marshal(map[string]any{"input": input})
			body = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(ctx, method, url, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+alice.token)
		req.Header.Set("Content-Type", "application/json")
		for key, value := range header {
			req.Header.Set(key, value)
		}
		resp, err := insecure.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, url, err)
		}
		defer resp.Body.Close() //nolint:errcheck
		raw, _ := io.ReadAll(resp.Body)
		var envelope map[string]any
		_ = json.Unmarshal(raw, &envelope)
		return resp.StatusCode, envelope
	}
	wait(t, "kcp to forward files-content to the server", func(context.Context) (bool, error) {
		code, got := verb(http.MethodPut, filesContent, map[string]string{"If-None-Match": "*"}, map[string]any{"content": "<h1>shop</h1>"})
		return code == http.StatusOK, fmt.Errorf("files-content answered %d: %v", code, got)
	})
	if code, got := verb(http.MethodGet, filesContent, nil, nil); code != http.StatusOK || fmt.Sprint(got["result"].(map[string]any)["content"]) != "<h1>shop</h1>" {
		t.Fatalf("reading the file back: %d %v", code, got)
	}
	wait(t, "the file to be uncommitted, or its commit asked for", func(ctx context.Context) (bool, error) {
		p, err := project(ctx)
		if err != nil {
			return false, err
		}
		uncommitted, _, _ := unstructured.NestedStringSlice(p.Object, "status", "workspace", "uncommittedPaths")
		pending, _, _ := unstructured.NestedStringSlice(p.Object, "status", "workspace", "pendingCommit", "paths")
		return slices.Contains(uncommitted, "index.html") || slices.Contains(pending, "index.html"),
			fmt.Errorf("workspace: %v", p.Object["status"])
	})

	// A chat with the project's assistant, through kcp, on a fake model: a
	// Model the add-on assigns the Project and grants its ServiceAccount, a
	// session that picks no Model (and its Session object), a turn through
	// the shared verbs and its status through the Session's.
	model := httptest.NewServer(fakeChat("pong"))
	t.Cleanup(model.Close)
	aiWorkspace := alice.cluster(t, teamCluster)
	if _, err := aiWorkspace.Resource(modelProvidersGVR).Create(ctx, object("ai.railgrid.ai/v1alpha1", "ModelProvider", "gateway", map[string]any{
		"type": "openai-compatible", "baseURL": model.URL + "/v1", "secretRef": map[string]any{"name": "gateway-key"},
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a ModelProvider: %v", err)
	}
	if _, err := alice.kube(t, teamCluster).CoreV1().Secrets("default").Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "gateway-key", Labels: map[string]string{"railgrid.ai/owner": "ai"}},
		StringData: map[string]string{"apiKey": "sk-e2e"},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating the provider's Secret: %v", err)
	}
	if _, err := aiWorkspace.Resource(modelsGVR).Create(ctx, object("ai.railgrid.ai/v1alpha1", "Model", "smart", map[string]any{
		"providerRef": map[string]any{"name": "gateway"}, "model": "gpt-5",
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating a Model: %v", err)
	}
	// Nobody grants the Project anything: it is assigned the only Ready
	// Model, and the add-on grants its ServiceAccount `use` on it, in a role
	// of its own, before it is Ready.
	wait(t, "the Project to be assigned the Model and be Ready", func(ctx context.Context) (bool, error) {
		p, err := project(ctx)
		if err != nil {
			return false, err
		}
		assigned, _, _ := unstructured.NestedString(p.Object, "status", "model")
		return assigned == "smart" && conditionTrue(p, "ModelAssigned") && conditionTrue(p, "PermissionsReady") && conditionTrue(p, "Ready"),
			fmt.Errorf("model %q, %v", assigned, conditions(p))
	})
	role, err := alice.kube(t, teamCluster).RbacV1().ClusterRoles().Get(ctx, account, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("the Project's role: %v", err)
	}
	if len(role.OwnerReferences) != 1 || role.OwnerReferences[0].Kind != "Project" || role.Labels["railgrid.ai/owner"] != "apps" {
		t.Errorf("the Project's role is owned by %v, labelled %v", role.OwnerReferences, role.Labels)
	}
	appsAPI := hub.url + "/clusters/" + teamCluster + "/apis/apps.ai.railgrid.ai/v1alpha1/"
	result := func(method, url string, input any) map[string]any {
		t.Helper()
		code, got := verb(method, url, nil, input)
		result, ok := got["result"].(map[string]any)
		if code != http.StatusOK || !ok {
			t.Fatalf("%s %s: %d %v", method, url, code, got)
		}
		return result
	}
	session := result(http.MethodPost, appsAPI+"projects/shop/create-session", map[string]any{"title": "e2e"})
	sessionID, _ := session["id"].(string)
	started := result(http.MethodPost, appsAPI+"projects/shop/turn", map[string]any{"sessionID": sessionID, "content": "ping"})
	turnID, _ := started["turn"].(map[string]any)["id"].(string)
	wait(t, "the chat turn to complete", func(context.Context) (bool, error) {
		status := result(http.MethodGet, appsAPI+"sessions/"+sessionID+"/turn-status?turn="+turnID, nil)
		turn, _ := status["turn"].(map[string]any)
		raw, _ := json.Marshal(turn["result"])
		return turn["status"] == "completed" && bytes.Contains(raw, []byte("pong")), fmt.Errorf("turn: %v", turn)
	})
	sessions := alice.cluster(t, teamCluster).Resource(schema.GroupVersionResource{Group: "apps.ai.railgrid.ai", Version: "v1alpha1", Resource: "sessions"})
	wait(t, "the Session to count the turn", func(ctx context.Context) (bool, error) {
		s, err := sessions.Get(ctx, sessionID, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		actor, _, _ := unstructured.NestedString(s.Object, "spec", "actorID")
		count, _, _ := unstructured.NestedInt64(s.Object, "status", "turnCount")
		active, _, _ := unstructured.NestedString(s.Object, "status", "activeTurnID")
		return actor != "" && count == 1 && active == "", fmt.Errorf("Session: %v", s.Object)
	})

	// Deleting it deletes the Instance and releases the Repository, which
	// holds the user's code.
	if err := projects.Delete(ctx, "shop", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("deleting the Project: %v", err)
	}
	wait(t, "the Project to be gone", func(ctx context.Context) (bool, error) {
		_, err := project(ctx)
		return apierrors.IsNotFound(err), err
	})
	wait(t, "the Project's Instance to be deleted", func(ctx context.Context) (bool, error) {
		_, err := instances.Get(ctx, "shop-dev", metav1.GetOptions{})
		return apierrors.IsNotFound(err), err
	})
	repo, err := repositories.Get(ctx, "shop", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("the Repository after the Project was deleted: %v", err)
	}
	if _, claimed := repo.GetLabels()["apps.ai.railgrid.ai/project"]; claimed {
		t.Fatalf("the Repository is still claimed by a deleted Project: %v", repo.GetLabels())
	}
}
