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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/util/retry"
)

// TenantAdminRoleName is the bounded data-administration ClusterRole the hub
// keeps in every tenant workspace and binds to each member who has access.
const TenantAdminRoleName = "railgrid:tenant-admin"

// userAdminCRBPrefix prefixes the per-user tenant-admin bindings. The suffix
// is a hash of the rbacIdentity: identities are not valid object names, and
// the hash keeps the name stable while never colliding between users.
const userAdminCRBPrefix = "railgrid-user-admin-"

const (
	managedByLabel         = "tenancy.railgrid.ai/managed-by"
	rbacIdentityAnnotation = "tenancy.railgrid.ai/rbac-identity"
)

var (
	clusterRoleGVR = schema.GroupVersionResource{
		Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles",
	}
	clusterRoleBindingGVR = schema.GroupVersionResource{
		Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings",
	}
)

// tenantAdminRules is what a workspace member may do inside the workspace:
// manage ordinary tenant data and delegate permissions they already hold.
// The role carries neither bind nor escalate, so Kubernetes' RBAC escalation
// checks stay in force and a member cannot publish a permission they lack.
func tenantAdminRules() []rbacv1.PolicyRule {
	read := []string{"get", "list", "watch"}
	write := []string{"get", "list", "watch", "create", "update", "patch", "delete", "deletecollection"}
	return []rbacv1.PolicyRule{
		// kcp checks this workspace-local entry gate for human users before
		// evaluating ordinary resource permissions.
		{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}},
		{APIGroups: []string{""}, Resources: []string{"configmaps", "secrets", "serviceaccounts", "namespaces"}, Verbs: write},
		{APIGroups: []string{""}, Resources: []string{"events"}, Verbs: read},
		{APIGroups: []string{"coordination.k8s.io"}, Resources: []string{"leases"}, Verbs: write},
		{APIGroups: []string{"rbac.authorization.k8s.io"}, Resources: []string{"roles", "rolebindings", "clusterroles", "clusterrolebindings"}, Verbs: write},
		{APIGroups: []string{"core.kcp.io"}, Resources: []string{"logicalclusters"}, Verbs: read},
		{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apibindings", "apiexports", "apiexportendpointslices", "apiresourceschemas"}, Verbs: read},
		{APIGroups: []string{"apiextensions.k8s.io"}, Resources: []string{"customresourcedefinitions"}, Verbs: read},
		{APIGroups: []string{"authorization.k8s.io"}, Resources: []string{"selfsubjectaccessreviews", "selfsubjectrulesreviews"}, Verbs: []string{"create"}},
		{NonResourceURLs: []string{"/api", "/api/*", "/apis", "/apis/*", "/openapi", "/openapi/*", "/version", "/healthz", "/livez", "/readyz"}, Verbs: []string{"get"}},
	}
}

// ensureTenantAdminRole brings the tenant-admin ClusterRole in the workspace
// client targets to tenantAdminRules. Idempotent.
func ensureTenantAdminRole(ctx context.Context, client dynamic.Interface) error {
	desired, err := toUnstructured(&rbacv1.ClusterRole{
		TypeMeta:   metav1.TypeMeta{APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "ClusterRole"},
		ObjectMeta: metav1.ObjectMeta{Name: TenantAdminRoleName, Labels: map[string]string{managedByLabel: "hub"}},
		Rules:      tenantAdminRules(),
	})
	if err != nil {
		return err
	}
	roles := client.Resource(clusterRoleGVR)
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := roles.Get(ctx, TenantAdminRoleName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = roles.Create(ctx, desired, metav1.CreateOptions{})
			if apierrors.IsAlreadyExists(err) {
				return apierrors.NewConflict(clusterRoleGVR.GroupResource(), TenantAdminRoleName, err)
			}
			return err
		}
		if err != nil {
			return err
		}
		if reflect.DeepEqual(current.Object["rules"], desired.Object["rules"]) {
			return nil
		}
		next := current.DeepCopy()
		next.Object["rules"] = desired.Object["rules"]
		_, err = roles.Update(ctx, next, metav1.UpdateOptions{})
		return err
	})
	if err != nil {
		return fmt.Errorf("reconciling tenant-admin role: %w", err)
	}
	return nil
}

// userAdminCRBName returns the per-user tenant-admin binding name for an
// rbacIdentity.
func userAdminCRBName(rbacIdentity string) string {
	sum := sha256.Sum256([]byte(rbacIdentity))
	return userAdminCRBPrefix + hex.EncodeToString(sum[:])[:16]
}

