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

package integrations

// The project assistant's integration tools: what the project is integrated
// with and could be, attaching an object, and calling an approved action.
// They act for the person whose session it is, through the same code as the
// verbs: attaching asks kcp whether that person may read the object, and a
// call whether they may call the action themselves, before it goes to kcp as
// the project. The assistant never approves an action; a person does, in
// the Integrations tab.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"k8s.io/apiserver/pkg/authentication/user"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsassistant "github.com/railgrid/railgrid/pkg/addons/apps/assistant"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/integrations"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// The tools' names.
const (
	ToolList   = "list_integrations"
	ToolAttach = "attach_integration"
	ToolCall   = "call_integration_action"
)

// ActionsNodeVersion is the @railgrid/actions-node release the assistant
// tells the application to pin: the version in sdk/actions-node/package.json.
const ActionsNodeVersion = "0.3.0"

// AssistantSource is the integration tools, for one turn of a project
// (appsassistant.Options.Sources).
func (s *Server) AssistantSource() appsassistant.Source {
	return func(_ context.Context, turn appsassistant.Turn) []tools.Source {
		if turn.Project == nil || strings.TrimSpace(turn.Session.CreatedBy) == "" {
			return nil
		}
		call := turn.Call
		call.Caller = &user.DefaultInfo{Name: turn.Session.CreatedBy}
		t := &turnTools{s: s, call: call, readOnly: turn.Mode.ReadOnly()}
		return []tools.Source{tools.SourceFunc(t.open)}
	}
}

type turnTools struct {
	s        *Server
	call     verbs.Call
	readOnly bool
}

func (t *turnTools) open(ctx context.Context, _ tools.TurnInfo) (tools.Set, error) {
	p, err := t.call.Project(ctx)
	if err != nil {
		return tools.Set{}, fmt.Errorf("the project's integrations: %w", err)
	}
	set := tools.Set{Tools: []tools.Tool{t.list()}, Instructions: []string{instructions(p, integrations.BaseURL(t.s.opts.ExternalURL, t.call.Cluster, p))}}
	if !t.readOnly {
		set.Tools = append(set.Tools, t.attach(), t.invoke())
	}
	return set, nil
}

// instructions tell the model what the project is integrated with and how
// the application calls it.
func instructions(p *appsv1alpha1.Project, baseURL string) string {
	var b strings.Builder
	b.WriteString("## Integrations\n\n")
	all := integrations.All(p)
	if len(all) == 0 {
		b.WriteString("The project has no integrations with other add-ons' objects. " + ToolList + " shows what it could integrate with; " +
			ToolAttach + " attaches one, and a person approves its actions in the Integrations tab.\n")
		return b.String()
	}
	b.WriteString("The project is integrated with these objects of other add-ons. Only the approved actions can be called, by " + ToolCall + " or by the application:\n")
	for _, l := range all {
		ref := l.Binding.ResourceRef
		var approved []string
		for _, a := range l.Binding.AllowedActions {
			if integrations.Active(a) {
				approved = append(approved, a.Name+"/"+a.Version)
			}
		}
		actions := "no action approved yet"
		if len(approved) > 0 {
			actions = "approved: " + strings.Join(approved, ", ")
		}
		fmt.Fprintf(&b, "- %s (%s %s %q, %s add-on, %s environment): %s\n", l.Binding.Name, ref.APIVersion, ref.Kind, ref.Name, l.Binding.Provider, l.Environment, actions)
	}
	b.WriteString("\nServer-side application code calls an approved action with the pinned dependency `\"@railgrid/actions-node\": \"" + ActionsNodeVersion + "\"`: " +
		"`createActionsClient().integration('<alias>').invoke('<name>/<version>', {…})` returns the action's result. " +
		"It sends `POST <RAILGRID_ACTIONS_BASE_URL>/<alias>` with the body " +
		"`{\"input\": {\"action\": \"<name>\", \"actionVersion\": \"<version>\", \"input\": {…}}}` and the bearer read from RAILGRID_ACTIONS_TOKEN_FILE; " +
		"the answer's `result` is what the action answered. Never put that token in browser code, and never call another add-on's URL directly.")
	if baseURL != "" {
		b.WriteString(" RAILGRID_ACTIONS_BASE_URL is " + baseURL + ".")
	}
	b.WriteString("\n")
	return b.String()
}

