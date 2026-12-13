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

	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/integrations"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

const testCluster = "ws1"

var instanceGVK = schema.GroupVersionKind{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Kind: "Instance"}

// reviewer allows what allow lists, as "<who> <verb> <resource>[/<sub>] <name>".
type reviewer struct {
	mu    sync.Mutex
	allow map[string]bool
}

func (r *reviewer) Allowed(_ context.Context, cluster string, who user.Info, attrs authorizationv1.ResourceAttributes) (bool, error) {
	if cluster != testCluster {
		return false, errors.New("unexpected workspace")
	}
	resource := attrs.Resource
	if attrs.Subresource != "" {
		resource += "/" + attrs.Subresource
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.allow[who.GetName()+" "+attrs.Verb+" "+resource+" "+attrs.Name], nil
}

type minter struct{ minted int }

func (m *minter) Mint(_ context.Context, cluster string, owner client.Object) (string, time.Time, error) {
	m.minted++
	return "project-token", time.Now().Add(10 * time.Minute), nil
}

// kcp is the front door: the catalog's reads, and the instances' verbs,
// which it allows the project's token to call as allowed says.
type kcp struct {
	mu      sync.Mutex
	allowed map[string]bool
	calls   []string
}

func (k *kcp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer project-token" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch r.URL.Path {
	case "/clusters/ws1/apis/apis.kcp.io/v1alpha2/apibindings":
		_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"infrastructure"},"spec":{"reference":{"export":{"name":"infrastructure.providers.railgrid.ai"}}},
			"status":{"phase":"Bound","boundResources":[{"group":"infrastructure.railgrid.ai","resource":"instances"},{"group":"infrastructure.railgrid.ai","resource":"ui"}]}},{"metadata":{"name":"agents"},"spec":{"reference":{"export":{"name":"agents.providers.railgrid.ai"}}},
			"status":{"phase":"Bound","boundResources":[{"group":"agents.ai.railgrid.ai","resource":"agents"},{"group":"apps.ai.railgrid.ai","resource":"projects"}]}}]}`))
		return
	case "/clusters/ws1/apis/rbac.authorization.k8s.io/v1/clusterroles/railgrid:workspace-tools":
		_, _ = w.Write([]byte(`{"rules":[{"apiGroups":["infrastructure.railgrid.ai"],"resources":["instances","instances/env","instances/restart"]},{"apiGroups":["agents.ai.railgrid.ai"],"resources":["agents","agents/run"]},{"apiGroups":["apps.ai.railgrid.ai"],"resources":["projects","projects/view"]}]}`))
		return
	case "/clusters/ws1/apis/infrastructure.railgrid.ai":
		_, _ = w.Write([]byte(`{"preferredVersion":{"version":"v1alpha1"}}`))
		return
	case "/clusters/ws1/apis/infrastructure.railgrid.ai/v1alpha1":
		_, _ = w.Write([]byte(`{"resources":[{"name":"instances","kind":"Instance"}]}`))
		return
	case "/clusters/ws1/apis/agents.ai.railgrid.ai":
		_, _ = w.Write([]byte(`{"preferredVersion":{"version":"v1alpha1"}}`))
		return
	case "/clusters/ws1/apis/agents.ai.railgrid.ai/v1alpha1":
		_, _ = w.Write([]byte(`{"resources":[{"name":"agents","kind":"Agent"}]}`))
		return
	case "/clusters/ws1/apis/apps.ai.railgrid.ai":
		_, _ = w.Write([]byte(`{"preferredVersion":{"version":"v1alpha1"}}`))
		return
	case "/clusters/ws1/apis/apps.ai.railgrid.ai/v1alpha1":
		_, _ = w.Write([]byte(`{"resources":[{"name":"projects","kind":"Project"}]}`))
		return
	}
	if verb, ok := strings.CutPrefix(r.URL.Path, "/clusters/ws1/apis/infrastructure.railgrid.ai/v1alpha1/instances/"); ok && r.Method == http.MethodPost {
		k.mu.Lock()
		k.calls = append(k.calls, verb)
		allowed := k.allowed[verb]
		k.mu.Unlock()
		if !allowed {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"kind":"Status","reason":"Forbidden","message":"forbidden"}`))
			return
		}
		_, _ = w.Write([]byte(`{"requestID":"x","addon":"infrastructure","verb":"env","result":{"applied":["A"]}}`))
		return
	}
	http.NotFound(w, r)
}

