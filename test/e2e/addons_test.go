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
	"sort"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	railgridclientset "github.com/railgrid/railgrid/pkg/client/clientset/versioned"
	extensionsclient "github.com/railgrid/railgrid/pkg/client/clientset/versioned/typed/extensions/v1alpha1"
)

var (
	addonBindingsGVR      = extensionsv1alpha1.SchemeGroupVersion.WithResource("addonbindings")
	apiResourceSchemasGVR = schema.GroupVersionResource{Group: "apis.kcp.io", Version: "v1alpha1", Resource: "apiresourceschemas"}
	apiExportsGVR         = schema.GroupVersionResource{Group: "apis.kcp.io", Version: "v1alpha2", Resource: "apiexports"}
	// widgetsGVR is the API the test's add-on brings.
	widgetsGVR = schema.GroupVersionResource{Group: "e2e.example.dev", Version: "v1", Resource: "widgets"}
)

// extensions is the extensions API at a scope: "<organization>" for its
// add-on requests, "<organization>:<workspace>" for that workspace's catalog.
func (c *caller) extensions(t *testing.T, scope string) extensionsclient.ExtensionsV1alpha1Interface {
	t.Helper()
	client, err := railgridclientset.NewForConfig(c.config("/services/extensions/clusters/" + scope))
	if err != nil {
		t.Fatal(err)
	}
	return client.ExtensionsV1alpha1()
}

// addonBindings is the add-ons one workspace has bound. AddonBinding is
// served only by the virtual workspace and has no generated client.
func (c *caller) addonBindings(t *testing.T, scope string) dynamic.ResourceInterface {
	t.Helper()
	client, err := dynamic.NewForConfig(c.config("/services/extensions/clusters/" + scope))
	if err != nil {
		t.Fatal(err)
	}
	return client.Resource(addonBindingsGVR)
}

// stored is the extensions kinds stored in a workspace itself, reached in kcp
// with the caller's own credentials: an add-on's authors edit their Addon
// there, not through the virtual workspace.
func (c *caller) stored(t *testing.T, cluster string) extensionsclient.ExtensionsV1alpha1Interface {
	t.Helper()
	client, err := railgridclientset.NewForConfig(c.config("/clusters/" + cluster))
	if err != nil {
		t.Fatal(err)
	}
	return client.ExtensionsV1alpha1()
}