func (t *turnTools) list() tools.Tool {
	return tools.Tool{
		Name:        ToolList,
		Description: "List the project's integrations with other add-ons' objects and their approved actions, the objects it could integrate with and the actions on each, and the add-ons' action catalog.",
		Effect:      assistant.ToolRead,
		Approval:    tools.ApprovalNever,
		Exec: func(ctx context.Context, _ json.RawMessage) (string, error) {
			p, err := t.call.Project(ctx)
			if err != nil {
				return "", err
			}
			type action struct {
				ID       string `json:"id"`
				Approved bool   `json:"approved,omitempty"`
				Revoked  bool   `json:"revoked,omitempty"`
			}
			type item struct {
				Alias       string                                         `json:"alias"`
				Environment string                                         `json:"environment"`
				Provider    string                                         `json:"provider"`
				ResourceRef *appsv1alpha1.ProjectProviderResourceReference `json:"resourceRef"`
				Actions     []action                                       `json:"actions"`
			}
			out := struct {
				Integrations []item   `json:"integrations"`
				Available    []item   `json:"available"`
				Discovery    string   `json:"discovery"`
				Issues       []string `json:"issues,omitempty"`
			}{Integrations: []item{}, Available: []item{}, Discovery: integrations.DiscoveryAvailable}
			for _, l := range integrations.All(p) {
				it := item{Alias: l.Binding.Name, Environment: l.Environment, Provider: l.Binding.Provider, ResourceRef: l.Binding.ResourceRef, Actions: []action{}}
				for _, a := range l.Binding.AllowedActions {
					it.Actions = append(it.Actions, action{ID: a.Name + "/" + a.Version, Approved: integrations.Active(a), Revoked: a.Revoked})
				}
				out.Integrations = append(out.Integrations, it)
			}
			catalog, err := t.s.Catalog(ctx, t.call.Cluster, p)
			if err != nil {
				out.Discovery = integrations.DiscoveryUnavailable
				out.Issues = append(out.Issues, asError(err).Error())
			} else {
				candidates, _, issues := t.s.candidates(ctx, t.call, p, catalog.Entries)
				for _, c := range candidates {
					it := item{Alias: c.Alias, Environment: c.Environment, Provider: c.Provider, ResourceRef: c.ResourceRef, Actions: []action{}}
					for _, a := range c.Actions {
						it.Actions = append(it.Actions, action{ID: a.ID})
					}
					out.Available = append(out.Available, it)
				}
				for _, issue := range append(catalog.Issues, issues...) {
					out.Issues = append(out.Issues, issue.Message)
				}
				if len(out.Issues) > 0 {
					out.Discovery = integrations.DiscoveryPartial
				}
			}
			raw, err := json.Marshal(out)
			return string(raw), err
		},
	}
}

func (t *turnTools) attach() tools.Tool {
	return tools.Tool{
		Name: ToolAttach,
		Description: "Attach an object of another add-on to the project as an integration, under an alias. No action is approved by attaching: " +
			"tell the person to review and approve the actions the application needs in the Integrations tab.",
		Schema: json.RawMessage(`{"type":"object","required":["alias","provider","resourceRef"],"properties":{` +
			`"alias":{"type":"string","description":"The integration's name in the project: letters, digits, _ and -."},` +
			`"provider":{"type":"string","description":"The add-on that serves the object (list_integrations names it)."},` +
			`"environment":{"type":"string","description":"The environment; development when empty."},` +
			`"resourceRef":{"type":"object","required":["apiVersion","kind","resource","name"],"properties":{` +
			`"apiVersion":{"type":"string"},"kind":{"type":"string"},"resource":{"type":"string"},"name":{"type":"string"}}}}}`),
		Effect:   assistant.ToolWrite,
		Approval: tools.ApprovalOnRequest,
		Exec: func(ctx context.Context, args json.RawMessage) (string, error) {
			var req integrations.AddRequest
			if err := json.Unmarshal(args, &req); err != nil {
				return "", fmt.Errorf("arguments: %w", err)
			}
			req.AllowedActions, req.Actions, req.ConsentAccepted = nil, nil, false
			view, err := t.s.Attach(ctx, t.call, req)
			if err != nil {
				return "", asError(err)
			}
			raw, err := json.Marshal(view)
			return string(raw) + "\nAttached with no approved action: a person approves actions in the Integrations tab.", err
		},
	}
}

func (t *turnTools) invoke() tools.Tool {
	return tools.Tool{
		Name:        ToolCall,
		Description: "Call an approved action of one of the project's integrations, as the project, and return what it answered.",
		Schema: json.RawMessage(`{"type":"object","required":["alias","action"],"properties":{` +
			`"alias":{"type":"string","description":"The integration's alias."},` +
			`"action":{"type":"string","description":"The action, name/version as approved (env/v1alpha1)."},` +
			`"input":{"type":"object","description":"The action's input, sent as {\"input\": …}."},` +
			`"body":{"type":"object","description":"Instead of input, the whole request body, for add-ons whose verbs take it so (agents, infrastructure's runtime verbs)."}}}`),
		Effect:   assistant.ToolWrite,
		Approval: tools.ApprovalOnRequest,
		Exec: func(ctx context.Context, args json.RawMessage) (string, error) {
			var req struct {
				Alias  string          `json:"alias"`
				Action string          `json:"action"`
				Input  json.RawMessage `json:"input"`
				Body   json.RawMessage `json:"body"`
			}
			if err := json.Unmarshal(args, &req); err != nil {
				return "", fmt.Errorf("arguments: %w", err)
			}
			answer, err := t.s.Invoke(ctx, t.call, req.Alias, integrations.InvokeRequest{Action: req.Action, Input: req.Input, Body: req.Body})
			if err != nil {
				return "", asError(err)
			}
			if answer.Error != nil {
				return "", fmt.Errorf("the action answered %d %s: %s", answer.Status, answer.Error.Code, answer.Error.Message)
			}
			return string(answer.Result), nil
		},
	}
}
