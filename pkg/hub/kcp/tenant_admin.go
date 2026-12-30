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
	"strings"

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

// addonAuthorRules is what an add-on workspace adds for its members on top of
// tenantAdminRules: publishing an API, reaching the workspaces that bound it
// through the export's virtual workspace, and editing the Addon that presents
// it. The Addon itself is created by the hub and goes with the workspace, so
// neither create nor delete is granted.
//
// An add-on with a server of its own needs addonServerRules too.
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

// addonServerRules is what an add-on with a server of its own needs on top
// of addonAuthorRules. An API with verbs names where kcp forwards them: an
// EndpointSlice of the add-on's own group, a kind the add-on defines in its
// workspace. So its role may define kinds there, and write the endpoint
// slices of any group: the hub does not know an add-on's group.
//
// Every add-on workspace gets these, an organization's as well as a core
// one. Whoever writes such a slice chooses an address kcp dials. What kcp
// sends there is the caller's request and who it is from, and nothing that
// authenticates to kcp: neither the caller's token nor a credential of its
// own. The caller is one who chose to call a verb of this add-on, in a
// workspace whose admins bound it.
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

// orgAddonRules is the tenant-admin role of the workspace of an
// organization's add-on: what its authors, and the server they run, may do
// there.
func orgAddonRules() []rbacv1.PolicyRule {
	return append(append(tenantAdminRules(), addonAuthorRules()...), addonServerRules()...)
}

// coreAddonRules is the tenant-admin role of a core add-on's workspace.
func coreAddonRules() []rbacv1.PolicyRule {
	return append(orgAddonRules(), addonUsageRules()...)
}

// workspaceAdminRules is the tenant-admin role of the workspace wsUUID of
// organization orgUUID: what its members may do there. An add-on workspace
// adds the authors' rules; a team workspace adds what a member may do with
// the add-ons it has bound (addons.Member) and, as far as each allows, with
// the bindings WorkspaceSeeds put there.
func (b *Bootstrapper) workspaceAdminRules(ctx context.Context, orgUUID, wsUUID string, addons workspaceAddonRules) ([]rbacv1.PolicyRule, error) {
	if IsAddonWorkspace(wsUUID) {
		return orgAddonRules(), nil
	}
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return nil, fmt.Errorf("creating tenant client for %s/%s: %w", orgUUID, wsUUID, err)
	}
	seeded, err := b.seedBindingRules(ctx, client)
	if err != nil {
		return nil, err
	}
	return append(append(tenantAdminRules(), addons.Member...), seeded...), nil
}

// syncWorkspaceRoles brings the tenant-admin role of a workspace to
// workspaceAdminRules and, in a team workspace, the accepted claims of its
// add-on bindings (syncAddonClaims), the add-on callers' role and binding
// (syncAddonCallers), what each add-on's server may use of the others
// (syncAddonUses), and the tools, access, app-builder and admins' add-on
// roles (syncWorkspaceToolsRole) along with it: all follow the add-ons the
// workspace has bound. Idempotent; ReconcileWorkspace runs it.
func (b *Bootstrapper) syncWorkspaceRoles(ctx context.Context, orgUUID, wsUUID string) error {
	var addons workspaceAddonRules
	if !IsAddonWorkspace(wsUUID) {
		// Each add-on bound to the export its Addon names, then the add-ons'
		// claims: what they may do follows their exports like the roles do.
		if err := b.syncAddonExports(ctx, orgUUID, wsUUID); err != nil {
			return err
		}
		if err := b.syncAddonClaims(ctx, orgUUID, wsUUID); err != nil {
			return err
		}
		var err error
		if addons, err = b.workspaceAddonRules(ctx, orgUUID, wsUUID); err != nil {
			return err
		}
	}
	rules, err := b.workspaceAdminRules(ctx, orgUUID, wsUUID, addons)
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
	if err := b.syncAddonUses(ctx, orgUUID, wsUUID); err != nil {
		return err
	}
	return syncWorkspaceToolsRole(ctx, client, addons)
}

// ensureTenantAdminRole brings the tenant-admin ClusterRole in the workspace
// client targets to rules. Idempotent.
func ensureTenantAdminRole(ctx context.Context, client dynamic.Interface, rules []rbacv1.PolicyRule) error {
	return ensureClusterRole(ctx, client, TenantAdminRoleName, rules)
}