type fixture struct {
	t        *testing.T
	client   client.Client
	reviewer *reviewer
	kcp      *kcp
	minter   *minter
	server   *Server
	table    verbs.Table
}

func (f *fixture) For(_ context.Context, cluster string) (verbs.Workspace, error) {
	if cluster != testCluster {
		return verbs.Workspace{}, errors.New("not bound")
	}
	return verbs.Workspace{Client: f.client}, nil
}

func instance(name string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"template": "database"}, "status": map[string]any{"phase": "Ready"}}}
	obj.SetGroupVersionKind(instanceGVK)
	obj.SetName(name)
	return obj
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{instanceGVK, appsv1alpha1.SchemeGroupVersion.WithKind("Project")} {
		mapper.Add(gvk, meta.RESTScopeRoot)
	}
	project := &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-shop"}, Spec: appsv1alpha1.ProjectSpec{DisplayName: "Shop"}}
	k := &kcp{allowed: map[string]bool{}}
	srv := httptest.NewServer(k)
	t.Cleanup(srv.Close)
	front, err := integrations.NewKCPFor(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{
		t: t,
		client: fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithRESTMapper(mapper).
			WithObjects(project, instance("orders-db"), instance("other-db")).Build(),
		reviewer: &reviewer{allow: map[string]bool{}},
		kcp:      k,
		minter:   &minter{},
	}
	f.server = New(Options{
		Identities: f.minter, KCP: front, Reviewer: f.reviewer, IdentityPrefix: "project", ExternalURL: "https://kcp.example",
		SkipGroup: appsv1alpha1.GroupName,
		Now:       func() time.Time { return time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC) },
	})
	f.table = f.server.Table()
	return f
}

// call serves verb on the project shop as who.
func (f *fixture) call(who, method, verb, tail string, input any) *httptest.ResponseRecorder {
	f.t.Helper()
	var body string
	if input != nil {
		raw, _ := json.Marshal(map[string]any{"input": input})
		body = string(raw)
	}
	target := "/apis/apps.ai.railgrid.ai/v1alpha1/projects/shop/" + verb
	if tail != "" {
		target += "/" + tail
	}
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: testCluster, Group: appsv1alpha1.GroupName, Version: appsv1alpha1.Version,
		Resource: verbs.ProjectsResource, Name: "shop", Verb: verb, Tail: tail,
	})
	w := httptest.NewRecorder()
	f.table.Serve(w, r.WithContext(genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: who})), f)
	return w
}

func result(t *testing.T, w *httptest.ResponseRecorder, status int, out any) {
	t.Helper()
	var env verbs.Envelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("answer %d %q: %v", w.Code, w.Body.String(), err)
	}
	if w.Code != status || env.Error != nil {
		t.Fatalf("answer %d %+v, want %d", w.Code, env.Error, status)
	}
	if out != nil {
		if err := json.Unmarshal(env.Result, out); err != nil {
			t.Fatalf("result %s: %v", env.Result, err)
		}
	}
}

func failure(t *testing.T, w *httptest.ResponseRecorder, status int) string {
	t.Helper()
	var env verbs.Envelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Error == nil || w.Code != status {
		t.Fatalf("answer %d %q, want %d with an error", w.Code, w.Body.String(), status)
	}
	return env.Error.Message
}

