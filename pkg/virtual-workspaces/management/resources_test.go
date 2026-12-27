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
	"errors"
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
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/apiserver/pkg/registry/rest"
	k8stesting "k8s.io/client-go/testing"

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
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				UID:               types.UID("uid-" + name),
				CreationTimestamp: metav1.NewTime(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)),
				Finalizers:        []string{tenancyv1alpha1.UserFinalizer},
			},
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

// Organizations, workspaces and add-ons are read-only for managers too; users
// support delete (tested separately) but not create or update.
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
		if name == "users" {
			continue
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

type fakeBilling struct {
	statuses map[string]string
	err      error
	calls    []string
}

func (f *fakeBilling) SubscriptionStatus(_ context.Context, org string) (string, error) {
	f.calls = append(f.calls, org)
	if f.err != nil {
		return "", f.err
	}
	return f.statuses[org], nil
}

func createMembership(t *testing.T, client *tenancyfake.Clientset, org, workspace, user, scope, role string, deleting bool) {
	t.Helper()
	m := &tenancyv1alpha1.Membership{
		ObjectMeta: metav1.ObjectMeta{
			Name:   tenancyv1alpha1.MembershipName(org, workspace, user),
			Labels: tenancyv1alpha1.MembershipLabels(org, workspace, user),
		},
		Spec: tenancyv1alpha1.MembershipSpec{
			User:         user,
			Organization: org,
			Workspace:    workspace,
			Scope:        scope,
			Role:         role,
		},
	}
	if deleting {
		now := metav1.NewTime(time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC))
		m.DeletionTimestamp = &now
	}
	if _, err := client.TenantsV1alpha1().Memberships().Create(context.Background(), m, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestServedUserProjectsManagerAndDeletionTimestamp(t *testing.T) {
	p := newPlatform(t)
	ctx := context.Background()
	deletedAt := metav1.NewTime(time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC))
	carol, err := p.client.TenantsV1alpha1().Users().Get(ctx, "carol", metav1.GetOptions{})
	wantCode(t, err, 0)
	carol.DeletionTimestamp = &deletedAt
	_, err = p.client.TenantsV1alpha1().Users().Update(ctx, carol, metav1.UpdateOptions{})
	wantCode(t, err, 0)

	s := p.h.users()
	listObj, err := s.List(as("alice", ""), nil)
	wantCode(t, err, 0)
	byName := map[string]*tenancyv1alpha1.User{}
	for i := range listObj.(*tenancyv1alpha1.UserList).Items {
		u := &listObj.(*tenancyv1alpha1.UserList).Items[i]
		byName[u.Name] = u
	}

	if got := byName["alice"].Annotations[ManagerAnnotation]; got != "true" {
		t.Fatalf("alice ManagerAnnotation = %q, want true", got)
	}
	if byName["bob"].Annotations != nil {
		t.Fatalf("bob annotations = %v, want nil", byName["bob"].Annotations)
	}
	if byName["carol"].DeletionTimestamp == nil || !byName["carol"].DeletionTimestamp.Equal(&deletedAt) {
		t.Fatalf("carol DeletionTimestamp = %v, want %v", byName["carol"].DeletionTimestamp, deletedAt)
	}
	if byName["bob"].DeletionTimestamp != nil {
		t.Fatalf("bob DeletionTimestamp = %v, want nil", byName["bob"].DeletionTimestamp)
	}

	gotAlice, err := s.Get(as("alice", ""), "alice", nil)
	wantCode(t, err, 0)
	if got := gotAlice.(*tenancyv1alpha1.User).Annotations[ManagerAnnotation]; got != "true" {
		t.Fatalf("Get alice ManagerAnnotation = %q, want true", got)
	}
	gotCarol, err := s.Get(as("alice", ""), "carol", nil)
	wantCode(t, err, 0)
	servedCarol := gotCarol.(*tenancyv1alpha1.User)
	if servedCarol.DeletionTimestamp == nil || !servedCarol.DeletionTimestamp.Equal(&deletedAt) {
		t.Fatalf("Get carol DeletionTimestamp = %v, want %v", servedCarol.DeletionTimestamp, deletedAt)
	}
	// Mutating the projected DeletionTimestamp must not mutate stored state.
	later := metav1.NewTime(deletedAt.Add(time.Hour))
	*servedCarol.DeletionTimestamp = later
	storedCarol, err := p.client.TenantsV1alpha1().Users().Get(ctx, "carol", metav1.GetOptions{})
	wantCode(t, err, 0)
	if !storedCarol.DeletionTimestamp.Equal(&deletedAt) {
		t.Fatalf("stored carol DeletionTimestamp mutated to %v", storedCarol.DeletionTimestamp)
	}
}

func TestDeleteUserSuccessAndIdempotency(t *testing.T) {
	p := newPlatform(t)
	s := p.h.users()

	// Non-managers are refused.
	_, _, err := s.Delete(as("bob", ""), "carol", nil, &metav1.DeleteOptions{})
	wantCode(t, err, http.StatusForbidden)

	// Cluster-scoped delete is rejected.
	_, _, err = s.Delete(as("alice", "o1"), "bob", nil, &metav1.DeleteOptions{})
	wantCode(t, err, http.StatusBadRequest)

	// Regular user delete succeeds and passes the UID precondition.
	p.client.ClearActions()
	_, _, err = s.Delete(as("alice", ""), "bob", nil, &metav1.DeleteOptions{})
	wantCode(t, err, 0)

	var sawDeleteUID types.UID
	for _, action := range p.client.Actions() {
		if da, ok := action.(k8stesting.DeleteAction); ok && da.GetResource().Resource == "users" && da.GetName() == "bob" {
			opts := da.GetDeleteOptions()
			if opts.Preconditions != nil && opts.Preconditions.UID != nil {
				sawDeleteUID = *opts.Preconditions.UID
			}
		}
	}
	if sawDeleteUID != types.UID("uid-bob") {
		t.Fatalf("delete precondition UID = %q, want %q", sawDeleteUID, "uid-bob")
	}
	if _, err := p.client.TenantsV1alpha1().Users().Get(context.Background(), "bob", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("bob still exists after delete: %v", err)
	}

	// Idempotent on NotFound.
	_, _, err = s.Delete(as("alice", ""), "bob", nil, &metav1.DeleteOptions{})
	wantCode(t, err, 0)

	// Idempotent on already-deleting user (does not call Delete again).
	now := metav1.NewTime(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	carol, err := p.client.TenantsV1alpha1().Users().Get(context.Background(), "carol", metav1.GetOptions{})
	wantCode(t, err, 0)
	carol.DeletionTimestamp = &now
	_, err = p.client.TenantsV1alpha1().Users().Update(context.Background(), carol, metav1.UpdateOptions{})
	wantCode(t, err, 0)

	p.client.ClearActions()
	_, _, err = s.Delete(as("alice", ""), "carol", nil, &metav1.DeleteOptions{})
	wantCode(t, err, 0)
	for _, action := range p.client.Actions() {
		if action.GetVerb() == "delete" {
			t.Fatalf("unexpected delete action for already-deleting user: %+v", action)
		}
	}

	// Racing NotFound during Delete is treated as success.
	p2 := newPlatform(t)
	p2.client.PrependReactor("delete", "users", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(usersResource, "bob")
	})
	_, _, err = p2.h.users().Delete(as("alice", ""), "bob", nil, &metav1.DeleteOptions{})
	wantCode(t, err, 0)
}

func TestDeleteUserRefusesSelfAndManagers(t *testing.T) {
	p := newPlatform(t)
	// Make carol a second platform manager (matched by User name).
	p.h = New(Options{Users: []string{"alice@example.com", "carol"}}, p.client.TenantsV1alpha1(), p.ops, p.h.workspaces)
	s := p.h.users()

	for _, target := range []string{"alice", "carol"} {
		_, _, err := s.Delete(as("alice", ""), target, nil, &metav1.DeleteOptions{})
		wantCode(t, err, http.StatusForbidden)
		if !strings.Contains(err.Error(), "platform manager accounts cannot be deleted here") {
			t.Fatalf("delete %s error = %v, want manager refusal message", target, err)
		}
		if _, err := p.client.TenantsV1alpha1().Users().Get(context.Background(), target, metav1.GetOptions{}); err != nil {
			t.Fatalf("%s should not have been deleted: %v", target, err)
		}
	}
}

func TestDeleteUserSoleAdminGuard(t *testing.T) {
	t.Run("sole admin of single live shared org is refused", func(t *testing.T) {
		p := newPlatform(t)
		createMembership(t, p.client, "o1", "", "bob", tenancyv1alpha1.MembershipScopeOrg, tenancyv1alpha1.MembershipRoleAdmin, false)

		_, _, err := p.h.users().Delete(as("alice", ""), "bob", nil, &metav1.DeleteOptions{})
		wantCode(t, err, http.StatusConflict)
		if !strings.Contains(err.Error(), `user is the sole admin of organization "Bob's team"; add another admin or delete the organization first`) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("sole admin of multiple shared orgs lists names deterministically with fallback", func(t *testing.T) {
		p := newPlatform(t)
		_, err := p.client.TenantsV1alpha1().Organizations().Create(context.Background(), &tenancyv1alpha1.Organization{
			ObjectMeta: metav1.ObjectMeta{Name: "acme-fallback"},
		}, metav1.CreateOptions{})
		wantCode(t, err, 0)
		createMembership(t, p.client, "o1", "", "bob", tenancyv1alpha1.MembershipScopeOrg, tenancyv1alpha1.MembershipRoleAdmin, false)
		createMembership(t, p.client, "acme-fallback", "", "bob", tenancyv1alpha1.MembershipScopeOrg, tenancyv1alpha1.MembershipRoleAdmin, false)

		_, _, err = p.h.users().Delete(as("alice", ""), "bob", nil, &metav1.DeleteOptions{})
		wantCode(t, err, http.StatusConflict)
		if !strings.Contains(err.Error(), `user is the sole admin of organizations "Bob's team", "acme-fallback"; add another admin or delete the organizations first`) {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("terminating or missing co-admin does not satisfy sole-admin check", func(t *testing.T) {
		p := newPlatform(t)
		now := metav1.NewTime(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
		carol, err := p.client.TenantsV1alpha1().Users().Get(context.Background(), "carol", metav1.GetOptions{})
		wantCode(t, err, 0)
		carol.DeletionTimestamp = &now
		_, err = p.client.TenantsV1alpha1().Users().Update(context.Background(), carol, metav1.UpdateOptions{})
		wantCode(t, err, 0)

		createMembership(t, p.client, "o1", "", "bob", tenancyv1alpha1.MembershipScopeOrg, tenancyv1alpha1.MembershipRoleAdmin, false)
		// carol is terminating, ghost does not exist, alice is only a member, workspace admin is not org admin.
		createMembership(t, p.client, "o1", "", "carol", tenancyv1alpha1.MembershipScopeOrg, tenancyv1alpha1.MembershipRoleAdmin, false)
		createMembership(t, p.client, "o1", "", "ghost", tenancyv1alpha1.MembershipScopeOrg, tenancyv1alpha1.MembershipRoleAdmin, false)
		createMembership(t, p.client, "o1", "", "alice", tenancyv1alpha1.MembershipScopeOrg, tenancyv1alpha1.MembershipRoleMember, false)
		createMembership(t, p.client, "o1", "team", "alice", tenancyv1alpha1.MembershipScopeWorkspace, tenancyv1alpha1.MembershipRoleAdmin, false)

		_, _, err = p.h.users().Delete(as("alice", ""), "bob", nil, &metav1.DeleteOptions{})
		wantCode(t, err, http.StatusConflict)
	})

	t.Run("allowed when live co-admin exists", func(t *testing.T) {
		p := newPlatform(t)
		createMembership(t, p.client, "o1", "", "bob", tenancyv1alpha1.MembershipScopeOrg, tenancyv1alpha1.MembershipRoleAdmin, false)
		createMembership(t, p.client, "o1", "", "carol", tenancyv1alpha1.MembershipScopeOrg, tenancyv1alpha1.MembershipRoleAdmin, false)

		_, _, err := p.h.users().Delete(as("alice", ""), "bob", nil, &metav1.DeleteOptions{})
		wantCode(t, err, 0)
	})

	t.Run("pending invited co-admin does not satisfy sole-admin check", func(t *testing.T) {
		p := newPlatform(t)
		pendingName := tenancyv1alpha1.InvitedUserName("pending@example.com")
		_, err := p.client.TenantsV1alpha1().Users().Create(context.Background(), &tenancyv1alpha1.User{
			ObjectMeta: metav1.ObjectMeta{
				Name:   pendingName,
				Labels: map[string]string{tenancyv1alpha1.InvitedUserLabel: "true"},
			},
			Spec: tenancyv1alpha1.UserSpec{Email: "pending@example.com"},
		}, metav1.CreateOptions{})
		wantCode(t, err, 0)

		createMembership(t, p.client, "o1", "", "bob", tenancyv1alpha1.MembershipScopeOrg, tenancyv1alpha1.MembershipRoleAdmin, false)
		_, err = p.client.TenantsV1alpha1().Memberships().Create(context.Background(), &tenancyv1alpha1.Membership{
			ObjectMeta: metav1.ObjectMeta{
				Name:        tenancyv1alpha1.MembershipName("o1", "", pendingName),
				Labels:      tenancyv1alpha1.MembershipLabels("o1", "", pendingName),
				Annotations: map[string]string{tenancyv1alpha1.InviteEmailAnnotation: "pending@example.com"},
			},
			Spec: tenancyv1alpha1.MembershipSpec{
				User:         pendingName,
				Organization: "o1",
				Scope:        tenancyv1alpha1.MembershipScopeOrg,
				Role:         tenancyv1alpha1.MembershipRoleAdmin,
			},
		}, metav1.CreateOptions{})
		wantCode(t, err, 0)

		_, _, err = p.h.users().Delete(as("alice", ""), "bob", nil, &metav1.DeleteOptions{})
		wantCode(t, err, http.StatusConflict)
	})

	t.Run("adopted invited co-admin satisfies sole-admin check even when Membership retains invite annotation", func(t *testing.T) {
		p := newPlatform(t)
		createMembership(t, p.client, "o1", "", "bob", tenancyv1alpha1.MembershipScopeOrg, tenancyv1alpha1.MembershipRoleAdmin, false)
		// carol has no tenants.railgrid.ai/invited label (adopted), while her
		// Membership still carries InviteEmailAnnotation.
		_, err := p.client.TenantsV1alpha1().Memberships().Create(context.Background(), &tenancyv1alpha1.Membership{
			ObjectMeta: metav1.ObjectMeta{
				Name:        tenancyv1alpha1.MembershipName("o1", "", "carol"),
				Labels:      tenancyv1alpha1.MembershipLabels("o1", "", "carol"),
				Annotations: map[string]string{tenancyv1alpha1.InviteEmailAnnotation: "carol@example.com"},
			},
			Spec: tenancyv1alpha1.MembershipSpec{
				User:         "carol",
				Organization: "o1",
				Scope:        tenancyv1alpha1.MembershipScopeOrg,
				Role:         tenancyv1alpha1.MembershipRoleAdmin,
			},
		}, metav1.CreateOptions{})
		wantCode(t, err, 0)

		_, _, err = p.h.users().Delete(as("alice", ""), "bob", nil, &metav1.DeleteOptions{})
		wantCode(t, err, 0)
	})

	t.Run("allowed for personal org, deleting shared org, non-admin member, or workspace-scoped admin", func(t *testing.T) {
		p := newPlatform(t)
		now := metav1.NewTime(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
		o1, err := p.client.TenantsV1alpha1().Organizations().Get(context.Background(), "o1", metav1.GetOptions{})
		wantCode(t, err, 0)
		o1.DeletionTimestamp = &now
		_, err = p.client.TenantsV1alpha1().Organizations().Update(context.Background(), o1, metav1.UpdateOptions{})
		wantCode(t, err, 0)

		createMembership(t, p.client, "p-bob", "", "bob", tenancyv1alpha1.MembershipScopeOrg, tenancyv1alpha1.MembershipRoleAdmin, false)
		createMembership(t, p.client, "o1", "", "bob", tenancyv1alpha1.MembershipScopeOrg, tenancyv1alpha1.MembershipRoleAdmin, false)
		createMembership(t, p.client, "o2", "", "bob", tenancyv1alpha1.MembershipScopeOrg, tenancyv1alpha1.MembershipRoleMember, false)
		createMembership(t, p.client, "o2", "team", "bob", tenancyv1alpha1.MembershipScopeWorkspace, tenancyv1alpha1.MembershipRoleAdmin, false)
		createMembership(t, p.client, "missing-org", "", "bob", tenancyv1alpha1.MembershipScopeOrg, tenancyv1alpha1.MembershipRoleAdmin, false)

		_, _, err = p.h.users().Delete(as("alice", ""), "bob", nil, &metav1.DeleteOptions{})
		wantCode(t, err, 0)
	})
}

func TestDeleteUserBillingSubscriptionGuard(t *testing.T) {
	for _, status := range []string{"active", "trialing", "past_due", "unpaid", "incomplete"} {
		t.Run("refuses non-terminal status "+status, func(t *testing.T) {
			p := newPlatform(t)
			billing := &fakeBilling{statuses: map[string]string{"p-bob": status}}
			p.h.WithBilling(billing)

			_, _, err := p.h.users().Delete(as("alice", ""), "bob", nil, &metav1.DeleteOptions{})
			wantCode(t, err, http.StatusConflict)
			if !strings.Contains(err.Error(), "active subscription") {
				t.Fatalf("err = %v, want active subscription conflict", err)
			}
			if _, err := p.client.TenantsV1alpha1().Users().Get(context.Background(), "bob", metav1.GetOptions{}); err != nil {
				t.Fatalf("bob should not have been deleted: %v", err)
			}
		})
	}

	t.Run("fails closed on billing lookup error", func(t *testing.T) {
		p := newPlatform(t)
		p.h.WithBilling(&fakeBilling{err: errors.New("metering unreachable")})

		_, _, err := p.h.users().Delete(as("alice", ""), "bob", nil, &metav1.DeleteOptions{})
		if err == nil {
			t.Fatal("expected error on billing lookup failure")
		}
		wantCode(t, err, http.StatusInternalServerError)
		if _, err := p.client.TenantsV1alpha1().Users().Get(context.Background(), "bob", metav1.GetOptions{}); err != nil {
			t.Fatalf("bob should not have been deleted on billing error: %v", err)
		}
	})

	for name, status := range map[string]string{
		"canceled":           "canceled",
		"incomplete_expired": "incomplete_expired",
		"empty status":       "",
	} {
		t.Run("allows "+name, func(t *testing.T) {
			p := newPlatform(t)
			p.h.WithBilling(&fakeBilling{statuses: map[string]string{"p-bob": status}})

			_, _, err := p.h.users().Delete(as("alice", ""), "bob", nil, &metav1.DeleteOptions{})
			wantCode(t, err, 0)
		})
	}
}
