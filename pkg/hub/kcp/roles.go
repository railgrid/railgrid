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
	"errors"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
)

// The roles the hub keeps in a team workspace (tenant-admin, workspace-tools)
// follow the add-ons it has bound: each bound export's resources become
// rules. So do the claims each add-on binding accepts: they are the export's
// (syncAddonClaims). Bind and unbind write them; pkg/hub/controllers/addonroles
// writes them again when a core add-on's export changes and when a hub
// starts, so an export that grows a resource (an upgrade adding a verb, or
// the add-on's MCP endpoint) or a claim reaches the workspaces that bound it.

// SyncWorkspaceRoles brings the hub-managed roles of the team workspace
// wsUUID of organization orgUUID to the add-ons it has bound. Idempotent.
func (b *Bootstrapper) SyncWorkspaceRoles(ctx context.Context, orgUUID, wsUUID string) error {
	return b.syncWorkspaceAdminRole(ctx, orgUUID, wsUUID)
}

// SyncAllWorkspaceRoles does SyncWorkspaceRoles for every team workspace of
// every organization, applying the WorkspaceSeeds as they are now, and
// brings the authors' role of every add-on workspace to what it is now. A
// workspace that fails, or that a seed is not all there in yet, is reported
// and the rest are still synced.
func (b *Bootstrapper) SyncAllWorkspaceRoles(ctx context.Context) error {
	seeds, err := b.acceptedSeeds(ctx)
	if err != nil {
		return err
	}
	if seeds == nil {
		// Not nil: nil asks syncWorkspace to read them again.
		seeds = []managementv1alpha1.WorkspaceSeed{}
	}
	tenants, err := dynamic.NewForConfig(configForPath(b.config, tenantsParentPath))
	if err != nil {
		return fmt.Errorf("creating tenants client: %w", err)
	}
	orgs, err := tenants.Resource(workspaceGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing organization workspaces: %w", err)
	}
	var errs []error
	synced := 0
	for i := range orgs.Items {
		org := orgs.Items[i].GetName()
		if orgs.Items[i].GetDeletionTimestamp() != nil {
			continue
		}
		workspaces, err := b.ListChildWorkspaces(ctx, org)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, ws := range workspaces {
			// An add-on workspace has a role of the hub's too, the authors',
			// and a hub that grants them less than the one before it has to
			// say so in the workspaces that are already there.
			seedErr, err := b.syncWorkspace(ctx, org, ws, seeds)
			if err = errors.Join(err, seedErr); err != nil {
				errs = append(errs, fmt.Errorf("workspace %s/%s: %w", org, ws, err))
				continue
			}
			synced++
		}
	}
	klog.FromContext(ctx).V(2).Info("Workspace roles synced", "workspaces", synced, "failed", len(errs))
	return errors.Join(errs...)
}

// CoreAddonConfigs returns a rest.Config for the workspace of every core
// add-on, by add-on name: where each one's APIExport lives.
func (b *Bootstrapper) CoreAddonConfigs() map[string]*rest.Config {
	out := make(map[string]*rest.Config, len(b.coreAddons))
	for _, name := range b.coreAddons {
		out[name] = configForPath(b.config, addonPath("", name))
	}
	return out
}
