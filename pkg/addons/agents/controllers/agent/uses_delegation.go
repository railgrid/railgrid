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
	"strings"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// delegationGrants lets the Agent's identity run its delegates: `create` on
// agents/run of each Agent spec.delegates names, and of no other. The add-on
// asks kcp exactly that before it starts a delegated Run (engine
// delegation.go), so the grant is the permission, and the child runs as the
// delegate's own identity, never this one's.
func delegationGrants(agent *agentsv1alpha1.Agent) []workloadidentity.Grant {
	names := agent.Spec.DelegateNames()
	if len(names) == 0 {
		return nil
	}
	return []workloadidentity.Grant{{
		Group: agentsv1alpha1.GroupName, Resource: agentsv1alpha1.RunVerbResource, Verbs: []string{"create"}, Names: names,
	}}
}

// selfConfigurationGrants is what spec.selfConfiguration gives the Agent's
// identity: `get` on its own Agent, and on agents/self-configuration of its
// own Agent one verb per scope it may change (prompt, triggers, memory).
// That subresource serves nothing: it is the permission the add-on asks kcp
// for (engine selfconfig.go) before it writes a change as itself, because
// RBAC cannot say which fields of the Agent a token may write, nor scope a
// create by name: an `update` on its own Agent would let the identity widen
// its own tools, and a harness on an edge holds a token of it. A harness
// agent's identity may also reach the add-on's own mcp resource, which is
// where its harness finds the self-configuration tools.
func selfConfigurationGrants(agent *agentsv1alpha1.Agent) []workloadidentity.Grant {
	scopes := agent.Spec.SelfConfigScopesGranted()
	if len(scopes) == 0 {
		return nil
	}
	verbs := make([]string, 0, len(scopes))
	for _, s := range scopes {
		verbs = append(verbs, strings.ToLower(s))
	}
	self := []string{agent.Name}
	grants := []workloadidentity.Grant{
		{Group: agentsv1alpha1.GroupName, Resource: "agents", Verbs: []string{"get"}, Names: self},
		{Group: agentsv1alpha1.GroupName, Resource: agentsv1alpha1.SelfConfigurationResource, Verbs: verbs, Names: self},
	}
	if agent.Spec.HarnessBacked() {
		grants = append(grants, workloadidentity.Grant{
			Group: agentsv1alpha1.GroupName, Resource: agentsv1alpha1.MCPResource, Verbs: []string{"create", "list"}, Every: true,
		})
	}
	return grants
}
