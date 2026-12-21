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

// windowsHarnessAgent is a harness Agent on the WindowsServer "winbox".
func windowsHarnessAgent() *agentsv1alpha1.Agent {
	return &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid", Generation: 2},
		Spec: agentsv1alpha1.AgentSpec{DisplayName: "Coder", Runtime: agentsv1alpha1.AgentRuntime{
			Type: agentsv1alpha1.RuntimeHarness,
			Harness: &agentsv1alpha1.AgentHarnessRuntime{
				EdgeRef:  agentsv1alpha1.HarnessEdgeRef{Kind: "WindowsServer", Name: "winbox"},
				ModelRef: agentsv1alpha1.LocalObjectReference{Name: "sonnet"},
			},
		}},
		Status: agentsv1alpha1.AgentStatus{ServiceAccount: &agentsv1alpha1.ServiceAccountReference{Namespace: "default", Name: "sa"}},
	}
}

// A harness Agent on a Windows host is granted that WindowsServer and its
// harness verb on windowsservers, and nothing of a Linux server.
func TestUsesOnWindows(t *testing.T) {
	grants, err := Uses(context.Background(), nil, windowsHarnessAgent())
	if err != nil {
		t.Fatal(err)
	}
	rules := workloadidentity.Rules(grants)
	for _, want := range []rbacv1.PolicyRule{
		{APIGroups: []string{"edges.railgrid.ai"}, Resources: []string{"windowsservers"}, ResourceNames: []string{"winbox"}, Verbs: []string{"get"}},
		{APIGroups: []string{"edges.railgrid.ai"}, Resources: []string{"windowsservers/harness"}, ResourceNames: []string{"winbox"}, Verbs: []string{"create", "get", "update"}},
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
				t.Errorf("a Windows host's Agent is granted %s", resource)
			}
		}
	}
}

// A Windows host's harness is ready when the WindowsServer reports it ready.
// A Linux server of the same name says nothing about it.
func TestAHarnessAgentOnWindowsWaitsForItsHarness(t *testing.T) {
	provider := &aiv1alpha1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: "claude"}, Spec: aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderClaudeCode}}
	edge := func(gvk string, ready bool) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": "winbox"},
			"status": map[string]any{"harnesses": []any{map[string]any{"name": "claude", "ready": ready}}}}}
		if gvk == "WindowsServer" {
			u.SetGroupVersionKind(WindowsServerGVK)
		} else {
			u.SetGroupVersionKind(LinuxServerGVK)
		}
		return u
	}

	c := fakes.Client(windowsHarnessAgent(), readyModel("sonnet", "claude"), provider.DeepCopy(), edge("LinuxServer", true))
	got, _ := reconcileAgent(t, c)
	if cond := condition(got, agentsv1alpha1.ConditionBackendReady); cond.Reason != agentsv1alpha1.ReasonNotFound || !strings.Contains(cond.Message, "WindowsServer") {
		t.Errorf("with no WindowsServer, BackendReady = %+v", cond)
	}

	for _, ready := range []bool{false, true} {
		c := fakes.Client(windowsHarnessAgent(), readyModel("sonnet", "claude"), provider.DeepCopy(), edge("WindowsServer", ready))
		got, _ := reconcileAgent(t, c)
		cond := condition(got, agentsv1alpha1.ConditionBackendReady)
		if ready && cond.Status != metav1.ConditionTrue {
			t.Errorf("with the Windows host's claude ready, BackendReady = %+v", cond)
		}
		if !ready && cond.Reason != agentsv1alpha1.ReasonHarnessNotReady {
			t.Errorf("with the Windows host's claude not ready, BackendReady = %+v", cond)
		}
	}
}
