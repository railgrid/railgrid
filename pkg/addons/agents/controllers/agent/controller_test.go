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
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// permissions answers what Identities.Permissions would: missing, and
// whether the role is written but kcp has not caught up.
type permissions struct {
	missing string
	written bool
	asked   *[]string
}

func (p permissions) Permissions(_ context.Context, _ client.Reader, _ string, _ client.Object, grants []workloadidentity.Grant) (string, bool, error) {
	if p.asked != nil {
		for _, rule := range workloadidentity.Rules(grants) {
			*p.asked = append(*p.asked, rule.Resources[0]+"/"+strings.Join(rule.ResourceNames, ","))
		}
	}
	return p.missing, p.written, nil
}

func readyModel(name, provider string) *aiv1alpha1.Model {
	return &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       aiv1alpha1.ModelSpec{ProviderRef: aiv1alpha1.LocalObjectReference{Name: provider}, Model: "m"},
		Status: aiv1alpha1.ModelStatus{Conditions: []metav1.Condition{{Type: aiv1alpha1.ConditionReady, Status: metav1.ConditionTrue,
			Reason: "Ready", Message: "ok", LastTransitionTime: metav1.Now()}}},
	}
}

func unreadyModel(name, provider, message string) *aiv1alpha1.Model {
	return &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       aiv1alpha1.ModelSpec{ProviderRef: aiv1alpha1.LocalObjectReference{Name: provider}, Model: "m"},
		Status: aiv1alpha1.ModelStatus{Conditions: []metav1.Condition{{Type: aiv1alpha1.ConditionReady, Status: metav1.ConditionFalse,
			Reason: "ProviderNotReady", Message: message, LastTransitionTime: metav1.Now()}}},
	}
}

func modelAgent() *agentsv1alpha1.Agent {
	return &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid", Generation: 2},
		Spec: agentsv1alpha1.AgentSpec{
			DisplayName: "Helper",
			Runtime: agentsv1alpha1.AgentRuntime{Type: agentsv1alpha1.RuntimeModel, Model: &agentsv1alpha1.AgentModelRuntime{
				ModelRef: agentsv1alpha1.LocalObjectReference{Name: "smart"},
			}},
			Tools: agentsv1alpha1.AgentTools{Interactive: agentsv1alpha1.ToolGrant{Connections: []agentsv1alpha1.LocalObjectReference{{Name: "github"}}}},
		},
		Status: agentsv1alpha1.AgentStatus{ServiceAccount: &agentsv1alpha1.ServiceAccountReference{Namespace: "default", Name: "agent-helper-abc"}},
	}
}

func reconcileAgent(t *testing.T, c client.Client, granted ...permissions) (*agentsv1alpha1.Agent, reconcile.Result) {
	t.Helper()
	p := permissions{}
	if len(granted) > 0 {
		p = granted[0]
	}
	r := &Reconciler{Manager: fakes.Manager{C: c}, Permissions: p}
	// The first reconcile of a new Agent only puts its finalizer on.
	var res reconcile.Result
	for range 2 {
		var err error
		res, err = r.Reconcile(context.Background(), mcreconcile.Request{ClusterName: fakes.Cluster,
			Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "helper"}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	got := &agentsv1alpha1.Agent{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: "helper"}, got); err != nil {
		t.Fatal(err)
	}
	return got, res
}

func condition(a *agentsv1alpha1.Agent, t string) metav1.Condition {
	if c := apimeta.FindStatusCondition(a.Status.Conditions, t); c != nil {
		return *c
	}
	return metav1.Condition{}
}

func TestAnAgentIsReadyWhenItsUseIsGranted(t *testing.T) {
	toolConn := &aiv1alpha1.ToolConnection{ObjectMeta: metav1.ObjectMeta{Name: "github"}}
	agent := modelAgent()
	c := fakes.Client(agent, readyModel("smart", "openai"), toolConn)
	got, res := reconcileAgent(t, c)
	if ready := condition(got, agentsv1alpha1.ConditionReady); ready.Status != metav1.ConditionTrue {
		t.Errorf("Ready = %+v; conditions %+v", ready, got.Status.Conditions)
	}
	if res.RequeueAfter != 0 {
		t.Errorf("a usable agent requeues after %v", res.RequeueAfter)
	}
}

// What the identity lacks is PermissionsReady, and the Agent is not Ready
// without it. A role written that kcp has not caught up with is asked again
// shortly; anything else waits for a watch.
func TestPermissionsReady(t *testing.T) {
	toolConn := &aiv1alpha1.ToolConnection{ObjectMeta: metav1.ObjectMeta{Name: "github"}}
	for _, tc := range []struct {
		name    string
		p       permissions
		requeue bool
	}{
		{name: "role not written", p: permissions{missing: "ClusterRole agent-helper-abc is not written yet"}},
		{name: "authorizer lags", p: permissions{missing: "kcp does not yet let ServiceAccount default/agent-helper-abc use models \"smart\"", written: true}, requeue: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked []string
			tc.p.asked = &asked
			c := fakes.Client(modelAgent(), readyModel("smart", "openai"), toolConn)
			got, res := reconcileAgent(t, c, tc.p)
			cond := condition(got, agentsv1alpha1.ConditionPermissionsReady)
			if cond.Status != metav1.ConditionFalse || cond.Reason != agentsv1alpha1.ReasonPermissionsPending || cond.Message != tc.p.missing {
				t.Errorf("PermissionsReady = %+v", cond)
			}
			if condition(got, agentsv1alpha1.ConditionReady).Status != metav1.ConditionFalse {
				t.Error("an agent without its permissions is Ready")
			}
			if (res.RequeueAfter != 0) != tc.requeue {
				t.Errorf("RequeueAfter = %v, want a requeue: %v", res.RequeueAfter, tc.requeue)
			}
			if want := []string{"models/smart", "toolconnections/github", "apibindings/"}; !slices.Equal(asked, want) {
				t.Errorf("asked about %v, want what the agent names %v", asked, want)
			}
		})
	}
}

