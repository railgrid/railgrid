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

package project

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/integrations"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// minter hands out numbered tokens that live ttl from the clock.
type minter struct {
	now    func() time.Time
	ttl    time.Duration
	minted int
	err    error
}

func (m *minter) Mint(_ context.Context, cluster string, owner client.Object) (string, time.Time, error) {
	if m.err != nil {
		return "", time.Time{}, m.err
	}
	m.minted++
	return "token-" + strings.Repeat("x", m.minted), m.now().Add(m.ttl), nil
}

// withApprovedAction gives the project an integration with one action in
// force.
func withApprovedAction(p *appsv1alpha1.Project) *appsv1alpha1.Project {
	at := metav1.Now()
	env := &p.Spec.Environments[0]
	env.Bindings = append(env.Bindings, appsv1alpha1.ProjectProviderBindingSpec{
		Name: "db", Provider: "infrastructure", Kind: appsv1alpha1.ProjectBindingKindProviderReference,
		ResourceRef: instanceRef("orders-db"),
		AllowedActions: []appsv1alpha1.ProjectProviderActionSpec{{
			Name: "env", Version: "v1alpha1", SchemaDigest: "sha256:" + strings.Repeat("a", 64), GrantedBy: "alice", GrantedAt: &at,
		}},
	})
	return p
}

func (w *workspace) reconcileWith(t *testing.T, r *Reconciler, name string) (reconcile.Result, error) {
	t.Helper()
	r.clusters = w
	return r.Reconcile(t.Context(), mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: name}}})
}

// credentialCall is one call of infrastructure's actions-credential verb.
type credentialCall struct {
	path  string
	input map[string]any
}

// infrastructure answers the actions-credential verb as the infrastructure
// add-on does, and records what it was given; fail makes it refuse.
type infrastructure struct {
	mu    sync.Mutex
	calls []credentialCall
	fail  bool
}

func (f *infrastructure) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Input map[string]any `json:"input"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.calls = append(f.calls, credentialCall{path: r.URL.Path, input: body.Input})
	fail := f.fail
	f.mu.Unlock()
	if fail {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":"not_ready","message":"the instance does not run yet","retryable":true}}`))
		return
	}
	_, _ = w.Write([]byte(`{"result":{"stored":true}}`))
}

func (f *infrastructure) taken() []credentialCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

// tokenWorkspace is a project with an approved action, in a workspace whose
// verbs answer at infra.
func tokenWorkspace(t *testing.T, infra *infrastructure) (*workspace, *appsv1alpha1.Project) {
	t.Helper()
	server := httptest.NewServer(infra)
	t.Cleanup(server.Close)
	p := withApprovedAction(newProject(t))
	p.Finalizers = []string{appsv1alpha1.ProjectFinalizer}
	w := newWorkspace(t, p)
	w.config = &rest.Config{Host: server.URL + "/clusters/" + testCluster}
	return w, p
}

const testCABundle = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"

