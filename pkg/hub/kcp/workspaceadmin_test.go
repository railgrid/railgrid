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
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/fake"
)

func newCRBClient(t *testing.T) dynamic.Interface {
	t.Helper()
	return fake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		clusterRoleBindingGVR: "ClusterRoleBindingList",
		apiBindingGVR:         "APIBindingList",
		clusterRoleGVR:        "ClusterRoleList",
	})
}

func crbSubjects(t *testing.T, c dynamic.Interface, name string) []string {
	t.Helper()
	got, err := c.Resource(clusterRoleBindingGVR).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get %s: %v", name, err)
	}
	subjects, _, _ := unstructured.NestedSlice(got.Object, "subjects")
	var names []string
	for _, s := range subjects {
		names = append(names, s.(map[string]interface{})["name"].(string))
	}
	return names
}

func crbMissing(t *testing.T, c dynamic.Interface, name string) bool {
	t.Helper()
	_, err := c.Resource(clusterRoleBindingGVR).Get(context.Background(), name, metav1.GetOptions{})
	return apierrors.IsNotFound(err)
}

// Regression: the hub used to keep one shared binding per workspace and
// overwrite its only subject on every grant, so granting bob revoked alice.
func TestEnsureWorkspaceAdmin_GrantsAreAdditive(t *testing.T) {
	c := newCRBClient(t)
	ctx := context.Background()
	for _, id := range []string{"railgrid:alice@example.com", "railgrid:bob@example.com", "railgrid:alice@example.com"} {
		if err := ensureWorkspaceAdmin(ctx, c, id); err != nil {
			t.Fatalf("ensure %s: %v", id, err)
		}
	}
	for _, id := range []string{"railgrid:alice@example.com", "railgrid:bob@example.com"} {
		if got := crbSubjects(t, c, userAdminCRBName(id)); len(got) != 1 || got[0] != id {
			t.Errorf("binding for %s: subjects %v", id, got)
		}
		binding, err := c.Resource(clusterRoleBindingGVR).Get(context.Background(), userAdminCRBName(id), metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		role, _, _ := unstructured.NestedString(binding.Object, "roleRef", "name")
		if role != TenantAdminRoleName || role == "cluster-admin" {
			t.Errorf("binding for %s role=%q, want bounded %q", id, role, TenantAdminRoleName)
		}
	}
	if userAdminCRBName("railgrid:alice@example.com") == userAdminCRBName("railgrid:bob@example.com") {
		t.Error("per-user binding names collide")
	}
}

func TestRevokeWorkspaceAdmin_OnlyTouchesThatUser(t *testing.T) {
	c := newCRBClient(t)
	ctx := context.Background()
	for _, id := range []string{"railgrid:alice@example.com", "railgrid:bob@example.com"} {
		if err := ensureWorkspaceAdmin(ctx, c, id); err != nil {
			t.Fatalf("ensure %s: %v", id, err)
		}
	}
	if err := revokeWorkspaceAdmin(ctx, c, "railgrid:bob@example.com"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if !crbMissing(t, c, userAdminCRBName("railgrid:bob@example.com")) {
		t.Error("bob still bound")
	}
	if got := crbSubjects(t, c, userAdminCRBName("railgrid:alice@example.com")); len(got) != 1 {
		t.Errorf("alice lost her binding: %v", got)
	}
	// Idempotent on NotFound.
	if err := revokeWorkspaceAdmin(ctx, c, "railgrid:bob@example.com"); err != nil {
		t.Errorf("second revoke: %v", err)
	}
}

// The membership projection's write: the bindings become exactly the
// identities given, and a binding the hub did not make is left alone.
func TestSyncWorkspaceAdmins_BindsExactlyTheGivenIdentities(t *testing.T) {
	c := newCRBClient(t)
	ctx := context.Background()
	alice, bob, carol := "railgrid:alice@example.com", "railgrid:bob@example.com", "railgrid:carol@example.com"
	if err := syncWorkspaceAdmins(ctx, c, []string{alice, bob}); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	foreign := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "rbac.authorization.k8s.io/v1",
		"kind":       "ClusterRoleBinding",
		"metadata":   map[string]interface{}{"name": "tenant-own"},
	}}
	if _, err := c.Resource(clusterRoleBindingGVR).Create(ctx, foreign, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	if err := syncWorkspaceAdmins(ctx, c, []string{bob, carol, ""}); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if !crbMissing(t, c, userAdminCRBName(alice)) {
		t.Error("alice keeps a binding no identity justifies")
	}
	for _, id := range []string{bob, carol} {
		if got := crbSubjects(t, c, userAdminCRBName(id)); len(got) != 1 || got[0] != id {
			t.Errorf("binding for %s: subjects %v", id, got)
		}
	}
	if crbMissing(t, c, "tenant-own") {
		t.Error("a binding the hub did not make was removed")
	}

	if err := syncWorkspaceAdmins(ctx, c, nil); err != nil {
		t.Fatalf("emptying sync: %v", err)
	}
	for _, id := range []string{bob, carol} {
		if !crbMissing(t, c, userAdminCRBName(id)) {
			t.Errorf("%s still bound with no identity given", id)
		}
	}
	// The role is the per-workspace reconciler's: bindings only here.
	if _, err := c.Resource(clusterRoleGVR).Get(ctx, TenantAdminRoleName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("the binding sync wrote the tenant-admin role: %v", err)
	}
}
