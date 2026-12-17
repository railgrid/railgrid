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

package engine

import (
	"net/url"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/skills"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

// HarnessSelfMCPName is how a harness addresses its agent's
// self-configuration server: Claude Code shows its tools as
// mcp__agent__<tool>, as v1 did. The runner refuses "railgrid", its own.
const HarnessSelfMCPName = "agent"

// HarnessSelfMCPURL is the add-on's mcp resource in cluster, through kcp at
// hub, naming the turn the harness runs: where a harness agent configures
// itself (virtual-workspaces/mcpserver selfconfig.go).
func HarnessSelfMCPURL(hub, cluster, turnID string) string {
	return hub + "/clusters/" + url.PathEscape(cluster) + "/apis/" + agentsv1alpha1.GroupName + "/" + agentsv1alpha1.Version + "/" +
		agentsv1alpha1.MCPResource + "?turn=" + url.QueryEscape(turnID)
}

// harnessSelfMCP is the MCP server a harness turn of a self-configuring
// Agent is given: the add-on's mcp resource, with a token of the Agent's
// own ServiceAccount. None without self-configuration, or without kcp's
// public address to give a machine elsewhere.
func (a *Adapter) harnessSelfMCP(tp *TurnPlan, cluster string, turn assistant.Turn, token string) []runner.MCPServer {
	if a.hubURL == "" || token == "" || !tp.Agent.Spec.SelfConfigEnabled() {
		return nil
	}
	return []runner.MCPServer{{Name: HarnessSelfMCPName, URL: HarnessSelfMCPURL(a.hubURL, cluster, turn.ID), Token: token}}
}

// HarnessWorkspaceMCPName is how a harness addresses the workspace's MCP
// endpoint. The runner refuses "railgrid", its own.
const HarnessWorkspaceMCPName = "workspace"

// HarnessWorkspaceMCPURL is the workspace's MCP endpoint through kcp at hub
// (the hub's /services/mcp virtual workspace).
func HarnessWorkspaceMCPURL(hub, cluster string) string {
	return hub + "/services/mcp/clusters/" + url.PathEscape(cluster) + "/mcp"
}

// harnessWorkspaceMCP is the workspace's MCP endpoint, given to a harness
// turn of an Agent that reaches into its workspace, with a token of the
// Agent's own ServiceAccount. It is how a harness finds the workspace's
// skills: skills_search and skills_read are the only tools of it the harness
// may call without asking. The bound add-ons' tools are on the endpoint too,
// as kcp lets that ServiceAccount call them, and each call of one goes
// through the harness's permission prompts like any other tool; a harness
// that cannot ask per tool is not given the endpoint (runner.MCPServer).
// None for an Agent with no workspace access, or without kcp's public
// address to give a machine elsewhere.
func (a *Adapter) harnessWorkspaceMCP(tp *TurnPlan, cluster, token string) []runner.MCPServer {
	if a.hubURL == "" || token == "" || tp.Agent.Spec.EffectiveWorkspaceAccess() == agentsv1alpha1.WorkspaceAccessNone {
		return nil
	}
	return []runner.MCPServer{{
		Name: HarnessWorkspaceMCPName, URL: HarnessWorkspaceMCPURL(a.hubURL, cluster), Token: token,
		AllowedTools: []string{skills.SearchToolName, skills.ReadToolName},
	}}
}