// With an approved action the development sandbox is handed a token of the
// project's ServiceAccount through infrastructure's verb, and its Instance
// records until when it is good, never the token. The reconciler asks to
// be woken when half of it is left; a pass before then hands nothing over,
// one after hands over a new one. With no action in force the token is
// cleared and the record goes. The sandbox is told the project's actions
// context and CA bundle while an action is in force, and emptied of it
// after.
func TestReconcileHandsTheActionsTokenToTheSandbox(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	m := &minter{now: clock, ttl: 10 * time.Minute}
	infra := &infrastructure{}
	w, _ := tokenWorkspace(t, infra)
	r := &Reconciler{Tokens: m, Now: clock, ActionsExternalURL: "https://kcp.example", ActionsCABundle: testCABundle}

	result, err := w.reconcileWith(t, r, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if m.minted != 1 {
		t.Fatalf("minted %d tokens", m.minted)
	}
	if result.RequeueAfter != 5*time.Minute {
		t.Errorf("woken again in %s, want half the token's life", result.RequeueAfter)
	}
	calls := infra.taken()
	if len(calls) != 1 {
		t.Fatalf("%d calls of the verb, want 1: %+v", len(calls), calls)
	}
	if want := "/clusters/ws1/apis/infrastructure.railgrid.ai/v1alpha1/instances/shop-dev/actions-credential"; calls[0].path != want {
		t.Errorf("the hand-over went to %s, want %s", calls[0].path, want)
	}
	if calls[0].input["token"] != "token-x" || calls[0].input["expiresAt"] != "2026-12-05T10:10:00Z" {
		t.Errorf("handed over %v", calls[0].input)
	}
	inst, err := w.get(t, InstanceGVK, "shop-dev")
	if err != nil {
		t.Fatal(err)
	}
	if got := inst.GetAnnotations()[integrations.DeliveredAnnotation]; got != "2026-12-05T10:10:00Z" {
		t.Errorf("the Instance records %q", got)
	}
	if strings.Contains(mustJSON(t, inst.Object), "token-x") {
		t.Error("the token is on the Instance")
	}
	got, _, _ := unstructured.NestedMap(inst.Object, "spec", "values")
	if got[bindings.ActionsProjectField] != "shop" || got[bindings.ActionsProjectUIDField] != "uid-1" || got[bindings.ActionsInstanceField] != "shop-dev" ||
		got[bindings.ActionsEnvironmentField] != "development" || got[bindings.ActionsCABundleField] != testCABundle ||
		got[bindings.ActionsBaseURLField] != "https://kcp.example/clusters/ws1/apis/apps.ai.railgrid.ai/v1alpha1/projects/shop/integration-actions" {
		t.Errorf("the sandbox's actions context %v", got)
	}
	if _, ok := got["railgridActionsExchangeURL"]; ok {
		t.Error("the sandbox is told of an exchange")
	}
	// The add-on keeps no copy of the token.
	secrets := &corev1.SecretList{}
	if err := w.client.List(t.Context(), secrets); err != nil {
		t.Fatal(err)
	}
	for _, s := range secrets.Items {
		t.Errorf("the add-on wrote Secret %s", s.Name)
	}

	// Four minutes on: still fresh, nothing minted or handed over.
	now = now.Add(4 * time.Minute)
	result, err = w.reconcileWith(t, r, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if m.minted != 1 || len(infra.taken()) != 0 || result.RequeueAfter != time.Minute {
		t.Errorf("minted %d, woken in %s; want 1, no call and a minute", m.minted, result.RequeueAfter)
	}
	// Six minutes on: due, a new one handed over.
	now = now.Add(2 * time.Minute)
	if _, err := w.reconcileWith(t, r, "shop"); err != nil {
		t.Fatal(err)
	}
	if calls := infra.taken(); m.minted != 2 || len(calls) != 1 || calls[0].input["token"] != "token-xx" {
		t.Errorf("minted %d, calls %+v; want a second token handed over", m.minted, calls)
	}
	inst, _ = w.get(t, InstanceGVK, "shop-dev")
	if got := inst.GetAnnotations()[integrations.DeliveredAnnotation]; got != "2026-12-05T10:16:00Z" {
		t.Errorf("after the refresh the Instance records %q", got)
	}

	// The action revoked: the token is cleared, and the sandbox forgets.
	current := w.project(t, "shop")
	current.Spec.Environments[0].Bindings[1].AllowedActions[0].Revoked = true
	if err := w.client.Update(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	if _, err := w.reconcileWith(t, r, "shop"); err != nil {
		t.Fatal(err)
	}
	calls = infra.taken()
	if len(calls) != 1 || len(calls[0].input) != 0 {
		t.Fatalf("after the last revocation the verb was called %+v, want one clear", calls)
	}
	inst, _ = w.get(t, InstanceGVK, "shop-dev")
	if _, ok := inst.GetAnnotations()[integrations.DeliveredAnnotation]; ok {
		t.Error("the Instance still records a token")
	}
	got, _, _ = unstructured.NestedMap(inst.Object, "spec", "values")
	for key, value := range got {
		if strings.HasPrefix(key, bindings.ActionsFieldPrefix) && value != "" {
			t.Errorf("the sandbox still has %s=%v", key, value)
		}
	}
	// Cleared is cleared: the next pass calls nothing.
	if _, err := w.reconcileWith(t, r, "shop"); err != nil {
		t.Fatal(err)
	}
	if calls := infra.taken(); len(calls) != 0 || m.minted != 2 {
		t.Errorf("a pass with nothing to hand over called %+v and minted %d", calls, m.minted)
	}
}

// A hand-over infrastructure refuses is retried with backoff, and nothing is
// recorded: the next pass hands over again.
func TestReconcileRetriesARefusedHandOver(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	m := &minter{now: func() time.Time { return now }, ttl: 10 * time.Minute}
	infra := &infrastructure{fail: true}
	w, _ := tokenWorkspace(t, infra)
	r := &Reconciler{Tokens: m, Now: func() time.Time { return now }, ActionsExternalURL: "https://kcp.example"}

	if _, err := w.reconcileWith(t, r, "shop"); !errors.Is(err, errRetry) {
		t.Fatalf("a refused hand-over returned %v, want the retry", err)
	}
	inst, _ := w.get(t, InstanceGVK, "shop-dev")
	if _, ok := inst.GetAnnotations()[integrations.DeliveredAnnotation]; ok {
		t.Fatal("a refused hand-over was recorded as handed over")
	}
	infra.mu.Lock()
	infra.fail = false
	infra.mu.Unlock()
	infra.taken()
	if _, err := w.reconcileWith(t, r, "shop"); err != nil {
		t.Fatal(err)
	}
	if calls := infra.taken(); len(calls) != 1 || calls[0].input["token"] == nil {
		t.Fatalf("after the refusal the verb was called %+v, want one hand-over", calls)
	}
}

// A ServiceAccount not created yet is no failure: nothing is handed over and
// nothing retried; the Project's status records it when it is, and that
// wakes the project.
func TestReconcileWaitsForTheIdentity(t *testing.T) {
	now := time.Now()
	m := &minter{now: func() time.Time { return now }, ttl: 10 * time.Minute, err: workloadidentity.ErrNotReady}
	infra := &infrastructure{}
	w, _ := tokenWorkspace(t, infra)
	if _, err := w.reconcileWith(t, &Reconciler{Tokens: m}, "shop"); err != nil {
		t.Fatal(err)
	}
	if calls := infra.taken(); len(calls) != 0 {
		t.Errorf("handed over without a token: %+v", calls)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
