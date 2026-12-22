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
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
	railgridclientset "github.com/railgrid/railgrid/pkg/client/clientset/versioned"
	managementclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/management/v1alpha1"
	hubkcp "github.com/railgrid/railgrid/pkg/hub/kcp"
)

var (
	gadgetsGVR   = schema.GroupVersionResource{Group: "gadgets.e2e.example.dev", Version: "v1", Resource: "gadgets"}
	sprocketsGVR = schema.GroupVersionResource{Group: "sprockets.e2e.example.dev", Version: "v1", Resource: "sprockets"}
	secretsGVR   = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
)

// gadgetsExport is the API of the platform service: Gadgets, and a claim on
// the Secrets it labels.
const gadgetsExport = `
apiVersion: apis.kcp.io/v1alpha2
kind: APIExport
metadata:
  name: gadgets
spec:
  permissionClaims:
  - group: ""
    resource: secrets
    verbs: [get, list, watch, create, update, delete]
    defaultSelector:
      matchExpressions:
      - {key: gadgets.e2e.example.dev/owned, operator: Exists}
  resources:
  - group: gadgets.e2e.example.dev
    name: gadgets
    schema: v1.gadgets.gadgets.e2e.example.dev
    storage:
      crd: {}
`

func (c *caller) managementKinds(t *testing.T) managementclient.ManagementV1alpha1Interface {
	t.Helper()
	client, err := railgridclientset.NewForConfig(c.config(managementPrefix))
	if err != nil {
		t.Fatal(err)
	}
	return client.ManagementV1alpha1()
}

// managementSend makes one request with a body to the management virtual
// workspace.
func managementSend(t *testing.T, token, method, path string, body []byte) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, hub.url+managementPrefix+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := insecureHTTP.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out bytes.Buffer
	_, _ = out.ReadFrom(resp.Body)
	return resp.StatusCode, out.Bytes()
}

func fromYAML(t *testing.T, text string) *unstructured.Unstructured {
	t.Helper()
	obj := &unstructured.Unstructured{}
	if err := yaml.Unmarshal([]byte(text), &obj.Object); err != nil {
		t.Fatal(err)
	}
	return obj
}