func userAdminCRB(rbacIdentity string) *unstructured.Unstructured {
	return &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "rbac.authorization.k8s.io/v1",
			"kind":       "ClusterRoleBinding",
			"metadata": map[string]interface{}{
				"name":        userAdminCRBName(rbacIdentity),
				"labels":      map[string]interface{}{managedByLabel: "hub"},
				"annotations": map[string]interface{}{rbacIdentityAnnotation: rbacIdentity},
			},
			"roleRef": map[string]interface{}{
				"apiGroup": "rbac.authorization.k8s.io",
				"kind":     "ClusterRole",
				"name":     TenantAdminRoleName,
			},
			"subjects": []interface{}{
				map[string]interface{}{
					"apiGroup": "rbac.authorization.k8s.io",
					"kind":     "User",
					"name":     rbacIdentity,
				},
			},
		},
	}
}

// EnsureWorkspaceAdmin grants rbacIdentity bounded tenant-admin access in the
// workspace identified by clusterName (a path or a logical-cluster name).
// Idempotent.
func (b *Bootstrapper) EnsureWorkspaceAdmin(ctx context.Context, clusterName, rbacIdentity string) error {
	if clusterName == "" || rbacIdentity == "" {
		return nil
	}
	client, err := dynamic.NewForConfig(configForPath(b.config, clusterName))
	if err != nil {
		return fmt.Errorf("creating tenant client for %s: %w", clusterName, err)
	}
	return ensureWorkspaceAdmin(ctx, client, rbacIdentity)
}

// RevokeWorkspaceAdmin removes rbacIdentity's tenant-admin grant in the
// workspace identified by clusterName. Only that user's binding is touched.
// Idempotent.
func (b *Bootstrapper) RevokeWorkspaceAdmin(ctx context.Context, clusterName, rbacIdentity string) error {
	if clusterName == "" || rbacIdentity == "" {
		return nil
	}
	client, err := dynamic.NewForConfig(configForPath(b.config, clusterName))
	if err != nil {
		return fmt.Errorf("creating tenant client for %s: %w", clusterName, err)
	}
	return revokeWorkspaceAdmin(ctx, client, rbacIdentity)
}

// EnsureChildWorkspaceAdmin is EnsureWorkspaceAdmin for the team Workspace at
// root:railgrid:tenants:{orgUUID}:{wsUUID}.
func (b *Bootstrapper) EnsureChildWorkspaceAdmin(ctx context.Context, orgUUID, wsUUID, rbacIdentity string) error {
	if orgUUID == "" || wsUUID == "" {
		return fmt.Errorf("EnsureChildWorkspaceAdmin: orgUUID and wsUUID are required")
	}
	return b.EnsureWorkspaceAdmin(ctx, workspacePath(orgUUID, wsUUID), rbacIdentity)
}

// RevokeChildWorkspaceAdmin is RevokeWorkspaceAdmin for the team Workspace at
// root:railgrid:tenants:{orgUUID}:{wsUUID}.
func (b *Bootstrapper) RevokeChildWorkspaceAdmin(ctx context.Context, orgUUID, wsUUID, rbacIdentity string) error {
	if orgUUID == "" || wsUUID == "" {
		return fmt.Errorf("RevokeChildWorkspaceAdmin: orgUUID and wsUUID are required")
	}
	return b.RevokeWorkspaceAdmin(ctx, workspacePath(orgUUID, wsUUID), rbacIdentity)
}

// ensureWorkspaceAdmin creates rbacIdentity's own tenant-admin
// ClusterRoleBinding in the workspace client targets. Grants are additive:
// each member holds their own binding, so granting one user never disturbs
// another's access.
func ensureWorkspaceAdmin(ctx context.Context, client dynamic.Interface, rbacIdentity string) error {
	if err := ensureTenantAdminRole(ctx, client); err != nil {
		return err
	}
	want := userAdminCRB(rbacIdentity)
	bindings := client.Resource(clusterRoleBindingGVR)
	_, err := bindings.Create(ctx, want, metav1.CreateOptions{})
	if err == nil {
		return nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("creating tenant-admin ClusterRoleBinding: %w", err)
	}
	existing, err := bindings.Get(ctx, want.GetName(), metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("getting tenant-admin ClusterRoleBinding: %w", err)
	}
	wantSubjects, _, _ := unstructured.NestedSlice(want.Object, "subjects")
	gotSubjects, _, _ := unstructured.NestedSlice(existing.Object, "subjects")
	if reflect.DeepEqual(gotSubjects, wantSubjects) {
		return nil
	}
	if err := unstructured.SetNestedSlice(existing.Object, wantSubjects, "subjects"); err != nil {
		return fmt.Errorf("rewriting tenant-admin subjects: %w", err)
	}
	if _, err := bindings.Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("updating tenant-admin ClusterRoleBinding: %w", err)
	}
	return nil
}

func revokeWorkspaceAdmin(ctx context.Context, client dynamic.Interface, rbacIdentity string) error {
	err := client.Resource(clusterRoleBindingGVR).Delete(ctx, userAdminCRBName(rbacIdentity), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting tenant-admin ClusterRoleBinding: %w", err)
	}
	return nil
}
