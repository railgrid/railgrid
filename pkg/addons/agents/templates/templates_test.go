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

package templates

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
)

// sampleInputs fills every parameter and every slot of a template, so a
// test exercises each substitution and each slot kind.
func sampleInputs(t Template) Inputs {
	in := Inputs{Name: t.Spec.SuggestedName, Parameters: map[string]string{}, Wiring: map[string]string{}}
	if in.Name == "" {
		in.Name = t.Metadata.Name
	}
	for _, p := range t.Spec.Parameters {
		switch {
		case p.Type == ParameterList:
			in.Parameters[p.Key] = "alpha item\nbeta item\n"
		case p.Type == ParameterText:
			in.Parameters[p.Key] = "Sample " + p.Label + "."
		case p.Default != "":
			in.Parameters[p.Key] = p.Default
		default:
			in.Parameters[p.Key] = "sample-" + p.Key
		}
	}
	for _, w := range t.Spec.Wiring {
		switch w.Slot {
		case SlotEdge:
			in.Wiring[w.Key] = "LinuxServer/sample-edge"
		case SlotHarness:
			in.Wiring[w.Key] = "claude"
		case SlotConnection:
			in.Wiring[w.Key] = "sample-" + w.ConnectionType
		default:
			in.Wiring[w.Key] = "sample-" + w.Key
		}
	}
	return in
}

