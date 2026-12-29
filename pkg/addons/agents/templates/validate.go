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
	"errors"
	"fmt"
	"regexp"
	"strings"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

// dnsLabelRE is the object-name rule of every create form.
var dnsLabelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// keyRE is the grammar of a parameter or slot key: an identifier.
var keyRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// connectionTypes are the ToolConnection types a connection slot may take.
var connectionTypes = map[string]bool{
	string(aiv1alpha1.ToolConnectionMCP):       true,
	string(aiv1alpha1.ToolConnectionHTTP):      true,
	string(aiv1alpha1.ToolConnectionGitHub):    true,
	string(aiv1alpha1.ToolConnectionWebSearch): true,
}

var slotKinds = map[string]bool{
	SlotModel: true, SlotChannel: true, SlotConnection: true,
	SlotEdge: true, SlotHarness: true, SlotHarnessProvider: true, SlotGitHubConnection: true,
}

// Validate checks a template is well-formed and can only produce an Agent
// the reconciler accepts. TestBuiltinCatalog runs it on every shipped file,
// so the rules are spelled out here rather than found by the create path.
func Validate(t Template) error {
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if t.APIVersion != APIVersion {
		fail("apiVersion must be %q, got %q", APIVersion, t.APIVersion)
	}
	if t.Kind != Kind {
		fail("kind must be %q, got %q", Kind, t.Kind)
	}
	if !dnsLabelRE.MatchString(t.Metadata.Name) {
		fail("metadata.name %q must be a DNS label", t.Metadata.Name)
	}
	if strings.TrimSpace(t.Spec.DisplayName) == "" {
		fail("spec.displayName is required")
	}
	if categoryRank(t.Spec.Category) >= len(Categories) {
		fail("spec.category %q must be one of %s", t.Spec.Category, strings.Join(Categories, ", "))
	}
	if t.Spec.SuggestedName != "" && !dnsLabelRE.MatchString(t.Spec.SuggestedName) {
		fail("spec.suggestedName %q must be a DNS label", t.Spec.SuggestedName)
	}

	// Parameters: well-formed, unique, each one used, each use declared.
	declared := map[string]bool{}
	for i, p := range t.Spec.Parameters {
		at := fmt.Sprintf("spec.parameters[%d]", i)
		if !keyRE.MatchString(p.Key) {
			fail("%s.key %q must be an identifier", at, p.Key)
		}
		if declared[p.Key] {
			fail("%s.key %q is declared twice", at, p.Key)
		}
		declared[p.Key] = true
		if strings.TrimSpace(p.Label) == "" {
			fail("%s.label is required", at)
		}
		switch p.Type {
		case ParameterString, ParameterText, ParameterList:
		default:
			fail("%s.type %q must be string, text or list", at, p.Type)
		}
	}
	used := map[string]bool{}
	for _, field := range textFields(&t) {
		for _, key := range placeholders(*field) {
			used[key] = true
			if !declared[key] {
				fail("{{%s}} is used but not declared in spec.parameters", key)
			}
		}
	}
	for _, p := range t.Spec.Parameters {
		if declared[p.Key] && !used[p.Key] {
			fail("spec.parameters %q is declared but never used", p.Key)
		}
	}

	// Wiring: known kinds, unique keys, one of each kind but connection, and
	// the set the runtime needs.
	keys := map[string]bool{}
	kinds := map[string]int{}
	for i, w := range t.Spec.Wiring {
		at := fmt.Sprintf("spec.wiring[%d]", i)
		if !keyRE.MatchString(w.Key) {
			fail("%s.key %q must be an identifier", at, w.Key)
		}
		if keys[w.Key] {
			fail("%s.key %q is declared twice", at, w.Key)
		}
		keys[w.Key] = true
		if !slotKinds[w.Slot] {
			fail("%s.slot %q is not a known slot kind", at, w.Slot)
			continue
		}
		kinds[w.Slot]++
		if w.Slot == SlotConnection {
			if !connectionTypes[w.ConnectionType] {
				fail("%s is a connection slot and needs a connectionType (mcp, http, github, websearch), got %q", at, w.ConnectionType)
			}
		} else if w.ConnectionType != "" {
			fail("%s.connectionType is only meaningful on a connection slot", at)
		}
	}
	for kind, n := range kinds {
		if kind != SlotConnection && n > 1 {
			fail("spec.wiring declares %d %s slots; an agent has one", n, kind)
		}
	}

	spec := t.Spec.Agent
	switch spec.Runtime.Type {
	case agentsv1alpha1.RuntimeHarness:
		for _, need := range []string{SlotEdge, SlotHarness} {
			if kinds[need] == 0 {
				fail("a harness template must declare a %s wiring slot", need)
			}
		}
		for _, no := range []string{SlotModel, SlotConnection} {
			if kinds[no] > 0 {
				fail("a harness template cannot declare a %s slot: the harness brings its own tools and model", no)
			}
		}
		if spec.Runtime.Model != nil {
			fail("spec.agent.runtime.model is refused on a harness template")
		}
		if len(spec.Tools.Interactive.Connections)+len(spec.Tools.Interactive.RequireApproval)+
			len(spec.Tools.Background.Connections)+len(spec.Tools.Background.RequireApproval) > 0 {
			fail("spec.agent.tools is meaningless on a harness template; the harness brings its own tools")
		}
		if h := spec.Runtime.Harness; h != nil {
			if h.EdgeRef.Kind != "" || h.EdgeRef.Name != "" {
				fail("spec.agent.runtime.harness.edgeRef must be empty: it comes from the edge wiring slot")
			}
			if h.Harness != "" {
				fail("spec.agent.runtime.harness.harness must be empty: it comes from the harness wiring slot")
			}
			if h.ProviderRef != nil {
				fail("spec.agent.runtime.harness.providerRef must be empty: it comes from the harnessProvider wiring slot")
			}
			if h.GitHubConnectionRef != nil {
				fail("spec.agent.runtime.harness.githubConnectionRef must be empty: it comes from the githubConnection wiring slot")
			}
		}
	case agentsv1alpha1.RuntimeModel:
		if kinds[SlotModel] == 0 {
			fail("a model template must declare a model wiring slot")
		}
		for _, no := range []string{SlotEdge, SlotHarness, SlotHarnessProvider, SlotGitHubConnection} {
			if kinds[no] > 0 {
				fail("a model template cannot declare a %s slot; a GitHub connection is a connection slot of type github", no)
			}
		}
		if spec.Runtime.Harness != nil {
			fail("spec.agent.runtime.harness is refused on a model template")
		}
		if m := spec.Runtime.Model; m != nil && (m.ModelRef.Name != "" || m.Background != nil || len(m.Fallbacks) > 0) {
			fail("spec.agent.runtime.model must be empty: the model comes from the model wiring slot")
		}
		for _, grant := range []struct {
			name string
			g    agentsv1alpha1.ToolGrant
		}{{"interactive", spec.Tools.Interactive}, {"background", spec.Tools.Background}} {
			if len(grant.g.Connections) > 0 {
				fail("spec.agent.tools.%s.connections must be empty: connections come from connection wiring slots", grant.name)
			}
		}
	default:
		fail("spec.agent.runtime.type %q must be Model or Harness", spec.Runtime.Type)
	}
	if len(spec.Channels) > 0 {
		fail("spec.agent.channels must be empty: the channel comes from the channel wiring slot")
	}
	if len(spec.Skills) > 0 {
		fail("spec.agent.skills must be empty: a template cannot know the workspace's Skills")
	}
	switch spec.Autonomy {
	case "", agentsv1alpha1.AutonomySuggest, agentsv1alpha1.AutonomyAsk, agentsv1alpha1.AutonomyAuto:
	default:
		fail("spec.agent.autonomy %q must be suggest, ask or auto", spec.Autonomy)
	}

	// Schedules: cron only, named, unique, answering on the one channel a
	// template can wire.
	names := map[string]bool{}
	for i, s := range t.Spec.Schedules {
		at := fmt.Sprintf("spec.schedules[%d]", i)
		if !dnsLabelRE.MatchString(s.Name) {
			fail("%s.name %q must be a DNS label", at, s.Name)
		}
		if names[s.Name] {
			fail("%s.name %q is declared twice", at, s.Name)
		}
		names[s.Name] = true
		if s.Spec.AgentRef != "" {
			fail("%s.spec.agentRef must be empty: it is the created agent", at)
		}
		if s.Spec.AddonVerb != nil {
			fail("%s.spec.addonVerb is not supported on an agent template schedule", at)
		}
		if s.Spec.Type != agentsv1alpha1.ScheduleTypeCron {
			fail("%s.spec.type must be cron", at)
		}
		if strings.TrimSpace(s.Spec.Schedule) == "" {
			fail("%s.spec.schedule is required", at)
		}
		if strings.TrimSpace(s.Spec.Task) == "" {
			fail("%s.spec.task is required", at)
		}
		if s.Spec.RunAt != nil || s.Spec.Checklist != "" {
			fail("%s carries wakeup or heartbeat fields on a cron schedule", at)
		}
		if s.Spec.ChannelRef != "" && s.Spec.ChannelRef != primaryChannelName {
			fail("%s.spec.channelRef %q must be %q or empty: a template wires one channel", at, s.Spec.ChannelRef, primaryChannelName)
		}
		if s.Spec.ChannelRef != "" && kinds[SlotChannel] == 0 {
			fail("%s answers on a channel but the template declares no channel slot", at)
		}
	}
	return errors.Join(errs...)
}
