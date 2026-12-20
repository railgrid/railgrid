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

package modelprovider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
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
	"github.com/railgrid/railgrid/pkg/addons/ai/probe"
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

func provider(t aiv1alpha1.ModelProviderType) *aiv1alpha1.ModelProvider {
	return &aiv1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "p", Generation: 1},
		Spec:       aiv1alpha1.ModelProviderSpec{Type: t, BaseURL: "http://gw/v1", SecretRef: &aiv1alpha1.SecretKeyRef{Name: "p-key"}},
	}
}

func key(data map[string]string) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "p-key"}, Data: map[string][]byte{}}
	for k, v := range data {
		s.Data[k] = []byte(v)
	}
	return s
}

var req = mcreconcile.Request{ClusterName: "ws", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "p"}}}

func reconcileOnce(t *testing.T, r *Reconciler, c client.Client) (time.Duration, *aiv1alpha1.ModelProvider) {
	t.Helper()
	result, err := r.Reconcile(context.Background(), req)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	var got aiv1alpha1.ModelProvider
	if err := c.Get(context.Background(), client.ObjectKey{Name: "p"}, &got); err != nil {
		t.Fatal(err)
	}
	return result.RequeueAfter, &got
}

func ready(p *aiv1alpha1.ModelProvider) *metav1.Condition {
	return apimeta.FindStatusCondition(p.Status.Conditions, aiv1alpha1.ConditionReady)
}

// A provider goes from no Secret, to a Secret without the entry, to one the
// provider accepts; the Secret states wait for the watch, not a timer.
func TestReconcileSecretToReady(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithStatusSubresource(&aiv1alpha1.ModelProvider{}).
		WithObjects(provider(aiv1alpha1.ModelProviderOpenAICompatible)).Build()
	var asked string
	r := &Reconciler{Manager: fakeManager{c: c}, Probe: func(_ context.Context, _ aiv1alpha1.ModelProviderSpec, credential string) ([]string, error) {
		asked = credential
		return []string{"a", "b"}, nil
	}}

	requeue, got := reconcileOnce(t, r, c)
	if cond := ready(got); cond == nil || cond.Reason != aiv1alpha1.ReasonSecretUnresolved || !strings.Contains(cond.Message, "railgrid.ai/owner=ai") || requeue != 0 {
		t.Fatalf("without a Secret: Ready = %+v, requeue %s; want SecretUnresolved naming the label, no timer", cond, requeue)
	}

	if err := c.Create(context.Background(), key(map[string]string{"token": "sk"})); err != nil {
		t.Fatal(err)
	}
	requeue, got = reconcileOnce(t, r, c)
	if cond := ready(got); cond == nil || cond.Reason != aiv1alpha1.ReasonSecretIncomplete || requeue != 0 {
		t.Fatalf("without the entry: Ready = %+v, requeue %s", cond, requeue)
	}

	secret := key(map[string]string{"apiKey": "sk-1"})
	if err := c.Update(context.Background(), secret); err != nil {
		t.Fatal(err)
	}
	requeue, got = reconcileOnce(t, r, c)
	if cond := ready(got); cond == nil || cond.Status != metav1.ConditionTrue || asked != "sk-1" ||
		!slices.Equal(got.Status.Models, []string{"a", "b"}) || got.Status.LastProbeTime == nil || requeue != readyResync {
		t.Fatalf("ready: %+v models %v, asked with %q, requeue %s", cond, got.Status.Models, asked, requeue)
	}
}

// A provider that does not answer backs off and keeps the models it listed
// last.
func TestReconcileProbeFailure(t *testing.T) {
	p := provider(aiv1alpha1.ModelProviderOpenAICompatible)
	p.Status.Models = []string{"a"}
	c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithStatusSubresource(&aiv1alpha1.ModelProvider{}).
		WithObjects(p, key(map[string]string{"apiKey": "sk-1"})).Build()
	r := &Reconciler{Manager: fakeManager{c: c}, Probe: func(context.Context, aiv1alpha1.ModelProviderSpec, string) ([]string, error) {
		return nil, errors.New("GET http://gw/v1/models answered 401 Unauthorized; check the key")
	}}
	requeue, got := reconcileOnce(t, r, c)
	if cond := ready(got); cond == nil || cond.Reason != aiv1alpha1.ReasonProbeFailed || !strings.Contains(cond.Message, "401") || requeue != backoffInitial {
		t.Fatalf("Ready = %+v, requeue %s", cond, requeue)
	}
	if !slices.Equal(got.Status.Models, []string{"a"}) {
		t.Fatalf("models = %v, want the last listing kept", got.Status.Models)
	}
}