// copyTemplate is a deep copy, through JSON.
func copyTemplate(t *testing.T, tmpl Template) Template {
	t.Helper()
	raw, err := json.Marshal(tmpl)
	if err != nil {
		t.Fatal(err)
	}
	var out Template
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestBuiltinCatalog is the gate every shipped template passes: it parses
// strictly, Validate accepts it, and it instantiates into an agent whose
// wired fields are all filled.
func TestBuiltinCatalog(t *testing.T) {
	want := map[string]bool{"code-reviewer": true, "news-reporter": true, "researcher": true, "workspace-assistant": true}
	for _, tmpl := range Builtin() {
		delete(want, tmpl.Metadata.Name)
		t.Run(tmpl.Metadata.Name, func(t *testing.T) {
			res, err := Instantiate(tmpl, sampleInputs(tmpl))
			if err != nil {
				t.Fatal(err)
			}
			spec := res.Agent.Spec
			if spec.DisplayName != tmpl.Spec.DisplayName {
				t.Errorf("displayName = %q, want the template's %q", spec.DisplayName, tmpl.Spec.DisplayName)
			}
			if tmpl.Metadata.Name == "workspace-assistant" && spec.Limits.MaxToolTurns != 150 {
				t.Errorf("workspace-assistant limits.maxToolTurns = %d, want 150", spec.Limits.MaxToolTurns)
			}
			if strings.Contains(spec.SystemPrompt, "{{") || strings.Contains(spec.Description, "{{") {
				t.Errorf("a placeholder is left in the agent's text:\n%s", spec.SystemPrompt)
			}
			for _, s := range res.Schedules {
				if s.Spec.AgentRef != res.Agent.Name || !strings.HasPrefix(s.Name, res.Agent.Name+"-") {
					t.Errorf("schedule %s is not the agent's: agentRef %q", s.Name, s.Spec.AgentRef)
				}
				if strings.Contains(s.Spec.Task, "{{") || strings.Contains(s.Spec.Schedule, "{{") {
					t.Errorf("a placeholder is left in schedule %s", s.Name)
				}
			}
			switch spec.Runtime.Type {
			case agentsv1alpha1.RuntimeHarness:
				h := spec.Runtime.Harness
				if h == nil || h.EdgeRef.Name == "" || !h.Harness.Valid() || spec.Runtime.Model != nil {
					t.Errorf("harness runtime not wired: %+v", spec.Runtime)
				}
			case agentsv1alpha1.RuntimeModel:
				if m := spec.Runtime.Model; m == nil || m.ModelRef.Name == "" || spec.Runtime.Harness != nil {
					t.Errorf("model runtime not wired: %+v", spec.Runtime)
				}
			default:
				t.Errorf("runtime type %q", spec.Runtime.Type)
			}
		})
	}
	for name := range want {
		t.Errorf("starter template %q is missing from the catalog", name)
	}
}

// TestInstantiateWiresEverySlotKind pins what each slot kind writes, with the
// news reporter (Model) and the code reviewer (Harness).
func TestInstantiateWiresEverySlotKind(t *testing.T) {
	reporter, _ := Lookup("news-reporter")
	res, err := Instantiate(reporter, Inputs{
		Name:       "daily",
		Parameters: map[string]string{"topics": "kcp\n\n  kubernetes  \n"},
		Wiring:     map[string]string{"model": "gpt-5", "channel": "tg", "websearch": "searx"},
	})
	if err != nil {
		t.Fatal(err)
	}
	spec := res.Agent.Spec
	if spec.Runtime.Model == nil || spec.Runtime.Model.ModelRef.Name != "gpt-5" {
		t.Errorf("model = %+v", spec.Runtime.Model)
	}
	if len(spec.Channels) != 1 || spec.Channels[0].ChannelRef.Name != "tg" || !spec.Channels[0].Primary || spec.Channels[0].Name != "primary" {
		t.Errorf("channels = %+v", spec.Channels)
	}
	for _, grant := range []agentsv1alpha1.ToolGrant{spec.Tools.Interactive, spec.Tools.Background} {
		if len(grant.Connections) != 1 || grant.Connections[0].Name != "searx" {
			t.Errorf("connection slot not in grant: %+v", grant)
		}
	}
	if !strings.Contains(spec.SystemPrompt, "- kcp\n- kubernetes\n") {
		t.Errorf("list parameter not written as bullets:\n%s", spec.SystemPrompt)
	}
	if len(res.Schedules) != 1 || res.Schedules[0].Name != "daily-daily-digest" || res.Schedules[0].Spec.Schedule != "0 8 * * 1-5" {
		t.Fatalf("schedules = %+v", res.Schedules)
	}
	if res.Schedules[0].Spec.ChannelRef != "primary" || res.Schedules[0].Spec.Type != agentsv1alpha1.ScheduleTypeCron {
		t.Errorf("schedule = %+v", res.Schedules[0].Spec)
	}

	reviewer, _ := Lookup("code-reviewer")
	res, err = Instantiate(reviewer, Inputs{
		Name:        "rev",
		DisplayName: "PR reviewer",
		Parameters:  map[string]string{"repositories": "railgrid/railgrid"},
		Wiring:      map[string]string{"edge": "LinuxServer/box", "harness": "claude", "harnessProvider": "claude-prov", "githubConnection": "gh"},
	})
	if err != nil {
		t.Fatal(err)
	}
	spec = res.Agent.Spec
	h := spec.Runtime.Harness
	if h == nil || h.EdgeRef.Kind != "LinuxServer" || h.EdgeRef.Name != "box" || h.Harness != agentsv1alpha1.HarnessClaude ||
		h.ProviderRef == nil || h.ProviderRef.Name != "claude-prov" ||
		h.GitHubConnectionRef == nil || h.GitHubConnectionRef.Name != "gh" || h.Workspace != agentsv1alpha1.HarnessWorkspacePersistent {
		t.Errorf("harness = %+v", h)
	}
	if spec.DisplayName != "PR reviewer" {
		t.Errorf("displayName override ignored: %q", spec.DisplayName)
	}
	if !strings.Contains(spec.SystemPrompt, "Correctness first") {
		t.Error("parameter default not applied")
	}
}

func TestInstantiateInputErrors(t *testing.T) {
	reporter, _ := Lookup("news-reporter")
	good := map[string]string{"model": "m", "channel": "tg"}
	cases := []struct {
		name string
		in   Inputs
		want string
	}{
		{"no name", Inputs{Parameters: map[string]string{"topics": "x"}, Wiring: good}, "name is required"},
		{"bad name", Inputs{Name: "Bad_Name", Parameters: map[string]string{"topics": "x"}, Wiring: good}, "lowercase"},
		{"missing required parameter", Inputs{Name: "a", Wiring: good}, `parameter "topics"`},
		{"blank list is missing", Inputs{Name: "a", Parameters: map[string]string{"topics": " \n "}, Wiring: good}, `parameter "topics"`},
		{"undeclared parameter", Inputs{Name: "a", Parameters: map[string]string{"topics": "x", "nope": "y"}, Wiring: good}, `parameter "nope" is not declared`},
		{"missing required wiring", Inputs{Name: "a", Parameters: map[string]string{"topics": "x"}, Wiring: map[string]string{"model": "m"}}, `wiring "channel"`},
		{"undeclared wiring", Inputs{Name: "a", Parameters: map[string]string{"topics": "x"}, Wiring: map[string]string{"model": "m", "channel": "c", "edge": "LinuxServer/x"}}, `wiring "edge" is not declared`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Instantiate(reporter, tc.in)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
			var ie *InputError
			if !errors.As(err, &ie) {
				t.Errorf("not an InputError: %T", err)
			}
		})
	}

	reviewer, _ := Lookup("code-reviewer")
	for _, edge := range []string{"box", "KubernetesCluster/prod", "/x", "LinuxServer/", "MacOSServer/", "WindowsServer/"} {
		_, err := Instantiate(reviewer, Inputs{Name: "r", Parameters: map[string]string{"repositories": "a/b"},
			Wiring: map[string]string{"edge": edge, "harness": "claude", "githubConnection": "g"}})
		if err == nil {
			t.Errorf("edge %q accepted", edge)
		}
	}
	// A harness runs on a Mac and on Windows as well.
	for _, tc := range []struct {
		wiring string
		kind   string
		name   string
	}{
		{wiring: "MacOSServer/mini", kind: "MacOSServer", name: "mini"},
		{wiring: "WindowsServer/winbox", kind: "WindowsServer", name: "winbox"},
	} {
		result, err := Instantiate(reviewer, Inputs{Name: "r", Parameters: map[string]string{"repositories": "a/b"},
			Wiring: map[string]string{"edge": tc.wiring, "harness": "claude", "githubConnection": "g"}})
		if err != nil {
			t.Fatalf("%s edge refused: %v", tc.kind, err)
		}
		if ref := result.Agent.Spec.Runtime.Harness.EdgeRef; ref.Kind != tc.kind || ref.Name != tc.name {
			t.Errorf("%s edge wired as %+v", tc.kind, ref)
		}
	}
}

