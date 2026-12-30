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
	"k8s.io/client-go/rest"
)

// The roles the hub keeps in a team workspace (tenant-admin, workspace-tools,
// workspace-access, app-builder, workspace-admin-addons, addon-callers)
// follow the add-ons it has bound: each bound export's resources become
// rules, for members or, of an export that narrows what members get
// (install.MemberRulesAnnotation), for its admins alone (memberaccess.go). So do the claims each add-on binding accepts: they
// are the export's (syncAddonClaims), and so does the export a binding
// references: the one its Addon names (syncAddonExports). They are written
// per workspace by ReconcileWorkspace (hubbinding.go), which
// pkg/hub/controllers/addonroles runs whenever an APIBinding of the workspace
// changes, whenever an APIExport changes in the workspace of an add-on it
// binds (core or the organization's own), and once for every workspace when
// a hub starts leading.

// CoreAddonConfigs returns a rest.Config for the workspace of every core
// add-on, by add-on name: where each one's APIExport lives.
func (b *Bootstrapper) CoreAddonConfigs() map[string]*rest.Config {
	out := make(map[string]*rest.Config, len(b.coreAddons))
	for _, name := range b.coreAddons {
		out[name] = configForPath(b.config, addonPath("", name))
	}
	return out
}