// What an Agent names is what its ServiceAccount is granted, by name: every
// Model, every ToolConnection, and a harness Agent's edge.
func TestUses(t *testing.T) {
	agent := modelAgent()
	agent.Spec.Runtime.Model.Background = &agentsv1alpha1.LocalObjectReference{Name: "cheap"}
	agent.Spec.Runtime.Model.Fallbacks = []agentsv1alpha1.LocalObjectReference{{Name: "smart"}, {Name: "spare"}}
	agent.Spec.Tools.Background.Connections = []agentsv1alpha1.LocalObjectReference{{Name: "slack"}}
	grants, err := Uses(context.Background(), nil, agent)
	if err != nil {
		t.Fatal(err)
	}
	rules := workloadidentity.Rules(grants)
	want := []rbacv1.PolicyRule{
		{APIGroups: []string{"ai.railgrid.ai"}, Resources: []string{"models"}, ResourceNames: []string{"cheap", "smart", "spare"}, Verbs: []string{"use"}},
		{APIGroups: []string{"ai.railgrid.ai"}, Resources: []string{"toolconnections"}, ResourceNames: []string{"github", "slack"}, Verbs: []string{"use"}},
		{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apibindings"}, Verbs: []string{"get", "list"}},
	}
	if !equality.Semantic.DeepEqual(rules, want) {
		t.Errorf("rules = %+v, want %+v", rules, want)
	}
	for _, rule := range rules {
		if slices.Contains(rule.APIGroups, "apps.ai.railgrid.ai") {
			t.Errorf("unexpected apps.ai.railgrid.ai grant on default agent role: %+v", rule)
		}
	}

	harness := &agentsv1alpha1.Agent{ObjectMeta: metav1.ObjectMeta{Name: "coder", UID: "u"}, Spec: agentsv1alpha1.AgentSpec{Runtime: agentsv1alpha1.AgentRuntime{
		Type: agentsv1alpha1.RuntimeHarness,
		Harness: &agentsv1alpha1.AgentHarnessRuntime{
			EdgeRef:             agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
			Harness:             agentsv1alpha1.HarnessClaude,
			ProviderRef:         &agentsv1alpha1.LocalObjectReference{Name: "claude-oauth"},
			GitHubConnectionRef: &agentsv1alpha1.LocalObjectReference{Name: "gh"},
		},
	}}}
	grants, err = Uses(context.Background(), nil, harness)
	if err != nil {
		t.Fatal(err)
	}
	want = []rbacv1.PolicyRule{
		{APIGroups: []string{"ai.railgrid.ai"}, Resources: []string{"modelproviders"}, ResourceNames: []string{"claude-oauth"}, Verbs: []string{"use"}},
		{APIGroups: []string{"ai.railgrid.ai"}, Resources: []string{"toolconnections"}, ResourceNames: []string{"gh"}, Verbs: []string{"use"}},
		{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apibindings"}, Verbs: []string{"get", "list"}},
		{APIGroups: []string{"edges.railgrid.ai"}, Resources: []string{"linuxservers"}, ResourceNames: []string{"box"}, Verbs: []string{"get"}},
		{APIGroups: []string{"edges.railgrid.ai"}, Resources: []string{"linuxservers/harness"}, ResourceNames: []string{"box"}, Verbs: []string{"create", "get", "update"}},
	}
	if rules := workloadidentity.Rules(grants); !equality.Semantic.DeepEqual(rules, want) {
		t.Errorf("harness rules = %+v, want %+v", rules, want)
	}

	hostHarness := harness.DeepCopy()
	hostHarness.Spec.Runtime.Harness.ProviderRef = nil
	grants, err = Uses(context.Background(), nil, hostHarness)
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range workloadidentity.Rules(grants) {
		if slices.Contains(rule.Resources, "modelproviders") || slices.Contains(rule.Resources, "models") {
			t.Errorf("host-auth harness should not grant model or modelprovider access: %+v", rule)
		}
	}
}

func TestMissingThingsAndPendingIdentity(t *testing.T) {
	agent := modelAgent()
	agent.Status.ServiceAccount = nil
	c := fakes.Client(agent)
	got, _ := reconcileAgent(t, c)
	for typ, reason := range map[string]string{
		agentsv1alpha1.ConditionIdentityReady:         agentsv1alpha1.ReasonIdentityPending,
		agentsv1alpha1.ConditionModelUsable:           agentsv1alpha1.ReasonNotFound,
		agentsv1alpha1.ConditionToolConnectionsUsable: agentsv1alpha1.ReasonNotFound,
	} {
		if cond := condition(got, typ); cond.Reason != reason || cond.ObservedGeneration != 2 {
			t.Errorf("%s = %+v, want %s", typ, cond, reason)
		}
	}
}

func readyProvider(name string, ptype aiv1alpha1.ModelProviderType, authMode aiv1alpha1.ModelProviderAuthMode) *aiv1alpha1.ModelProvider {
	return &aiv1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       aiv1alpha1.ModelProviderSpec{Type: ptype, AuthMode: authMode},
		Status: aiv1alpha1.ModelProviderStatus{Conditions: []metav1.Condition{{
			Type: aiv1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: "Ready", Message: "ok", LastTransitionTime: metav1.Now(),
		}}},
	}
}

func TestAHarnessNeedsAHarnessCredentialAndItsEdge(t *testing.T) {
	agent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"},
		Spec: agentsv1alpha1.AgentSpec{DisplayName: "Coder", Runtime: agentsv1alpha1.AgentRuntime{
			Type: agentsv1alpha1.RuntimeHarness,
			Harness: &agentsv1alpha1.AgentHarnessRuntime{
				EdgeRef:     agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
				Harness:     agentsv1alpha1.HarnessClaude,
				ProviderRef: &agentsv1alpha1.LocalObjectReference{Name: "openai"},
			},
		}},
		Status: agentsv1alpha1.AgentStatus{ServiceAccount: &agentsv1alpha1.ServiceAccountReference{Namespace: "default", Name: "sa"}},
	}
	provider := readyProvider("openai", aiv1alpha1.ModelProviderOpenAI, "")
	c := fakes.Client(agent, provider)
	got, _ := reconcileAgent(t, c)
	if cond := condition(got, agentsv1alpha1.ConditionModelUsable); cond.Reason != agentsv1alpha1.ReasonNotAHarnessCredential {
		t.Errorf("ModelUsable = %+v", cond)
	}
	if cond := condition(got, agentsv1alpha1.ConditionBackendReady); cond.Reason != agentsv1alpha1.ReasonNotFound {
		t.Errorf("BackendReady = %+v", cond)
	}

	// Host-auth harness requires no Model or ModelProvider CR at all.
	hostOnly := agent.DeepCopy()
	hostOnly.Spec.Runtime.Harness.ProviderRef = nil
	edge := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "box"},
		"status":   map[string]any{"harnesses": []any{map[string]any{"name": "claude", "ready": true, "hostAuth": "ready"}}},
	}}
	edge.SetGroupVersionKind(LinuxServerGVK)
	got, _ = reconcileAgent(t, fakes.Client(hostOnly, edge))
	if cond := condition(got, agentsv1alpha1.ConditionModelUsable); cond.Status != metav1.ConditionTrue {
		t.Errorf("host-only ModelUsable = %+v, want True", cond)
	}
	if cond := condition(got, agentsv1alpha1.ConditionBackendReady); cond.Status != metav1.ConditionTrue {
		t.Errorf("host-only BackendReady = %+v, want True", cond)
	}
}

