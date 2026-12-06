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
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// rulesFor are the role rules of what the spec grants, beyond what every
// model agent holds.
func rulesFor(t *testing.T, agent *agentsv1alpha1.Agent) []rbacv1.PolicyRule {
	t.Helper()
	grants, err := Uses(context.Background(), nil, agent)
	if err != nil {
		t.Fatal(err)
	}
	var out []rbacv1.PolicyRule
	for _, rule := range workloadidentity.Rules(grants) {
		if rule.APIGroups[0] == agentsv1alpha1.GroupName {
			out = append(out, rule)
		}
	}
	return out
}

// The role says what the spec allows: create on agents/run of each delegate
// and no other, a verb per self-configuration scope on its own Agent, and
// for a harness agent the add-on's mcp resource. No update on any Agent.
func TestTheRoleRulesMatchTheSpec(t *testing.T) {
	agent := modelAgent()
	if rules := rulesFor(t, agent); len(rules) != 0 {
		t.Fatalf("an agent with neither holds %+v", rules)
	}

	agent.Spec.Delegates = []agentsv1alpha1.LocalObjectReference{{Name: "researcher"}, {Name: "writer"}, {Name: "researcher"}}
	agent.Spec.SelfConfiguration = &agentsv1alpha1.AgentSelfConfiguration{Enabled: true,
		Scopes: []agentsv1alpha1.AgentSelfConfigurationScope{{Name: agentsv1alpha1.SelfConfigScopeMemory}, {Name: agentsv1alpha1.SelfConfigScopePrompt}}}
	want := []rbacv1.PolicyRule{
		{APIGroups: []string{agentsv1alpha1.GroupName}, Resources: []string{"agents"}, Verbs: []string{"get"}, ResourceNames: []string{"helper"}},
		{APIGroups: []string{agentsv1alpha1.GroupName}, Resources: []string{"agents/run"}, Verbs: []string{"create"}, ResourceNames: []string{"researcher", "writer"}},
		{APIGroups: []string{agentsv1alpha1.GroupName}, Resources: []string{"agents/self-configuration"}, Verbs: []string{"memory", "prompt"}, ResourceNames: []string{"helper"}},
	}
	if got := rulesFor(t, agent); !equality.Semantic.DeepEqual(got, want) {
		t.Errorf("rules = %+v\nwant  %+v", got, want)
	}

	// Self-configuration off grants none of it, whatever the scopes say.
	agent.Spec.SelfConfiguration.Enabled = false
	for _, rule := range rulesFor(t, agent) {
		if rule.Resources[0] != "agents/run" {
			t.Errorf("self-configuration off still grants %+v", rule)
		}
	}

	// A harness agent reaches its tools on the add-on's mcp resource.
	agent.Spec.SelfConfiguration = &agentsv1alpha1.AgentSelfConfiguration{Enabled: true}
	agent.Spec.Runtime = agentsv1alpha1.AgentRuntime{Type: agentsv1alpha1.RuntimeHarness, Harness: &agentsv1alpha1.AgentHarnessRuntime{
		EdgeRef: agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"}, ModelRef: agentsv1alpha1.LocalObjectReference{Name: "claude"}}}
	var mcp, self *rbacv1.PolicyRule
	for _, rule := range rulesFor(t, agent) {
		switch rule.Resources[0] {
		case agentsv1alpha1.MCPResource:
			mcp = &rule
		case agentsv1alpha1.SelfConfigurationResource:
			self = &rule
		}
		for _, verb := range rule.Verbs {
			if rule.Resources[0] == "agents" && verb != "get" {
				t.Errorf("the identity may %s its Agent", verb)
			}
		}
	}
	if mcp == nil || len(mcp.ResourceNames) != 0 || strings.Join(mcp.Verbs, ",") != "create,list" {
		t.Errorf("mcp rule = %+v", mcp)
	}
	if self == nil || strings.Join(self.Verbs, ",") != "memory,prompt,triggers" {
		t.Errorf("every scope = %+v", self)
	}
}

// DelegatesResolved says which delegate is missing or not Ready, and an
// agent naming none has no such condition. It is not part of Ready.
func TestDelegatesResolved(t *testing.T) {
	agent := modelAgent()
	agent.Spec.Tools = agentsv1alpha1.AgentTools{}
	agent.Spec.Delegates = []agentsv1alpha1.LocalObjectReference{{Name: "researcher"}}
	unready := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "researcher"}}
	c := fakes.Client(agent, readyModel("smart", "openai"))

	got, _ := reconcileAgent(t, c)
	if d := condition(got, agentsv1alpha1.ConditionDelegatesResolved); d.Status != metav1.ConditionFalse || d.Reason != agentsv1alpha1.ReasonNotFound {
		t.Errorf("missing delegate: %+v", d)
	}
	if ready := condition(got, agentsv1alpha1.ConditionReady); ready.Status != metav1.ConditionTrue {
		t.Errorf("a missing delegate made the agent not Ready: %+v", ready)
	}

	if err := c.Create(context.Background(), unready); err != nil {
		t.Fatal(err)
	}
	got, _ = reconcileAgent(t, c)
	if d := condition(got, agentsv1alpha1.ConditionDelegatesResolved); d.Reason != agentsv1alpha1.ReasonDelegateNotReady || !strings.Contains(d.Message, "researcher") {
		t.Errorf("unready delegate: %+v", d)
	}

	unready.Status.Conditions = []metav1.Condition{{Type: agentsv1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: "Ready", LastTransitionTime: metav1.Now()}}
	if err := c.Status().Update(context.Background(), unready); err != nil {
		t.Fatal(err)
	}
	got, _ = reconcileAgent(t, c)
	if d := condition(got, agentsv1alpha1.ConditionDelegatesResolved); d.Status != metav1.ConditionTrue {
		t.Errorf("ready delegate: %+v", d)
	}

	got.Spec.Delegates = nil
	if err := c.Update(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	got, _ = reconcileAgent(t, c)
	if d := condition(got, agentsv1alpha1.ConditionDelegatesResolved); d.Type != "" {
		t.Errorf("no delegates, still %+v", d)
	}
}
