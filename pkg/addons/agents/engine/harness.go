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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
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
	if servers := a.harnessWorkspaceMCP(tp, cluster, turn, token); len(servers) > 0 {
		config.MCPServers = append(config.MCPServers, servers...)
		system = append(system, harnessWorkspacePrompt)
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
		if a.hooks.Attachments != nil && len(tc.Input.Data) > 0 {
			scope := tc.Session.Scope
			sessionID := tc.Session.ID
			actor := turn.Actor
			turnData := append(json.RawMessage(nil), tc.Input.Data...)
			config.LoadInputFiles = func(loadCtx context.Context) ([]harness.InputFile, error) {
				return a.harnessInputFiles(loadCtx, scope, sessionID, actor, turnData)
			}
		}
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

func (a *Adapter) harnessInputFiles(ctx context.Context, scope assistant.Scope, sessionID, actor string, raw json.RawMessage) ([]harness.InputFile, error) {
	var turnData struct {
		Attachments []string `json:"attachments"`
	}
	if json.Unmarshal(raw, &turnData) != nil || len(turnData.Attachments) == 0 {
		return nil, nil
	}
	out := make([]harness.InputFile, 0, min(len(turnData.Attachments), runner.MaxInputFiles))
	seen := make(map[string]struct{}, len(turnData.Attachments))
	usedIDs := make(map[string]struct{}, len(turnData.Attachments))
	var totalBytes int64
	for _, id := range turnData.Attachments {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		att, data, err := a.hooks.Attachments.Open(ctx, scope, actor, id)
		if errors.Is(err, assistantstore.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("opening attachment %s: %w", id, err)
		}
		if sessionID != "" && att.SessionID != "" && att.SessionID != sessionID {
			continue
		}
		if len(out) >= runner.MaxInputFiles {
			return nil, fmt.Errorf("attachment count exceeds runner limit of %d files", runner.MaxInputFiles)
		}
		size := int64(len(data))
		if totalBytes > runner.MaxInputBytes-size {
			return nil, fmt.Errorf("attachments exceed runner aggregate limit of %d bytes", runner.MaxInputBytes)
		}
		totalBytes += size
		mediaType := strings.TrimSpace(att.MediaType)
		if mediaType == "" {
			mediaType = "application/octet-stream"
		}
		fileID := uniqueSafeInputFileID(att.ID, usedIDs)
		out = append(out, harness.InputFile{
			Reference: runner.InputFile{
				ID:        fileID,
				Name:      safeInputFileName(att.Filename, fileID),
				MediaType: mediaType,
				Digest:    "sha256:" + att.SHA256,
				Size:      att.Size,
			},
			Data: data,
		})
	}
	return out, nil
}

func uniqueSafeInputFileID(rawID string, used map[string]struct{}) string {
	base := safeInputFileID(rawID)
	key := strings.ToLower(base)
	if _, exists := used[key]; !exists {
		used[key] = struct{}{}
		return base
	}
	sum := sha256.Sum256([]byte(rawID))
	hashBase := "att-" + hex.EncodeToString(sum[:12])
	for i := 0; ; i++ {
		cand := hashBase
		if i > 0 {
			cand = fmt.Sprintf("%s-%d", hashBase, i)
		}
		ck := strings.ToLower(cand)
		if _, exists := used[ck]; !exists {
			used[ck] = struct{}{}
			return cand
		}
	}
}

func safeInputFileID(id string) string {
	if len(id) > 0 && len(id) <= 128 && isASCIIAlphaNum(id[0]) {
		valid := true
		for i := 1; i < len(id); i++ {
			b := id[i]
			if !isASCIIAlphaNum(b) && b != '.' && b != '_' && b != '-' {
				valid = false
				break
			}
		}
		if valid {
			return id
		}
	}
	sum := sha256.Sum256([]byte(id))
	return "att-" + hex.EncodeToString(sum[:12])
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func safeInputFileName(filename, id string) string {
	base := strings.TrimSpace(filename)
	base = strings.ReplaceAll(base, `\`, "/")
	base = path.Base(base)
	var b strings.Builder
	for _, r := range base {
		if unicode.IsControl(r) || r == '/' || r == '\\' || r == ':' {
			continue
		}
		b.WriteRune(r)
	}
	trimTrail := func(r rune) bool { return r == '.' || unicode.IsSpace(r) }
	clean := strings.TrimRightFunc(strings.TrimSpace(b.String()), trimTrail)
	if len(clean) > 255 {
		var end int
		for _, r := range clean {
			n := utf8.RuneLen(r)
			if end+n > 255 {
				break
			}
			end += n
		}
		clean = strings.TrimRightFunc(strings.TrimSpace(clean[:end]), trimTrail)
	}
	if clean == "" || clean == "." || clean == ".." {
		fallbackID := strings.TrimRight(id, ".")
		if fallbackID == "" {
			return "attachment"
		}
		return "attachment-" + fallbackID
	}
	return clean
}