func TestAChannelBelongsToTheOldestAgent(t *testing.T) {
	older := modelAgent()
	older.Name, older.CreationTimestamp = "older", metav1.NewTime(time.Unix(1, 0))
	older.Spec.Channels = []agentsv1alpha1.AgentChannel{{Name: "primary", ChannelRef: agentsv1alpha1.LocalObjectReference{Name: "tg"}}}
	agent := modelAgent()
	agent.CreationTimestamp = metav1.NewTime(time.Unix(2, 0))
	agent.Spec.Channels = older.Spec.Channels
	ch := &agentsv1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: "tg"}}
	c := fakes.Client(agent, older, ch)
	got, _ := reconcileAgent(t, c)
	if cond := condition(got, agentsv1alpha1.ConditionChannelsResolved); cond.Reason != agentsv1alpha1.ReasonChannelConflict {
		t.Errorf("ChannelsResolved = %+v", cond)
	}
}

// A harness Agent's backend is ready when its edge reports the configured
// harness ready.
func TestAHarnessAgentWaitsForItsHarness(t *testing.T) {
	agent := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"},
		Spec: agentsv1alpha1.AgentSpec{DisplayName: "Coder", Runtime: agentsv1alpha1.AgentRuntime{
			Type: agentsv1alpha1.RuntimeHarness,
			Harness: &agentsv1alpha1.AgentHarnessRuntime{
				EdgeRef:     agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
				Harness:     agentsv1alpha1.HarnessClaude,
				ProviderRef: &agentsv1alpha1.LocalObjectReference{Name: "claude"},
			},
		}},
		Status: agentsv1alpha1.AgentStatus{ServiceAccount: &agentsv1alpha1.ServiceAccountReference{Namespace: "default", Name: "sa"}},
	}
	provider := readyProvider("claude", aiv1alpha1.ModelProviderClaudeCode, "")
	edge := func(ready bool) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": "box"},
			"status": map[string]any{"harnesses": []any{
				map[string]any{"name": "codex", "ready": true},
				map[string]any{"name": "claude", "ready": ready},
			}}}}
		u.SetGroupVersionKind(LinuxServerGVK)
		return u
	}
	for _, ready := range []bool{false, true} {
		c := fakes.Client(agent.DeepCopy(), provider.DeepCopy(), edge(ready))
		got, _ := reconcileAgent(t, c)
		cond := condition(got, agentsv1alpha1.ConditionBackendReady)
		if ready && cond.Status != metav1.ConditionTrue {
			t.Errorf("with claude ready, BackendReady = %+v", cond)
		}
		if !ready && (cond.Reason != agentsv1alpha1.ReasonHarnessNotReady || !strings.Contains(cond.Message, "claude")) {
			t.Errorf("with claude not ready, BackendReady = %+v", cond)
		}
	}
}

