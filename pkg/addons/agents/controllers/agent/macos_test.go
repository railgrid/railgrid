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
	"slices"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// macHarnessAgent is a harness Agent on the MacOSServer "box".
func macHarnessAgent() *agentsv1alpha1.Agent {
	return &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid", Generation: 2},
		Spec: agentsv1alpha1.AgentSpec{DisplayName: "Coder", Runtime: agentsv1alpha1.AgentRuntime{
			Type: agentsv1alpha1.RuntimeHarness,
			Harness: &agentsv1alpha1.AgentHarnessRuntime{
				EdgeRef:  agentsv1alpha1.HarnessEdgeRef{Kind: "MacOSServer", Name: "box"},
				ModelRef: agentsv1alpha1.LocalObjectReference{Name: "sonnet"},
			},
		}},
		Status: agentsv1alpha1.AgentStatus{ServiceAccount: &agentsv1alpha1.ServiceAccountReference{Namespace: "default", Name: "sa"}},
	}
}

// A harness Agent on a Mac is granted that Mac and its harness verb, on
// macosservers, and nothing of a Linux server.
func TestUsesOnAMac(t *testing.T) {
	grants, err := Uses(context.Background(), nil, macHarnessAgent())
	if err != nil {
		t.Fatal(err)
	}
	rules := workloadidentity.Rules(grants)
	for _, want := range []rbacv1.PolicyRule{
		{APIGroups: []string{"edges.railgrid.ai"}, Resources: []string{"macosservers"}, ResourceNames: []string{"box"}, Verbs: []string{"get"}},
		{APIGroups: []string{"edges.railgrid.ai"}, Resources: []string{"macosservers/harness"}, ResourceNames: []string{"box"}, Verbs: []string{"create", "get", "update"}},
	} {
		found := false
		for _, rule := range rules {
			found = found || (slices.Equal(rule.Resources, want.Resources) && slices.Equal(rule.ResourceNames, want.ResourceNames) && slices.Equal(rule.Verbs, want.Verbs))
		}
		if !found {
			t.Errorf("no rule %+v in %+v", want, rules)
		}
	}
	for _, rule := range rules {
		for _, resource := range rule.Resources {
			if strings.HasPrefix(resource, "linuxservers") {
				t.Errorf("a Mac's Agent is granted %s", resource)
			}
		}
	}
}

// A Mac's harness is ready when the MacOSServer reports it ready. A Linux
// server of the same name says nothing about it.
func TestAHarnessAgentOnAMacWaitsForItsHarness(t *testing.T) {
	provider := &aiv1alpha1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: "claude"}, Spec: aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderClaudeCode}}
	edge := func(gvk string, ready bool) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": "box"},
			"status": map[string]any{"harnesses": []any{map[string]any{"name": "claude", "ready": ready}}}}}
		if gvk == "MacOSServer" {
			u.SetGroupVersionKind(MacOSServerGVK)
		} else {
			u.SetGroupVersionKind(LinuxServerGVK)
		}
		return u
	}

	// Only a ready Linux server of that name: the Mac is not there.
	c := fakes.Client(macHarnessAgent(), readyModel("sonnet", "claude"), provider.DeepCopy(), edge("LinuxServer", true))
	got, _ := reconcileAgent(t, c)
	if cond := condition(got, agentsv1alpha1.ConditionBackendReady); cond.Reason != agentsv1alpha1.ReasonNotFound || !strings.Contains(cond.Message, "MacOSServer") {
		t.Errorf("with no Mac, BackendReady = %+v", cond)
	}

	for _, ready := range []bool{false, true} {
		c := fakes.Client(macHarnessAgent(), readyModel("sonnet", "claude"), provider.DeepCopy(), edge("MacOSServer", ready))
		got, _ := reconcileAgent(t, c)
		cond := condition(got, agentsv1alpha1.ConditionBackendReady)
		if ready && cond.Status != metav1.ConditionTrue {
			t.Errorf("with the Mac's claude ready, BackendReady = %+v", cond)
		}
		if !ready && cond.Reason != agentsv1alpha1.ReasonHarnessNotReady {
			t.Errorf("with the Mac's claude not ready, BackendReady = %+v", cond)
		}
	}
}