// TestValidateRejects spells out the authoring mistakes the catalog test
// would otherwise report as a wall of text.
func TestValidateRejects(t *testing.T) {
	ref := agentsv1alpha1.LocalObjectReference{Name: "x"}
	model := func(t *testing.T) Template {
		tmpl, _ := Lookup("news-reporter")
		return copyTemplate(t, tmpl)
	}
	cases := []struct {
		name   string
		mutate func(*Template)
		want   string
	}{
		{"undeclared placeholder", func(t *Template) { t.Spec.Agent.SystemPrompt += " {{missing}}" }, "{{missing}} is used but not declared"},
		{"unused parameter", func(t *Template) {
			t.Spec.Parameters = append(t.Spec.Parameters, Parameter{Key: "spare", Label: "Spare", Type: "string"})
		}, `"spare" is declared but never used`},
		{"bad parameter type", func(t *Template) { t.Spec.Parameters[0].Type = "number" }, "must be string, text or list"},
		{"channels pre-wired", func(t *Template) {
			t.Spec.Agent.Channels = []agentsv1alpha1.AgentChannel{{Name: "primary", ChannelRef: ref}}
		}, "spec.agent.channels must be empty"},
		{"model pre-wired", func(t *Template) {
			t.Spec.Agent.Runtime.Model = &agentsv1alpha1.AgentModelRuntime{ModelRef: ref}
		}, "runtime.model must be empty"},
		{"connections pre-wired", func(t *Template) {
			t.Spec.Agent.Tools.Interactive.Connections = []agentsv1alpha1.LocalObjectReference{ref}
		}, "connections must be empty"},
		{"skills named", func(t *Template) { t.Spec.Agent.Skills = []agentsv1alpha1.LocalObjectReference{ref} }, "skills must be empty"},
		{"model template without model slot", func(t *Template) { t.Spec.Wiring = t.Spec.Wiring[1:] }, "must declare a model"},
		{"model template with edge slot", func(t *Template) {
			t.Spec.Wiring = append(t.Spec.Wiring, WiringSlot{Key: "edge", Slot: SlotEdge})
		}, "cannot declare a edge slot"},
		{"connection slot without type", func(t *Template) { t.Spec.Wiring[2].ConnectionType = "" }, "needs a connectionType"},
		{"connection slot with a channel type", func(t *Template) { t.Spec.Wiring[2].ConnectionType = "telegram" }, "needs a connectionType"},
		{"duplicate slot key", func(t *Template) { t.Spec.Wiring[2].Key = "channel" }, `"channel" is declared twice`},
		{"two channel slots", func(t *Template) {
			t.Spec.Wiring = append(t.Spec.Wiring, WiringSlot{Key: "other", Slot: SlotChannel})
		}, "declares 2 channel slots"},
		{"wakeup schedule", func(t *Template) { t.Spec.Schedules[0].Spec.Type = "wakeup" }, "must be cron"},
		{"schedule agentRef set", func(t *Template) { t.Spec.Schedules[0].Spec.AgentRef = "x" }, "agentRef must be empty"},
		{"schedule addonVerb set", func(t *Template) {
			t.Spec.Schedules[0].Spec.AddonVerb = &agentsv1alpha1.ScheduleAddonVerbTarget{
				Group: "crm.acme.io", Resource: "syncjobs", Name: "nightly", Verb: "sync",
			}
		}, "addonVerb is not supported"},
		{"schedule to an unknown role", func(t *Template) { t.Spec.Schedules[0].Spec.ChannelRef = "news" }, `channelRef "news"`},
		{"schedule without task", func(t *Template) { t.Spec.Schedules[0].Spec.Task = "" }, "task is required"},
		{"bad category", func(t *Template) { t.Spec.Category = "misc" }, "spec.category"},
		{"bad autonomy", func(t *Template) { t.Spec.Agent.Autonomy = "yolo" }, "autonomy"},
		{"bad runtime", func(t *Template) { t.Spec.Agent.Runtime.Type = "model" }, "must be Model or Harness"},
		{"wrong kind", func(t *Template) { t.Kind = "Agent" }, "kind must be"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpl := model(t)
			tc.mutate(&tmpl)
			if err := Validate(tmpl); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}

	harness := func(t *testing.T) Template {
		tmpl, _ := Lookup("code-reviewer")
		return copyTemplate(t, tmpl)
	}
	harnessCases := []struct {
		name   string
		mutate func(*Template)
		want   string
	}{
		{"tools on harness", func(t *Template) { t.Spec.Agent.Tools.Interactive.RequireApproval = []string{"*"} }, "tools is meaningless"},
		{"edge pre-wired", func(t *Template) { t.Spec.Agent.Runtime.Harness.EdgeRef.Name = "x" }, "edgeRef must be empty"},
		{"harness pre-wired", func(t *Template) { t.Spec.Agent.Runtime.Harness.Harness = agentsv1alpha1.HarnessClaude }, "harness must be empty"},
		{"provider pre-wired", func(t *Template) { t.Spec.Agent.Runtime.Harness.ProviderRef = &ref }, "providerRef must be empty"},
		{"no edge slot", func(t *Template) { t.Spec.Wiring = t.Spec.Wiring[1:] }, "must declare a edge"},
		{"connection slot on harness", func(t *Template) {
			t.Spec.Wiring = append(t.Spec.Wiring, WiringSlot{Key: "ws", Slot: SlotConnection, ConnectionType: "websearch"})
		}, "cannot declare a connection slot"},
	}
	for _, tc := range harnessCases {
		t.Run(tc.name, func(t *testing.T) {
			tmpl := harness(t)
			tc.mutate(&tmpl)
			if err := Validate(tmpl); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestParseIsStrict(t *testing.T) {
	_, err := Parse([]byte(`
apiVersion: agents.ai.railgrid.ai/v1alpha1
kind: AgentTemplate
metadata: {name: x}
spec:
  displayName: X
  category: assistant
  wiring: [{key: model, slot: model, required: true}]
  agent:
    runtime: {type: Model}
    systemPromt: typo
`))
	if err == nil || !strings.Contains(err.Error(), "systemPromt") {
		t.Fatalf("unknown field accepted: %v", err)
	}
}

// TestInstantiateLeavesTheCatalogAlone: rendering works on a copy.
func TestInstantiateLeavesTheCatalogAlone(t *testing.T) {
	before, _ := Lookup("news-reporter")
	if _, err := Instantiate(before, sampleInputs(before)); err != nil {
		t.Fatal(err)
	}
	after, _ := Lookup("news-reporter")
	if !strings.Contains(after.Spec.Agent.SystemPrompt, "{{topics}}") || after.Spec.Agent.Runtime.Model != nil {
		t.Fatal("instantiating wrote into the catalog")
	}
}