func (f *fixture) project() *appsv1alpha1.Project {
	f.t.Helper()
	p := &appsv1alpha1.Project{}
	if err := f.client.Get(f.t.Context(), client.ObjectKey{Name: "shop"}, p); err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *fixture) digest(verb string) string {
	return integrations.NewAction("infrastructure", "infrastructure.railgrid.ai/v1alpha1", "Instance", "instances", verb).SchemaDigest
}

var dbRef = map[string]string{"name": "orders-db", "apiVersion": "infrastructure.railgrid.ai/v1alpha1", "kind": "Instance", "resource": "instances"}

// The list is the catalog read as the project, the objects the caller may
// read offered with the actions they may call, and the application's
// address.
func TestList(t *testing.T) {
	f := newFixture(t)
	f.reviewer.allow["alice get instances orders-db"] = true
	f.reviewer.allow["alice create instances/env orders-db"] = true
	var got integrations.ListResponse
	result(t, f.call("alice", http.MethodGet, integrations.Verb, "", nil), http.StatusOK, &got)
	if len(got.Providers) != 2 || got.Providers[0].Name != "agents" || got.Providers[1].Name != "infrastructure" || !got.Providers[1].UI || len(got.Providers[1].Export.Resources[0].Actions) != 2 {
		t.Fatalf("providers = %+v", got.Providers)
	}
	if len(got.Providers[0].Export.Resources) != 1 || got.Providers[0].Export.Resources[0].APIVersion != "agents.ai.railgrid.ai/v1alpha1" {
		t.Fatalf("agents provider should keep agents.ai.railgrid.ai and omit apps.ai.railgrid.ai: %+v", got.Providers[0])
	}
	if got.Discovery.State != integrations.DiscoveryAvailable || len(got.Items) != 0 {
		t.Errorf("discovery %+v items %+v", got.Discovery, got.Items)
	}
	if len(got.Available) != 1 || got.Available[0].ResourceRef.Name != "orders-db" || got.Available[0].Alias != "orders-db" ||
		len(got.Available[0].Actions) != 1 || got.Available[0].Actions[0].Name != "env" {
		t.Errorf("available = %+v", got.Available)
	}
	if len(got.Listed) != 2 || got.Listed[0] != "agents.ai.railgrid.ai/agents" || got.Listed[1] != "infrastructure.railgrid.ai/instances" {
		t.Errorf("listed = %v", got.Listed)
	}
	if f.minter.minted != 1 {
		t.Errorf("minted %d tokens for the catalog", f.minter.minted)
	}
	// The catalog is reused.
	result(t, f.call("alice", http.MethodGet, integrations.Verb, "", nil), http.StatusOK, &got)
	if f.minter.minted != 1 {
		t.Errorf("the catalog was read again within its TTL")
	}
}