func TestHarnessHostAuthBackendReadiness(t *testing.T) {
	for _, hcase := range []struct {
		harnessName  agentsv1alpha1.HarnessName
		providerType aiv1alpha1.ModelProviderType
	}{
		{agentsv1alpha1.HarnessClaude, aiv1alpha1.ModelProviderClaudeCode},
		{agentsv1alpha1.HarnessCodex, aiv1alpha1.ModelProviderCodex},
		{agentsv1alpha1.HarnessAntigravity, aiv1alpha1.ModelProviderAntigravity},
	} {
		t.Run(string(hcase.harnessName), func(t *testing.T) {
			agent := &agentsv1alpha1.Agent{
				ObjectMeta: metav1.ObjectMeta{Name: "helper", UID: "agent-uid"},
				Spec: agentsv1alpha1.AgentSpec{DisplayName: "Coder", Runtime: agentsv1alpha1.AgentRuntime{
					Type: agentsv1alpha1.RuntimeHarness,
					Harness: &agentsv1alpha1.AgentHarnessRuntime{
						EdgeRef: agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
						Harness: hcase.harnessName,
					},
				}},
				Status: agentsv1alpha1.AgentStatus{ServiceAccount: &agentsv1alpha1.ServiceAccountReference{Namespace: "default", Name: "sa"}},
			}
			makeEdge := func(hostAuth string) *unstructured.Unstructured {
				entry := map[string]any{"name": string(hcase.harnessName), "ready": true}
				if hostAuth != "" {
					entry["hostAuth"] = hostAuth
				}
				u := &unstructured.Unstructured{Object: map[string]any{
					"metadata": map[string]any{"name": "box"},
					"status":   map[string]any{"harnesses": []any{entry}},
				}}
				u.SetGroupVersionKind(LinuxServerGVK)
				return u
			}
			for _, tc := range []struct {
				hostAuth string
				want     metav1.ConditionStatus
				reason   string
			}{
				{"disabled", metav1.ConditionFalse, agentsv1alpha1.ReasonHarnessHostAuthDisabled},
				{"", metav1.ConditionFalse, agentsv1alpha1.ReasonHarnessHostAuthDisabled},
				{"login_required", metav1.ConditionFalse, agentsv1alpha1.ReasonHarnessHostAuthRequired},
				{"ready", metav1.ConditionTrue, ""},
			} {
				// Without providerRef (implicit host auth).
				c := fakes.Client(agent.DeepCopy(), makeEdge(tc.hostAuth))
				got, _ := reconcileAgent(t, c)
				cond := condition(got, agentsv1alpha1.ConditionBackendReady)
				if cond.Status != tc.want || (tc.reason != "" && cond.Reason != tc.reason) {
					t.Errorf("implicit hostAuth=%q: BackendReady = %+v, want status=%s reason=%q", tc.hostAuth, cond, tc.want, tc.reason)
				}
				// With explicit host-auth providerRef.
				withProv := agent.DeepCopy()
				withProv.Spec.Runtime.Harness.ProviderRef = &agentsv1alpha1.LocalObjectReference{Name: "host-prov"}
				prov := readyProvider("host-prov", hcase.providerType, aiv1alpha1.ModelProviderAuthHost)
				got, _ = reconcileAgent(t, fakes.Client(withProv, prov, makeEdge(tc.hostAuth)))
				cond = condition(got, agentsv1alpha1.ConditionBackendReady)
				if cond.Status != tc.want || (tc.reason != "" && cond.Reason != tc.reason) {
					t.Errorf("explicit hostAuth=%q: BackendReady = %+v, want status=%s reason=%q", tc.hostAuth, cond, tc.want, tc.reason)
				}
			}
		})
	}
}

