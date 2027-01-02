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
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

var digestA = "sha256:" + strings.Repeat("a", 64)

func TestParseAction(t *testing.T) {
	for _, tc := range []struct {
		action, version, name, wantVersion string
		bad                                bool
	}{
		{action: "env/v1alpha1", name: "env", wantVersion: "v1alpha1"},
		{action: "env", version: "v1alpha1", name: "env", wantVersion: "v1alpha1"},
		{action: "env/v1alpha1", version: "V1ALPHA1", name: "env", wantVersion: "v1alpha1"},
		{action: "env/v1alpha1", version: "v2", bad: true},
		{action: "a/b/c", bad: true},
		{action: "env", bad: true},
		{action: "", version: "v1", bad: true},
		{action: "1bad/v1", bad: true},
	} {
		name, version, err := ParseAction(tc.action, tc.version)
		if tc.bad {
			if err == nil || !IsValidation(err) {
				t.Errorf("ParseAction(%q, %q) = %q, %q, %v; want a validation error", tc.action, tc.version, name, version, err)
			}
			continue
		}
		if err != nil || name != tc.name || version != tc.wantVersion {
			t.Errorf("ParseAction(%q, %q) = %q, %q, %v; want %q, %q", tc.action, tc.version, name, version, err, tc.name, tc.wantVersion)
		}
	}
}

func action(name string, revoked bool, digest string) appsv1alpha1.ProjectProviderActionSpec {
	return appsv1alpha1.ProjectProviderActionSpec{Name: name, Version: "v1alpha1", SchemaDigest: digest, Revoked: revoked}
}

func TestNormalizeActions(t *testing.T) {
	at := metav1.Now()
	in := []appsv1alpha1.ProjectProviderActionSpec{{Name: "env", Version: "v1alpha1", SchemaDigest: digestA, GrantedBy: "mallory", GrantedAt: &at}}
	out, err := NormalizeActions(in)
	if err != nil {
		t.Fatal(err)
	}
	if out[0].GrantedBy != "" || out[0].GrantedAt != nil {
		t.Errorf("the request's record fields were kept: %+v", out[0])
	}
	if _, err := NormalizeActions([]appsv1alpha1.ProjectProviderActionSpec{action("env", false, digestA), action("env", false, digestA)}); err == nil {
		t.Error("a duplicate action was accepted")
	}
	if _, err := NormalizeActions([]appsv1alpha1.ProjectProviderActionSpec{action("env", false, "sha256:short")}); err == nil {
		t.Error("an approval without a digest was accepted")
	}
	if _, err := NormalizeActions([]appsv1alpha1.ProjectProviderActionSpec{action("env", true, "")}); err != nil {
		t.Errorf("a revocation without a digest was refused: %v", err)
	}
}

// Merge records approvals as the caller's and only after approve said yes;
// keeps an unchanged approval's record without asking again; records a
// revocation without asking; and refuses to revoke what is not there.
func TestMerge(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	earlier := metav1.NewTime(now.Add(-time.Hour))
	existing := []appsv1alpha1.ProjectProviderActionSpec{
		{Name: "log", Version: "v1alpha1", SchemaDigest: digestA, GrantedBy: "alice", GrantedAt: &earlier},
		{Name: "exec", Version: "v1alpha1", SchemaDigest: digestA, GrantedBy: "alice", GrantedAt: &earlier},
	}
	var asked []string
	approve := func(a appsv1alpha1.ProjectProviderActionSpec) error {
		asked = append(asked, a.Name)
		if a.Name == "restart" {
			return errors.New("not in the catalog")
		}
		return nil
	}
	merged, err := Merge(existing, []appsv1alpha1.ProjectProviderActionSpec{
		action("log", false, digestA), action("exec", true, ""), action("env", false, digestA),
	}, "bob", now, approve)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(asked, ",") != "env" {
		t.Errorf("approve was asked about %v, want only env", asked)
	}
	if len(merged) != 3 {
		t.Fatalf("merged = %+v", merged)
	}
	if merged[0].GrantedBy != "alice" || !merged[0].GrantedAt.Equal(&earlier) || !Active(merged[0]) {
		t.Errorf("the unchanged approval lost its record: %+v", merged[0])
	}
	if !merged[1].Revoked || merged[1].RevokedBy != "bob" || merged[1].GrantedBy != "alice" || Active(merged[1]) {
		t.Errorf("the revocation = %+v", merged[1])
	}
	if merged[2].GrantedBy != "bob" || merged[2].GrantedAt == nil || !Active(merged[2]) {
		t.Errorf("the approval = %+v", merged[2])
	}

	// A refused approval refuses the whole declaration.
	if _, err := Merge(existing, []appsv1alpha1.ProjectProviderActionSpec{action("restart", false, digestA)}, "bob", now, approve); err == nil {
		t.Error("a refused approval went through")
	}
	// A revocation of an action the binding does not have.
	if _, err := Merge(existing, []appsv1alpha1.ProjectProviderActionSpec{action("sync", true, "")}, "bob", now, approve); err == nil {
		t.Error("revoking an unknown action went through")
	}
	// Reactivating a revoked action is an approval again.
	asked = nil
	if _, err := Merge(merged, []appsv1alpha1.ProjectProviderActionSpec{action("exec", false, digestA)}, "carol", now, approve); err != nil || strings.Join(asked, ",") != "exec" {
		t.Errorf("reactivation: asked %v, err %v", asked, err)
	}
	// No caller, no change.
	if _, err := Merge(existing, nil, "", now, approve); err == nil {
		t.Error("a change without a caller went through")
	}
}

