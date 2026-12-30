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
	"fmt"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/client-go/dynamic"
)

// WorkspaceAdminRoleName is the ClusterRole, and its ClusterRoleBinding, the
// hub keeps in every team workspace for its admins alone: the workspace's
// own admins and the organization's. The tenant-admin role every member
// holds is the same for an admin and a member, so what only an admin may do
// in kcp is granted here.
//
// It grants AddonRequests: asking the hub for an add-on whose server runs in
// the workspace. The add-on's server gets the authors' role in the add-on
// workspace and the add-on is offered to the whole organization, which is
// an admin's decision, as asking for one through the extensions API is.
//
// What admins alone hold of the add-ons bound in the workspace is
// WorkspaceAdminAddonsRoleName, bound to the same identities.
const WorkspaceAdminRoleName = "railgrid:workspace-admin"

func workspaceAdminOnlyRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		{APIGroups: []string{"extensions.railgrid.ai"}, Resources: []string{"addonrequests"},
			Verbs: []string{"get", "list", "watch", "create", "update", "patch", "delete", "deletecollection"}},
		{APIGroups: []string{"extensions.railgrid.ai"}, Resources: []string{"addonrequests/status"}, Verbs: []string{"get"}},
	}
}

// SyncChildWorkspaceOwners brings WorkspaceAdminRoleName and its binding,
// and the binding of WorkspaceAdminAddonsRoleName, in the team workspace
// wsUUID of organization orgUUID to rbacIdentities: the workspace's admins. An add-on workspace has none of it. Idempotent; an
// identity that is no admin any more leaves the binding on the next sync.
func (b *Bootstrapper) SyncChildWorkspaceOwners(ctx context.Context, orgUUID, wsUUID string, rbacIdentities []string) error {
	if orgUUID == "" || wsUUID == "" {
		return fmt.Errorf("SyncChildWorkspaceOwners: orgUUID and wsUUID are required")
	}
	if IsAddonWorkspace(wsUUID) {
		return nil
	}
	client, err := dynamic.NewForConfig(b.ChildWorkspaceConfig(orgUUID, wsUUID))
	if err != nil {
		return fmt.Errorf("creating tenant client for %s/%s: %w", orgUUID, wsUUID, err)
	}
	return syncWorkspaceOwners(ctx, client, rbacIdentities)
}

func syncWorkspaceOwners(ctx context.Context, client dynamic.Interface, rbacIdentities []string) error {
	subjects := userSubjects(rbacIdentities)
	if err := ensureClusterRole(ctx, client, WorkspaceAdminRoleName, workspaceAdminOnlyRules()); err != nil {
		return err
	}
	if err := ensureClusterRoleBinding(ctx, client, WorkspaceAdminRoleName, WorkspaceAdminRoleName, subjects); err != nil {
		return err
	}
	// What the admins alone hold of the add-ons that narrow what members get.
	// The role follows the bound add-ons and is the per-workspace
	// reconciler's (syncWorkspaceToolsRole); its binding follows the admins.
	return ensureClusterRoleBinding(ctx, client, WorkspaceAdminAddonsRoleName, WorkspaceAdminAddonsRoleName, subjects)
}

// WorkspaceOfCluster names the workspace of an organization whose logical
// cluster is cluster: its organization and its name. ok is false for a
// cluster that is no workspace of an organization, or that is gone.
func (b *Bootstrapper) WorkspaceOfCluster(ctx context.Context, cluster string) (orgUUID, wsUUID string, ok bool, err error) {
	client, err := dynamic.NewForConfig(configForPath(b.config, cluster))
	if err != nil {
		return "", "", false, fmt.Errorf("creating cluster client for %s: %w", cluster, err)
	}
	path, gone, err := resolveClusterPath(ctx, client, cluster)
	if err != nil || gone {
		return "", "", false, err
	}
	orgUUID, wsUUID, ok = splitWorkspacePath(path)
	return orgUUID, wsUUID, ok, nil
}