// A spent allowance is its own reason, backs off like a failure and keeps
// the models listed last.
func TestReconcileAllowanceSpent(t *testing.T) {
	p := provider(aiv1alpha1.ModelProviderOpenAICompatible)
	p.Status.Models = []string{"a"}
	c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithStatusSubresource(&aiv1alpha1.ModelProvider{}).
		WithObjects(p, key(map[string]string{"apiKey": "sk-1"})).Build()
	r := &Reconciler{Manager: fakeManager{c: c}, Probe: func(context.Context, aiv1alpha1.ModelProviderSpec, string) ([]string, error) {
		return nil, fmt.Errorf("GET http://gw/v1/models answered 402 Payment Required: %w", probe.ErrAllowanceSpent)
	}}
	requeue, got := reconcileOnce(t, r, c)
	if cond := ready(got); cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != aiv1alpha1.ReasonAllowanceSpent ||
		!strings.Contains(cond.Message, "allowance") || requeue != backoffInitial {
		t.Fatalf("Ready = %+v, requeue %s", cond, requeue)
	}
	if !slices.Equal(got.Status.Models, []string{"a"}) {
		t.Fatalf("models = %v, want the last listing kept", got.Status.Models)
	}
}

func TestBackoffLadder(t *testing.T) {
	now := time.Now()
	for failing, want := range map[time.Duration]time.Duration{
		time.Minute: backoffInitial, 5 * time.Minute: backoffSecond, 30 * time.Minute: backoffThird, 3 * time.Hour: backoffMax,
	} {
		status := &aiv1alpha1.ModelProviderStatus{Conditions: []metav1.Condition{{Type: aiv1alpha1.ConditionReady, Status: metav1.ConditionFalse, LastTransitionTime: metav1.NewTime(now.Add(-failing))}}}
		if got := backoff(status, now); got != want {
			t.Errorf("failing for %s: backoff %s, want %s", failing, got, want)
		}
	}
}

// A harness credential is never probed over the network; its Secret's shape
// is the verdict, and nothing is timed.
func TestReconcileHarness(t *testing.T) {
	p := provider(aiv1alpha1.ModelProviderCodex)
	p.Spec.BaseURL = ""
	c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithStatusSubresource(&aiv1alpha1.ModelProvider{}).
		WithObjects(p, key(map[string]string{"auth.json": "not json"})).Build()
	r := &Reconciler{Manager: fakeManager{c: c}}
	requeue, got := reconcileOnce(t, r, c)
	if cond := ready(got); cond == nil || cond.Reason != aiv1alpha1.ReasonSecretIncomplete || requeue != 0 {
		t.Fatalf("half-pasted codex login: Ready = %+v, requeue %s", cond, requeue)
	}
	if err := c.Update(context.Background(), key(map[string]string{"auth.json": `{"tokens":{}}`})); err != nil {
		t.Fatal(err)
	}
	requeue, got = reconcileOnce(t, r, c)
	if cond := ready(got); cond == nil || cond.Status != metav1.ConditionTrue || requeue != 0 || got.Status.LastProbeTime != nil {
		t.Fatalf("codex login: Ready = %+v, requeue %s, probed at %v", cond, requeue, got.Status.LastProbeTime)
	}
}