// The catalog lists every bound add-on, omitting the skipped API group
// (apps.ai.railgrid.ai) while keeping sibling groups from the same export;
// an action's digest is of its contract and changes with it.
func TestBuild(t *testing.T) {
	bound := []Bound{
		{Name: "infrastructure", Export: "infrastructure.providers.railgrid.ai", Ready: true,
			Groups:    map[string]string{"infrastructure.railgrid.ai": "v1alpha1"},
			Resources: map[string][]string{"infrastructure.railgrid.ai": {"instances", "templates", "ui", "mcp"}},
			Kinds:     map[string]string{"infrastructure.railgrid.ai/instances": "Instance", "infrastructure.railgrid.ai/templates": "Template"}},
		{Name: "agents", Export: "agents.providers.railgrid.ai", Ready: true,
			Groups: map[string]string{"agents.ai.railgrid.ai": "v1alpha1", appsv1alpha1.GroupName: "v1alpha1"},
			Kinds:  map[string]string{"agents.ai.railgrid.ai/agents": "Agent", appsv1alpha1.GroupName + "/projects": "Project"}},
		{Name: "apps-only", Export: "apps.providers.railgrid.ai", Ready: true,
			Groups: map[string]string{appsv1alpha1.GroupName: "v1alpha1"},
			Kinds:  map[string]string{appsv1alpha1.GroupName + "/projects": "Project"}},
		{Name: "code", Export: "code.providers.railgrid.ai", Ready: false, Groups: map[string]string{"code.railgrid.ai": "v1alpha1"}},
	}
	verbs := []VerbRule{
		{Group: "infrastructure.railgrid.ai", Resource: "instances", Verb: "restart"},
		{Group: "infrastructure.railgrid.ai", Resource: "instances", Verb: "env"},
		{Group: "infrastructure.railgrid.ai", Resource: "instances", Verb: "env"},
		{Group: "infrastructure.railgrid.ai", Resource: "widgets", Verb: "spin"},
		{Group: "agents.ai.railgrid.ai", Resource: "agents", Verb: "run"},
		{Group: appsv1alpha1.GroupName, Resource: "projects", Verb: "turn"},
	}
	catalog := Build(bound, verbs, appsv1alpha1.GroupName)
	if len(catalog) != 3 || catalog[0].Name != "agents" || catalog[1].Name != "code" || catalog[2].Name != "infrastructure" {
		t.Fatalf("catalog = %+v", catalog)
	}
	if len(catalog[0].Export.Resources) != 1 || catalog[0].Export.Resources[0].APIVersion != "agents.ai.railgrid.ai/v1alpha1" || catalog[0].Export.Resources[0].Name != "agents" {
		t.Fatalf("agents catalog entry = %+v", catalog[0])
	}
	infra := catalog[2]
	if !infra.UI || !infra.MCP || !infra.Ready || len(infra.Export.Resources) != 1 {
		t.Fatalf("infrastructure = %+v", infra)
	}
	r := infra.Export.Resources[0]
	if r.Name != "instances" || r.Kind != "Instance" || r.APIVersion != "infrastructure.railgrid.ai/v1alpha1" || len(r.Actions) != 2 {
		t.Fatalf("instances = %+v", r)
	}
	env := r.Actions[0]
	if env.ID != "env/v1alpha1" || env.Name != "env" || env.Version != "v1alpha1" || !SchemaDigestRE.MatchString(env.SchemaDigest) || !env.Consent.Required {
		t.Errorf("env = %+v", env)
	}
	if again := NewAction("infrastructure", "infrastructure.railgrid.ai/v1alpha1", "Instance", "instances", "env"); again.SchemaDigest != env.SchemaDigest {
		t.Error("the same contract has two digests")
	}
	if other := NewAction("infrastructure", "infrastructure.railgrid.ai/v1alpha2", "Instance", "instances", "env"); other.SchemaDigest == env.SchemaDigest {
		t.Error("another contract has the same digest")
	}
	if got, ok := Lookup(catalog, "infrastructure", "infrastructure.railgrid.ai/v1alpha1", "instances", "restart", "v1alpha1"); !ok || got.Name != "restart" {
		t.Errorf("Lookup = %+v, %v", got, ok)
	}
	if _, ok := Lookup(catalog, "infrastructure", "infrastructure.railgrid.ai/v1alpha1", "instances", "exec", "v1alpha1"); ok {
		t.Error("Lookup found a verb the workspace does not serve")
	}
}