func TestRequestsForModelProvider(t *testing.T) {
	a1 := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "a1"},
		Spec: agentsv1alpha1.AgentSpec{Runtime: agentsv1alpha1.AgentRuntime{
			Type: agentsv1alpha1.RuntimeHarness,
			Harness: &agentsv1alpha1.AgentHarnessRuntime{
				EdgeRef:     agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
				Harness:     agentsv1alpha1.HarnessAntigravity,
				ProviderRef: &agentsv1alpha1.LocalObjectReference{Name: "agy-host"},
			},
		}},
	}
	a2 := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "a2"},
		Spec: agentsv1alpha1.AgentSpec{Runtime: agentsv1alpha1.AgentRuntime{
			Type:  agentsv1alpha1.RuntimeModel,
			Model: &agentsv1alpha1.AgentModelRuntime{ModelRef: agentsv1alpha1.LocalObjectReference{Name: "gpt"}},
		}},
	}
	c := fakes.Client(a1, a2, readyModel("gpt", "openai"))
	reqs := requestsForModelProvider(context.Background(), c, "agy-host")
	if len(reqs) != 1 || reqs[0].Name != "a1" {
		t.Fatalf("requestsForModelProvider(agy-host) = %+v, want [a1]", reqs)
	}
	reqs = requestsForModelProvider(context.Background(), c, "openai")
	if len(reqs) != 1 || reqs[0].Name != "a2" {
		t.Fatalf("requestsForModelProvider(openai) = %+v, want [a2]", reqs)
	}
	if empty := requestsForModelProvider(context.Background(), c, "unused"); len(empty) != 0 {
		t.Fatalf("requestsForModelProvider(unused) = %+v, want empty", empty)
	}
}

// purger records what it was asked to purge, and fails while fail is set.
type purger struct {
	purged []string
	fail   error
}

func (p *purger) Purge(_ context.Context, cluster string, agent *agentsv1alpha1.Agent) error {
	if p.fail != nil {
		return p.fail
	}
	p.purged = append(p.purged, cluster+"/"+agent.Name+"/"+string(agent.UID))
	return nil
}

// The finalizer is on an Agent before anything else is said about it, so
// before it can be Ready and anything is written for it; a deleted Agent is
// let go only once what it left is purged, and a purge that fails holds it.
func TestAnAgentIsPurgedBeforeItGoes(t *testing.T) {
	toolConn := &aiv1alpha1.ToolConnection{ObjectMeta: metav1.ObjectMeta{Name: "github"}}
	agent := modelAgent()
	c := fakes.Client(agent, readyModel("smart", "openai"), toolConn)
	p := &purger{}
	r := &Reconciler{Manager: fakes.Manager{C: c}, Permissions: permissions{}, Purger: p}
	req := mcreconcile.Request{ClusterName: fakes.Cluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "helper"}}}
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	got := &agentsv1alpha1.Agent{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: "helper"}, got); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(got.Finalizers, agentsv1alpha1.AgentFinalizer) || len(got.Status.Conditions) != 0 {
		t.Fatalf("after the first reconcile: finalizers %v, conditions %v; want the finalizer alone", got.Finalizers, got.Status.Conditions)
	}

	if err := c.Delete(context.Background(), got); err != nil {
		t.Fatal(err)
	}
	p.fail = errors.New("the database is away")
	if _, err := r.Reconcile(context.Background(), req); err == nil {
		t.Fatal("a purge that failed let the agent go")
	}
	if err := c.Get(context.Background(), client.ObjectKey{Name: "helper"}, got); err != nil {
		t.Fatalf("the agent is gone after a failed purge: %v", err)
	}
	p.fail = nil
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if len(p.purged) != 1 || p.purged[0] != fakes.Cluster+"/helper/agent-uid" {
		t.Errorf("purged %v; want the agent's incarnation in its workspace", p.purged)
	}
	if err := c.Get(context.Background(), client.ObjectKey{Name: "helper"}, got); !apierrors.IsNotFound(err) {
		t.Errorf("the purged agent is still there: %v", err)
	}
}

