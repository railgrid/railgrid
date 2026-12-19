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

package extensions

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
)

func asking(displayName string) *extensionsv1alpha1.Request {
	return &extensionsv1alpha1.Request{Spec: extensionsv1alpha1.RequestSpec{DisplayName: displayName}}
}

// people sets up the usual cast in organization o1: an organization admin,
// an admin and a member of its team workspace, and a stranger.
func people(e *env) {
	for _, name := range []string{"owner", "lead", "dev", "stranger"} {
		e.user(name)
	}
	e.org("o1")
	e.kcp.join("owner", "o1", "", admin)
	e.kcp.join("lead", "o1", "", member)
	e.kcp.join("lead", "o1", "team", admin)
	e.kcp.join("dev", "o1", "", member)
	e.kcp.join("dev", "o1", "team", member)
}

func TestWhoMayAskForAnAddon(t *testing.T) {
	for _, tc := range []struct {
		name       string
		adminsOnly bool
		who        string
		code       int32
	}{
		{name: "organization admin", who: "owner"},
		{name: "team workspace admin", who: "lead"},
		{name: "team workspace member", who: "dev", code: http.StatusForbidden},
		{name: "not in the organization", who: "stranger", code: http.StatusForbidden},
		{name: "organization admin, creation restricted", adminsOnly: true, who: "owner"},
		{name: "team workspace admin, creation restricted", adminsOnly: true, who: "lead", code: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			people(e)
			if tc.adminsOnly {
				orgs := e.kcp.client.TenantsV1alpha1().Organizations()
				org, _ := orgs.Get(context.Background(), "o1", metav1.GetOptions{})
				org.Spec.WorkspaceCreation = tenancyv1alpha1.WorkspaceCreationAdmin
				if _, err := orgs.Update(context.Background(), org, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			_, err := e.mgr.requests().Create(as(tc.who, "o1"), asking("Widgets"), nil, nil)
			wantCode(t, err, tc.code)
			if stored := storedWorkspaces(t, e); tc.code != 0 && len(stored) != 0 {
				t.Fatalf("a refused request was stored: %v", stored)
			}
		})
	}
}

// storedWorkspaces names the stored Workspaces.
func storedWorkspaces(t *testing.T, e *env) []string {
	t.Helper()
	list, err := e.kcp.client.TenantsV1alpha1().Workspaces().List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ws := range list.Items {
		out = append(out, ws.Name)
	}
	return out
}

// A Request is the add-on workspace's stored Workspace: asking for one
// writes that, and only that; the hub provisions it.
func TestRequestStoresAnAddonWorkspace(t *testing.T) {
	e := newEnv(t)
	people(e)
	requests := e.mgr.requests()

	obj, err := requests.Create(as("lead", "o1"), asking("Widgets"), nil, nil)
	wantCode(t, err, 0)
	got := obj.(*extensionsv1alpha1.Request)
	if !kcp.IsAddonWorkspace(got.Name) {
		t.Fatalf("the request is named %q, want an add-on workspace name", got.Name)
	}
	if got.Status.Phase != extensionsv1alpha1.RequestPhaseReady || got.Status.ClusterName != "cluster-"+got.Name {
		t.Fatalf("status: got %+v, want Ready with the workspace's cluster", got.Status)
	}
	if role := got.Annotations[tenancyv1alpha1.CallerRoleAnnotation]; role != admin {
		t.Fatalf("the requester is served as %q, want admin", role)
	}
	stored, err := e.kcp.client.TenantsV1alpha1().Workspaces().Get(context.Background(), got.Name, metav1.GetOptions{})
	wantCode(t, err, 0)
	if stored.Spec.Type != tenancyv1alpha1.WorkspaceTypeAddon || stored.Spec.Organization != "o1" || stored.Spec.Creator != "lead" ||
		stored.Spec.DisplayName != "Widgets" || stored.Labels[tenancyv1alpha1.MembershipOrganizationLabel] != "o1" || len(stored.OwnerReferences) != 1 {
		t.Fatalf("stored: %+v", stored)
	}
	if len(e.kcp.workspaces["o1"]) != 1 || e.kcp.addons["o1/"+got.Name] != nil {
		t.Fatal("the request provisioned kcp itself; that is the controller's")
	}

	// Its author and the organization's admins see it; nobody else does.
	e.kcp.join("lead", "o1", got.Name, admin)
	for who, want := range map[string]int{"lead": 1, "owner": 1, "dev": 0} {
		list, err := requests.List(as(who, "o1"), nil)
		wantCode(t, err, 0)
		if n := len(list.(*extensionsv1alpha1.RequestList).Items); n != want {
			t.Errorf("%s lists %d requests, want %d", who, n, want)
		}
	}
	_, err = requests.Get(as("dev", "o1"), got.Name, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = requests.List(as("stranger", "o1"), nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = requests.List(as("owner", "o1:team"), nil)
	wantCode(t, err, http.StatusBadRequest)
	// A team workspace is no request.
	_, err = requests.Get(as("owner", "o1"), "team", nil)
	wantCode(t, err, http.StatusNotFound)
}

// A refused request says why and is not kept: its creator is no member of
// its workspace yet, and could neither see nor delete it.
func TestFailedRequestSaysWhy(t *testing.T) {
	e := newEnv(t)
	people(e)
	e.kcp.refusal = "kcp is having a day"

	_, err := e.mgr.requests().Create(as("lead", "o1"), asking("Widgets"), nil, nil)
	if err == nil || !strings.Contains(err.Error(), "having a day") {
		t.Fatalf("got %v, want the provisioning error", err)
	}
	if stored := storedWorkspaces(t, e); len(stored) != 0 {
		t.Fatalf("the refused request was kept: %v", stored)
	}

	// The plan's limit is answered as such.
	e.kcp.refusal = `admission webhook "enforce.metering.railgrid.ai" denied the request: metering: workspaces limit exceeded for account o1 (limit 3)`
	_, err = e.mgr.requests().Create(as("owner", "o1"), asking("Widgets"), nil, nil)
	wantCode(t, err, http.StatusConflict)
}

// With a request ID a retried request finds the one the first attempt
// stored, never a second add-on workspace.
func TestRequestRetry(t *testing.T) {
	e := newEnv(t)
	people(e)
	id := uuid.Must(uuid.NewV7()).String()
	in := func(displayName string) *extensionsv1alpha1.Request {
		r := asking(displayName)
		r.Annotations = map[string]string{tenancyv1alpha1.RequestIDAnnotation: id}
		return r
	}
	first, err := e.mgr.requests().Create(as("lead", "o1"), in("Widgets"), nil, nil)
	wantCode(t, err, 0)
	again, err := e.mgr.requests().Create(as("lead", "o1"), in("Widgets"), nil, nil)
	wantCode(t, err, 0)
	name := first.(*extensionsv1alpha1.Request).Name
	if again.(*extensionsv1alpha1.Request).Name != name || !kcp.IsAddonWorkspace(name) {
		t.Fatalf("names %q and %q", name, again.(*extensionsv1alpha1.Request).Name)
	}
	if stored := storedWorkspaces(t, e); len(stored) != 1 {
		t.Fatalf("stored: %v", stored)
	}
	_, err = e.mgr.requests().Create(as("lead", "o1"), in("Gadgets"), nil, nil)
	wantCode(t, err, http.StatusConflict)
}

func TestDeleteRequest(t *testing.T) {
	e := newEnv(t)
	people(e)
	requests := e.mgr.requests()
	name := e.request("lead", "o1", "Widgets")
	e.kcp.publish("o1", name, "widgets")

	wantCode(t, remove(as("dev", "o1"), requests, name), http.StatusForbidden)

	// An add-on in use stays until its users let go of it.
	_, _ = e.kcp.EnsureAddonBinding(context.Background(), "o1", "team", name, "widgets")
	wantCode(t, remove(as("lead", "o1"), requests, name), http.StatusConflict)
	if len(storedWorkspaces(t, e)) != 1 {
		t.Fatal("a refused delete removed the add-on workspace")
	}

	_ = e.kcp.DeleteAddonBinding(context.Background(), "o1", "team", name)
	wantCode(t, remove(as("owner", "o1"), requests, name), 0)
	if stored := storedWorkspaces(t, e); len(stored) != 0 {
		t.Fatalf("after the delete: %v, want it gone", stored)
	}
	wantCode(t, remove(as("owner", "o1"), requests, name), http.StatusNotFound)
}

func catalogOf(t *testing.T, e *env, who, scope string) []string {
	t.Helper()
	list, err := e.mgr.addons().List(as(who, scope), nil)
	wantCode(t, err, 0)
	var out []string
	for _, a := range list.(*extensionsv1alpha1.AddonList).Items {
		name := a.Spec.DisplayName
		if a.Annotations[extensionsv1alpha1.BoundAnnotation] == "true" {
			name += "=bound"
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func TestCatalogOffersPublishedAddons(t *testing.T) {
	e := newEnv(t)
	people(e)
	draft := e.request("lead", "o1", "Draft")
	dangling := e.request("lead", "o1", "Dangling")
	widgets := e.request("lead", "o1", "Widgets")
	gears := e.request("owner", "o1", "Gears")
	// A draft names no APIExport; a dangling one names an APIExport that is
	// not there.
	e.kcp.addons["o1/"+dangling].Spec.Export = &extensionsv1alpha1.AddonExport{Name: "missing"}
	e.kcp.publish("o1", widgets, "widgets")
	e.kcp.publish("o1", gears, "gears")
	_, _ = e.kcp.EnsureAddonBinding(context.Background(), "o1", "team", gears, "gears")

	// Every member of the workspace is offered the same.
	for _, who := range []string{"owner", "lead", "dev"} {
		got := catalogOf(t, e, who, "o1:team")
		equal(t, who+"'s catalog", got, []string{"Gears=bound", "Widgets"})
	}

	addons := e.mgr.addons()
	obj, err := addons.Get(as("dev", "o1:team"), gears, nil)
	wantCode(t, err, 0)
	if a := obj.(*extensionsv1alpha1.Addon); a.Annotations[extensionsv1alpha1.BoundAnnotation] != "true" || a.Spec.Export.Name != "gears" {
		t.Fatalf("the bound add-on is served as %+v", a)
	}
	_, err = addons.Get(as("dev", "o1:team"), draft, nil)
	wantCode(t, err, http.StatusNotFound)
	_, err = addons.Get(as("dev", "o1:team"), "team", nil)
	wantCode(t, err, http.StatusNotFound)

	// The catalog belongs to a team workspace the caller is in.
	_, err = addons.List(as("stranger", "o1:team"), nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = addons.List(as("owner", "o1"), nil)
	wantCode(t, err, http.StatusBadRequest)
	_, err = addons.List(as("lead", "o1:"+widgets), nil)
	wantCode(t, err, http.StatusBadRequest)
}

// A core add-on is one add-on for the whole platform: once published it is in
// the catalog of every organization's workspaces, next to their own, and each
// workspace binds it for itself.
func TestCoreAddonsAreOfferedToEveryOrganization(t *testing.T) {
	e := newEnv(t)
	people(e)
	e.user("other")
	e.org("o2")
	e.kcp.join("other", "o2", "", admin)
	e.kcp.join("other", "o2", "team", admin)
	e.kcp.coreAddon("edges")
	widgets := e.request("lead", "o1", "Widgets")
	e.kcp.publish("o1", widgets, "widgets")

	// Not offered until its init has published the export.
	equal(t, "o1's catalog before the core add-on is installed", catalogOf(t, e, "dev", "o1:team"), []string{"Widgets"})
	equal(t, "o2's catalog before the core add-on is installed", catalogOf(t, e, "other", "o2:team"), nil)

	e.kcp.publish("", "edges", "edges.example")
	equal(t, "o1's catalog", catalogOf(t, e, "dev", "o1:team"), []string{"Widgets", "edges"})
	equal(t, "o2's catalog", catalogOf(t, e, "other", "o2:team"), []string{"edges"})

	bindings := e.mgr.addonBindings()
	bind := func(who, scope, addon string) error {
		_, err := bindings.Create(as(who, scope), &extensionsv1alpha1.AddonBinding{ObjectMeta: metav1.ObjectMeta{Name: addon}}, nil, nil)
		return err
	}
	wantCode(t, bind("other", "o2:team", "edges"), 0)
	equal(t, "o2's catalog once bound", catalogOf(t, e, "other", "o2:team"), []string{"edges=bound"})
	equal(t, "o1's catalog, which did not bind it", catalogOf(t, e, "dev", "o1:team"), []string{"Widgets", "edges"})
	// One organization's own add-on is not another's.
	wantCode(t, bind("other", "o2:team", widgets), http.StatusNotFound)
	// Nor is any other name an add-on.
	wantCode(t, bind("other", "o2:team", "controllers"), http.StatusNotFound)

	wantCode(t, remove(as("other", "o2:team"), bindings, "edges"), 0)
	equal(t, "o2's catalog once unbound", catalogOf(t, e, "other", "o2:team"), []string{"edges"})
}

func TestBindAndUnbind(t *testing.T) {
	e := newEnv(t)
	people(e)
	bindings := e.mgr.addonBindings()
	widgets := e.request("lead", "o1", "Widgets")
	draft := e.request("lead", "o1", "Draft")
	e.kcp.publish("o1", widgets, "widgets")
	bind := func(who, addon string) error {
		_, err := bindings.Create(as(who, "o1:team"), &extensionsv1alpha1.AddonBinding{ObjectMeta: metav1.ObjectMeta{Name: addon}}, nil, nil)
		return err
	}

	wantCode(t, bind("dev", widgets), http.StatusForbidden)
	wantCode(t, bind("stranger", widgets), http.StatusForbidden)
	wantCode(t, bind("lead", draft), http.StatusNotFound)
	wantCode(t, bind("lead", "team"), http.StatusNotFound)
	wantCode(t, bind("lead", ""), http.StatusBadRequest)
	if len(e.kcp.bindings["o1/team"]) != 0 {
		t.Fatalf("a refused bind wrote a binding: %v", e.kcp.bindings["o1/team"])
	}

	obj, err := bindings.Create(as("lead", "o1:team"), &extensionsv1alpha1.AddonBinding{ObjectMeta: metav1.ObjectMeta{Name: widgets}}, nil, nil)
	wantCode(t, err, 0)
	if b := obj.(*extensionsv1alpha1.AddonBinding); b.Name != widgets || b.Status.Export != "widgets" || b.Status.Phase != extensionsv1alpha1.AddonBindingPhaseBound {
		t.Fatalf("the binding is served as %+v", b)
	}
	// Binding again changes nothing.
	wantCode(t, bind("owner", widgets), 0)
	list, err := bindings.List(as("dev", "o1:team"), nil)
	wantCode(t, err, 0)
	if n := len(list.(*extensionsv1alpha1.AddonBindingList).Items); n != 1 {
		t.Fatalf("the workspace has %d bindings, want 1", n)
	}

	wantCode(t, remove(as("dev", "o1:team"), bindings, widgets), http.StatusForbidden)
	wantCode(t, remove(as("lead", "o1:team"), bindings, widgets), 0)
	wantCode(t, remove(as("lead", "o1:team"), bindings, widgets), http.StatusNotFound)
	equal(t, "the catalog once unbound", catalogOf(t, e, "dev", "o1:team"), []string{"Widgets"})
}

// An add-on that requires another is bound only next to it, and the one it
// requires stays bound while it is.
func TestRequiredAddons(t *testing.T) {
	e := newEnv(t)
	people(e)
	bindings := e.mgr.addonBindings()
	e.kcp.coreAddon("code")
	e.kcp.publish("", "code", "code.example")
	gadgets := e.request("lead", "o1", "Gadgets")
	e.kcp.publish("o1", gadgets, "gadgets")
	e.kcp.addons["o1/"+gadgets].Spec.Requires = []extensionsv1alpha1.AddonRequirement{{Name: "code"}}
	bind := func(addon string) error {
		_, err := bindings.Create(as("lead", "o1:team"), &extensionsv1alpha1.AddonBinding{ObjectMeta: metav1.ObjectMeta{Name: addon}}, nil, nil)
		return err
	}

	err := bind(gadgets)
	wantCode(t, err, http.StatusConflict)
	if !strings.Contains(err.Error(), "Gadgets requires code; bind that first") {
		t.Fatalf("the refusal says %q", err)
	}
	if len(e.kcp.bindings["o1/team"]) != 0 {
		t.Fatalf("a refused bind wrote a binding: %v", e.kcp.bindings["o1/team"])
	}
	wantCode(t, bind("code"), 0)
	wantCode(t, bind(gadgets), 0)

	err = remove(as("lead", "o1:team"), bindings, "code")
	wantCode(t, err, http.StatusConflict)
	if !strings.Contains(err.Error(), "Gadgets requires it; unbind that first") {
		t.Fatalf("the refusal says %q", err)
	}
	wantCode(t, remove(as("lead", "o1:team"), bindings, gadgets), 0)
	wantCode(t, remove(as("lead", "o1:team"), bindings, "code"), 0)
}

func TestOptionalRequiredAddons(t *testing.T) {
	e := newEnv(t)
	people(e)
	bindings := e.mgr.addonBindings()
	e.kcp.coreAddon("ai")
	e.kcp.publish("", "ai", "ai.example")
	e.kcp.coreAddon("code")
	e.kcp.publish("", "code", "code.example")
	gadgets := e.request("lead", "o1", "Gadgets")
	e.kcp.publish("o1", gadgets, "gadgets")
	e.kcp.addons["o1/"+gadgets].Spec.Requires = []extensionsv1alpha1.AddonRequirement{
		{Name: "ai"},
		{Name: "code", Optional: true},
	}
	bind := func(addon string) error {
		_, err := bindings.Create(as("lead", "o1:team"), &extensionsv1alpha1.AddonBinding{ObjectMeta: metav1.ObjectMeta{Name: addon}}, nil, nil)
		return err
	}

	// Required add-on ("ai") must still be bound first.
	err := bind(gadgets)
	wantCode(t, err, http.StatusConflict)
	if !strings.Contains(err.Error(), "Gadgets requires ai; bind that first") {
		t.Fatalf("refusal says %q", err)
	}

	// Once "ai" is bound, "gadgets" binds cleanly even without optional "code".
	wantCode(t, bind("ai"), 0)
	wantCode(t, bind(gadgets), 0)

	// Optional "code" can also be bound and unbound freely while "gadgets" stays bound.
	wantCode(t, bind("code"), 0)
	wantCode(t, remove(as("lead", "o1:team"), bindings, "code"), 0)

	// Unbinding required "ai" is still blocked while "gadgets" is bound.
	err = remove(as("lead", "o1:team"), bindings, "ai")
	wantCode(t, err, http.StatusConflict)
}

// A request may name a team workspace its creator administers for the
// add-on's server; the hub reports where the server's kubeconfig is.
func TestRequestServerWorkspace(t *testing.T) {
	e := newEnv(t)
	people(e)
	e.kcp.workspace("o1", "other")
	withServer := func(ws string) *extensionsv1alpha1.Request {
		r := asking("Widgets")
		r.Spec.Server = &extensionsv1alpha1.RequestServer{Workspace: ws}
		return r
	}
	for _, tc := range []struct {
		who, ws string
		code    int32
	}{
		{who: "lead", ws: "other", code: http.StatusForbidden},
		{who: "owner", ws: "nope", code: http.StatusBadRequest},
		{who: "owner", ws: "addon-" + uuid.NewString(), code: http.StatusBadRequest},
		{who: "owner", ws: "Not_A_Name", code: http.StatusBadRequest},
	} {
		_, err := e.mgr.requests().Create(as(tc.who, "o1"), withServer(tc.ws), nil, nil)
		wantCode(t, err, tc.code)
	}
	if stored := storedWorkspaces(t, e); len(stored) != 0 {
		t.Fatalf("a refused request was stored: %v", stored)
	}

	obj, err := e.mgr.requests().Create(as("lead", "o1"), withServer("team"), nil, nil)
	wantCode(t, err, 0)
	got := obj.(*extensionsv1alpha1.Request)
	if got.Spec.Server == nil || got.Spec.Server.Workspace != "team" || got.Status.Server != nil {
		t.Fatalf("served: %+v", got)
	}
	workspaces := e.kcp.client.TenantsV1alpha1().Workspaces()
	stored, err := workspaces.Get(context.Background(), got.Name, metav1.GetOptions{})
	wantCode(t, err, 0)
	if stored.Spec.AddonServer == nil || stored.Spec.AddonServer.Workspace != "team" {
		t.Fatalf("stored: %+v", stored.Spec)
	}

	// What the workspace controller records is what the request reports.
	e.kcp.join("lead", "o1", got.Name, admin)
	secret := extensionsv1alpha1.ServerKubeconfigSecretName(got.Name)
	stored.Status.Conditions = []metav1.Condition{{Type: tenancyv1alpha1.WorkspaceConditionAddonServerKubeconfig, Status: metav1.ConditionTrue, Reason: "Written", Message: secret}}
	if _, err := workspaces.UpdateStatus(context.Background(), stored, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	obj, err = e.mgr.requests().Get(as("lead", "o1"), got.Name, nil)
	wantCode(t, err, 0)
	if s := obj.(*extensionsv1alpha1.Request).Status.Server; s == nil || s.SecretName != secret || s.Message != "" {
		t.Fatalf("status.server: %+v", s)
	}
}

// An add-on's resourceRoutes may name resources across the groups its own
// APIExport exports, and never a resource from another add-on's group.
func TestAddonResourceRoutesFilteredByAPIExport(t *testing.T) {
	e := newEnv(t)
	people(e)
	e.kcp.coreAddon("agents")
	e.kcp.publish("", "agents", "agents.providers.railgrid.ai")
	e.kcp.exportResources["/agents"] = map[string][]schema.GroupResource{
		"agents.providers.railgrid.ai": {
			{Group: "agents.ai.railgrid.ai", Resource: "agents"},
			{Group: "agents.ai.railgrid.ai", Resource: "ui"},
			{Group: "agents.ai.railgrid.ai", Resource: "agents/chat"},
			{Group: "apps.ai.railgrid.ai", Resource: "projects"},
		},
	}
	e.kcp.addons["/agents"].Spec.UI = &extensionsv1alpha1.AddonUI{
		Group:   "agents.ai.railgrid.ai",
		Version: "v1alpha1",
		ResourceRoutes: []extensionsv1alpha1.AddonResourceRoute{
			{Resource: "agents", PathTemplate: "agents/{name}/config"},
			{Group: "apps.ai.railgrid.ai", Version: "v1alpha1", Resource: "projects", PathTemplate: "projects/{name}"},
			{Resource: "ui"},
		},
	}

	rogue := e.request("lead", "o1", "Rogue")
	e.kcp.publish("o1", rogue, "rogue.example")
	e.kcp.exportResources["o1/"+rogue] = map[string][]schema.GroupResource{
		"rogue.example": {
			{Group: "rogue.example", Resource: "widgets"},
		},
	}
	e.kcp.addons["o1/"+rogue].Spec.UI = &extensionsv1alpha1.AddonUI{
		Group:   "rogue.example",
		Version: "v1",
		ResourceRoutes: []extensionsv1alpha1.AddonResourceRoute{
			{Resource: "widgets"},
			{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Resource: "instances"},
			{Resource: "secrets"},
		},
	}

	addons := e.mgr.addons()
	gotAgentsObj, err := addons.Get(as("dev", "o1:team"), "agents", nil)
	wantCode(t, err, 0)
	gotAgents := gotAgentsObj.(*extensionsv1alpha1.Addon)
	if len(gotAgents.Spec.UI.ResourceRoutes) != 2 ||
		gotAgents.Spec.UI.ResourceRoutes[0].Resource != "agents" ||
		gotAgents.Spec.UI.ResourceRoutes[1].Group != "apps.ai.railgrid.ai" ||
		gotAgents.Spec.UI.ResourceRoutes[1].Resource != "projects" {
		t.Fatalf("agents resourceRoutes = %+v", gotAgents.Spec.UI.ResourceRoutes)
	}

	gotRogueObj, err := addons.Get(as("dev", "o1:team"), rogue, nil)
	wantCode(t, err, 0)
	gotRogue := gotRogueObj.(*extensionsv1alpha1.Addon)
	if len(gotRogue.Spec.UI.ResourceRoutes) != 1 || gotRogue.Spec.UI.ResourceRoutes[0].Resource != "widgets" {
		t.Fatalf("rogue resourceRoutes = %+v, want only [widgets]", gotRogue.Spec.UI.ResourceRoutes)
	}

	// Ensure filtering did not mutate the stored Addon in fakeKCP.
	if len(e.kcp.addons["o1/"+rogue].Spec.UI.ResourceRoutes) != 3 {
		t.Fatalf("stored rogue resourceRoutes mutated: %+v", e.kcp.addons["o1/"+rogue].Spec.UI.ResourceRoutes)
	}
}