func TestNormalizeInput(t *testing.T) {
	if got, err := NormalizeInput(nil); err != nil || string(got) != "{}" {
		t.Errorf("no input = %s, %v", got, err)
	}
	if _, err := NormalizeInput(json.RawMessage(`{"query":{"nested":[{"Access_Token":"x"}]}}`)); err == nil {
		t.Error("a nested credential key went through")
	}
	if _, err := NormalizeInput(json.RawMessage(`{"a":1} {"b":2}`)); err == nil {
		t.Error("two values went through")
	}
	if got, err := NormalizeInput(json.RawMessage(` {"lines": 20} `)); err != nil || string(got) != `{"lines": 20}` {
		t.Errorf("input = %s, %v", got, err)
	}
}

func TestGrantsOnlyForActiveActionsOfTheObjectsVersion(t *testing.T) {
	at := metav1.Now()
	p := &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "todo"}, Spec: appsv1alpha1.ProjectSpec{Environments: []appsv1alpha1.ProjectEnvironmentSpec{{
		Name: "development",
		Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
			// An owned object without approvals is no integration.
			Name: "dev", Provider: "apps", Kind: appsv1alpha1.ProjectBindingKindProviderResource,
			ResourceRef: &appsv1alpha1.ProjectProviderResourceReference{Name: "todo-dev", APIVersion: "infrastructure.railgrid.ai/v1alpha1", Kind: "Instance", Resource: "instances"},
		}, {
			Name: "repo", Provider: "code", Kind: appsv1alpha1.ProjectBindingKindProviderReference,
			ResourceRef:    &appsv1alpha1.ProjectProviderResourceReference{Name: "r", APIVersion: "code.railgrid.ai/v1alpha1", Kind: "Repository", Resource: "repositories"},
			AllowedActions: []appsv1alpha1.ProjectProviderActionSpec{{Name: "branch-list", Version: "v1alpha1", SchemaDigest: digestA}},
		}},
	}}}}
	if grants := Grants(p); grants != nil || HasActiveAction(p) {
		t.Errorf("an approval without its record grants %+v", grants)
	}
	p.Spec.Environments[0].Bindings[1].AllowedActions[0].GrantedBy = "alice"
	p.Spec.Environments[0].Bindings[1].AllowedActions[0].GrantedAt = &at
	grants := Grants(p)
	if len(grants) != 4 || grants[1].Resource != "repositories" || grants[1].Verbs[0] != "get" || grants[0].Resource != "repositories/branch-list" || grants[0].Names[0] != "r" || grants[0].Verbs[0] != "create" {
		t.Errorf("grants = %+v", grants)
	}
	if len(All(p)) != 1 {
		t.Errorf("integrations = %+v", All(p))
	}
}

