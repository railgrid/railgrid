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

import "testing"

func TestClusterURL(t *testing.T) {
	tests := []struct {
		name    string
		base    string
		cluster string
		want    string
	}{
		{
			name:    "plain base",
			base:    "https://kcp:6443",
			cluster: "abc123",
			want:    "https://kcp:6443/clusters/abc123",
		},
		{
			name:    "base with trailing slash",
			base:    "https://kcp:6443/",
			cluster: "abc123",
			want:    "https://kcp:6443/clusters/abc123",
		},
		{
			name:    "base already has /clusters/ — replaced",
			base:    "https://kcp:6443/clusters/old",
			cluster: "new",
			want:    "https://kcp:6443/clusters/new",
		},
		{
			name:    "kcp colon-path cluster",
			base:    "https://kcp:6443",
			cluster: "root:railgrid:user-default",
			want:    "https://kcp:6443/clusters/root:railgrid:user-default",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := clusterURL(tt.base, tt.cluster)
			if got != tt.want {
				t.Errorf("clusterURL(%q, %q) = %q, want %q", tt.base, tt.cluster, got, tt.want)
			}
		})
	}
}

// The name says where a workspace sits: add-on workspaces are kept under the
// organization's add-ons parent, team workspaces directly under it.
func TestWorkspacePath(t *testing.T) {
	const team, addon = "1cd72a89-9360-4edc-a6cb-783699bf6ce3", AddonWorkspacePrefix + "1cd72a89-9360-4edc-a6cb-783699bf6ce3"
	if IsAddonWorkspace(team) || !IsAddonWorkspace(addon) {
		t.Fatalf("IsAddonWorkspace: team=%v addon=%v, want false true", IsAddonWorkspace(team), IsAddonWorkspace(addon))
	}
	for _, tc := range []struct{ ws, parent, path string }{
		{team, "root:railgrid:tenants:org", "root:railgrid:tenants:org:" + team},
		{addon, "root:railgrid:tenants:org:addons", "root:railgrid:tenants:org:addons:" + addon},
	} {
		if got := workspaceParentPath("org", tc.ws); got != tc.parent {
			t.Errorf("workspaceParentPath(%s) = %s, want %s", tc.ws, got, tc.parent)
		}
		if got := workspacePath("org", tc.ws); got != tc.path {
			t.Errorf("workspacePath(%s) = %s, want %s", tc.ws, got, tc.path)
		}
	}
}

// An add-on is an organization's own or a core one, and its name says which:
// a core add-on is the same workspace whichever organization asks.
func TestAddonPath(t *testing.T) {
	const own = AddonWorkspacePrefix + "1cd72a89-9360-4edc-a6cb-783699bf6ce3"
	for _, tc := range []struct{ org, addon, path string }{
		{"org", own, "root:railgrid:tenants:org:addons:" + own},
		{"org", "edges", "root:railgrid:system:addons:edges"},
		{"other", "edges", "root:railgrid:system:addons:edges"},
	} {
		if got := addonPath(tc.org, tc.addon); got != tc.path {
			t.Errorf("addonPath(%s, %s) = %s, want %s", tc.org, tc.addon, got, tc.path)
		}
	}
	if err := validateCoreAddons([]string{"edges", "kuery"}); err != nil {
		t.Errorf("validateCoreAddons: %v", err)
	}
	for _, name := range []string{"", "Edges", "a:b", "a.b", own} {
		if err := validateCoreAddons([]string{name}); err == nil {
			t.Errorf("validateCoreAddons accepted %q", name)
		}
	}
}
