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

import "strings"

// The railgrid kcp workspace topology:
//
//	root:railgrid
//	  tenants:<org>          organization workspaces (hub-mediated)
//	    <ws>                 team workspaces, where tenant work lives
//	    addons               parent of the organization's add-on workspaces
//	                         (hub-mediated, created with the first add-on)
//	      addon-<id>         add-on workspaces: an add-on's APIExport and Addon
//	  system
//	    addons               parent of the core add-on workspaces
//	      <name>             a core add-on's workspace: one APIExport and Addon,
//	                         offered to the workspaces of every organization
//	    controllers          platform APIExports + APIResourceSchemas, and the
//	                         hub's own coordination objects
//	    tenants              User / Organization / UserMembershipIndex objects
//	    management           SystemWorkspace / WorkspaceSeed objects, and the
//	                         kubeconfig Secrets of the platform services
//	    services             parent of the platform services' workspaces
//	      <name>             a platform service's workspace (a SystemWorkspace):
//	                         its APIExports and configuration
//
// `tenants` holds the tenant workspaces, `system:tenants` the objects that
// describe them.
const (
	// rootPath is the railgrid root workspace.
	rootPath = "root:railgrid"
	// tenantsParentPath is the parent of the per-organization workspaces.
	tenantsParentPath = rootPath + ":tenants"
	// systemPath groups the platform-internal workspaces.
	systemPath = rootPath + ":system"
	// systemControllersPath holds the platform APIExports and
	// APIResourceSchemas. Every consumer binds the exports from here.
	systemControllersPath = systemPath + ":controllers"
	// systemTenantsPath holds the User / Organization / UserMembershipIndex
	// objects. Not the tenant workspaces themselves.
	systemTenantsPath = systemPath + ":tenants"

	// systemManagementPath holds what the platform's managers write: the
	// SystemWorkspace and WorkspaceSeed objects.
	systemManagementPath = systemPath + ":management"
	// systemServicesPath is the parent of the workspaces of the platform
	// services that are not add-ons, one per SystemWorkspace.
	systemServicesPath = systemPath + ":services"

	// systemAddonsPath is the parent of the core add-on workspaces: the
	// add-ons the platform itself runs, once, for every organization.
	systemAddonsPath = systemPath + ":" + addonsWorkspaceName

	// HubSystemNamespace is the namespace in system:controllers that holds
	// the hub's cross-replica coordination state: the controller
	// leader-election Lease. No tenant or user identity is ever granted
	// access to system:controllers.
	HubSystemNamespace = "railgrid-hub"
)

// orgPath returns the workspace path of an organization:
// root:railgrid:tenants:<org>.
func orgPath(orgUUID string) string { return tenantsParentPath + ":" + orgUUID }

// addonsWorkspaceName is the workspace that holds add-on workspaces: a child
// of an organization for its own add-ons, of system for the core ones.
const addonsWorkspaceName = "addons"

// AddonWorkspacePrefix starts the name of every add-on workspace of an
// organization, and of no team workspace (those are bare UUIDs) and no core
// add-on. The name alone therefore says which kind a workspace is and where
// it sits, without asking kcp.
const AddonWorkspacePrefix = "addon-"

// IsAddonWorkspace reports whether name names an add-on workspace of an
// organization.
func IsAddonWorkspace(name string) bool { return strings.HasPrefix(name, AddonWorkspacePrefix) }

// addonPath returns the path of the workspace of the add-on an organization
// knows as addon: its own add-on workspace of that name, or else the core
// add-on of that name, which is the same workspace for every organization.
func addonPath(orgUUID, addon string) string {
	if IsAddonWorkspace(addon) {
		return workspacePath(orgUUID, addon)
	}
	return CoreAddonPath(addon)
}

// SystemServicePath returns the path of the workspace of the platform service
// name: the one a SystemWorkspace of that name provisions.
func SystemServicePath(name string) string { return systemServicesPath + ":" + name }

// CoreAddonPath returns the path of the workspace of the core add-on addon.
func CoreAddonPath(addon string) string { return systemAddonsPath + ":" + addon }

// workspaceParentPath returns the path of the workspace that holds the kcp
// Workspace object of an organization's workspace: the organization for a
// team workspace, its add-ons parent for an add-on workspace.
func workspaceParentPath(orgUUID, wsUUID string) string {
	if IsAddonWorkspace(wsUUID) {
		return orgPath(orgUUID) + ":" + addonsWorkspaceName
	}
	return orgPath(orgUUID)
}

// workspacePath returns the path of a workspace within an organization:
// root:railgrid:tenants:<org>:<ws> for a team workspace,
// root:railgrid:tenants:<org>:addons:<ws> for an add-on workspace.
func workspacePath(orgUUID, wsUUID string) string {
	return workspaceParentPath(orgUUID, wsUUID) + ":" + wsUUID
}

// clusterURL returns base with a /clusters/<cluster> suffix: the address of
// one kcp logical cluster or workspace path. If base already contains a
// /clusters/ path it is replaced.
func clusterURL(base, cluster string) string {
	return clusterURLBase(base) + "/clusters/" + cluster
}

// clusterURLBase returns base without its /clusters/<cluster> path, if any.
func clusterURLBase(base string) string {
	base = strings.TrimSuffix(base, "/")
	if idx := strings.Index(base, "/clusters/"); idx != -1 {
		base = base[:idx]
	}
	return base
}