// ensureClusterRole brings the hub-managed ClusterRole name in the workspace
// client targets to rules. Idempotent.
func ensureClusterRole(ctx context.Context, client dynamic.Interface, name string, rules []rbacv1.PolicyRule) error {
	return ensureLabelledClusterRole(ctx, client, name, nil, rules)
}

// ensureLabelledClusterRole is ensureClusterRole for a role that carries
// labels besides the hub's own, which it keeps there.
func ensureLabelledClusterRole(ctx context.Context, client dynamic.Interface, name string, labels map[string]string, rules []rbacv1.PolicyRule) error {
	want := map[string]string{managedByLabel: "hub"}
	for k, v := range labels {
		want[k] = v
	}
	desired, err := toUnstructured(&rbacv1.ClusterRole{
		TypeMeta:   metav1.TypeMeta{APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "ClusterRole"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: want},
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
		next := current.DeepCopy()
		changed := false
		if !reflect.DeepEqual(current.Object["rules"], desired.Object["rules"]) {
			next.Object["rules"] = desired.Object["rules"]
			changed = true
		}
		currentLabels := next.GetLabels()
		for k, v := range labels {
			if currentLabels[k] != v {
				if currentLabels == nil {
					currentLabels = map[string]string{}
				}
				currentLabels[k] = v
				changed = true
			}
		}
		if !changed {
			return nil
		}
		next.SetLabels(currentLabels)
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

// SyncChildWorkspaceAdmins brings the per-user tenant-admin bindings in the
// workspace wsUUID of organization orgUUID to exactly rbacIdentities: each one
// gets its binding, and every other per-user binding the hub made there is
// removed. In a team workspace it brings the members' aggregated role, its
// marker and its binding to the same identities too (syncWorkspaceMembers).
// It is the membership projection's write into a workspace: whoever holds a
// binding no Membership justifies loses it here. The railgrid:tenant-admin
// role the per-user bindings name is the hub's per-workspace reconciler's
// (syncWorkspaceRoles). Idempotent.
func (b *Bootstrapper) SyncChildWorkspaceAdmins(ctx context.Context, orgUUID, wsUUID string, rbacIdentities []string) error {
	if orgUUID == "" || wsUUID == "" {
		return fmt.Errorf("SyncChildWorkspaceAdmins: orgUUID and wsUUID are required")
	}
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating tenant client for %s/%s: %w", orgUUID, wsUUID, err)
	}
	if err := syncWorkspaceAdmins(ctx, client, rbacIdentities); err != nil {
		return err
	}
	if IsAddonWorkspace(wsUUID) {
		return nil
	}
	return syncWorkspaceMembers(ctx, client, rbacIdentities)
}

// syncWorkspaceAdmins is SyncChildWorkspaceAdmins against the workspace client
// targets.
func syncWorkspaceAdmins(ctx context.Context, client dynamic.Interface, rbacIdentities []string) error {
	want := map[string]bool{}
	for _, id := range rbacIdentities {
		if id == "" {
			continue
		}
		want[userAdminCRBName(id)] = true
		if err := ensureWorkspaceAdmin(ctx, client, id); err != nil {
			return err
		}
	}
	bindings := client.Resource(clusterRoleBindingGVR)
	list, err := bindings.List(ctx, metav1.ListOptions{LabelSelector: managedByLabel + "=hub"})
	if err != nil {
		return fmt.Errorf("listing tenant-admin ClusterRoleBindings: %w", err)
	}
	for i := range list.Items {
		name := list.Items[i].GetName()
		if !strings.HasPrefix(name, userAdminCRBPrefix) || want[name] {
			continue
		}
		if err := bindings.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting tenant-admin ClusterRoleBinding %s: %w", name, err)
		}
	}
	return nil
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

// ensureWorkspaceAdmin creates rbacIdentity's own ClusterRoleBinding to the
// tenant-admin role in the workspace client targets. Grants are additive:
// each member holds their own binding, so granting one user never disturbs
// another's access.
func ensureWorkspaceAdmin(ctx context.Context, client dynamic.Interface, rbacIdentity string) error {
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
