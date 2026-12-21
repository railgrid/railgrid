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
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/client"
)

// harnessPermissionMode maps an Agent's autonomy posture to the runner
// permission mode requested for a conversational harness turn.
func harnessPermissionMode(autonomy string) string {
	switch autonomy {
	case agentsv1alpha1.AutonomyAuto:
		return runner.PermissionModeBypass
	case agentsv1alpha1.AutonomySuggest:
		return runner.PermissionModeDefault
	default:
		return runner.PermissionModeAcceptEdits
	}
}

// harnessPlan is a turn of a Harness agent: it runs on the coding harness of
// the agent's server, a LinuxServer or a MacOSServer, logged in with the
// agent's Model (a claude-code, codex, or antigravity credential), and reaches the edge as
// the Agent: with a token of its ServiceAccount, which needs get on the edge
// and get, create and update on its harness verb. The harness owns its tools, so the plan
// offers none and gates none: tp.Autonomy requests the turn's permission mode
// (capped by the edge's spec.harness.permissionMode ceiling), and prompts that
// remain park the turn as approvals.
func (a *Adapter) harnessPlan(ctx context.Context, ws tools.Workspace, tp *TurnPlan, tc assistantengine.TurnContext) (assistantengine.Plan, error) {
	turn := tc.Turn
	h := tp.Harness
	if a.runtimes[harness.Name] == nil || a.addons == nil || h == nil {
		return assistantengine.Plan{}, ErrHarnessUnavailable
	}
	model, effort := tp.Model, ""
	if override := strings.TrimSpace(tc.Session.Model); override != "" && override != model && chat(tc.Turn.Trigger) && !tp.Background {
		if slices.Contains(tp.Agent.Spec.Models(), override) {
			if err := ws.Use(ctx, tools.Models, override); err != nil {
				return assistantengine.Plan{}, err
			}
			model = override
		}
	}
	if chat(tc.Turn.Trigger) {
		if sessionEffort := sessionReasoningEffort(tc.Session.Settings, model); sessionEffort != "" {
			effort = sessionEffort
		}
	}
	var repositoryRun *agentsv1alpha1.Run
	if name, ok := RunOf(turn); ok {
		var run agentsv1alpha1.Run
		err := tp.Workspace.Get(ctx, types.NamespacedName{Name: name}, &run)
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			return assistantengine.Plan{}, fmt.Errorf("reading run %s: %w", name, err)
		default:
			if run.Spec.Repository != nil {
				repositoryRun = &run
			}
			if s := run.Spec.HarnessSettings; s != nil {
				if m := s.Model; m != "" && m != model {
					if err := ws.Use(ctx, tools.Models, m); err != nil {
						return assistantengine.Plan{}, err
					}
					model = m
				}
				if e := s.ReasoningEffort; e != "" {
					effort = e
				}
			}
		}
	}
	token, _, err := tp.Token(ctx)
	if err != nil {
		return assistantengine.Plan{}, fmt.Errorf("minting the agent's token: %w", err)
	}
	cluster := ws.Cluster
	config := harness.Config{
		REST:            a.addons.workspace(cluster, token),
		Edge:            client.EdgeRef{Cluster: cluster, Kind: h.EdgeRef.Kind, Edge: h.EdgeRef.Name},
		ReasoningEffort: effort,
		Workspace:       harness.Workspace(h.Workspace),
	}
	var folderWorkspacePrompt string
	if repositoryRun == nil {
		if ew, ok := EdgeWorkspaceFromSettings(tc.Session.Settings); ok {
			if ew.ReuseWorkspaceKey != "" {
				if err := a.verifyReuseWorkspaceAccess(ctx, tc.Session.Scope, assistant.Viewer{User: turn.Actor}, tc.Session, ew.ReuseWorkspaceKey); err != nil {
					return assistantengine.Plan{}, err
				}
			}
			fwReq, fwPrompt, fwErr := resolveEdgeFolderWorkspace(ctx, tp.Workspace, h.EdgeRef, ew)
			if fwErr != nil {
				return assistantengine.Plan{}, fwErr
			}
			config.FolderWorkspace = fwReq
			folderWorkspacePrompt = fwPrompt
		}
	}
	if ref := h.GitHubConnectionRef; ref != nil {
		resolved, err := ws.ResolveConnection(ctx, ref.Name, aiv1alpha1.ToolConnectionGitHub, turn.Actor)
		if err != nil {
			return assistantengine.Plan{}, err
		}
		credential := resolved.Token
		config.Environment = []runner.EnvironmentVariable{{Name: "GH_TOKEN", Value: credential}, {Name: "GITHUB_TOKEN", Value: credential}}
	}
	// Self-configuration reaches a harness over MCP (harness_selfconfig.go).
	config.MCPServers = append(config.MCPServers, a.harnessSelfMCP(tp, cluster, turn, token)...)
	// The workspace's add-on tools and its skills reach a harness over MCP
	// too (harness_workspace.go).
	system := append(systemPrompt(tp, turn.Trigger), a.sideQuestionSystemPrompts(ctx, tc)...)
	if folderWorkspacePrompt != "" {
		system = append(system, folderWorkspacePrompt)
	}
	wsServers := a.harnessWorkspaceMCP(tp, cluster, turn, token)
	hasWorkspaceMCP := len(wsServers) > 0
	if hasWorkspaceMCP {
		config.MCPServers = append(config.MCPServers, wsServers...)
		var skipGroups []string
		hasLocalWorkspace := HasEdgeWorkspace(tc.Session) || repositoryRun != nil
		if hasLocalWorkspace {
			skipGroups = append(skipGroups, appsv1alpha1.GroupName)
		}
		var hasApps bool
		var addonInstructions []string
		if a.addons != nil {
			hasApps, addonInstructions = a.addons.instructions(ctx, cluster, true, func(context.Context) (string, error) { return token, nil }, skipGroups...)
		}
		includeApps := hasApps && !hasLocalWorkspace && tp.Agent.Spec.EffectiveWorkspaceAccess() == agentsv1alpha1.WorkspaceAccessWrite
		system = append(system, harnessWorkspacePrompt(chat(turn.Trigger), includeApps))
		system = append(system, addonInstructions...)
	}
	// Resolve pinned, /slash-selected, and tag-shortlisted skills into the
	// harness prompt. Without Workspace MCP, omit tool hints and skip add-on
	// skill fetching when workspacePermissions is None.
	var skillAddons *addonEndpoints
	if tp.Agent.Spec.EffectiveWorkspaceAccess() != agentsv1alpha1.WorkspaceAccessNone {
		skillAddons = a.addons
	}
	skillSrc, err := a.turnSkillsSource(tp, tc, skillAddons, func(context.Context) (string, error) { return token, nil }, !hasWorkspaceMCP)
	if err != nil {
		return assistantengine.Plan{}, err
	}
	skillSet, err := skillSrc.Open(ctx, tools.TurnInfo{Scope: tc.Session.Scope, SessionID: turn.SessionID, TurnID: turn.ID, Actor: turn.Actor})
	if err != nil {
		if ctx.Err() != nil {
			return assistantengine.Plan{}, err
		}
		system = append(system, "Workspace skills could not be loaded for this turn: "+err.Error())
	} else {
		system = append(system, skillSet.Instructions...)
		if skillSet.Close != nil {
			_ = skillSet.Close()
		}
	}
	if repositoryRun != nil {
		// A repository attempt: a fresh clone of the approved commit, with a
		// clone token minted as the Agent for this dispatch alone.
		if a.hooks.Repositories == nil {
			return assistantengine.Plan{}, errors.New("this add-on runs without repository runs")
		}
		repo, err := a.hooks.Repositories.Prepare(ctx, config.REST, repositoryRun)
		if err != nil {
			return assistantengine.Plan{}, fmt.Errorf("preparing repository run %s: %w", repositoryRun.Name, err)
		}
		config.Repository = repo
	} else {
		config.PermissionMode = harnessPermissionMode(tp.Autonomy)
	}
	return assistantengine.Plan{
		Runtime: harness.Name,
		Model:   model,
		Resolve: func(ctx context.Context, name string) (resolve.Settings, error) {
			settings, err := resolve.Model(ctx, tp.Workspace, name)
			if err == nil && !settings.Type.Harness() {
				err = fmt.Errorf("model %q is served by a %s provider; a Harness agent needs a claude-code, codex, or antigravity one", name, settings.Type)
			}
			return settings, err
		},
		System:        system,
		Limits:        runtime.Limits{MaxToolRounds: tp.MaxToolTurns},
		Timeout:       tp.Timeout,
		RuntimeConfig: config,
	}, nil
}