func TestHarnessAgentAdditionalModelsSameAndMixedProviders(t *testing.T) {
	agyProvider := &aiv1alpha1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: "antigravity"}, Spec: aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderAntigravity, AuthMode: aiv1alpha1.ModelProviderAuthHost}}
	claudeProvider := &aiv1alpha1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: "claude"}, Spec: aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderClaudeCode}}
	edge := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "box"},
		"status":   map[string]any{"harnesses": []any{map[string]any{"name": "antigravity", "ready": true, "hostAuth": "ready"}}},
	}}
	edge.SetGroupVersionKind(LinuxServerGVK)

	t.Run("accepts additional models of same harness provider", func(t *testing.T) {
		ag := &agentsv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid", Generation: 1},
			Spec: agentsv1alpha1.AgentSpec{DisplayName: "Coder", Runtime: agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeHarness,
				Harness: &agentsv1alpha1.AgentHarnessRuntime{
					EdgeRef:    agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
					ModelRef:   agentsv1alpha1.LocalObjectReference{Name: "agy-hydrogen"},
					Background: &agentsv1alpha1.LocalObjectReference{Name: "agy-flash"},
					Models:     []agentsv1alpha1.LocalObjectReference{{Name: "agy-neon"}},
				},
			}},
		}
		c := fakes.Client(ag, readyModel("agy-hydrogen", "antigravity"), readyModel("agy-flash", "antigravity"), readyModel("agy-neon", "antigravity"), agyProvider.DeepCopy(), edge.DeepCopy())
		got, _ := reconcileAgent(t, c)
		if cond := condition(got, agentsv1alpha1.ConditionModelUsable); cond.Status != metav1.ConditionTrue {
			t.Errorf("ModelUsable = %+v, want True", cond)
		}
		if cond := condition(got, agentsv1alpha1.ConditionBackendReady); cond.Status != metav1.ConditionTrue {
			t.Errorf("BackendReady = %+v, want True", cond)
		}
	})

	t.Run("rejects additional model from a different harness provider", func(t *testing.T) {
		ag := &agentsv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid", Generation: 1},
			Spec: agentsv1alpha1.AgentSpec{DisplayName: "Coder", Runtime: agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeHarness,
				Harness: &agentsv1alpha1.AgentHarnessRuntime{
					EdgeRef:  agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
					ModelRef: agentsv1alpha1.LocalObjectReference{Name: "agy-hydrogen"},
					Models:   []agentsv1alpha1.LocalObjectReference{{Name: "sonnet"}},
				},
			}},
		}
		c := fakes.Client(ag, readyModel("agy-hydrogen", "antigravity"), readyModel("sonnet", "claude"), agyProvider.DeepCopy(), claudeProvider.DeepCopy(), edge.DeepCopy())
		got, _ := reconcileAgent(t, c)
		cond := condition(got, agentsv1alpha1.ConditionModelUsable)
		if cond.Status != metav1.ConditionFalse || cond.Reason != agentsv1alpha1.ReasonInvalidSpec {
			t.Errorf("ModelUsable = %+v, want False / InvalidSpec", cond)
		}
	})

	t.Run("remains usable when primary harness model is ready and additional/background models are not ready", func(t *testing.T) {
		ag := &agentsv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid", Generation: 1},
			Spec: agentsv1alpha1.AgentSpec{DisplayName: "Coder", Runtime: agentsv1alpha1.AgentRuntime{
				Type: agentsv1alpha1.RuntimeHarness,
				Harness: &agentsv1alpha1.AgentHarnessRuntime{
					EdgeRef:    agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
					ModelRef:   agentsv1alpha1.LocalObjectReference{Name: "agy-hydrogen"},
					Background: &agentsv1alpha1.LocalObjectReference{Name: "agy-flash"},
					Models:     []agentsv1alpha1.LocalObjectReference{{Name: "agy-neon"}},
				},
			}},
			Status: agentsv1alpha1.AgentStatus{ServiceAccount: &agentsv1alpha1.ServiceAccountReference{Namespace: "default", Name: "sa"}},
		}
		c := fakes.Client(
			ag,
			readyModel("agy-hydrogen", "antigravity"),
			unreadyModel("agy-flash", "antigravity", "flash disabled"),
			unreadyModel("agy-neon", "antigravity", "neon disabled"),
			agyProvider.DeepCopy(),
			edge.DeepCopy(),
		)
		got, _ := reconcileAgent(t, c)
		cond := condition(got, agentsv1alpha1.ConditionModelUsable)
		if cond.Status != metav1.ConditionTrue {
			t.Errorf("ModelUsable = %+v, want True", cond)
		}
		if ready := condition(got, agentsv1alpha1.ConditionReady); ready.Status != metav1.ConditionTrue {
			t.Errorf("Ready = %+v, want True", ready)
		}
	})
}
