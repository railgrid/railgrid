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

package management

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/apiserver/pkg/registry/rest"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	managementv1alpha1 "github.com/railgrid/railgrid/apis/management/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	tenancyfake "github.com/railgrid/railgrid/pkg/client/clientset/versioned/fake"
	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

// fakeOps is kcp as the add-on list sees it: the workspaces of each
// organization and the Addon in each add-on workspace. Core add-ons are kept
// under the organization "".
type fakeOps struct {
	mu         sync.Mutex
	core       []string
	workspaces map[string][]string                  // org → workspaces
	addons     map[string]*extensionsv1alpha1.Addon // org/name
	reads      map[string]int                       // org → GetAddon calls
}

func (f *fakeOps) CoreAddons() []string { return f.core }

func (f *fakeOps) ListChildWorkspaces(_ context.Context, org string) ([]string, error) {
	return f.workspaces[org], nil
}

func (f *fakeOps) GetAddon(_ context.Context, org, name string) (*extensionsv1alpha1.Addon, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reads == nil {
		f.reads = map[string]int{}
	}
	f.reads[org]++
	if a := f.addons[org+"/"+name]; a != nil {
		return a.DeepCopy(), nil
	}
	return nil, apierrors.NewNotFound(addonsResource, name)
}

func (f *fakeOps) AddonExportExists(_ context.Context, org, name, export string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.addons[org+"/"+name]
	return a != nil && a.Spec.Export != nil && a.Spec.Export.Name == export, nil
}

// fakeWorkspaces serves workspaces as tenancy.Manager.OrganizationWorkspaces
// would; that it serves the tenancy shape is tested in the tenancy package.
type fakeWorkspaces struct {
	byOrg map[string][]string
}

func (f *fakeWorkspaces) OrganizationWorkspaces(_ context.Context, org string) (*tenancyv1alpha1.WorkspaceList, error) {
	names, ok := f.byOrg[org]
	if !ok {
		return nil, apierrors.NewNotFound(organizationsResource, org)
	}
	out := &tenancyv1alpha1.WorkspaceList{Items: []tenancyv1alpha1.Workspace{}}
	for _, n := range names {
		out.Items = append(out.Items, tenancyv1alpha1.Workspace{ObjectMeta: metav1.ObjectMeta{Name: n}, Spec: tenancyv1alpha1.WorkspaceSpec{DisplayName: "Workspace " + n}})
	}
	return out, nil
}

// platform is a hub with three people, none of whom shares an organization
// with alice, the manager:
//
//	bob    personal organization p-bob, and o1 with an add-on
//	carol  personal organization p-carol, and o2 with an add-on of the same
//	       name, a second one still being made, and one whose authors wrote
//	       the management annotations themselves
type platform struct {
	h      *Handler
	client *tenancyfake.Clientset
	ops    *fakeOps
}

func identityOf(name string) string { return "railgrid:" + name + "@example.com" }

