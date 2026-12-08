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

package kcp

import (
	"context"
	"slices"
	"testing"

	apisv1alpha2 "github.com/kcp-dev/sdk/apis/apis/v1alpha2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic/fake"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
)

func TestSplitWorkspacePath(t *testing.T) {
	for path, want := range map[string][2]string{
		"root:railgrid:tenants:o1:ws1":                {"o1", "ws1"},
		"root:railgrid:tenants:o1:addons:addon-gears": {"o1", "addon-gears"},
		"root:railgrid:tenants:o1":                    {},
		"root:railgrid:tenants:o1:addons":             {},
		"root:railgrid:tenants:o1:addon-gears":        {},
		"root:railgrid:tenants:o1:addons:ws1":         {},
		"root:railgrid:tenants:o1:ws1:deeper":         {},
		"root:railgrid:system:addons:edges":           {},
		"root:railgrid:system:services:switchboard":   {},
	} {
		org, ws, ok := splitWorkspacePath(path)
		if ok != (want[0] != "") || org != want[0] || ws != want[1] {
			t.Errorf("splitWorkspacePath(%q) = %q, %q, %v; want %q, %q", path, org, ws, ok, want[0], want[1])
		}
	}
}

// What the hub accepts on its binding is the embedded export's claims, as
// declared.
func TestHubBindingClaimsAreTheExports(t *testing.T) {
	claims, err := hubBindingClaims()
	if err != nil {
		t.Fatal(err)
	}
	byResource := map[string]apisv1alpha2.AcceptablePermissionClaim{}
	for _, c := range claims {
		if c.State != apisv1alpha2.ClaimAccepted {
			t.Errorf("claim on %s is %s", c.Resource, c.State)
		}
		byResource[c.Group+"/"+c.Resource] = c
	}
	if c, ok := byResource["apis.kcp.io/apibindings"]; !ok || !c.Selector.MatchAll {
		t.Errorf("apibindings claim = %+v, want every binding", c)
	}
	c, ok := byResource["/serviceaccounts"]
	if !ok || c.Selector.MatchAll || c.Selector.MatchLabels[tokenLabel] != "true" {
		t.Errorf("serviceaccounts claim = %+v, want the Tokens' only", c)
	}
	for _, c := range claims {
		for _, verb := range c.Verbs {
			if verb != "get" && verb != "list" && verb != "watch" {
				t.Errorf("claim on %s writes (%s): the hub writes with its own credential", c.Resource, verb)
			}
		}
	}
}

// The hub's binding, whatever kcp named it, gets the export's claims; the
// workspace's other bindings are not touched.
func TestEnsureHubBindingClaims(t *testing.T) {
	hub := seedTestBinding("hub.railgrid.ai-x7k2p", managementv1alpha1.SeedExportReference{Path: systemControllersPath, Name: HubExportName}, "Bound", nil, nil)
	addon := seedTestBinding("edges", managementv1alpha1.SeedExportReference{Path: "root:railgrid:system:addons:edges", Name: "edges"}, "Bound", nil, nil)
	client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{apiBindingGVR: "APIBindingList"}, hub, addon)
	claims, err := hubBindingClaims()
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := ensureHubBindingClaims(context.Background(), client, claims); err != nil {
			t.Fatal(err)
		}
	}
	got, err := client.Resource(apiBindingGVR).Get(context.Background(), hub.GetName(), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if accepted := decodeBinding(t, got).Spec.PermissionClaims; len(accepted) != len(claims) {
		t.Errorf("the hub's binding accepts %d claims, want %d", len(accepted), len(claims))
	}
	other, err := client.Resource(apiBindingGVR).Get(context.Background(), "edges", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if found, _, _ := unstructured.NestedSlice(other.Object, "spec", "permissionClaims"); len(found) != 0 {
		t.Errorf("an add-on's binding was given the hub's claims: %v", found)
	}
}

// A binding kcp made from the WorkspaceType carries the export's claims as
// they are, defaultSelector included; the hub's sync leaves it alone, and
// EnsureHubBinding leaves a workspace that has one alone too.
func TestHubBindingKcpMadeIsNotRewritten(t *testing.T) {
	claims, err := hubBindingClaims()
	if err != nil {
		t.Fatal(err)
	}
	client, updates := bindingClient(t, claims...)
	// bindingClient names its binding "apps"; point it at the hub export.
	stored, err := client.Resource(apiBindingGVR).Get(context.Background(), "apps", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_ = unstructured.SetNestedField(stored.Object, systemControllersPath, "spec", "reference", "export", "path")
	_ = unstructured.SetNestedField(stored.Object, HubExportName, "spec", "reference", "export", "name")
	if err := client.Tracker().Update(apiBindingGVR, stored, ""); err != nil {
		t.Fatal(err)
	}
	if err := ensureHubBindingClaims(context.Background(), client, claims); err != nil {
		t.Fatal(err)
	}
	if *updates != 0 {
		t.Errorf("the hub's binding was rewritten %d times", *updates)
	}
	if c := storedClaims(t, client); len(c) != len(claims) || !slices.ContainsFunc(c, func(c apisv1alpha2.AcceptablePermissionClaim) bool { return c.DefaultSelector != nil }) {
		t.Errorf("claims = %+v, want the export's defaultSelector kept", c)
	}
	if err := ensureHubBinding(context.Background(), client, claims); err != nil {
		t.Fatal(err)
	}
	list, _ := client.Resource(apiBindingGVR).List(context.Background(), metav1.ListOptions{})
	if len(list.Items) != 1 {
		t.Errorf("a second hub binding was made: %d bindings", len(list.Items))
	}

	// A workspace without one gets it, with the claims accepted.
	empty := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{apiBindingGVR: "APIBindingList"})
	if err := ensureHubBinding(context.Background(), empty, claims); err != nil {
		t.Fatal(err)
	}
	made, err := empty.Resource(apiBindingGVR).Get(context.Background(), HubExportName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if b := decodeBinding(t, made); len(b.Spec.PermissionClaims) != len(claims) || b.Spec.Reference.Export.Name != HubExportName {
		t.Errorf("made %+v", b.Spec)
	}
}

// A workspace that is gone, or being deleted, gets nothing written.
func TestResolveClusterPathGone(t *testing.T) {
	lc := func(deleting bool) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "core.kcp.io/v1alpha1", "kind": "LogicalCluster",
			"metadata": map[string]interface{}{"name": "cluster", "annotations": map[string]interface{}{"kcp.io/path": "root:railgrid:tenants:o1:ws1"}},
		}}
		if deleting {
			now := metav1.Now()
			u.SetDeletionTimestamp(&now)
		}
		return u
	}
	kinds := map[schema.GroupVersionResource]string{logicalClusterGVR: "LogicalClusterList"}
	for name, c := range map[string]struct {
		objects []runtime.Object
		gone    bool
	}{
		"live":     {[]runtime.Object{lc(false)}, false},
		"deleting": {[]runtime.Object{lc(true)}, true},
		"gone":     {nil, true},
	} {
		client := fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds, c.objects...)
		path, gone, err := resolveClusterPath(context.Background(), client, "c1")
		if err != nil || gone != c.gone || (!gone && path != "root:railgrid:tenants:o1:ws1") {
			t.Errorf("%s: resolveClusterPath = %q, %v, %v", name, path, gone, err)
		}
	}
}
