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

package model

import (
	"context"
	"strings"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	aischeme "github.com/railgrid/railgrid/pkg/addons/ai/scheme"
)

type fakeManager struct {
	mcmanager.Manager
	c client.Client
}

func (m fakeManager) GetCluster(context.Context, multicluster.ClusterName) (cluster.Cluster, error) {
	return fakeCluster{c: m.c}, nil
}

type fakeCluster struct {
	cluster.Cluster
	c client.Client
}

func (c fakeCluster) GetClient() client.Client { return c.c }

func provider(name string, t aiv1alpha1.ModelProviderType, ready bool, models ...string) *aiv1alpha1.ModelProvider {
	status := metav1.ConditionTrue
	if !ready {
		status = metav1.ConditionFalse
	}
	return &aiv1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: name, Generation: 1},
		Spec:       aiv1alpha1.ModelProviderSpec{Type: t, SecretRef: &aiv1alpha1.SecretKeyRef{Name: name}},
		Status: aiv1alpha1.ModelProviderStatus{ObservedGeneration: 1, Models: models, Conditions: []metav1.Condition{{
			Type: aiv1alpha1.ConditionReady, Status: status, Reason: "X", Message: "the key was refused",
		}}},
	}
}

func model(name, providerName, id string, age time.Duration, def bool) *aiv1alpha1.Model {
	return &aiv1alpha1.Model{
		ObjectMeta: metav1.ObjectMeta{Name: name, Generation: 1, CreationTimestamp: metav1.NewTime(time.Now().Add(-age).Truncate(time.Second))},
		Spec:       aiv1alpha1.ModelSpec{ProviderRef: aiv1alpha1.LocalObjectReference{Name: providerName}, Model: id, Default: def},
	}
}

func reconcileModel(t *testing.T, c client.Client, name string) *aiv1alpha1.Model {
	t.Helper()
	r := &Reconciler{Manager: fakeManager{c: c}}
	if _, err := r.Reconcile(context.Background(), mcreconcile.Request{ClusterName: "ws", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}}); err != nil {
		t.Fatalf("Reconcile(%s): %v", name, err)
	}
	var got aiv1alpha1.Model
	if err := c.Get(context.Background(), client.ObjectKey{Name: name}, &got); err != nil {
		t.Fatal(err)
	}
	return &got
}

func TestReady(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithStatusSubresource(&aiv1alpha1.Model{}).WithObjects(
		provider("openai", aiv1alpha1.ModelProviderOpenAI, true, "gpt-4o", "gpt-5"),
		provider("broken", aiv1alpha1.ModelProviderOpenAI, false),
		provider("codex", aiv1alpha1.ModelProviderCodex, true),
		provider("agy", aiv1alpha1.ModelProviderAntigravity, true),
		provider("claude", aiv1alpha1.ModelProviderClaudeCode, true),
		model("ok", "openai", "gpt-5", time.Hour, false),
		model("unserved", "openai", "gpt-9", time.Hour, false),
		model("orphan", "nobody", "gpt-5", time.Hour, false),
		model("down", "broken", "gpt-5", time.Hour, false),
		model("any", "codex", "gpt-5-codex", time.Hour, false),
		model("any-agy", "agy", "gemini-4-neon", time.Hour, false),
		model("any-claude", "claude", "fable", time.Hour, false),
	).Build()
	for name, want := range map[string]string{
		"ok": "", "any": "", "any-agy": "", "any-claude": "",
		"unserved": aiv1alpha1.ReasonModelNotServed,
		"orphan":   aiv1alpha1.ReasonProviderNotFound,
		"down":     aiv1alpha1.ReasonProviderNotReady,
	} {
		got := reconcileModel(t, c, name)
		cond := apimeta.FindStatusCondition(got.Status.Conditions, aiv1alpha1.ConditionReady)
		switch {
		case cond == nil:
			t.Errorf("%s: no Ready condition", name)
		case want == "" && cond.Status != metav1.ConditionTrue:
			t.Errorf("%s: Ready = %+v, want True", name, cond)
		case want != "" && (cond.Status != metav1.ConditionFalse || cond.Reason != want):
			t.Errorf("%s: Ready = %+v, want False/%s", name, cond, want)
		}
		if name == "down" && !strings.Contains(cond.Message, "the key was refused") {
			t.Errorf("down: message %q does not say why the provider is not ready", cond.Message)
		}
		if apimeta.FindStatusCondition(got.Status.Conditions, aiv1alpha1.ConditionDefault) != nil {
			t.Errorf("%s: a Default condition on a model not marked default", name)
		}
	}
}

// Of two Models marked default the older is honoured, and the other one says
// which it is.
func TestDefault(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithStatusSubresource(&aiv1alpha1.Model{}).WithObjects(
		provider("openai", aiv1alpha1.ModelProviderOpenAI, true, "gpt-5"),
		model("first", "openai", "gpt-5", time.Hour, true),
		model("second", "openai", "gpt-5", time.Minute, true),
	).Build()
	first := apimeta.FindStatusCondition(reconcileModel(t, c, "first").Status.Conditions, aiv1alpha1.ConditionDefault)
	second := apimeta.FindStatusCondition(reconcileModel(t, c, "second").Status.Conditions, aiv1alpha1.ConditionDefault)
	if first == nil || first.Status != metav1.ConditionTrue {
		t.Fatalf("first: Default = %+v, want True", first)
	}
	if second == nil || second.Status != metav1.ConditionFalse || second.Reason != aiv1alpha1.ReasonDefaultOverridden || !strings.Contains(second.Message, `"first"`) {
		t.Fatalf("second: Default = %+v, want False naming first", second)
	}
}