// The last change an agent made to itself, recorded on it by the tool call,
// is said on SelfConfigured by the reconciler, with the change's time.
func TestSelfConfiguredIsProjectedFromTheRecord(t *testing.T) {
	toolConn := &aiv1alpha1.ToolConnection{ObjectMeta: metav1.ObjectMeta{Name: "github"}}
	agent := modelAgent()
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	agent.Annotations = map[string]string{agentsv1alpha1.SelfConfiguredAnnotation: `{"at":"2026-12-06T09:00:00Z","message":"changed its skills, by turn s/t"}`}
	c := fakes.Client(agent, readyModel("smart", "openai"), toolConn)
	got, _ := reconcileAgent(t, c)
	cond := condition(got, agentsv1alpha1.ConditionSelfConfigured)
	if cond.Status != metav1.ConditionTrue || cond.Message != "changed its skills, by turn s/t" || !cond.LastTransitionTime.Time.Equal(at) {
		t.Errorf("SelfConfigured = %+v", cond)
	}
}

func TestModelUsablePartialReadiness(t *testing.T) {
	toolConn := &aiv1alpha1.ToolConnection{ObjectMeta: metav1.ObjectMeta{Name: "github"}}

	t.Run("primary ready with unready fallback stays usable", func(t *testing.T) {
		agent := modelAgent()
		agent.Spec.Runtime.Model.ModelRef.Name = "claude-haiku-5-5"
		agent.Spec.Runtime.Model.Fallbacks = []agentsv1alpha1.LocalObjectReference{{Name: "gemini-4-hydrogen"}}
		c := fakes.Client(
			agent,
			readyModel("claude-haiku-5-5", "anthropic"),
			unreadyModel("gemini-4-hydrogen", "google", "provider lookup timed out"),
			toolConn,
		)
		got, _ := reconcileAgent(t, c)
		cond := condition(got, agentsv1alpha1.ConditionModelUsable)
		if cond.Status != metav1.ConditionTrue || !strings.Contains(cond.Message, "gemini-4-hydrogen") {
			t.Errorf("ModelUsable = %+v, want True mentioning gemini-4-hydrogen", cond)
		}
		if ready := condition(got, agentsv1alpha1.ConditionReady); ready.Status != metav1.ConditionTrue {
			t.Errorf("Ready = %+v, want True", ready)
		}
	})

	t.Run("primary ready with missing fallback and unready background stays usable", func(t *testing.T) {
		agent := modelAgent()
		agent.Spec.Runtime.Model.Background = &agentsv1alpha1.LocalObjectReference{Name: "cheap"}
		agent.Spec.Runtime.Model.Fallbacks = []agentsv1alpha1.LocalObjectReference{{Name: "missing-fb"}}
		c := fakes.Client(
			agent,
			readyModel("smart", "openai"),
			unreadyModel("cheap", "google", "provider down"),
			toolConn,
		)
		got, _ := reconcileAgent(t, c)
		cond := condition(got, agentsv1alpha1.ConditionModelUsable)
		if cond.Status != metav1.ConditionTrue || !strings.Contains(cond.Message, "missing-fb") || !strings.Contains(cond.Message, "cheap") {
			t.Errorf("ModelUsable = %+v, want True mentioning missing-fb and cheap", cond)
		}
		if ready := condition(got, agentsv1alpha1.ConditionReady); ready.Status != metav1.ConditionTrue {
			t.Errorf("Ready = %+v, want True", ready)
		}
	})

	t.Run("primary not ready with ready fallback stays usable", func(t *testing.T) {
		agent := modelAgent()
		agent.Spec.Runtime.Model.Fallbacks = []agentsv1alpha1.LocalObjectReference{{Name: "backup"}}
		c := fakes.Client(
			agent,
			unreadyModel("smart", "openai", "401 Unauthorized"),
			readyModel("backup", "anthropic"),
			toolConn,
		)
		got, _ := reconcileAgent(t, c)
		cond := condition(got, agentsv1alpha1.ConditionModelUsable)
		if cond.Status != metav1.ConditionTrue || !strings.Contains(cond.Message, "backup") || !strings.Contains(cond.Message, "smart") {
			t.Errorf("ModelUsable = %+v, want True mentioning backup and smart", cond)
		}
		if ready := condition(got, agentsv1alpha1.ConditionReady); ready.Status != metav1.ConditionTrue {
			t.Errorf("Ready = %+v, want True", ready)
		}
	})

	t.Run("primary not ready and all fallbacks not ready fails with ModelNotReady naming primary", func(t *testing.T) {
		for _, fallbacks := range [][]agentsv1alpha1.LocalObjectReference{
			nil,
			{{Name: "backup"}},
		} {
			agent := modelAgent()
			agent.Spec.Runtime.Model.Fallbacks = fallbacks
			c := fakes.Client(
				agent,
				unreadyModel("smart", "openai", "401 Unauthorized"),
				unreadyModel("backup", "anthropic", "503 Unavailable"),
				toolConn,
			)
			got, _ := reconcileAgent(t, c)
			cond := condition(got, agentsv1alpha1.ConditionModelUsable)
			if cond.Status != metav1.ConditionFalse || cond.Reason != agentsv1alpha1.ReasonModelNotReady || !strings.Contains(cond.Message, `Model "smart"`) {
				t.Errorf("fallbacks=%v ModelUsable = %+v, want False/ModelNotReady naming smart", fallbacks, cond)
			}
			if ready := condition(got, agentsv1alpha1.ConditionReady); ready.Status != metav1.ConditionFalse {
				t.Errorf("Ready = %+v, want False", ready)
			}
		}
	})

	t.Run("primary missing with ready fallback fails with NotFound naming primary", func(t *testing.T) {
		agent := modelAgent()
		agent.Spec.Runtime.Model.Fallbacks = []agentsv1alpha1.LocalObjectReference{{Name: "backup"}}
		c := fakes.Client(
			agent,
			readyModel("backup", "anthropic"),
			toolConn,
		)
		got, _ := reconcileAgent(t, c)
		cond := condition(got, agentsv1alpha1.ConditionModelUsable)
		if cond.Status != metav1.ConditionFalse || cond.Reason != agentsv1alpha1.ReasonNotFound || !strings.Contains(cond.Message, `Model "smart"`) {
			t.Errorf("ModelUsable = %+v, want False/NotFound naming smart", cond)
		}
		if ready := condition(got, agentsv1alpha1.ConditionReady); ready.Status != metav1.ConditionFalse {
			t.Errorf("Ready = %+v, want False", ready)
		}
	})

	t.Run("primary unready skips unready first fallback and uses ready second fallback", func(t *testing.T) {
		agent := modelAgent()
		agent.Spec.Runtime.Model.Fallbacks = []agentsv1alpha1.LocalObjectReference{
			{Name: "fallback-down"},
			{Name: "fallback-up"},
		}
		c := fakes.Client(
			agent,
			unreadyModel("smart", "openai", "401 Unauthorized"),
			unreadyModel("fallback-down", "google", "dns timeout"),
			readyModel("fallback-up", "anthropic"),
			toolConn,
		)
		got, _ := reconcileAgent(t, c)
		cond := condition(got, agentsv1alpha1.ConditionModelUsable)
		if cond.Status != metav1.ConditionTrue || !strings.Contains(cond.Message, "fallback-up") || !strings.Contains(cond.Message, "smart") {
			t.Errorf("ModelUsable = %+v, want True naming fallback-up and smart", cond)
		}
		if ready := condition(got, agentsv1alpha1.ConditionReady); ready.Status != metav1.ConditionTrue {
			t.Errorf("Ready = %+v, want True", ready)
		}
	})

	t.Run("primary ready with unchecked fallback stays usable and notes unchecked status", func(t *testing.T) {
		agent := modelAgent()
		agent.Spec.Runtime.Model.Fallbacks = []agentsv1alpha1.LocalObjectReference{{Name: "unchecked-fb"}}
		unchecked := &aiv1alpha1.Model{
			ObjectMeta: metav1.ObjectMeta{Name: "unchecked-fb"},
			Spec:       aiv1alpha1.ModelSpec{ProviderRef: aiv1alpha1.LocalObjectReference{Name: "google"}, Model: "gemini-4-hydrogen"},
		}
		c := fakes.Client(
			agent,
			readyModel("smart", "openai"),
			unchecked,
			toolConn,
		)
		got, _ := reconcileAgent(t, c)
		cond := condition(got, agentsv1alpha1.ConditionModelUsable)
		if cond.Status != metav1.ConditionTrue || !strings.Contains(cond.Message, "it has not been checked yet") {
			t.Errorf("ModelUsable = %+v, want True mentioning unchecked fallback", cond)
		}
		if ready := condition(got, agentsv1alpha1.ConditionReady); ready.Status != metav1.ConditionTrue {
			t.Errorf("Ready = %+v, want True", ready)
		}
	})
}

