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
	"context"
	"errors"
	"fmt"
	"net/url"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/skills"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

// A harness turn reaches its workspace through the add-on.
//
// A harness brings its own tools and is offered none of a model turn's, so
// what a model turn has of the workspace (the tools of the add-ons bound
// there, and the workspace's skills) reaches a harness as one MCP server: the
// add-on's own mcp resource, its URL naming the turn and asking for the
// workspace's tools (virtual-workspaces/mcpserver gateway.go). The add-on
// serves that turn the tools HarnessWorkspaceTools opens, which are the ones
// a model turn of the same Agent would be given, under the same names, called
// with the same identity, and held to the same approval posture
// (spec.autonomy, the grant's requireApproval).
//
// The gate is the add-on's, not the harness's: the server is one that gates
// its own calls (runner.MCPServer with no AllowedTools), so every harness may
// be given it, one that cannot ask before an MCP tool call and an unattended
// one with nobody to ask included.

const (
	// HarnessWorkspaceMCPName is how a harness addresses its workspace's
	// tools. Not "workspace": Claude Code keeps that name for itself and
	// leaves such a server out of a launch without an error. The runner
	// refuses "railgrid", its own.
	HarnessWorkspaceMCPName = "platform"
	// HarnessToolsParam is the query parameter that says which tools of the
	// add-on's mcp resource a harness asks for, and HarnessToolsWorkspace the
	// value that asks for its workspace's.
	HarnessToolsParam     = "tools"
	HarnessToolsWorkspace = "workspace"
	// HarnessTurnParam names the turn a harness runs.
	HarnessTurnParam = "turn"
	// HarnessTurnProofParam carries the per-turn HMAC proof authenticating
	// ?turn=<turnID> on the agents MCP gateway and self-configuration endpoint.
	HarnessTurnProofParam = "turnProof"
	// HarnessTurnProofHeader is the HTTP header alternative for the per-turn
	// HMAC proof (used by direct HTTP callers).
	HarnessTurnProofHeader = "X-Railgrid-Turn-Proof"
)

// ErrNoHarnessWorkspace is a turn that is given no tools of its workspace.
var ErrNoHarnessWorkspace = errors.New("the turn reaches no tools of its workspace")

// HarnessWorkspaceMCPURL is where the harness of turnID finds its
// workspace's tools: the add-on's mcp resource in cluster, through kcp at hub.
func HarnessWorkspaceMCPURL(hub, cluster, turnID string) string {
	return HarnessWorkspaceMCPURLWithProof(hub, cluster, turnID, "")
}

// HarnessWorkspaceMCPURLWithProof is HarnessWorkspaceMCPURL with an optional
// per-turn HMAC proof query parameter attached when proof is non-empty.
func HarnessWorkspaceMCPURLWithProof(hub, cluster, turnID, proof string) string {
	query := url.Values{HarnessToolsParam: {HarnessToolsWorkspace}, HarnessTurnParam: {turnID}}
	if proof != "" {
		query.Set(HarnessTurnProofParam, proof)
	}
	return hub + "/clusters/" + url.PathEscape(cluster) + "/apis/" + agentsv1alpha1.GroupName + "/" + agentsv1alpha1.Version + "/" +
		agentsv1alpha1.MCPResource + "?" + query.Encode()
}

// harnessWorkspaceMCP is the workspace's tools as an MCP server, given to a
// harness turn of an Agent that reaches into its workspace, with a token of
// the Agent's own ServiceAccount. None for an Agent with no workspace access,
// or without kcp's public address to give a machine elsewhere.
func (a *Adapter) harnessWorkspaceMCP(tp *TurnPlan, cluster string, turn assistant.Turn, token string) []runner.MCPServer {
	if a.hubURL == "" || token == "" || a.addons == nil || tp.Agent.Spec.EffectiveWorkspaceAccess() == agentsv1alpha1.WorkspaceAccessNone {
		return nil
	}
	proof := ComputeGatewayTurnProof(a.signingKey, cluster, string(tp.Agent.UID), turn.ID)
	if proof == "" {
		return nil
	}
	return []runner.MCPServer{{Name: HarnessWorkspaceMCPName, URL: HarnessWorkspaceMCPURLWithProof(a.hubURL, cluster, turn.ID, proof), Token: token}}
}