func TestReconcileRejectsNonProviderSecrets(t *testing.T) {
	cases := []struct {
		name   string
		secret *corev1.Secret
	}{
		{
			name: "user-oauth-secret",
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "default",
					Name:      "p-key",
					Labels: map[string]string{
						aiv1alpha1.OwnerLabel:      aiv1alpha1.Owner,
						aiv1alpha1.LabelOAuthScope: string(aiv1alpha1.ToolConnectionOAuthScopeUser),
					},
					Annotations: map[string]string{aiv1alpha1.AnnotationOAuthActor: "victim"},
				},
				Data: map[string][]byte{"token": []byte("victim-tok")},
			},
		},
		{
			name: "toolconnection-secret",
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "default",
					Name:      "p-key",
					Labels: map[string]string{
						aiv1alpha1.OwnerLabel:          aiv1alpha1.Owner,
						aiv1alpha1.LabelToolConnection: "linear",
					},
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion: aiv1alpha1.SchemeGroupVersion.String(),
						Kind:       "ToolConnection",
						Name:       "linear",
						UID:        "uid-linear",
					}},
				},
				Data: map[string][]byte{"token": []byte("tc-tok")},
			},
		},
		{
			name: "other-modelprovider-secret",
			secret: &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "default",
					Name:      "p-key",
					Labels:    map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner},
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion: aiv1alpha1.SchemeGroupVersion.String(),
						Kind:       "ModelProvider",
						Name:       "other-provider",
						UID:        "uid-other",
					}},
				},
				Data: map[string][]byte{"apiKey": []byte("sk-other")},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := provider(aiv1alpha1.ModelProviderOpenAICompatible)
			p.Spec.SecretRef.Key = "token"
			if tc.name == "other-modelprovider-secret" {
				p.Spec.SecretRef.Key = "apiKey"
			}
			c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithStatusSubresource(&aiv1alpha1.ModelProvider{}).
				WithObjects(p, tc.secret).Build()
			var probed int
			r := &Reconciler{
				Manager: fakeManager{c: c},
				Probe: func(context.Context, aiv1alpha1.ModelProviderSpec, string) ([]string, error) {
					probed++
					return []string{"m1"}, nil
				},
			}
			requeue, got := reconcileOnce(t, r, c)
			if cond := ready(got); cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != aiv1alpha1.ReasonSecretUnresolved || requeue != 0 {
				t.Fatalf("%s: Ready = %+v, requeue %s", tc.name, cond, requeue)
			}
			if probed != 0 {
				t.Fatalf("%s: probe was invoked (%d times) on forbidden Secret", tc.name, probed)
			}
		})
	}
}

func TestReconcileHarnessHostAuth(t *testing.T) {
	for _, providerType := range []aiv1alpha1.ModelProviderType{
		aiv1alpha1.ModelProviderClaudeCode,
		aiv1alpha1.ModelProviderCodex,
		aiv1alpha1.ModelProviderAntigravity,
	} {
		p := &aiv1alpha1.ModelProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "p", Generation: 1},
			Spec:       aiv1alpha1.ModelProviderSpec{Type: providerType, AuthMode: aiv1alpha1.ModelProviderAuthHost},
		}
		c := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithStatusSubresource(&aiv1alpha1.ModelProvider{}).WithObjects(p).Build()
		r := &Reconciler{Manager: fakeManager{c: c}}
		requeue, got := reconcileOnce(t, r, c)
		if cond := ready(got); cond == nil || cond.Status != metav1.ConditionTrue || requeue != 0 || !strings.Contains(cond.Message, "host-managed") {
			t.Fatalf("%s host auth: Ready = %+v, requeue %s", providerType, cond, requeue)
		}
	}

	nonHarness := &aiv1alpha1.ModelProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "p", Generation: 1},
		Spec:       aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderOpenAI, AuthMode: aiv1alpha1.ModelProviderAuthHost},
	}
	c2 := fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithStatusSubresource(&aiv1alpha1.ModelProvider{}).WithObjects(nonHarness).Build()
	r2 := &Reconciler{Manager: fakeManager{c: c2}}
	_, got2 := reconcileOnce(t, r2, c2)
	if cond := ready(got2); cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != aiv1alpha1.ReasonSecretUnresolved {
		t.Fatalf("non-harness host auth: Ready = %+v, want False/%s", cond, aiv1alpha1.ReasonSecretUnresolved)
	}
}