// TestWorkspaceSeed is a platform service that is not an add-on reaching
// every team workspace. A manager gives it a workspace (SystemWorkspace), the
// service installs its API there with the kubeconfig the hub minted, and a
// WorkspaceSeed binds that API into every team workspace, read-only for the
// members, and creates an object of it there. Nobody but a manager reaches
// any of it.
func TestWorkspaceSeed(t *testing.T) {
	ctx := t.Context()
	manager := as(t, managerToken)
	dave := as(t, "e2e-dave")
	kinds := manager.managementKinds(t)

	const service = "gadgets"
	const (
		systemWorkspacesPath = "/apis/management.railgrid.ai/v1alpha1/systemworkspaces"
		seedsPath            = "/apis/management.railgrid.ai/v1alpha1/workspaceseeds"
		servicePath          = "/services/" + service
	)

	// Dave is a user of other tests too, and one who still administers a
	// shared organization cannot delete his account.
	deleteAfter := func(org string) {
		t.Cleanup(func() {
			if err := dave.tenancy(t, "").Organizations().Delete(context.Background(), org, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				t.Errorf("deleting the organization %s: %v", org, err)
			}
		})
	}

	// A workspace that exists before the seed does.
	before := createOrganization(t, dave, "Before the seed")
	deleteAfter(before)
	beforeTeam, beforeCluster := firstWorkspace(t, dave, before)

	// The service's workspace.
	if _, err := kinds.SystemWorkspaces().Create(ctx, &managementv1alpha1.SystemWorkspace{
		ObjectMeta: metav1.ObjectMeta{Name: service},
		Spec:       managementv1alpha1.SystemWorkspaceSpec{DisplayName: "Gadgets"},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating the SystemWorkspace: %v", err)
	}
	t.Cleanup(func() {
		ctx := context.WithoutCancel(ctx)
		_ = kinds.WorkspaceSeeds().Delete(ctx, service, metav1.DeleteOptions{})
		_ = kinds.SystemWorkspaces().Delete(ctx, service, metav1.DeleteOptions{})
	})
	var workspacePath string
	wait(t, "the SystemWorkspace to be Ready", func(ctx context.Context) (bool, error) {
		sw, err := kinds.SystemWorkspaces().Get(ctx, service, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		workspacePath = sw.Status.WorkspacePath
		return meta.IsStatusConditionTrue(sw.Status.Conditions, managementv1alpha1.ConditionReady), nil
	})
	if want := "root:railgrid:system:services:" + service; workspacePath != want {
		t.Fatalf("the service's workspace is %q, want %q", workspacePath, want)
	}

	// Nobody but a manager.
	for _, path := range []string{systemWorkspacesPath, systemWorkspacesPath + "/" + service, seedsPath, servicePath + "/kubeconfig", servicePath + "/proxy/api/v1/namespaces"} {
		if code, data := management(t, dave.token, http.MethodGet, path); code != http.StatusForbidden {
			t.Errorf("a signed-in non-manager GET %s: %d %s, want 403", path, code, data)
		}
		if code, data := management(t, "", http.MethodGet, path); code != http.StatusForbidden && code != http.StatusUnauthorized {
			t.Errorf("anonymous GET %s: %d %s, want 401 or 403", path, code, data)
		}
	}
	if code, data := managementSend(t, dave.token, http.MethodPost, seedsPath, []byte(`{"apiVersion":"management.railgrid.ai/v1alpha1","kind":"WorkspaceSeed","metadata":{"name":"daves"}}`)); code != http.StatusForbidden {
		t.Errorf("a non-manager creating a WorkspaceSeed: %d %s, want 403", code, data)
	}
	if ok, err := dave.canEnter(t, workspacePath); err != nil || ok {
		t.Errorf("a non-manager entering the service's workspace: %v, %v; want refused", ok, err)
	}

	// The service installs its API with the kubeconfig the hub minted.
	code, kubeconfig := management(t, managerToken, http.MethodGet, servicePath+"/kubeconfig")
	if code != http.StatusOK {
		t.Fatalf("the service's kubeconfig: %d %s", code, kubeconfig)
	}
	serviceConfig, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		t.Fatalf("loading the service's kubeconfig: %v", err)
	}
	if want := hub.url + "/clusters/" + workspacePath; serviceConfig.Host != want {
		t.Fatalf("the service's kubeconfig addresses %s, want %s", serviceConfig.Host, want)
	}
	installer, err := dynamic.NewForConfig(serviceConfig)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := installer.Resource(apiResourceSchemasGVR).Create(ctx, fromYAML(t, schemaFile("v1.gadgets.gadgets.e2e.example.dev", gadgetsGVR.Group, "Gadget", "gadgets")), metav1.CreateOptions{}); err != nil {
		t.Fatalf("the service creating its schema: %v", err)
	}
	if _, err := installer.Resource(apiExportsGVR).Create(ctx, fromYAML(t, gadgetsExport), metav1.CreateOptions{}); err != nil {
		t.Fatalf("the service creating its APIExport: %v", err)
	}

	// A manager reaches the service's own objects through the hub, and
	// nothing but that workspace's API.
	configMap := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"settings","namespace":"default"},"data":{"upstream":"example"}}`
	if code, data := managementSend(t, managerToken, http.MethodPost, servicePath+"/proxy/api/v1/namespaces/default/configmaps", []byte(configMap)); code != http.StatusCreated {
		t.Fatalf("a manager creating an object in the service's workspace: %d %s", code, data)
	}
	if _, err := installer.Resource(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}).Namespace("default").Get(ctx, "settings", metav1.GetOptions{}); err != nil {
		t.Fatalf("the object a manager created is not in the service's workspace: %v", err)
	}
	code, data := management(t, managerToken, http.MethodGet, servicePath+"/proxy/apis/apis.kcp.io/v1alpha2/apiexports/gadgets")
	if code != http.StatusOK || !strings.Contains(string(data), `"gadgets.e2e.example.dev"`) {
		t.Fatalf("a manager reading the service's APIExport: %d %s", code, data)
	}
	for _, path := range []string{"/proxy/clusters/root/api/v1/namespaces", "/proxy/api/../../root/api/v1/namespaces", "/proxy/services/tenancy", "/other"} {
		if code, data := management(t, managerToken, http.MethodGet, servicePath+path); code != http.StatusBadRequest && code != http.StatusNotFound {
			t.Errorf("a manager GET %s: %d %s, want 400 or 404", path, code, data)
		}
	}
	if code, data := management(t, managerToken, http.MethodGet, "/services/nonesuch/proxy/api/v1/namespaces"); code != http.StatusNotFound {
		t.Errorf("a manager reaching a workspace no SystemWorkspace made: %d %s, want 404", code, data)
	}

	// A seed the hub would not apply is refused when written.
	seed := func(name string, claimSelector *metav1.LabelSelector) *managementv1alpha1.WorkspaceSeed {
		return &managementv1alpha1.WorkspaceSeed{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: managementv1alpha1.WorkspaceSeedSpec{
				Bindings: []managementv1alpha1.SeedBinding{{
					Name:         "gadgets",
					Export:       managementv1alpha1.SeedExportReference{Path: workspacePath, Name: "gadgets"},
					TenantAccess: managementv1alpha1.SeedTenantAccessReadOnly,
					PermissionClaims: []managementv1alpha1.SeedPermissionClaim{{
						Resource: "secrets",
						Verbs:    []string{"get", "list", "watch", "create", "update", "delete"},
						Selector: claimSelector,
					}},
				}},
				Objects: []managementv1alpha1.SeedObject{
					{Resource: "gadgets", Manifest: runtime.RawExtension{Raw: []byte(`{"apiVersion":"gadgets.e2e.example.dev/v1","kind":"Gadget","metadata":{"name":"free"},"spec":{"plan":"free"}}`)}},
					{
						Resource: "configmaps",
						// Held back for good: nothing binds this export.
						WhenBound: []managementv1alpha1.SeedExportReference{{Path: workspacePath, Name: "nonesuch"}},
						Manifest:  runtime.RawExtension{Raw: []byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"held-back","namespace":"default"}}`)},
					},
				},
			},
		}
	}
	if _, err := kinds.WorkspaceSeeds().Create(ctx, seed(service, nil), metav1.CreateOptions{}); !apierrors.IsBadRequest(err) || !strings.Contains(err.Error(), "must carry a selector") {
		t.Fatalf("a seed claiming every Secret: got %v, want BadRequest naming the selector", err)
	}
	owned := &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "gadgets.e2e.example.dev/owned", Operator: metav1.LabelSelectorOpExists}}}
	if _, err := kinds.WorkspaceSeeds().Create(ctx, seed(service, owned), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating the WorkspaceSeed: %v", err)
	}
	wait(t, "the WorkspaceSeed to be Accepted", func(ctx context.Context) (bool, error) {
		s, err := kinds.WorkspaceSeeds().Get(ctx, service, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return meta.IsStatusConditionTrue(s.Status.Conditions, managementv1alpha1.ConditionAccepted) && s.Status.Bindings == 1 && s.Status.Objects == 2, nil
	})
	if err := kinds.SystemWorkspaces().Delete(ctx, service, metav1.DeleteOptions{}); !apierrors.IsConflict(err) {
		t.Fatalf("deleting a SystemWorkspace a seed references: got %v, want Conflict", err)
	}

	// Every team workspace holds it: the one from before the seed, and one
	// made after.
	after := createOrganization(t, dave, "After the seed")
	deleteAfter(after)
	afterTeam, afterCluster := firstWorkspace(t, dave, after)
	for _, ws := range []struct{ what, org, team, cluster string }{
		{"a workspace older than the seed", before, beforeTeam, beforeCluster},
		{"a workspace newer than the seed", after, afterTeam, afterCluster},
	} {
		admin := kcpAdmin(t, ws.cluster)
		wait(t, ws.what+" to hold the seed's object", func(ctx context.Context) (bool, error) {
			_, err := admin.Resource(gadgetsGVR).Get(ctx, "free", metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return err == nil, err
		})
		binding := getObject(t, admin.Resource(apiBindingsGVR), "seed-gadgets")
		if binding.GetLabels()[managementv1alpha1.WorkspaceSeedLabel] != service || binding.GetAnnotations()[managementv1alpha1.TenantAccessAnnotation] != "ReadOnly" {
			t.Errorf("%s: the seeded binding is labelled %v and annotated %v", ws.what, binding.GetLabels(), binding.GetAnnotations())
		}
		claims, _, _ := unstructured.NestedSlice(binding.Object, "status", "appliedPermissionClaims")
		if len(claims) != 1 {
			t.Errorf("%s: the seeded binding applies the claims %v, want the one on secrets", ws.what, claims)
		}
		if _, err := admin.Resource(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}).Namespace("default").Get(ctx, "held-back", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Errorf("%s: the object waiting for an export nobody bound: got %v, want NotFound", ws.what, err)
		}

		// Members read the seeded API and write none of it.
		member := dave.cluster(t, ws.cluster).Resource(gadgetsGVR)
		wait(t, ws.what+" to let its members read the seeded API", func(ctx context.Context) (bool, error) {
			_, err := member.Get(ctx, "free", metav1.GetOptions{})
			if apierrors.IsForbidden(err) {
				return false, nil
			}
			return err == nil, err
		})
		if err := member.Delete(ctx, "free", metav1.DeleteOptions{}); !apierrors.IsForbidden(err) {
			t.Errorf("%s: a member deleting the seed's object: got %v, want Forbidden", ws.what, err)
		}
		if _, err := member.Create(ctx, object(gadgetsGVR.GroupVersion().String(), "Gadget", "another", nil), metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
			t.Errorf("%s: a member creating an object of the seeded API: got %v, want Forbidden", ws.what, err)
		}
		// And cannot give themselves more: the role carries no escalate.
		_, err := dave.kube(t, ws.cluster).RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{
			ObjectMeta: metav1.ObjectMeta{Name: "gadget-writer"},
			Rules:      []rbacv1.PolicyRule{{APIGroups: []string{gadgetsGVR.Group}, Resources: []string{"gadgets"}, Verbs: []string{"delete"}}},
		}, metav1.CreateOptions{})
		if !apierrors.IsForbidden(err) {
			t.Errorf("%s: a member granting themselves delete on the seeded API: got %v, want Forbidden", ws.what, err)
		}
	}

	// An object of an add-on's API goes where that add-on is bound, as soon
	// as it is: the seed is changed to carry one, of an add-on dave publishes
	// and then binds in one of the two workspaces.
	request, err := dave.extensions(t, after).Requests().Create(ctx, &extensionsv1alpha1.Request{
		Spec: extensionsv1alpha1.RequestSpec{DisplayName: "Sprockets"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("asking for an add-on: %v", err)
	}
	sprockets, sprocketsCluster := request.Name, request.Status.ClusterName
	author := dave.cluster(t, sprocketsCluster)
	if _, err := author.Resource(apiResourceSchemasGVR).Create(ctx, fromYAML(t, schemaFile("v1.sprockets.sprockets.e2e.example.dev", sprocketsGVR.Group, "Sprocket", "sprockets")), metav1.CreateOptions{}); err != nil {
		t.Fatalf("the author creating a schema: %v", err)
	}
	if _, err := author.Resource(apiExportsGVR).Create(ctx, object("apis.kcp.io/v1alpha2", "APIExport", "sprockets", map[string]any{
		"resources": []any{map[string]any{
			"group": sprocketsGVR.Group, "name": "sprockets", "schema": "v1.sprockets.sprockets.e2e.example.dev",
			"storage": map[string]any{"crd": map[string]any{}},
		}},
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("the author creating an APIExport: %v", err)
	}
	addon, err := dave.stored(t, sprocketsCluster).Addons().Get(ctx, sprockets, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	addon.Spec.Export = &extensionsv1alpha1.AddonExport{Name: "sprockets"}
	if _, err := dave.stored(t, sprocketsCluster).Addons().Update(ctx, addon, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("publishing the add-on: %v", err)
	}
	current, err := kinds.WorkspaceSeeds().Get(ctx, service, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	current.Spec.Objects = append(current.Spec.Objects, managementv1alpha1.SeedObject{
		Resource:  "sprockets",
		WhenBound: []managementv1alpha1.SeedExportReference{{Path: "root:railgrid:tenants:" + after + ":addons:" + sprockets, Name: "sprockets"}},
		Manifest:  runtime.RawExtension{Raw: []byte(`{"apiVersion":"sprockets.e2e.example.dev/v1","kind":"Sprocket","metadata":{"name":"seeded"}}`)},
	})
	if _, err := kinds.WorkspaceSeeds().Update(ctx, current, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("adding an object to the WorkspaceSeed: %v", err)
	}
	if _, err := dave.addonBindings(t, after+":"+afterTeam).Create(ctx, object(extensionsv1alpha1.SchemeGroupVersion.String(), "AddonBinding", sprockets, nil), metav1.CreateOptions{}); err != nil {
		t.Fatalf("binding the add-on: %v", err)
	}
	wait(t, "the workspace that bound the add-on to hold the seed's object of it", func(ctx context.Context) (bool, error) {
		_, err := dave.cluster(t, afterCluster).Resource(sprocketsGVR).Get(ctx, "seeded", metav1.GetOptions{})
		if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
			return false, nil
		}
		return err == nil, err
	})
	if _, err := kcpAdmin(t, beforeCluster).Resource(sprocketsGVR).Get(ctx, "seeded", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("the add-on's object in a workspace that did not bind it: got %v, want NotFound", err)
	}

	// The service acts in a seeded workspace through its export's virtual
	// workspace, within its claim.
	var virtualWorkspace string
	wait(t, "the export's endpoint", func(ctx context.Context) (bool, error) {
		slice, err := installer.Resource(endpointSlicesGVR).Get(ctx, "gadgets", metav1.GetOptions{})
		if err != nil {
			return false, nil
		}
		endpoints, _, _ := unstructured.NestedSlice(slice.Object, "status", "endpoints")
		if len(endpoints) == 0 {
			return false, nil
		}
		virtualWorkspace, _ = endpoints[0].(map[string]any)["url"].(string)
		return virtualWorkspace != "", nil
	})
	viaExport := *serviceConfig
	viaExport.Host = virtualWorkspace + "/clusters/" + afterCluster
	exported, err := dynamic.NewForConfig(&viaExport)
	if err != nil {
		t.Fatal(err)
	}
	secret := func(name string, labels map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Secret",
			"metadata": map[string]any{"name": name, "namespace": "default", "labels": labels},
		}}
	}
	wait(t, "the service to write a Secret it claims", func(ctx context.Context) (bool, error) {
		_, err := exported.Resource(secretsGVR).Namespace("default").Create(ctx, secret("gadget-key", map[string]any{"gadgets.e2e.example.dev/owned": "true"}), metav1.CreateOptions{})
		if apierrors.IsAlreadyExists(err) {
			return true, nil
		}
		return err == nil, err
	})
	if _, err := exported.Resource(secretsGVR).Namespace("default").Create(ctx, secret("not-claimed", nil), metav1.CreateOptions{}); err == nil {
		t.Errorf("the service wrote a Secret outside its claim")
	}

	// Removing the seed takes what it seeded out of the workspaces before
	// the seed goes; then the service's workspace can go.
	if err := kinds.WorkspaceSeeds().Delete(ctx, service, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("deleting the WorkspaceSeed: %v", err)
	}
	wait(t, "the WorkspaceSeed to be gone", func(ctx context.Context) (bool, error) {
		_, err := kinds.WorkspaceSeeds().Get(ctx, service, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		return false, err
	})
	wait(t, "the seed's object to be gone with the seed", func(ctx context.Context) (bool, error) {
		_, err := kcpAdmin(t, afterCluster).Resource(gadgetsGVR).Get(ctx, "free", metav1.GetOptions{})
		return apierrors.IsNotFound(err), nil
	})
	if err := kinds.SystemWorkspaces().Delete(ctx, service, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("deleting the SystemWorkspace: %v", err)
	}
	wait(t, "the service's workspace to be gone", func(ctx context.Context) (bool, error) {
		_, err := kinds.SystemWorkspaces().Get(ctx, service, metav1.GetOptions{})
		if !apierrors.IsNotFound(err) {
			return false, err
		}
		_, err = kcpWorkspaces(t, "root:railgrid:system:services").Get(ctx, service, metav1.GetOptions{})
		return apierrors.IsNotFound(err), nil
	})
}

// TestInitialWorkspaceSeedAddons verifies one-shot starter-workspace add-on
// seeding: explicit prerequisites are enforced, only the initial/default
// workspace of organizations created after the seed receives the core add-ons
// (as real catalog AddonBindings) and starter objects, tenants retain full
// ownership (unbinds/deletions stick), and deleting the seed prunes nothing.
func TestInitialWorkspaceSeedAddons(t *testing.T) {
	ctx := t.Context()
	manager := as(t, managerToken)
	dave := as(t, "e2e-dave")
	kinds := manager.managementKinds(t)

	deleteAfter := func(org string) {
		t.Cleanup(func() {
			if err := dave.tenancy(t, "").Organizations().Delete(context.Background(), org, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				t.Errorf("deleting the organization %s: %v", org, err)
			}
		})
	}

	// Publish minimal core add-ons in the hub's existing ai and agents
	// workspaces, where agents requires ai.
	publishCoreAddon := func(addon, exportName, group, kind, resource string, requires []any) {
		wsPath := "root:railgrid:system:addons:" + addon
		admin := kcpAdmin(t, wsPath)
		schemaName := "v1." + resource + "." + group
		if _, err := admin.Resource(apiResourceSchemasGVR).Create(ctx, fromYAML(t, schemaFile(schemaName, group, kind, resource)), metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatalf("creating schema for %s: %v", addon, err)
		}
		if _, err := admin.Resource(apiExportsGVR).Create(ctx, object("apis.kcp.io/v1alpha2", "APIExport", exportName, map[string]any{
			"resources": []any{map[string]any{
				"group": group, "name": resource, "schema": schemaName,
				"storage": map[string]any{"crd": map[string]any{}},
			}},
		}), metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatalf("creating APIExport for %s: %v", addon, err)
		}
		patch := map[string]any{"spec": map[string]any{
			"displayName": strings.ToUpper(addon[:1]) + addon[1:],
			"export":      map[string]any{"name": exportName},
			"requires":    requires,
		}}
		body, _ := json.Marshal(patch)
		if _, err := admin.Resource(addonsGVR).Patch(ctx, addon, types.MergePatchType, body, metav1.PatchOptions{}); err != nil {
			t.Fatalf("publishing core add-on %s: %v", addon, err)
		}
		t.Cleanup(func() {
			bg := context.Background()
			_, _ = admin.Resource(addonsGVR).Patch(bg, addon, types.MergePatchType, []byte(`{"spec":{"export":null,"requires":null}}`), metav1.PatchOptions{})
			_ = admin.Resource(apiExportsGVR).Delete(bg, exportName, metav1.DeleteOptions{})
		})
	}
	publishCoreAddon(aiAddon, "ai.seed-e2e.railgrid.ai", "ai-seed-e2e.example.dev", "SeedModel", "seedmodels", nil)
	publishCoreAddon(agentsAddon, "agents.seed-e2e.railgrid.ai", "agents-seed-e2e.example.dev", "SeedAgent", "seedagents", []any{
		map[string]any{"name": aiAddon},
	})

	// Reject addons without initialWorkspacesOnly.
	const seedName = "starter-agents-e2e"
	if _, err := kinds.WorkspaceSeeds().Create(ctx, &managementv1alpha1.WorkspaceSeed{
		ObjectMeta: metav1.ObjectMeta{Name: seedName},
		Spec:       managementv1alpha1.WorkspaceSeedSpec{Addons: []string{aiAddon}},
	}, metav1.CreateOptions{}); !apierrors.IsBadRequest(err) || !strings.Contains(err.Error(), "initialWorkspacesOnly") {
		t.Fatalf("addons without initialWorkspacesOnly: got %v, want 400", err)
	}
	// Reject agents without required ai.
	if _, err := kinds.WorkspaceSeeds().Create(ctx, &managementv1alpha1.WorkspaceSeed{
		ObjectMeta: metav1.ObjectMeta{Name: seedName},
		Spec: managementv1alpha1.WorkspaceSeedSpec{
			InitialWorkspacesOnly: true,
			Addons:                []string{agentsAddon},
		},
	}, metav1.CreateOptions{}); !apierrors.IsBadRequest(err) || !strings.Contains(err.Error(), "requires "+aiAddon) {
		t.Fatalf("agents without required ai: got %v, want 400 naming ai", err)
	}

	// An organization created strictly before the seed (cross the 1-second RFC3339 boundary).
	before := createOrganization(t, dave, "Before starter seed")
	deleteAfter(before)
	beforeTeam, beforeCluster := firstWorkspace(t, dave, before)
	time.Sleep(1500 * time.Millisecond)

	if _, err := kinds.WorkspaceSeeds().Create(ctx, &managementv1alpha1.WorkspaceSeed{
		ObjectMeta: metav1.ObjectMeta{Name: seedName},
		Spec: managementv1alpha1.WorkspaceSeedSpec{
			InitialWorkspacesOnly: true,
			Addons:                []string{agentsAddon, aiAddon},
			Objects: []managementv1alpha1.SeedObject{{
				Resource: "configmaps",
				Manifest: runtime.RawExtension{Raw: []byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"starter-cm","namespace":"default"},"data":{"from":"starter"}}`)},
			}},
		},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating starter WorkspaceSeed: %v", err)
	}
	t.Cleanup(func() {
		_ = kinds.WorkspaceSeeds().Delete(context.WithoutCancel(ctx), seedName, metav1.DeleteOptions{})
	})
	wait(t, "starter WorkspaceSeed to be Accepted", func(ctx context.Context) (bool, error) {
		s, err := kinds.WorkspaceSeeds().Get(ctx, seedName, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return meta.IsStatusConditionTrue(s.Status.Conditions, managementv1alpha1.ConditionAccepted) && s.Status.Addons == 2, nil
	})

	// An organization created after the seed gets both core add-ons and the
	// starter ConfigMap in its initial workspace, and not in a second workspace.
	after := createOrganization(t, dave, "After starter seed")
	deleteAfter(after)
	afterTeam, afterCluster := firstWorkspace(t, dave, after)
	secondTeam, secondCluster := createWorkspace(t, dave, after, "Second workspace")

	cmGVR := schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	wait(t, "starter workspace to receive agents and ai add-ons and ConfigMap", func(ctx context.Context) (bool, error) {
		a1, err := dave.extensions(t, after+":"+afterTeam).Addons().Get(ctx, aiAddon, metav1.GetOptions{})
		if err != nil || a1.Annotations[extensionsv1alpha1.BoundAnnotation] != "true" {
			return false, nil
		}
		a2, err := dave.extensions(t, after+":"+afterTeam).Addons().Get(ctx, agentsAddon, metav1.GetOptions{})
		if err != nil || a2.Annotations[extensionsv1alpha1.BoundAnnotation] != "true" {
			return false, nil
		}
		_, err = kcpAdmin(t, afterCluster).Resource(cmGVR).Namespace("default").Get(ctx, "starter-cm", metav1.GetOptions{})
		return err == nil, nil
	})

	// Verify completion marker is recorded on the hub.railgrid.ai APIBinding.
	bindings, err := kcpAdmin(t, afterCluster).Resource(apiBindingsGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	marked := false
	for i := range bindings.Items {
		name, _, _ := unstructured.NestedString(bindings.Items[i].Object, "spec", "reference", "export", "name")
		if name == hubkcp.HubExportName {
			for k, v := range bindings.Items[i].GetAnnotations() {
				if strings.HasPrefix(k, managementv1alpha1.InitialSeedCompleteAnnotationPrefix) && v == "true" {
					marked = true
				}
			}
		}
	}
	if !marked {
		t.Fatalf("expected completion marker annotation on hub APIBinding in %s", afterCluster)
	}

	// Older org and second workspace must not be seeded.
	if _, err := dave.addonBindings(t, before+":"+beforeTeam).Get(ctx, agentsAddon, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("older org got agents binding: %v", err)
	}
	if _, err := kcpAdmin(t, beforeCluster).Resource(cmGVR).Namespace("default").Get(ctx, "starter-cm", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("older org got starter-cm: %v", err)
	}
	if _, err := dave.addonBindings(t, after+":"+secondTeam).Get(ctx, agentsAddon, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("second workspace got agents binding: %v", err)
	}
	if _, err := kcpAdmin(t, secondCluster).Resource(cmGVR).Namespace("default").Get(ctx, "starter-cm", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("second workspace got starter-cm: %v", err)
	}

	// Tenant unbinding agents and deleting starter-cm must stick.
	if err := dave.addonBindings(t, after+":"+afterTeam).Delete(ctx, agentsAddon, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("unbinding agents: %v", err)
	}
	if err := kcpAdmin(t, afterCluster).Resource(cmGVR).Namespace("default").Delete(ctx, "starter-cm", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("deleting starter-cm: %v", err)
	}
	wait(t, "agents binding to be removed", func(ctx context.Context) (bool, error) {
		_, err := dave.addonBindings(t, after+":"+afterTeam).Get(ctx, agentsAddon, metav1.GetOptions{})
		return apierrors.IsNotFound(err), nil
	})
	// Trigger a re-reconcile by updating the seed object.
	currentSeed, err := kinds.WorkspaceSeeds().Get(ctx, seedName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	currentSeed.Spec.Objects = append(currentSeed.Spec.Objects, managementv1alpha1.SeedObject{
		Resource: "configmaps",
		Manifest: runtime.RawExtension{Raw: []byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"after-complete","namespace":"default"}}`)},
	})
	if _, err := kinds.WorkspaceSeeds().Update(ctx, currentSeed, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := dave.addonBindings(t, after+":"+afterTeam).Get(ctx, agentsAddon, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("unbound agents was re-bound after seed update: %v", err)
	}
	if _, err := kcpAdmin(t, afterCluster).Resource(cmGVR).Namespace("default").Get(ctx, "starter-cm", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("deleted starter-cm was recreated after seed update: %v", err)
	}
	if _, err := kcpAdmin(t, afterCluster).Resource(cmGVR).Namespace("default").Get(ctx, "after-complete", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("completed starter workspace received new seed object: %v", err)
	}

	// Direct kcp writes (bypassing the management virtual workspace) must also
	// reject flipping spec.initialWorkspacesOnly in either direction.
	seedGVR := managementv1alpha1.SchemeGroupVersion.WithResource("workspaceseeds")
	directSeeds := kcpAdmin(t, "root:railgrid:system:management").Resource(seedGVR)
	if _, err := directSeeds.Patch(ctx, seedName, types.MergePatchType, []byte(`{"spec":{"initialWorkspacesOnly":false}}`), metav1.PatchOptions{}); !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "spec.initialWorkspacesOnly is immutable") {
		t.Fatalf("direct kcp flipping starter seed to false: got %v, want Invalid naming immutability", err)
	}
	if _, err := directSeeds.Patch(ctx, seedName, types.MergePatchType, []byte(`{"spec":{"initialWorkspacesOnly":null}}`), metav1.PatchOptions{}); !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "spec.initialWorkspacesOnly is immutable") {
		t.Fatalf("direct kcp omitting starter seed initialWorkspacesOnly: got %v, want Invalid naming immutability", err)
	}
	const continuousName = "continuous-immutability-e2e"
	if _, err := directSeeds.Create(ctx, object(managementv1alpha1.SchemeGroupVersion.String(), "WorkspaceSeed", continuousName, nil), metav1.CreateOptions{}); err != nil {
		t.Fatalf("creating continuous seed directly: %v", err)
	}
	t.Cleanup(func() {
		_ = directSeeds.Delete(context.WithoutCancel(ctx), continuousName, metav1.DeleteOptions{})
	})
	if _, err := directSeeds.Patch(ctx, continuousName, types.MergePatchType, []byte(`{"spec":{"initialWorkspacesOnly":true}}`), metav1.PatchOptions{}); !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "spec.initialWorkspacesOnly is immutable") {
		t.Fatalf("direct kcp flipping continuous seed to true: got %v, want Invalid naming immutability", err)
	}
	_ = directSeeds.Delete(ctx, continuousName, metav1.DeleteOptions{})

	// Deleting the starter seed leaves ai bound.
	if err := kinds.WorkspaceSeeds().Delete(ctx, seedName, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	wait(t, "starter WorkspaceSeed to be gone", func(ctx context.Context) (bool, error) {
		_, err := kinds.WorkspaceSeeds().Get(ctx, seedName, metav1.GetOptions{})
		return apierrors.IsNotFound(err), nil
	})
	if _, err := dave.addonBindings(t, after+":"+afterTeam).Get(ctx, aiAddon, metav1.GetOptions{}); err != nil {
		t.Errorf("deleting starter seed removed ai binding: %v", err)
	}
}