// harnessWorkspacePrompt tells a harness what the server is: it has no other
// way to know its tools act on the platform it runs for.
func harnessWorkspacePrompt(includeUI, includeApps bool) string {
	toolsDesc := "Its tools are those of the add-ons bound in the workspace, each named <add-on>__<tool>, and skills_search and skills_read (which find and load the workspace's skills). "
	if includeUI {
		toolsDesc = "Its tools are those of the add-ons bound in the workspace, each named <add-on>__<tool>, skills_search and skills_read (which find and load the workspace's skills), render_ui and read_ui (which render and inspect interactive HTML widgets and prototype mocks in Railgrid's Workbench or inline in chat), and update_focus (live single-line turn status indicator). "
	}
	prompt := "You are connected to the railgrid workspace this agent belongs to, as the MCP server \"" + HarnessWorkspaceMCPName + "\". " +
		toolsDesc +
		"They act as this agent, with what its identity is allowed. A call the agent's autonomy holds for a person is refused with a message saying so: do not retry it, say what you wanted to do."
	if includeUI {
		prompt += "\n\nLive Status Updates (`update_focus`): Tool calls are collapsed by default in the Railgrid chat UI, so the user only sees a single status line beneath the turn timer. " +
			"On any multi-step task (2+ tool calls or any inspection, debugging, or editing workflow), ALWAYS call `update_focus` on MCP server \"" + HarnessWorkspaceMCPName + "\" with `{\"focus\": \"<3-8 word present-participle phrase>\"}` (for example, `{\"focus\": \"Inspecting auth token refresh flow\"}` or `{\"focus\": \"Running unit tests to verify fix\"}`) in parallel with your first tool call—you do not need to read its schema file first—and call it again whenever you transition to a distinct new phase. " +
			"Skip it only for trivial replies that need no tool calls."
	}
	if includeApps {
		prompt += "\n\nRailgrid is the target platform for building, previewing, and deploying end-to-end applications and add-ons in this workspace. " +
			"When the user asks to build, modify, preview, or deploy an app, web app, website, service, or Railgrid add-on, create and manage it as a Railgrid Project using the \"" + HarnessWorkspaceMCPName + "\" MCP server's `apps__*` tools (`apps__list_templates`, `apps__create_project`, `apps__write_file`, `apps__edit_file`, `apps__sync_development`, `apps__promote_project`, etc.) rather than only writing standalone files in your local scratch directory. " +
			"You may still use the local working directory as scratch space for temporary helpers or checks. " +
			"Multiple Projects may share one repository via a `SourceWorkspace` (each Project owning a non-overlapping `path`, optionally sharing `includePaths` and a `workflowFile`). " +
			"You can read and list files repo-wide (pass `scope: \"workspace\"` when listing outside the current Project's closure), but writes targeting a Project are scoped to its `path`, shared `includePaths`, and `workflowFile`. " +
			"To modify files inside a sibling Project's owned `path`, call the `apps__*` write/edit tools explicitly with that sibling Project's name (`project: \"<sibling>\"`); if a write returns `OwnedBySiblingProject`, retry against the named `ownerProject`. " +
			"When creating a new Project inside an existing repository or monorepo, pass `existingRepositoryRef`, `branch`, `path`, and `includePaths` on `apps__create_project`. " +
			"Load the `build-app` (or `build-addon`) skill via `skills_search`/`skills_read` (or `apps__read_guide`) before creating or modifying a project."
	}
	return prompt
}

