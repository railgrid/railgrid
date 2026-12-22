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

package cli

import (
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/agentapi"
)

// A qualified name says which kind of server it is, without asking the
// workspace; one that names no server kind is refused.
func TestServerNamedQualified(t *testing.T) {
	for ref, want := range map[string]string{
		"mac/mini":     agentapi.ResourceMacOSServers,
		"macos/mini":   agentapi.ResourceMacOSServers,
		"win/mini":     agentapi.ResourceWindowsServers,
		"windows/mini": agentapi.ResourceWindowsServers,
		"linux/mini":   agentapi.ResourceLinuxServers,
		"server/mini":  agentapi.ResourceLinuxServers,
	} {
		k, name, err := serverNamed(t.Context(), nil, ref)
		if err != nil || k.resource != want || name != "mini" {
			t.Errorf("%s = %s %q %v, want %s mini", ref, k.resource, name, err, want)
		}
	}
	if _, _, err := serverNamed(t.Context(), nil, "kubernetes/prod"); err == nil {
		t.Error("a Kubernetes edge was taken for a server")
	}
	if got := verbPath(mac, "mini", "ssh"); got != "apis/edges.railgrid.ai/v1alpha1/macosservers/mini/ssh" {
		t.Errorf("a Mac's ssh verb is at %s", got)
	}
	if got := verbPath(win, "winbox", "ssh"); got != "apis/edges.railgrid.ai/v1alpha1/windowsservers/winbox/ssh" {
		t.Errorf("a Windows host's ssh verb is at %s", got)
	}
}