func TestRuntime(t *testing.T) {
	if _, err := ValidateExternalURL("http://kcp.example"); err == nil {
		t.Error("an http URL was accepted")
	}
	origin, err := ValidateExternalURL("https://kcp.example:6443/")
	if err != nil {
		t.Fatal(err)
	}
	p := &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "todo", UID: "u-1"}}
	if got := BaseURL(origin, "abc", p); got != "https://kcp.example:6443/clusters/abc/apis/apps.ai.railgrid.ai/v1alpha1/projects/todo/integration-actions" {
		t.Errorf("BaseURL = %s", got)
	}
	now := time.Now()
	if due, _ := TokenDue(now.Add(10*time.Minute), now); due {
		t.Error("a fresh token is due")
	}
	if due, _ := TokenDue(now.Add(4*time.Minute), now); !due {
		t.Error("a token with less than half its life left is not due")
	}
	if _, in := TokenDue(now.Add(10*time.Minute), now); in != 5*time.Minute {
		t.Errorf("a fresh token is due in %s", in)
	}
}

// Discover reads the bindings, the tools role and discovery as the bearer
// it is given; Call posts the envelope and unwraps the answer.
func TestKCP(t *testing.T) {
	var bearers []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearers = append(bearers, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/clusters/c1/apis/apis.kcp.io/v1alpha2/apibindings":
			if r.URL.Query().Get("labelSelector") != "extensions.railgrid.ai/addon" {
				t.Errorf("bindings listed with %q", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"items":[{"metadata":{"name":"infrastructure"},"spec":{"reference":{"export":{"name":"infrastructure.providers.railgrid.ai"}}},
				"status":{"phase":"Bound","boundResources":[{"group":"infrastructure.railgrid.ai","resource":"instances"}]}}]}`))
		case "/clusters/c1/apis/rbac.authorization.k8s.io/v1/clusterroles/railgrid:workspace-tools":
			_, _ = w.Write([]byte(`{"rules":[{"apiGroups":["infrastructure.railgrid.ai"],"resources":["instances","instances/env","instances/status"]}]}`))
		case "/clusters/c1/apis/infrastructure.railgrid.ai":
			_, _ = w.Write([]byte(`{"preferredVersion":{"version":"v1alpha1"}}`))
		case "/clusters/c1/apis/infrastructure.railgrid.ai/v1alpha1":
			_, _ = w.Write([]byte(`{"resources":[{"name":"instances","kind":"Instance"},{"name":"instances/status","kind":"Instance"}]}`))
		case "/clusters/c1/apis/infrastructure.railgrid.ai/v1alpha1/instances/db/env":
			var body map[string]json.RawMessage
			_ = json.NewDecoder(r.Body).Decode(&body)
			if string(body["input"]) != `{"x":1}` {
				t.Errorf("the call sent %s", body["input"])
			}
			_, _ = w.Write([]byte(`{"requestID":"r","addon":"infrastructure","verb":"env","result":{"ok":true}}`))
		case "/clusters/c1/apis/infrastructure.railgrid.ai/v1alpha1/instances/db/restart":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"kind":"Status","reason":"Forbidden","message":"instances/restart is forbidden"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	k, err := NewKCPFor(srv.URL, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	bound, verbs, issues, err := k.Discover(context.Background(), "c1", "tok")
	if err != nil || len(issues) != 0 {
		t.Fatalf("Discover: %v %v", err, issues)
	}
	if len(verbs) != 1 || verbs[0] != (VerbRule{Group: "infrastructure.railgrid.ai", Resource: "instances", Verb: "env"}) {
		t.Errorf("verbs = %+v", verbs)
	}
	if len(bound) != 1 || bound[0].Kinds["infrastructure.railgrid.ai/instances"] != "Instance" || bound[0].Groups["infrastructure.railgrid.ai"] != "v1alpha1" || !bound[0].Ready {
		t.Errorf("bound = %+v", bound)
	}
	answer, err := k.Call(context.Background(), "c1", "tok", "infrastructure.railgrid.ai", "v1alpha1", "instances", "db", "env", json.RawMessage(`{"input":{"x":1}}`))
	if err != nil || answer.Error != nil || string(answer.Result) != `{"ok":true}` {
		t.Errorf("Call = %+v, %v", answer, err)
	}
	answer, err = k.Call(context.Background(), "c1", "tok", "infrastructure.railgrid.ai", "v1alpha1", "instances", "db", "restart", json.RawMessage(`{}`))
	if err != nil || answer.Status != http.StatusForbidden || answer.Error == nil || answer.Error.Code != "Forbidden" {
		t.Errorf("a refused Call = %+v, %v", answer, err)
	}
	for _, b := range bearers {
		if b != "Bearer tok" {
			t.Errorf("a request carried %q", b)
		}
	}
}
