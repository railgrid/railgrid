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

// Package kcp embeds the kcp objects the hub applies at bootstrap. The
// workspace layout they build is described in pkg/kcppaths.
package kcp

import "embed"

// RootWorkspaceFS is applied to the kcp root workspace: root:railgrid.
//
//go:embed workspace-railgrid.yaml
var RootWorkspaceFS embed.FS

// RailgridWorkspaceFS is applied to root:railgrid: the tenant-fleet parent and
// the system container.
//
//go:embed workspace-tenants.yaml workspace-system.yaml
var RailgridWorkspaceFS embed.FS

// SystemWorkspaceFS is applied to root:railgrid:system: controllers (platform
// APIExports and hub coordination objects) and tenants (User, Organization and
// UserMembershipIndex objects).
//
//go:embed workspace-system-controllers.yaml workspace-system-tenants.yaml
var SystemWorkspaceFS embed.FS

// ExportsFS holds the generated APIResourceSchemas and APIExports, applied to
// root:railgrid:system:controllers.
//
//go:embed apiresourceschema-*.yaml apiexport-*.yaml
var ExportsFS embed.FS

// WorkspaceTypesFS holds the organization and workspace WorkspaceTypes,
// applied to root:railgrid after ExportsFS: the organization type carries a
// defaultAPIBinding to tenants.railgrid.ai, and kcp's WorkspaceType admission
// requires that export to exist.
//
//go:embed workspacetype-organization.yaml workspacetype-workspace.yaml
var WorkspaceTypesFS embed.FS