// cluster is the contents of a workspace, for kinds without a typed client.
func (c *caller) cluster(t *testing.T, cluster string) dynamic.Interface {
	t.Helper()
	client, err := dynamic.NewForConfig(c.config("/clusters/" + cluster))
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// catalog is the add-ons a workspace is offered, as "display name" or
// "display name=bound".
func catalog(t *testing.T, c *caller, scope string) []string {
	t.Helper()
	list, err := c.extensions(t, scope).Addons().List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("%s reading the catalog of %s: %v", c.token, scope, err)
	}
	var out []string
	for _, a := range list.Items {
		name := a.Spec.DisplayName
		if a.Annotations[extensionsv1alpha1.BoundAnnotation] == "true" {
			name += "=bound"
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func object(apiVersion, kind, name string, spec map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   map[string]any{"name": name},
		"spec":       spec,
	}}
}

// An add-on from request to use: its author asks for a workspace, publishes
// an API from it, and a team workspace binds that API through the catalog.
func TestAddon(t *testing.T) {
	alice, bob := as(t, "e2e-alice"), as(t, "e2e-bob")
	ctx := t.Context()

	org := createOrganization(t, alice, "Add-ons")
	team, teamCluster := firstWorkspace(t, alice, org)
	scope := org + ":" + team
	if err := addMember(t, alice, scope, bob.name, member); err != nil {
		t.Fatalf("adding bob to the team workspace: %v", err)
	}
	entry(t, bob, teamCluster, true)

	// Asking for an add-on gives its author a workspace of their own.
	if _, err := bob.extensions(t, org).Requests().Create(ctx, &extensionsv1alpha1.Request{
		Spec: extensionsv1alpha1.RequestSpec{DisplayName: "Not allowed"},
	}, metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("a workspace member asking for an add-on: got %v, want Forbidden", err)
	}
	request, err := alice.extensions(t, org).Requests().Create(ctx, &extensionsv1alpha1.Request{
		Spec: extensionsv1alpha1.RequestSpec{DisplayName: "Widgets"},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("asking for an add-on: %v", err)
	}
	addon, addonCluster := request.Name, request.Status.ClusterName
	if request.Status.Phase != extensionsv1alpha1.RequestPhaseReady || addonCluster == "" {
		t.Fatalf("the request came back as %+v, want Ready with a cluster", request.Status)
	}
	entry(t, alice, addonCluster, true)
	entry(t, bob, addonCluster, false)

	// The add-on workspace is a workspace of the organization, of its own
	// type, under the organization's add-ons parent in kcp.
	obj, err := alice.workspaces(t, org).Get(ctx, addon, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("reading the add-on workspace: %v", err)
	}
	if ws := workspaceFrom(t, obj); ws.Spec.Type != tenancyv1alpha1.WorkspaceTypeAddon || ws.Spec.DisplayName != "Widgets" || ws.Status.ClusterName != addonCluster {
		t.Fatalf("the add-on workspace is served as %+v / %+v", ws.Spec, ws.Status)
	}
	equal(t, "alice's workspaces", workspaces(t, alice, org), []string{"Widgets", "default"})
	equal(t, "bob's workspaces", workspaces(t, bob, org), []string{"default"})
	if err := alice.workspaces(t, org).Delete(ctx, addon, metav1.DeleteOptions{}); !apierrors.IsBadRequest(err) {
		t.Fatalf("deleting the add-on workspace as a workspace: got %v, want BadRequest", err)
	}
	addonWorkspaces := kcpWorkspaces(t, "root:railgrid:tenants:"+org+":addons")
	if _, err := addonWorkspaces.Get(ctx, addon, metav1.GetOptions{}); err != nil {
		t.Fatalf("the add-on's kcp workspace: %v", err)
	}
	if _, err := bob.extensions(t, org).Requests().Get(ctx, addon, metav1.GetOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("bob reading alice's request: got %v, want Forbidden", err)
	}

	// A draft is not offered.
	equal(t, "the catalog before publishing", catalog(t, alice, scope), nil)

	// The author publishes: an API of their own, exported, and named in the
	// Addon the hub put there. All of it with their own credentials.
	author := alice.cluster(t, addonCluster)
	if _, err := author.Resource(apiResourceSchemasGVR).Create(ctx, object("apis.kcp.io/v1alpha1", "APIResourceSchema", "v1.widgets.e2e.example.dev", map[string]any{
		"group": widgetsGVR.Group,
		"names": map[string]any{"kind": "Widget", "listKind": "WidgetList", "plural": "widgets", "singular": "widget"},
		"scope": "Namespaced",
		"versions": []any{map[string]any{
			"name": "v1", "served": true, "storage": true,
			"schema": map[string]any{"type": "object", "properties": map[string]any{
				"spec": map[string]any{"type": "object", "properties": map[string]any{"size": map[string]any{"type": "string"}}},
			}},
		}},
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("the author creating an APIResourceSchema: %v", err)
	}
	if _, err := author.Resource(apiExportsGVR).Create(ctx, object("apis.kcp.io/v1alpha2", "APIExport", "widgets", map[string]any{
		"resources": []any{map[string]any{
			"group": widgetsGVR.Group, "name": "widgets", "schema": "v1.widgets.e2e.example.dev",
			"storage": map[string]any{"crd": map[string]any{}},
		}},
	}), metav1.CreateOptions{}); err != nil {
		t.Fatalf("the author creating an APIExport: %v", err)
	}
	addons := alice.stored(t, addonCluster).Addons()
	stored, err := addons.Get(ctx, addon, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("the author reading their Addon: %v", err)
	}
	if stored.Spec.DisplayName != "Widgets" || stored.Spec.Export != nil {
		t.Fatalf("the Addon the hub created is %+v, want a draft named after the request", stored.Spec)
	}
	stored.Spec.Description = "Widgets, as a service"
	stored.Spec.Export = &extensionsv1alpha1.AddonExport{Name: "widgets"}
	if _, err := addons.Update(ctx, stored, metav1.UpdateOptions{}); err != nil {
		t.Fatalf("the author publishing their Addon: %v", err)
	}
	if err := addons.Delete(ctx, addon, metav1.DeleteOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("the author deleting their Addon: got %v, want Forbidden", err)
	}

	// Now every member of the organization's workspaces sees it.
	equal(t, "alice's catalog", catalog(t, alice, scope), []string{"Widgets"})
	equal(t, "bob's catalog", catalog(t, bob, scope), []string{"Widgets"})
	offered, err := bob.extensions(t, scope).Addons().Get(ctx, addon, metav1.GetOptions{})
	if err != nil || offered.Spec.Description != "Widgets, as a service" {
		t.Fatalf("bob reading the offered add-on: %+v, %v", offered, err)
	}

	// Binding takes a workspace admin, and brings the add-on's API.
	binding := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": extensionsv1alpha1.SchemeGroupVersion.String(),
		"kind":       "AddonBinding",
		"metadata":   map[string]any{"name": addon},
	}}
	if _, err := bob.addonBindings(t, scope).Create(ctx, binding, metav1.CreateOptions{}); !apierrors.IsForbidden(err) {
		t.Fatalf("a workspace member binding an add-on: got %v, want Forbidden", err)
	}
	if _, err := alice.addonBindings(t, scope).Create(ctx, binding, metav1.CreateOptions{}); err != nil {
		t.Fatalf("binding the add-on: %v", err)
	}
	wait(t, "the add-on being bound", func(ctx context.Context) (bool, error) {
		got, err := alice.addonBindings(t, scope).Get(ctx, addon, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		phase, _, _ := unstructured.NestedString(got.Object, "status", "phase")
		return phase == extensionsv1alpha1.AddonBindingPhaseBound, nil
	})
	equal(t, "bob's catalog once bound", catalog(t, bob, scope), []string{"Widgets=bound"})
	widgets := bob.cluster(t, teamCluster).Resource(widgetsGVR).Namespace("default")
	wait(t, "the add-on's API being served in the team workspace", func(ctx context.Context) (bool, error) {
		_, err := widgets.Create(ctx, object("e2e.example.dev/v1", "Widget", "first", map[string]any{"size": "large"}), metav1.CreateOptions{})
		return err == nil || apierrors.IsAlreadyExists(err), err
	})
	// Using an add-on gives no way into its workspace.
	entry(t, bob, addonCluster, false)

	// An add-on in use is not deleted from under its users.
	if err := alice.extensions(t, org).Requests().Delete(ctx, addon, metav1.DeleteOptions{}); !apierrors.IsConflict(err) {
		t.Fatalf("deleting a bound add-on: got %v, want Conflict", err)
	}
	if err := alice.addonBindings(t, scope).Delete(ctx, addon, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("unbinding the add-on: %v", err)
	}
	wait(t, "the add-on's API leaving the team workspace", func(ctx context.Context) (bool, error) {
		_, err := kcpAdmin(t, teamCluster).Resource(widgetsGVR).List(ctx, metav1.ListOptions{})
		return apierrors.IsNotFound(err), err
	})
	if _, err := widgets.List(ctx, metav1.ListOptions{}); !apierrors.IsForbidden(err) && !apierrors.IsNotFound(err) {
		t.Fatalf("bob listing widgets after the add-on was unbound: got %v, want Forbidden or NotFound", err)
	}
	equal(t, "the catalog once unbound", catalog(t, alice, scope), []string{"Widgets"})

	// Deleting the request takes the workspace with it.
	if err := alice.extensions(t, org).Requests().Delete(ctx, addon, metav1.DeleteOptions{}); err != nil {
		t.Fatalf("deleting the add-on: %v", err)
	}
	wait(t, "kcp removing the add-on workspace", func(ctx context.Context) (bool, error) {
		_, err := addonWorkspaces.Get(ctx, addon, metav1.GetOptions{})
		return apierrors.IsNotFound(err), nil
	})
	equal(t, "the catalog after deleting the add-on", catalog(t, alice, scope), nil)
	equal(t, "alice's workspaces after deleting the add-on", workspaces(t, alice, org), []string{"default"})
	list, err := alice.extensions(t, org).Requests().List(ctx, metav1.ListOptions{})
	if err != nil || len(list.Items) != 0 {
		t.Fatalf("the organization's requests after deleting the add-on: %v, %v", list, err)
	}
}