// HarnessWorkspaceTools opens what a harness turn of scope's Agent reaches
// of its workspace: the workspace's skills, and the tools of the add-ons
// bound there, found and called as the Agent. The Approver is the Agent's
// posture over them, as a model turn's is. The caller closes the Set.
//
// A source that does not open is left out and named in the Set's
// instructions, as a model turn's transcript would.
func (a *Adapter) HarnessWorkspaceTools(ctx context.Context, scope assistant.Scope, turn assistant.Turn) (tools.Set, tools.Approver, error) {
	if a.addons == nil {
		return tools.Set{}, nil, fmt.Errorf("%w: this add-on reaches no other add-on", ErrNoHarnessWorkspace)
	}
	session, err := a.store.GetSession(ctx, scope, assistant.Viewer{System: true}, turn.SessionID)
	if err != nil {
		return tools.Set{}, nil, fmt.Errorf("the turn's session: %w", err)
	}
	tp, err := a.hooks.PrepareTurn(ctx, scope, session, turn)
	if err != nil {
		return tools.Set{}, nil, err
	}
	if tp.Runtime != agentsv1alpha1.RuntimeHarness {
		return tools.Set{}, nil, fmt.Errorf("%w: agent %s does not run on a harness", ErrNoHarnessWorkspace, tp.Agent.Name)
	}
	if tp.Agent.Spec.EffectiveWorkspaceAccess() == agentsv1alpha1.WorkspaceAccessNone {
		return tools.Set{}, nil, fmt.Errorf("%w: agent %s has workspacePermissions None", ErrNoHarnessWorkspace, tp.Agent.Name)
	}
	token := func(ctx context.Context) (string, error) {
		t, _, err := tp.Token(ctx)
		return t, err
	}
	skillReader := tp.Workspace
	if a.hooks.DirectSharedSkills {
		if skillReader, err = skills.WithDirectSharedSkills(tp.Workspace, tp.Config); err != nil {
			return tools.Set{}, nil, err
		}
	}
	agentSA := agentServiceAccount(tp.Agent)
	sources := []tools.Source{
		agentSkillsSource{
			reader: skillReader, addons: a.addons, cluster: scope.Cluster, token: token, agentSA: agentSA,
			pinned: tp.Skills, agentTags: tp.SkillTags,
		},
	}
	if chat(turn.Trigger) {
		tc := assistantengine.TurnContext{Session: session, Turn: turn}
		sources = append(sources, a.generativeUITools(tc), a.focusTools(tc))
	} else if subagentAllowsParentUI(session.Settings) {
		tc := assistantengine.TurnContext{Session: session, Turn: turn}
		sources = append(sources, a.readUITools(tc))
	}
	var skipGroups []string
	if HasEdgeWorkspace(session) {
		skipGroups = append(skipGroups, appsv1alpha1.GroupName)
	}
	turnAuth := turnAssertionParams{
		signer:       a.turnSigner,
		agentSA:      agentSA,
		turn:         turn,
		visibility:   session.Visibility,
		visibilityFn: a.sessionVisibilityLookup(scope, turn.SessionID),
		background:   tp.Background,
	}
	sources = append(sources, a.addons.sourcesWithTurn(ctx, scope.Cluster, true, tp.Background, token, a.signingKey, scope.OwnerUID, turn.ID, turnAuth, nil, false, nil, skipGroups...)...)

	info := tools.TurnInfo{Scope: scope, SessionID: turn.SessionID, TurnID: turn.ID, Actor: turn.Actor}
	claimed := map[string]bool{}
	var out tools.Set
	var closers []func() error
	for _, src := range sources {
		set, err := unique(src, claimed).Open(ctx, info)
		if err != nil {
			out.Instructions = append(out.Instructions, "Some of the workspace's tools are missing from this turn: "+err.Error())
			continue
		}
		out.Tools = append(out.Tools, set.Tools...)
		if _, isSkills := src.(agentSkillsSource); !isSkills {
			// Skill instructions are already injected into the harness system prompt by harnessPlan.
			out.Instructions = append(out.Instructions, set.Instructions...)
		}
		if set.Close != nil {
			closers = append(closers, set.Close)
		}
	}
	out.Close = func() error {
		var errs []error
		for _, c := range closers {
			errs = append(errs, c())
		}
		return errors.Join(errs...)
	}
	approver := Approver(tp.Autonomy, tp.RequireApproval)
	return out, approver, nil
}
