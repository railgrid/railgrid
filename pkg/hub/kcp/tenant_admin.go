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
	"k8s.io/klog/v2"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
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

// addonAuthorRules is what an add-on workspace adds for its members on top of
// tenantAdminRules: publishing an API, reaching the workspaces that bound it
// through the export's virtual workspace, and editing the Addon that presents
// it. The Addon itself is created by the hub and goes with the workspace, so
// neither create nor delete is granted.
//
// What is not here is what an add-on with a server of its own needs
// (addonServerRules): an organization's add-on is an API, stored by kcp.
func addonAuthorRules() []rbacv1.PolicyRule {
	write := []string{"get", "list", "watch", "create", "update", "patch", "delete", "deletecollection"}
	return []rbacv1.PolicyRule{
		{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apiresourceschemas", "apiexports", "apiexportendpointslices"}, Verbs: write},
		{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apiexports"}, Verbs: []string{"bind"}},
		// init binds the add-on's own export in its workspace (install.EnsureSelfBinding).
		{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apibindings"}, Verbs: write},
		{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apiexports/content"}, Verbs: []string{"*"}},
		// An export may serve a kind of the add-on's workspace to the
		// workspaces that bind it read-only, from kcp's cache: the
		// infrastructure add-on's catalog of Templates.
		{APIGroups: []string{"cache.kcp.io"}, Resources: []string{"clustercachedresources", "clustercachedresourceendpointslices"}, Verbs: write},
		{APIGroups: []string{"extensions.railgrid.ai"}, Resources: []string{"addons"}, Verbs: []string{"get", "list", "watch", "update", "patch"}},
	}
}

// addonServerRules is what a core add-on's workspace adds on top of
// addonAuthorRules, for an add-on with a server of its own. An API with verbs
// names where kcp forwards them: an EndpointSlice of the add-on's own group, a
// kind the add-on defines in its workspace. So its role may define kinds
// there, and write the endpoint slices of any group: the hub does not know an
// add-on's group.
//
// Only a core add-on gets these. Whoever writes such a slice chooses an
// address kcp dials, with the caller's request and whatever kcp presents
// there. That is the platform's to decide, not an organization's: the authors
// of an organization's add-on are its members, and their slice would send
// every workspace that bound the add-on, and kcp itself, to a server of
// theirs.
func addonServerRules() []rbacv1.PolicyRule {
	write := []string{"get", "list", "watch", "create", "update", "patch", "delete", "deletecollection"}
	return []rbacv1.PolicyRule{
		{APIGroups: []string{"apiextensions.k8s.io"}, Resources: []string{"customresourcedefinitions"}, Verbs: write},
		{APIGroups: []string{"*"}, Resources: []string{"endpointslices", "endpointslices/status"}, Verbs: write},
	}
}

// addonUsageRules is what lets a core add-on report usage to metering: the
// UsageRecords it writes into its own workspace (pkg/addons/sdk/usage). The
// kind is served there once metering is installed and the hub has bound its
// export (pkg/hub/controllers/metering); until then the rule names nothing.
//
// Only a core add-on gets it. A UsageRecord states usage for whatever
// workspace its writer names, and that counts against the limits of the
// organization that workspace belongs to.
func addonUsageRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		{APIGroups: []string{"metering.contrib.kcp.io"}, Resources: []string{"usagerecords"}, Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete"}},
	}
}

// coreAddonRules is the tenant-admin role of a core add-on's workspace.
func coreAddonRules() []rbacv1.PolicyRule {
	return append(append(append(tenantAdminRules(), addonAuthorRules()...), addonServerRules()...), addonUsageRules()...)
}

// workspaceAdminRules is the tenant-admin role of the workspace wsUUID of
// organization orgUUID: what its members may do there. An add-on workspace
// adds the authors' rules; a team workspace adds the APIs of the add-ons it
// has bound and, as far as each allows, of the bindings WorkspaceSeeds put
// there.
func (b *Bootstrapper) workspaceAdminRules(ctx context.Context, orgUUID, wsUUID string) ([]rbacv1.PolicyRule, error) {
	if IsAddonWorkspace(wsUUID) {
		return append(tenantAdminRules(), addonAuthorRules()...), nil
	}
	bound, err := b.boundAddonRules(ctx, orgUUID, wsUUID)
	if err != nil {
		return nil, err
	}
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return nil, fmt.Errorf("creating tenant client for %s/%s: %w", orgUUID, wsUUID, err)
	}
	seeded, err := b.seedBindingRules(ctx, client)
	if err != nil {
		return nil, err
	}
	return append(append(tenantAdminRules(), bound...), seeded...), nil
}

// syncWorkspaceAdminRole brings the tenant-admin role of a workspace to
// workspaceAdminRules, and a team workspace's tools role (see tokens.go) and
// the accepted claims of its add-on bindings (syncAddonClaims) along with
// it: all follow the add-ons the workspace has bound. Idempotent.
//
// The WorkspaceSeeds are applied on the way, since an object of a seed may be
// waiting for the add-on that was just bound. A seed that is not all there
// yet does not fail the sync, which a member's bind is waiting on: it is
// logged, and SyncAllWorkspaceRoles reports it to whoever retries.
func (b *Bootstrapper) syncWorkspaceAdminRole(ctx context.Context, orgUUID, wsUUID string) error {
	seedErr, err := b.syncWorkspace(ctx, orgUUID, wsUUID, nil)
	if seedErr != nil {
		klog.FromContext(ctx).Error(seedErr, "Seeding the workspace is not complete", "organization", orgUUID, "workspace", wsUUID)
	}
	return err
}

// seedWorkspaceNow applies the accepted WorkspaceSeeds to one team workspace.
func (b *Bootstrapper) seedWorkspaceNow(ctx context.Context, orgUUID, wsUUID string) error {
	if IsAddonWorkspace(wsUUID) {
		return nil
	}
	seeds, err := b.acceptedSeeds(ctx)
	if err != nil {
		return err
	}
	return b.seedWorkspace(ctx, orgUUID, wsUUID, seeds)
}

// syncWorkspace is syncWorkspaceAdminRole with the seeds to apply; nil reads
// them. What a seed still lacks is returned apart from what failed.
func (b *Bootstrapper) syncWorkspace(ctx context.Context, orgUUID, wsUUID string, seeds []managementv1alpha1.WorkspaceSeed) (seedErr, err error) {
	if !IsAddonWorkspace(wsUUID) {
		if seeds == nil {
			if seeds, seedErr = b.acceptedSeeds(ctx); seedErr == nil {
				seedErr = b.seedWorkspace(ctx, orgUUID, wsUUID, seeds)
			}
		} else {
			seedErr = b.seedWorkspace(ctx, orgUUID, wsUUID, seeds)
		}
	}
	return seedErr, b.syncWorkspaceRoles(ctx, orgUUID, wsUUID)
}

func (b *Bootstrapper) syncWorkspaceRoles(ctx context.Context, orgUUID, wsUUID string) error {
	if !IsAddonWorkspace(wsUUID) {
		// The add-ons' claims first: what they may do follows their exports
		// like the roles do.
		if err := b.syncAddonClaims(ctx, orgUUID, wsUUID); err != nil {
			return err
		}
	}
	rules, err := b.workspaceAdminRules(ctx, orgUUID, wsUUID)
	if err != nil {
		return err
	}
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating tenant client for %s/%s: %w", orgUUID, wsUUID, err)
	}
	if err := ensureTenantAdminRole(ctx, client, rules); err != nil {
		return err
	}
	if IsAddonWorkspace(wsUUID) {
		return nil
	}
	if err := b.syncAddonCallers(ctx, orgUUID, wsUUID); err != nil {
		return err
	}
	return b.syncWorkspaceToolsRole(ctx, orgUUID, wsUUID)
}

// ensureTenantAdminRole brings the tenant-admin ClusterRole in the workspace
// client targets to rules. Idempotent.
func ensureTenantAdminRole(ctx context.Context, client dynamic.Interface, rules []rbacv1.PolicyRule) error {
	return ensureClusterRole(ctx, client, TenantAdminRoleName, rules)
}

// ensureClusterRole brings the hub-managed ClusterRole name in the workspace
// client targets to rules. Idempotent.
func ensureClusterRole(ctx context.Context, client dynamic.Interface, name string, rules []rbacv1.PolicyRule) error {
	desired, err := toUnstructured(&rbacv1.ClusterRole{
		TypeMeta:   metav1.TypeMeta{APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "ClusterRole"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{managedByLabel: "hub"}},
		Rules:      rules,
	})
	if err != nil {
		return err
	}
	roles := client.Resource(clusterRoleGVR)
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current, err := roles.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = roles.Create(ctx, desired, metav1.CreateOptions{})
			if apierrors.IsAlreadyExists(err) {
				return apierrors.NewConflict(clusterRoleGVR.GroupResource(), name, err)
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
		return fmt.Errorf("reconciling ClusterRole %s: %w", name, err)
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

// EnsureChildWorkspaceAdmin grants rbacIdentity the tenant-admin role in the
// workspace wsUUID of organization orgUUID. Idempotent.
func (b *Bootstrapper) EnsureChildWorkspaceAdmin(ctx context.Context, orgUUID, wsUUID, rbacIdentity string) error {
	if orgUUID == "" || wsUUID == "" {
		return fmt.Errorf("EnsureChildWorkspaceAdmin: orgUUID and wsUUID are required")
	}
	if rbacIdentity == "" {
		return nil
	}
	rules, err := b.workspaceAdminRules(ctx, orgUUID, wsUUID)
	if err != nil {
		return err
	}
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating tenant client for %s/%s: %w", orgUUID, wsUUID, err)
	}
	return ensureWorkspaceAdmin(ctx, client, rules, rbacIdentity)
}

// RevokeChildWorkspaceAdmin removes rbacIdentity's tenant-admin grant in the
// workspace wsUUID of organization orgUUID. Only that user's binding is
// touched. Idempotent.
func (b *Bootstrapper) RevokeChildWorkspaceAdmin(ctx context.Context, orgUUID, wsUUID, rbacIdentity string) error {
	if orgUUID == "" || wsUUID == "" {
		return fmt.Errorf("RevokeChildWorkspaceAdmin: orgUUID and wsUUID are required")
	}
	if rbacIdentity == "" {
		return nil
	}
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating tenant client for %s/%s: %w", orgUUID, wsUUID, err)
	}
	return revokeWorkspaceAdmin(ctx, client, rbacIdentity)
}

// ensureWorkspaceAdmin brings the tenant-admin role in the workspace client
// targets to rules and creates rbacIdentity's own ClusterRoleBinding to it. Grants are additive:
// each member holds their own binding, so granting one user never disturbs
// another's access.
func ensureWorkspaceAdmin(ctx context.Context, client dynamic.Interface, rules []rbacv1.PolicyRule, rbacIdentity string) error {
	if err := ensureTenantAdminRole(ctx, client, rules); err != nil {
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
