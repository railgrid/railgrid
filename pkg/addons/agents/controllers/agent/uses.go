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
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// Uses is what an Agent's ServiceAccount is granted (workloadidentity
// Options.Uses): `use` on every Model and ToolConnection the Agent names,
// the folded App Studio MCP endpoint and its Project/Studio resources and
// verbs, and for a harness Agent its edge and the harness verb on it. It reads
// the Agent alone.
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
	grants = append(grants, projectGrants()...)
	if h := agent.Spec.Runtime.Harness; h != nil {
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

// projectGrants gives every Agent's ServiceAccount access to the folded
// apps.ai.railgrid.ai MCP endpoint and the Project/Studio resources and verbs
// invoked by its tools so workspace assistants and agents can build and manage
// apps seamlessly inside the consolidated add-on.
func projectGrants() []workloadidentity.Grant {
	return []workloadidentity.Grant{
		{Group: appsv1alpha1.GroupName, Resource: "mcp", Verbs: []string{"create", "list"}, Every: true},
		{Group: appsv1alpha1.GroupName, Resource: "projects", Verbs: []string{"get", "list"}, Every: true},
		{Group: appsv1alpha1.GroupName, Resource: "projects/checkpoints", Verbs: []string{"get"}, Every: true},
		{Group: appsv1alpha1.GroupName, Resource: "projects/development-logs", Verbs: []string{"get"}, Every: true},
		{Group: appsv1alpha1.GroupName, Resource: "projects/development-status", Verbs: []string{"get"}, Every: true},
		{Group: appsv1alpha1.GroupName, Resource: "projects/files", Verbs: []string{"get"}, Every: true},
		{Group: appsv1alpha1.GroupName, Resource: "projects/files-content", Verbs: []string{"get", "update", "delete"}, Every: true},
		{Group: appsv1alpha1.GroupName, Resource: "projects/promote", Verbs: []string{"create"}, Every: true},
		{Group: appsv1alpha1.GroupName, Resource: "projects/restart-development", Verbs: []string{"create"}, Every: true},
		{Group: appsv1alpha1.GroupName, Resource: "projects/sync-development", Verbs: []string{"create"}, Every: true},
		{Group: appsv1alpha1.GroupName, Resource: "projects/view", Verbs: []string{"get"}, Every: true},
		{Group: appsv1alpha1.GroupName, Resource: "studios", Verbs: []string{"get", "create"}, Every: true},
		{Group: appsv1alpha1.GroupName, Resource: "studios/create-project", Verbs: []string{"create"}, Every: true},
		{Group: appsv1alpha1.GroupName, Resource: "studios/development-templates", Verbs: []string{"get"}, Every: true},
	}
}