// Attaching with an action approves it only with consent, the reviewed
// digest, and the caller allowed to call it themselves; the approval is
// recorded as theirs. Revoking keeps the record; detaching drops the
// binding.
func TestAttachApproveRevokeDetach(t *testing.T) {
	f := newFixture(t)
	add := map[string]any{"alias": "db", "provider": "infrastructure", "resourceRef": dbRef,
		"allowedActions": []map[string]any{{"name": "env", "version": "v1alpha1", "schemaDigest": f.digest("env")}}}

	// The caller may not read the object.
	failure(t, f.call("alice", http.MethodPost, integrations.Verb, "", add), http.StatusForbidden)
	f.reviewer.allow["alice get instances orders-db"] = true
	// No consent.
	failure(t, f.call("alice", http.MethodPost, integrations.Verb, "", add), http.StatusBadRequest)
	add["consentAccepted"] = true
	// The caller may not call env themselves.
	failure(t, f.call("alice", http.MethodPost, integrations.Verb, "", add), http.StatusForbidden)
	f.reviewer.allow["alice create instances/env orders-db"] = true
	// A digest that is not the catalog's.
	stale := map[string]any{"alias": "db", "provider": "infrastructure", "resourceRef": dbRef, "consentAccepted": true,
		"allowedActions": []map[string]any{{"name": "env", "version": "v1alpha1", "schemaDigest": "sha256:" + strings.Repeat("0", 64)}}}
	failure(t, f.call("alice", http.MethodPost, integrations.Verb, "", stale), http.StatusConflict)
	if len(f.project().Spec.Environments) != 0 {
		t.Fatal("a refused attach wrote the project")
	}

	var view integrations.View
	result(t, f.call("alice", http.MethodPost, integrations.Verb, "", add), http.StatusCreated, &view)
	if view.Alias != "db" || view.Environment != "development" || view.Phase != "Ready" || len(view.AllowedActions) != 1 || view.AllowedActions[0].GrantedBy != "alice" {
		t.Fatalf("view = %+v", view)
	}
	p := f.project()
	if grants := integrations.Grants(p); len(grants) != 4 || grants[0].Resource != "instances/env" || grants[0].Names[0] != "orders-db" {
		t.Errorf("grants = %+v", grants)
	}
	// The same alias again.
	failure(t, f.call("alice", http.MethodPost, integrations.Verb, "", add), http.StatusConflict)

	// Revoke: no approval asked, the record kept.
	revoke := map[string]any{"consentAccepted": true, "allowedActions": []map[string]any{{"name": "env", "version": "v1alpha1", "revoked": true}}}
	delete(f.reviewer.allow, "alice create instances/env orders-db")
	result(t, f.call("bob", http.MethodPatch, integrations.Verb, "db", revoke), http.StatusOK, &view)
	if a := view.AllowedActions[0]; !a.Revoked || a.RevokedBy != "bob" || a.GrantedBy != "alice" {
		t.Errorf("revoked = %+v", a)
	}
	if integrations.Grants(f.project()) != nil {
		t.Error("a revoked action still grants")
	}

	w := f.call("alice", http.MethodDelete, integrations.Verb, "db", nil)
	if w.Code != http.StatusNoContent {
		t.Fatalf("detach answered %d %s", w.Code, w.Body.String())
	}
	if len(integrations.All(f.project())) != 0 {
		t.Error("the integration is still there")
	}
	failure(t, f.call("alice", http.MethodDelete, integrations.Verb, "db", nil), http.StatusNotFound)
}

// A call of an approved action goes to kcp with the project's token; an
// action not approved is refused before anything is called, and so is a
// person who may not call it themselves, and another project's identity.
func TestInvoke(t *testing.T) {
	f := newFixture(t)
	f.reviewer.allow["alice get instances orders-db"] = true
	f.reviewer.allow["alice create instances/env orders-db"] = true
	f.kcp.allowed["orders-db/env"] = true
	add := map[string]any{"alias": "db", "provider": "infrastructure", "resourceRef": dbRef, "consentAccepted": true,
		"allowedActions": []map[string]any{{"name": "env", "version": "v1alpha1", "schemaDigest": f.digest("env")}}}
	result(t, f.call("alice", http.MethodPost, integrations.Verb, "", add), http.StatusCreated, nil)

	var answer map[string]any
	result(t, f.call("alice", http.MethodPost, integrations.ActionsVerb, "db", map[string]any{"action": "env/v1alpha1", "input": map[string]any{"env": map[string]any{"A": "1"}}}), http.StatusOK, &answer)
	if applied, _ := answer["applied"].([]any); len(applied) != 1 {
		t.Errorf("answer = %v", answer)
	}

	// Not approved: refused here, never called.
	before := len(f.kcp.calls)
	failure(t, f.call("alice", http.MethodPost, integrations.ActionsVerb, "db", map[string]any{"action": "restart", "actionVersion": "v1alpha1"}), http.StatusForbidden)
	if len(f.kcp.calls) != before {
		t.Error("an action not approved was called")
	}
	// A person who may not call it themselves.
	failure(t, f.call("mallory", http.MethodPost, integrations.ActionsVerb, "db", map[string]any{"action": "env/v1alpha1"}), http.StatusForbidden)
	// The project's own identity needs no review of its own.
	own := "system:serviceaccount:default:" + workloadidentity.Name("project", "shop", "uid-shop")
	result(t, f.call(own, http.MethodPost, integrations.ActionsVerb, "db", map[string]any{"action": "env/v1alpha1"}), http.StatusOK, nil)
	// Another project's identity.
	other := "system:serviceaccount:default:" + workloadidentity.Name("project", "blog", "uid-blog")
	failure(t, f.call(other, http.MethodPost, integrations.ActionsVerb, "db", map[string]any{"action": "env/v1alpha1"}), http.StatusForbidden)
	// Input that names a target.
	failure(t, f.call("alice", http.MethodPost, integrations.ActionsVerb, "db", map[string]any{"action": "env/v1alpha1", "input": map[string]any{"cluster": "elsewhere"}}), http.StatusBadRequest)

	// kcp refusing the project (its role lags): the refusal is answered.
	f.kcp.allowed["orders-db/env"] = false
	failure(t, f.call("alice", http.MethodPost, integrations.ActionsVerb, "db", map[string]any{"action": "env/v1alpha1"}), http.StatusForbidden)
}