func TestHarnessValidationAndProviderFreshness(t *testing.T) {
	readyLinuxEdge := func(name string) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{
			"metadata": map[string]any{"name": name},
			"status":   map[string]any{"harnesses": []any{map[string]any{"name": "claude", "ready": true}}},
		}}
		u.SetGroupVersionKind(LinuxServerGVK)
		return u
	}
	baseHarness := func() *agentsv1alpha1.Agent {
		a := &agentsv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "helper"},
			Spec: agentsv1alpha1.AgentSpec{
				DisplayName: "Coder",
				Runtime: agentsv1alpha1.AgentRuntime{
					Type: agentsv1alpha1.RuntimeHarness,
					Harness: &agentsv1alpha1.AgentHarnessRuntime{
						EdgeRef: agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
						Harness: agentsv1alpha1.HarnessClaude,
					},
				},
			},
		}
		return a
	}

	t.Run("rejects whitespace providerRef instead of falling back to host auth", func(t *testing.T) {
		a := baseHarness()
		a.Spec.Runtime.Harness.ProviderRef = &agentsv1alpha1.LocalObjectReference{Name: "   "}
		got, _ := reconcileAgent(t, fakes.Client(a, readyLinuxEdge("box")))
		if c := condition(got, agentsv1alpha1.ConditionValidated); c.Status != metav1.ConditionFalse || c.Reason != agentsv1alpha1.ReasonInvalidSpec {
			t.Errorf("Validated = %+v, want False/InvalidSpec", c)
		}
		if c := condition(got, agentsv1alpha1.ConditionModelUsable); c.Status != metav1.ConditionFalse || c.Reason != agentsv1alpha1.ReasonInvalidSpec {
			t.Errorf("ModelUsable = %+v, want False/InvalidSpec", c)
		}
		if c := condition(got, agentsv1alpha1.ConditionBackendReady); c.Status != metav1.ConditionFalse || c.Reason != agentsv1alpha1.ReasonInvalidSpec {
			t.Errorf("BackendReady = %+v, want False/InvalidSpec", c)
		}
	})

	t.Run("rejects control characters in defaultModel and backgroundModel", func(t *testing.T) {
		a := baseHarness()
		a.Spec.Runtime.Harness.DefaultModel = "opus\n--bad"
		got, _ := reconcileAgent(t, fakes.Client(a, readyLinuxEdge("box")))
		if c := condition(got, agentsv1alpha1.ConditionValidated); c.Status != metav1.ConditionFalse || c.Reason != agentsv1alpha1.ReasonInvalidSpec {
			t.Errorf("defaultModel Validated = %+v, want False/InvalidSpec", c)
		}
		b := baseHarness()
		b.Spec.Runtime.Harness.BackgroundModel = "haiku\x00x"
		gotB, _ := reconcileAgent(t, fakes.Client(b, readyLinuxEdge("box")))
		if c := condition(gotB, agentsv1alpha1.ConditionValidated); c.Status != metav1.ConditionFalse || c.Reason != agentsv1alpha1.ReasonInvalidSpec {
			t.Errorf("backgroundModel Validated = %+v, want False/InvalidSpec", c)
		}
	})

	t.Run("rejects stale ModelProvider generation and deleting ModelProvider", func(t *testing.T) {
		a := baseHarness()
		a.Spec.Runtime.Harness.ProviderRef = &agentsv1alpha1.LocalObjectReference{Name: "claude-cred"}
		staleProvider := &aiv1alpha1.ModelProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "claude-cred", Generation: 2},
			Spec:       aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderClaudeCode},
			Status: aiv1alpha1.ModelProviderStatus{
				ObservedGeneration: 1,
				Conditions: []metav1.Condition{{
					Type:               aiv1alpha1.ConditionReady,
					Status:             metav1.ConditionTrue,
					ObservedGeneration: 1,
					Reason:             "Ready",
				}},
			},
		}
		got, _ := reconcileAgent(t, fakes.Client(a, staleProvider, readyLinuxEdge("box")))
		if c := condition(got, agentsv1alpha1.ConditionModelUsable); c.Status != metav1.ConditionFalse || c.Reason != agentsv1alpha1.ReasonModelNotReady {
			t.Errorf("stale provider ModelUsable = %+v, want False/ModelNotReady", c)
		}

		now := metav1.Now()
		deletingProvider := staleProvider.DeepCopy()
		deletingProvider.Finalizers = []string{"railgrid.ai/test"}
		deletingProvider.DeletionTimestamp = &now
		gotDel, _ := reconcileAgent(t, fakes.Client(a, deletingProvider, readyLinuxEdge("box")))
		if c := condition(gotDel, agentsv1alpha1.ConditionModelUsable); c.Status != metav1.ConditionFalse || c.Reason != agentsv1alpha1.ReasonNotFound {
			t.Errorf("deleting provider ModelUsable = %+v, want False/NotFound", c)
		}
	})
}
