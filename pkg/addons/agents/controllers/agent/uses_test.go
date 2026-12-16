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

package agent

import (
	"context"
	"testing"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// spec.workspacePermissions picks the one hub-kept role the Agent's
// ServiceAccount is bound to; unset is Write.
func TestUsesWorkspaceRole(t *testing.T) {
	for _, tc := range []struct {
		level agentsv1alpha1.WorkspaceAccessLevel
		want  string
	}{
		{"", workloadidentity.WorkspaceToolsRoleName},
		{agentsv1alpha1.WorkspaceAccessWrite, workloadidentity.WorkspaceToolsRoleName},
		{agentsv1alpha1.WorkspaceAccessRead, workloadidentity.WorkspaceAccessRoleName},
		{agentsv1alpha1.WorkspaceAccessNone, ""},
	} {
		agent := &agentsv1alpha1.Agent{Spec: agentsv1alpha1.AgentSpec{WorkspacePermissions: tc.level}}
		grants, err := Uses(context.Background(), nil, agent)
		if err != nil {
			t.Fatalf("%q: %v", tc.level, err)
		}
		var roles []string
		for _, g := range grants {
			if g.Role != "" {
				roles = append(roles, g.Role)
			}
		}
		switch {
		case tc.want == "" && len(roles) != 0:
			t.Errorf("%q: roles %v, want none", tc.level, roles)
		case tc.want != "" && (len(roles) != 1 || roles[0] != tc.want):
			t.Errorf("%q: roles %v, want [%s]", tc.level, roles, tc.want)
		}
	}
}