func TestAlias(t *testing.T) {
	used := map[string]bool{"orders-db": true}
	if got := Alias("infrastructure", "orders-db", used); got != "infrastructure-orders-db" {
		t.Errorf("Alias = %q", got)
	}
	used["infrastructure-orders-db"] = true
	if got := Alias("infrastructure", "orders-db", used); got != "infrastructure-orders-db-2" {
		t.Errorf("Alias = %q", got)
	}
	if got := Alias("code", "9.lives", map[string]bool{}); integrations.ValidateAlias(got) != nil {
		t.Errorf("Alias = %q, not an alias", got)
	}
}

// The application's runtime is what its Instances record of the token handed
// to them: delivered while that has not expired, and never the token.
func TestListReportsTheTokenHandedOver(t *testing.T) {
	f := newFixture(t)
	p := f.project()
	at := metav1.Now()
	p.Spec.Environments = []appsv1alpha1.ProjectEnvironmentSpec{{Name: "development", Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
		Name: "db", Provider: "infrastructure", Kind: appsv1alpha1.ProjectBindingKindProviderReference,
		ResourceRef:    &appsv1alpha1.ProjectProviderResourceReference{APIVersion: "infrastructure.railgrid.ai/v1alpha1", Kind: "Instance", Resource: "instances", Name: "orders-db"},
		AllowedActions: []appsv1alpha1.ProjectProviderActionSpec{{Name: "env", Version: "v1alpha1", SchemaDigest: f.digest("env"), GrantedBy: "alice", GrantedAt: &at}},
	}}}}
	if err := f.client.Update(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	var got integrations.ListResponse
	result(t, f.call("alice", http.MethodGet, integrations.Verb, "", nil), http.StatusOK, &got)
	if got.Runtime.Delivered || got.Runtime.TokenExpiresAt != "" {
		t.Fatalf("runtime before any hand-over = %+v", got.Runtime)
	}

	sandbox := instance("shop-dev")
	sandbox.SetLabels(map[string]string{bindings.ProjectLabel: "shop"})
	sandbox.SetAnnotations(map[string]string{integrations.DeliveredAnnotation: "2026-12-05T10:10:00Z"})
	if err := f.client.Create(t.Context(), sandbox); err != nil {
		t.Fatal(err)
	}
	result(t, f.call("alice", http.MethodGet, integrations.Verb, "", nil), http.StatusOK, &got)
	if !got.Runtime.Delivered || got.Runtime.TokenExpiresAt != "2026-12-05T10:10:00Z" || got.Runtime.BaseURL == "" {
		t.Fatalf("runtime after the hand-over = %+v", got.Runtime)
	}
}
