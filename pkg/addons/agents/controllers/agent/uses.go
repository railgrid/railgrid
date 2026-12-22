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
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// Uses is what an Agent's ServiceAccount is granted (workloadidentity
// Options.Uses): `use` on every Model and ToolConnection the Agent names,
// `FindAddons`, the workspace role spec.workspacePermissions asks for
// (`railgrid:workspace-tools` for Write, the default: every verb of the bound
// add-ons; `railgrid:workspace-access` for Read: reading them and calling
// their `mcp` endpoints), its harness edge, delegates, and opt-in
// self-configuration. It reads the Agent alone. Anything else (any add-on
// access when spec.workspacePermissions is None) stays a person's grant written
// with the user's own credentials (per pkg/addons/sdk/workloadidentity).
func Uses(_ context.Context, _ client.Reader, owner workloadidentity.Owner) ([]workloadidentity.Grant, error) {
	agent, ok := owner.(*agentsv1alpha1.Agent)
	if !ok {
		return nil, fmt.Errorf("%T is not an Agent", owner)
	}
	grants := []workloadidentity.Grant{
		{Group: modelsResource.Group, Resource: modelsResource.Resource, Verbs: []string{"use"}, Names: agent.Spec.Models()},
		{Group: toolConnectionsResource.Group, Resource: toolConnectionsResource.Resource, Verbs: []string{"use"}, Names: agent.Spec.ToolConnections()},
		// A turn offers the tools of the add-ons bound in the workspace.
		workloadidentity.FindAddons,
	}
	// The workspace and its add-ons' tools: a hub-kept role, bound, so a
	// newly bound add-on is reached with nothing done here.
	switch agent.Spec.EffectiveWorkspaceAccess() {
	case agentsv1alpha1.WorkspaceAccessWrite:
		grants = append(grants, workloadidentity.WorkspaceTools)
	case agentsv1alpha1.WorkspaceAccessRead:
		grants = append(grants, workloadidentity.WorkspaceAccess)
	}
	if h := agent.Spec.Runtime.Harness; h != nil {
		if p := agent.Spec.HarnessProvider(); p != "" {
			grants = append(grants, workloadidentity.Grant{
				Group:    modelProvidersResource.Group,
				Resource: modelProvidersResource.Resource,
				Verbs:    []string{"use"},
				Names:    []string{p},
			})
		}
		if kind, ok := harnessEdges[h.EdgeRef.Kind]; ok {
			// The turn reaches the edge as the Agent: a verb is answered
			// only to a caller who may read the object it is on.
			edge := []string{h.EdgeRef.Name}
			grants = append(grants,
				workloadidentity.Grant{Group: kind.gvk.Group, Resource: kind.resource, Verbs: []string{"get"}, Names: edge},
				workloadidentity.Grant{Group: kind.gvk.Group, Resource: kind.resource + "/harness", Verbs: []string{"get", "create", "update"}, Names: edge},
			)
		}
	}
	grants = append(grants, delegationGrants(agent)...)
	grants = append(grants, selfConfigurationGrants(agent)...)
	return grants, nil
}
