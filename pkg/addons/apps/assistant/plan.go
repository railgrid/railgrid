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

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/adk"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	appskills "github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/skills"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// ErrNoModel is a turn of a session that names no Model, of a Project
// that has none assigned (status.model: ModelAssigned says why).
var ErrNoModel = errors.New("no model: choose one for the session, or add a Model to the workspace")

// turnData is what a turn's input carries for PrepareTurn.
type turnData struct {
	// Skills are the qualified ids of the project's catalog the message
	// picked (skills.go).
	Skills []string `json:"skills,omitempty"`
	// Annotations are the preview annotations the message carries
	// (annotations.go).
	Annotations []annotation `json:"annotations,omitempty"`
}

// prepare is the engine's PrepareTurn: the Project and its Studio as they
// are now, made into what the turn runs with. It is asked again on every
// resume, so a model replaced, a grant taken away or a mode changed holds
// from the next stretch of the turn on.
func (a *Assistant) prepare(ctx context.Context, tc assistantengine.TurnContext) (assistantengine.Plan, error) {
	scope := tc.Session.Scope
	ws, p, err := a.project(ctx, scope)
	if err != nil {
		return assistantengine.Plan{}, err
	}
	model := strings.TrimSpace(tc.Session.Model)
	if model == "" {
		model = p.Status.Model
	}
	if model == "" {
		return assistantengine.Plan{}, ErrNoModel
	}
	reader, err := a.reader(ctx, scope.Cluster)
	if err != nil {
		return assistantengine.Plan{}, err
	}
	identity := tools.Workspace{Cluster: scope.Cluster, Owner: p, Reader: reader, Authorizer: a.opts.Identities}
	// The Project's ServiceAccount must be granted use of the Model. The
	// add-on grants it the Models the Project's Sessions name and the
	// Studio's default; the Session object says which this one names, and a
	// session from before it did learns it here.
	if err := a.projectModel(ctx, tc.Session); err != nil {
		return assistantengine.Plan{}, fmt.Errorf("recording the session's model: %w", err)
	}
	if err := identity.Use(ctx, tools.Models, model); err != nil {
		return assistantengine.Plan{}, err
	}

	mode := modeOf(tc.Turn.Mode)
	var uploads *turnAttachments
	if a.opts.Attachments != nil {
		uploads = &turnAttachments{svc: a.opts.Attachments, scope: scope, actor: tc.Turn.Actor, session: tc.Session.ID, turn: tc.Turn.ID}
	}
	var data turnData
	if len(tc.Input.Data) > 0 {
		_ = json.Unmarshal(tc.Input.Data, &data)
	}
	files := workspace.Scope{Cluster: scope.Cluster, ProjectName: p.Name, ProjectUID: string(p.UID)}
	plan := assistantengine.Plan{
		Runtime:  adk.Name,
		Model:    model,
		Resolve:  identity.Model,
		System:   systemPrompt(ctx, p, mode, a.opts.Files, files),
		Approver: approver(approvalModeOf(tc.Session.Settings)),
	}
	options := &adk.TurnOptions{}
	plan.RuntimeConfig = options

	claimed := map[string]bool{}
	add := func(src tools.Source) { plan.Sources = append(plan.Sources, unique(src, claimed)) }
	if a.opts.Files != nil {
		fs, err := filesystem(a.opts.Files, files)
		if err != nil {
			return assistantengine.Plan{}, fmt.Errorf("the project's working copy: %w", err)
		}
		options.Filesystem = fs
		// The filesystem middleware's own tools are named before any
		// source's, so no source may take their names.
		for _, name := range []string{toolLS, toolGlob, toolGrep} {
			claimed[name] = true
		}
		call := verbs.Call{Request: virtualworkspace.Request{Cluster: scope.Cluster, Resource: verbs.ProjectsResource, Name: p.Name}, Workspace: ws}
		ft := &fileTools{
			files: a.opts.Files, scope: files,
			ctx: func(ctx context.Context) context.Context {
				ctx = workspace.ContextWithLedger(ctx, projectledger.FromControllerClient(ws.Client))
				return workspace.ContextWithMutationOrigin(ctx, tc.Session.ID, tc.Turn.ID)
			},
			changed: func(ctx context.Context) { a.sourceChanged(ctx, call, p) },
		}
		add(tools.Static(ft.tools(mode.ReadOnly())...))
		rb := &readBeforeWrite{store: a.opts.Store, cluster: scope.Cluster, session: tc.Session.ID, turn: tc.Turn.ID, files: a.opts.Files, scope: files}
		plan.Middleware = append(plan.Middleware, rb.middleware())
		if !mode.ReadOnly() {
			add(binarySource(ft, rb, uploads))
		}
	}
	if uploads != nil {
		// A message's attachments are read for the model when it is asked:
		// images shown, text inline up to the shared bound, a larger text
		// file through read_chat_attachment.
		plan.Hydrate = uploads.svc.Hydrate(scope, tc.Turn.Actor)
		add(uploads.svc.ReadTool())
	}
	add(tools.AskUser())
	snapshot, err := appskills.Catalog(ctx, a.opts.Files, ws.Client, scope.Cluster, p)
	if err != nil {
		return assistantengine.Plan{}, fmt.Errorf("the project's skills: %w", err)
	}
	add(skillSource{snapshot: snapshot, picked: data.Skills})
	add(annotationSource{annotations: data.Annotations})
	// The other parts' tools, each reading the Project as it is when called.
	call := verbs.Call{Request: virtualworkspace.Request{Cluster: scope.Cluster, Resource: verbs.ProjectsResource, Name: p.Name}, Workspace: ws}
	current := func(ctx context.Context) (*appsv1alpha1.Project, error) {
		_, p, err := a.project(ctx, scope)
		return p, err
	}
	parts := turnParts{call: call, sandbox: a.devSandbox(), files: a.opts.Files, scope: files, project: current, uploads: uploads,
		ledger: func(ctx context.Context) context.Context {
			return workspace.ContextWithLedger(ctx, projectledger.FromControllerClient(ws.Client))
		}}
	gate := func(src tools.Source) tools.Source {
		if mode.ReadOnly() {
			return readOnly(src)
		}
		return src
	}
	add(parts.workflowSource())
	add(tools.Static(authenticationTools(call, current, mode.ReadOnly())...))
	add(parts.searchSource())
	add(tools.Web{Workspace: identity})
	if parts.sandbox != nil {
		rt := &runtimeTools{sandbox: parts.sandbox, call: call, project: current, turnID: tc.Turn.ID, poll: execPoll}
		add(tools.Static(rt.tools(mode.ReadOnly())...))
		plan.Middleware = append(plan.Middleware, rt.execReconcile())
		if a.opts.Files != nil {
			add(gate(parts.previewSource()))
		}
	}
	if a.addons != nil && a.opts.Identities != nil {
		// The other add-ons' tools, as the Project: kcp decides every call
		// on what the workspace's people granted its ServiceAccount.
		token := func(ctx context.Context) (string, error) {
			t, _, err := a.opts.Identities.Mint(ctx, scope.Cluster, p)
			return t, err
		}
		for _, src := range a.addons.Sources(ctx, scope.Cluster, token) {
			add(src)
		}
	}
	turn := Turn{
		Call:    verbs.Call{Request: virtualworkspace.Request{Cluster: scope.Cluster, Resource: verbs.ProjectsResource, Name: p.Name}, Workspace: ws},
		Project: p, Session: tc.Session, TurnID: tc.Turn.ID, Mode: mode,
	}
	for _, source := range a.opts.Sources {
		for _, src := range source(ctx, turn) {
			add(src)
		}
	}
	return plan, nil
}

// sourceChanged tells the development sandbox about a turn's change.
func (a *Assistant) sourceChanged(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) {
	if sb := a.devSandbox(); sb != nil {
		sb.ScheduleSync(ctx, call, p)
	}
}

// unique opens src and leaves out every tool whose name an earlier source of
// the turn claimed, saying so to the model: two tools of one name would fail
// the whole turn. claimed is the turn's; the engine opens its sources one
// after the other.
func unique(src tools.Source, claimed map[string]bool) tools.Source {
	return tools.SourceFunc(func(ctx context.Context, turn tools.TurnInfo) (tools.Set, error) {
		set, err := src.Open(ctx, turn)
		if err != nil {
			return set, err
		}
		kept := make([]tools.Tool, 0, len(set.Tools))
		var dropped []string
		for _, t := range set.Tools {
			if claimed[t.Name] {
				dropped = append(dropped, t.Name)
				continue
			}
			claimed[t.Name] = true
			kept = append(kept, t)
		}
		set.Tools = kept
		if len(dropped) > 0 {
			set.Instructions = append(set.Instructions, fmt.Sprintf("These tools are left out because another tool has their name: %s.", strings.Join(dropped, ", ")))
		}
		return set, nil
	})
}