func newPlatform(t *testing.T) *platform {
	t.Helper()
	client := tenancyfake.NewSimpleClientset()
	ctx := context.Background()
	lastLogin := metav1.NewTime(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	orgs := int32(7)
	for _, name := range []string{"alice", "bob", "carol"} {
		u := &tenancyv1alpha1.User{
			ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))},
			Spec: tenancyv1alpha1.UserSpec{
				Email: name + "@example.com", Name: strings.ToUpper(name[:1]) + name[1:], RBACIdentity: identityOf(name),
				DefaultCluster: "cluster-" + name,
				OIDCProviders: []tenancyv1alpha1.OIDCProvider{{
					Name: "dex", Issuer: "https://idp.example.com", ProviderID: "sub-" + name, Email: name + "@example.com",
					AccessToken: "access-token-of-" + name, RefreshToken: "refresh-token-of-" + name,
				}},
				Quota: &tenancyv1alpha1.UserQuota{Organizations: &orgs},
			},
			Status: tenancyv1alpha1.UserStatus{Active: true, LastLogin: &lastLogin, PersonalOrg: "p-" + name, DefaultWorkspace: "ws-" + name},
		}
		identity.SetRBACIdentityLabel(u)
		if _, err := client.TenantsV1alpha1().Users().Create(ctx, u, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, o := range []*tenancyv1alpha1.Organization{
		{ObjectMeta: metav1.ObjectMeta{Name: "o1", Labels: map[string]string{tenancyv1alpha1.OrganizationCreatorLabel: "bob"}}, Spec: tenancyv1alpha1.OrganizationSpec{DisplayName: "Bob's team", WorkspaceCreation: tenancyv1alpha1.WorkspaceCreationAdmin}},
		{ObjectMeta: metav1.ObjectMeta{Name: "o2"}, Spec: tenancyv1alpha1.OrganizationSpec{DisplayName: "Carol's team"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "p-bob"}, Spec: tenancyv1alpha1.OrganizationSpec{DisplayName: "bob", Personal: true}, Status: tenancyv1alpha1.OrganizationStatus{DefaultWorkspace: "ws-bob"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "p-carol"}, Spec: tenancyv1alpha1.OrganizationSpec{DisplayName: "carol", Personal: true}},
	} {
		if _, err := client.TenantsV1alpha1().Organizations().Create(ctx, o, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for user, orgs := range map[string][]string{"bob": {"o1", "p-bob"}, "carol": {"o2", "p-carol"}} {
		idx := &tenancyv1alpha1.UserMembershipIndex{ObjectMeta: metav1.ObjectMeta{Name: user}}
		for _, org := range orgs {
			idx.Spec.Entries = append(idx.Spec.Entries, tenancyv1alpha1.MembershipIndexEntry{OrgUUID: org, Role: tenancyv1alpha1.MembershipRoleAdmin})
		}
		if _, err := client.TenantsV1alpha1().UserMembershipIndices().Create(ctx, idx, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	addon := func(name, displayName string, annotations map[string]string) *extensionsv1alpha1.Addon {
		return &extensionsv1alpha1.Addon{
			ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: annotations, ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "kubectl"}}},
			Spec:       extensionsv1alpha1.AddonSpec{DisplayName: displayName, Export: &extensionsv1alpha1.AddonExport{Name: name + ".example.com"}},
		}
	}
	ops := &fakeOps{
		core: []string{"edges", "unmade"},
		workspaces: map[string][]string{
			"o1":      {"team", "addon-x"},
			"o2":      {"addon-making", "addon-spoof", "addon-x", "team"},
			"p-bob":   {"ws-bob"},
			"p-carol": {"ws-carol"},
		},
		addons: map[string]*extensionsv1alpha1.Addon{
			"/edges":         addon("edges", "Edges", nil),
			"o1/addon-x":     addon("addon-x", "Bob's X", nil),
			"o2/addon-x":     addon("addon-x", "Carol's X", map[string]string{"kcp.io/cluster": "c-x"}),
			"o2/addon-spoof": addon("addon-spoof", "Spoof", map[string]string{OrganizationAnnotation: "o1", WorkspaceAnnotation: "addon-x", "management.railgrid.ai/bindings": "1000"}),
		},
	}
	workspaces := &fakeWorkspaces{byOrg: map[string][]string{"o1": {"team"}, "o2": {"team"}, "p-bob": {"ws-bob"}, "p-carol": {"ws-carol"}}}
	return &platform{h: New(Options{Users: []string{"alice@example.com"}}, client.TenantsV1alpha1(), ops, workspaces), client: client, ops: ops}
}

// as is a request by name at the given scope ("" or an organization).
func as(name, scope string) context.Context {
	ctx := genericapirequest.WithUser(context.Background(), authenticated(identityOf(name)))
	path := PathPrefix + "/apis"
	if scope != "" {
		path = PathPrefix + "/clusters/" + scope + "/apis"
	}
	_, _, ctx = resource.Resolver(PathPrefix)(ctx, framework.NewPathMatch(path, "", nil))
	return ctx
}

func wantCode(t *testing.T, err error, code int32) {
	t.Helper()
	if code == 0 {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return
	}
	status, ok := err.(apierrors.APIStatus)
	if !ok {
		t.Fatalf("got %v, want an API error with code %d", err, code)
	}
	if got := status.Status().Code; got != code {
		t.Fatalf("got %d (%v), want %d", got, err, code)
	}
}

func equal(t *testing.T, what string, got, want []string) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

// storages are the served resources and the scope each is addressed at.
func (p *platform) storages() map[string]struct {
	s     *resource.Storage
	scope string
} {
	return map[string]struct {
		s     *resource.Storage
		scope string
	}{
		"organizations": {p.h.organizations(), ""},
		"workspaces":    {p.h.workspaceList(), "o1"},
		"users":         {p.h.users(), ""},
		"addons":        {p.h.addons(), ""},
	}
}

func TestManagerSeesEveryOrganization(t *testing.T) {
	p := newPlatform(t)
	s := p.h.organizations()
	list, err := s.List(as("alice", ""), nil)
	wantCode(t, err, 0)
	var names []string
	for _, o := range list.(*tenancyv1alpha1.OrganizationList).Items {
		names = append(names, o.Name)
	}
	sort.Strings(names)
	equal(t, "organizations", names, []string{"o1", "o2", "p-bob", "p-carol"})

	obj, err := s.Get(as("alice", ""), "o1", nil)
	wantCode(t, err, 0)
	o1 := obj.(*tenancyv1alpha1.Organization)
	if o1.Spec.DisplayName != "Bob's team" || o1.Spec.WorkspaceCreation != tenancyv1alpha1.WorkspaceCreationAdmin || o1.Labels[tenancyv1alpha1.OrganizationCreatorLabel] != "bob" {
		t.Errorf("o1 as served: %+v", o1)
	}
	obj, err = s.Get(as("alice", ""), "p-bob", nil)
	wantCode(t, err, 0)
	if personal := obj.(*tenancyv1alpha1.Organization); !personal.Spec.Personal || personal.Status.DefaultWorkspace != "ws-bob" {
		t.Errorf("p-bob as served: %+v", personal)
	}
	_, err = s.Get(as("alice", ""), "missing", nil)
	wantCode(t, err, http.StatusNotFound)
	_, err = s.List(as("alice", "o1"), nil)
	wantCode(t, err, http.StatusBadRequest)
}

func TestManagerSeesEveryOrganizationsWorkspaces(t *testing.T) {
	p := newPlatform(t)
	s := p.h.workspaceList()
	for org, want := range map[string][]string{"o2": {"team"}, "p-carol": {"ws-carol"}} {
		list, err := s.List(as("alice", org), nil)
		wantCode(t, err, 0)
		var names []string
		for _, w := range list.(*tenancyv1alpha1.WorkspaceList).Items {
			names = append(names, w.Name)
		}
		equal(t, org, names, want)
	}
	_, err := s.List(as("alice", "missing"), nil)
	wantCode(t, err, http.StatusNotFound)
	_, err = s.List(as("alice", ""), nil)
	wantCode(t, err, http.StatusBadRequest)
	_, err = s.List(as("alice", "o1:team"), nil)
	wantCode(t, err, http.StatusBadRequest)
	_, err = s.Get(as("alice", "o1"), "team", nil)
	wantCode(t, err, http.StatusMethodNotAllowed)
}

func TestManagerSeesEveryUser(t *testing.T) {
	p := newPlatform(t)
	s := p.h.users()
	list, err := s.List(as("alice", ""), nil)
	wantCode(t, err, 0)
	var names []string
	for _, u := range list.(*tenancyv1alpha1.UserList).Items {
		names = append(names, u.Name)
	}
	sort.Strings(names)
	equal(t, "users", names, []string{"alice", "bob", "carol"})

	obj, err := s.Get(as("alice", ""), "carol", nil)
	wantCode(t, err, 0)
	carol := obj.(*tenancyv1alpha1.User)
	if carol.Spec.Email != "carol@example.com" || carol.Spec.Name != "Carol" || carol.Spec.RBACIdentity != identityOf("carol") ||
		carol.Spec.Quota == nil || *carol.Spec.Quota.Organizations != 7 ||
		!carol.Status.Active || carol.Status.LastLogin == nil || carol.Status.PersonalOrg != "p-carol" || carol.CreationTimestamp.IsZero() {
		t.Errorf("carol as served: %+v", carol)
	}
	_, err = s.Get(as("alice", ""), "missing", nil)
	wantCode(t, err, http.StatusNotFound)
}

// The User holds the identity provider's tokens. They are never served, nor
// is anything else the projection does not name.
func TestUserProjectionCarriesNoTokens(t *testing.T) {
	p := newPlatform(t)
	s := p.h.users()
	list, err := s.List(as("alice", ""), nil)
	wantCode(t, err, 0)
	one, err := s.Get(as("alice", ""), "bob", nil)
	wantCode(t, err, 0)
	for what, obj := range map[string]runtime.Object{"list": list, "get": one} {
		data, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		for _, leaked := range []string{"oidcProviders", "access-token", "refresh-token", "sub-bob", "idp.example.com", "defaultCluster", "defaultWorkspace", "rbac-identity", "labels"} {
			if strings.Contains(string(data), leaked) {
				t.Errorf("%s serves %q: %s", what, leaked, data)
			}
		}
	}
	var raw map[string]any
	data, _ := json.Marshal(one)
	_ = json.Unmarshal(data, &raw)
	spec, status, metadata := raw["spec"].(map[string]any), raw["status"].(map[string]any), raw["metadata"].(map[string]any)
	keys := func(m map[string]any) []string {
		var out []string
		for k := range m {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	equal(t, "metadata", keys(metadata), []string{"creationTimestamp", "name"})
	equal(t, "spec", keys(spec), []string{"email", "name", "quota", "rbacIdentity"})
	equal(t, "status", keys(status), []string{"active", "lastLogin", "personalOrg"})
}

func TestManagerSeesEveryAddon(t *testing.T) {
	p := newPlatform(t)
	list, err := p.h.addons().List(as("alice", ""), nil)
	wantCode(t, err, 0)
	var got []string
	for _, a := range list.(*extensionsv1alpha1.AddonList).Items {
		if a.ManagedFields != nil {
			t.Errorf("%s carries managed fields", a.Name)
		}
		row := fmt.Sprintf("%s org=%s ws=%s %s", a.Name, a.Annotations[OrganizationAnnotation], a.Annotations[WorkspaceAnnotation], a.Spec.DisplayName)
		if _, ok := a.Annotations["management.railgrid.ai/bindings"]; ok {
			row += " bindings"
		}
		got = append(got, row)
	}
	// Core add-ons first, then the organizations' in organization order;
	// one whose Addon is not written yet is not listed. Where an add-on
	// lives is the platform's to say, whatever its authors wrote.
	equal(t, "addons", got, []string{
		"edges org= ws= Edges",
		"addon-x org=o1 ws=addon-x Bob's X",
		"addon-spoof org=o2 ws=addon-spoof Spoof",
		"addon-x org=o2 ws=addon-x Carol's X",
	})
	if c := list.(*extensionsv1alpha1.AddonList).Items[3].Annotations["kcp.io/cluster"]; c != "c-x" {
		t.Errorf("stored annotations are kept: kcp.io/cluster = %q", c)
	}
	// Only add-on workspaces are read.
	if p.ops.reads["p-bob"] != 0 || p.ops.reads["o1"] != 1 || p.ops.reads["o2"] != 3 {
		t.Errorf("Addon reads per organization: %v", p.ops.reads)
	}
	_, err = p.h.addons().Get(as("alice", ""), "edges", nil)
	wantCode(t, err, http.StatusMethodNotAllowed)
	_, err = p.h.addons().List(as("alice", "o1"), nil)
	wantCode(t, err, http.StatusBadRequest)
}

// Nobody but a manager reaches any resource: the authorizer turns them away,
// and the resources refuse them again on their own.
func TestNonManagerIsRefusedEverywhere(t *testing.T) {
	p := newPlatform(t)
	callers := map[string]context.Context{
		"member of everything listed": as("bob", ""),
		"anonymous":                   genericapirequest.WithUser(context.Background(), &user.DefaultInfo{Name: user.Anonymous, Groups: []string{user.AllUnauthenticated}}),
		"nobody":                      context.Background(),
	}
	for name, st := range p.storages() {
		for _, ctx := range callers {
			if st.scope != "" {
				_, _, ctx = resource.Resolver(PathPrefix)(ctx, framework.NewPathMatch(PathPrefix+"/clusters/"+st.scope+"/apis", "", nil))
			}
			_, err := st.s.List(ctx, nil)
			wantCode(t, err, http.StatusForbidden)
			if name == "organizations" || name == "users" {
				_, err = st.s.Get(ctx, "o1", nil)
				wantCode(t, err, http.StatusForbidden)
			}
		}
	}
	for _, path := range []string{
		PathPrefix + "/apis/tenants.railgrid.ai/v1alpha1/organizations",
		PathPrefix + "/apis/tenants.railgrid.ai/v1alpha1/users",
		PathPrefix + "/clusters/o1/apis/tenants.railgrid.ai/v1alpha1/workspaces",
		PathPrefix + "/apis/extensions.railgrid.ai/v1alpha1/addons",
		PathPrefix + "/apis",
	} {
		for _, caller := range []user.Info{authenticated(identityOf("bob")), authenticated(identityOf("carol")), anonymous} {
			decision, _, err := p.h.Authorize(context.Background(), authorizer.AttributesRecord{User: caller, Verb: "list", Path: path, ResourceRequest: true})
			if err != nil || decision == authorizer.DecisionAllow {
				t.Errorf("%s may list %s: %v %v", caller.GetName(), path, decision, err)
			}
		}
		decision, _, err := p.h.Authorize(context.Background(), authorizer.AttributesRecord{User: authenticated(identityOf("alice")), Verb: "list", Path: path, ResourceRequest: true})
		if err != nil || decision != authorizer.DecisionAllow {
			t.Errorf("the manager may not list %s: %v %v", path, decision, err)
		}
	}
}

// Everything is read-only, for managers too.
func TestWritesAreRefused(t *testing.T) {
	p := newPlatform(t)
	unchanged := rest.DefaultUpdatedObjectInfo(nil)
	for name, st := range p.storages() {
		ctx := as("alice", st.scope)
		_, err := st.s.Create(ctx, st.s.New(), nil, &metav1.CreateOptions{})
		if !apierrors.IsMethodNotSupported(err) {
			t.Errorf("create %s: %v, want MethodNotSupported", name, err)
		}
		_, _, err = st.s.Update(ctx, "o1", unchanged, nil, nil, false, &metav1.UpdateOptions{})
		if !apierrors.IsMethodNotSupported(err) {
			t.Errorf("update %s: %v, want MethodNotSupported", name, err)
		}
		_, _, err = st.s.Delete(ctx, "o1", nil, &metav1.DeleteOptions{})
		if !apierrors.IsMethodNotSupported(err) {
			t.Errorf("delete %s: %v, want MethodNotSupported", name, err)
		}
		wantCode(t, err, http.StatusMethodNotAllowed)
	}
	// Nothing was written.
	orgs, err := p.client.TenantsV1alpha1().Organizations().List(context.Background(), metav1.ListOptions{})
	wantCode(t, err, 0)
	if len(orgs.Items) != 4 {
		t.Errorf("%d organizations after the refused writes, want 4", len(orgs.Items))
	}
}

// kubectl's table carries the columns without a second read.
func TestTables(t *testing.T) {
	p := newPlatform(t)
	list, err := p.h.addons().List(as("alice", ""), nil)
	wantCode(t, err, 0)
	table, err := p.h.addons().ConvertToTable(context.Background(), list, nil)
	wantCode(t, err, 0)
	// Name, display name, export, release (none: no fixture is a release
	// build), organization.
	if len(table.Rows) != 4 || table.Rows[1].Cells[3] != "" || table.Rows[1].Cells[4] != "o1" {
		t.Errorf("add-on table: %+v", table.Rows)
	}
}

func TestWorkspaceSeedsValidateAddonsAndImmutability(t *testing.T) {
	p := newPlatform(t)
	p.ops.core = []string{"ai", "edges", "agents"}
	p.ops.addons["/ai"] = &extensionsv1alpha1.Addon{
		ObjectMeta: metav1.ObjectMeta{Name: "ai"},
		Spec:       extensionsv1alpha1.AddonSpec{DisplayName: "AI", Export: &extensionsv1alpha1.AddonExport{Name: "ai.providers.railgrid.ai"}},
	}
	p.ops.addons["/edges"] = &extensionsv1alpha1.Addon{
		ObjectMeta: metav1.ObjectMeta{Name: "edges"},
		Spec:       extensionsv1alpha1.AddonSpec{DisplayName: "Edges", Export: &extensionsv1alpha1.AddonExport{Name: "edges.providers.railgrid.ai"}},
	}
	p.ops.addons["/agents"] = &extensionsv1alpha1.Addon{
		ObjectMeta: metav1.ObjectMeta{Name: "agents"},
		Spec: extensionsv1alpha1.AddonSpec{
			DisplayName: "Agents",
			Export:      &extensionsv1alpha1.AddonExport{Name: "agents.providers.railgrid.ai"},
			Requires: []extensionsv1alpha1.AddonRequirement{
				{Name: "ai"},
				{Name: "edges"},
				{Name: "code", Optional: true},
			},
		},
	}
	p.h.WithPlatformServices(p.client.ManagementV1alpha1(), nil)
	seeds := p.h.workspaceSeeds()
	ctx := as("alice", "")

	// addons without initialWorkspacesOnly is rejected.
	_, err := seeds.Create(ctx, &managementv1alpha1.WorkspaceSeed{
		ObjectMeta: metav1.ObjectMeta{Name: "bad-mode"},
		Spec:       managementv1alpha1.WorkspaceSeedSpec{Addons: []string{"ai"}},
	}, nil, &metav1.CreateOptions{})
	wantCode(t, err, http.StatusBadRequest)

	// Missing required prerequisite is rejected.
	_, err = seeds.Create(ctx, &managementv1alpha1.WorkspaceSeed{
		ObjectMeta: metav1.ObjectMeta{Name: "missing-dep"},
		Spec: managementv1alpha1.WorkspaceSeedSpec{
			InitialWorkspacesOnly: true,
			Addons:                []string{"agents", "ai"},
		},
	}, nil, &metav1.CreateOptions{})
	wantCode(t, err, http.StatusBadRequest)
	if !strings.Contains(err.Error(), "requires edges") {
		t.Fatalf("err = %v, want missing edges", err)
	}

	// Valid starter seed with all required addons (optional omitted) succeeds.
	created, err := seeds.Create(ctx, &managementv1alpha1.WorkspaceSeed{
		ObjectMeta: metav1.ObjectMeta{Name: "starter-agents"},
		Spec: managementv1alpha1.WorkspaceSeedSpec{
			InitialWorkspacesOnly: true,
			Addons:                []string{"agents", "edges", "ai"},
		},
	}, nil, &metav1.CreateOptions{})
	wantCode(t, err, 0)
	if !created.(*managementv1alpha1.WorkspaceSeed).Spec.InitialWorkspacesOnly {
		t.Fatal("expected initialWorkspacesOnly to be stored")
	}

	// Flipping initialWorkspacesOnly on Update is rejected.
	_, _, err = seeds.Update(ctx, "starter-agents", rest.DefaultUpdatedObjectInfo(&managementv1alpha1.WorkspaceSeed{
		ObjectMeta: metav1.ObjectMeta{Name: "starter-agents"},
		Spec:       managementv1alpha1.WorkspaceSeedSpec{InitialWorkspacesOnly: false},
	}), nil, nil, false, &metav1.UpdateOptions{})
	wantCode(t, err, http.StatusBadRequest)
	if !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("err = %v, want immutable error", err)
	}

	// Updating addons to omit a required dependency is rejected.
	_, _, err = seeds.Update(ctx, "starter-agents", rest.DefaultUpdatedObjectInfo(&managementv1alpha1.WorkspaceSeed{
		ObjectMeta: metav1.ObjectMeta{Name: "starter-agents"},
		Spec: managementv1alpha1.WorkspaceSeedSpec{
			InitialWorkspacesOnly: true,
			Addons:                []string{"agents"},
		},
	}), nil, nil, false, &metav1.UpdateOptions{})
	wantCode(t, err, http.StatusBadRequest)
	if !strings.Contains(err.Error(), "requires ai, edges") {
		t.Fatalf("err = %v, want missing deps", err)
	}
}
