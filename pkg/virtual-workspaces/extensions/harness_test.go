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
	"fmt"
	"sort"
	"testing"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	railgridfake "github.com/railgrid/railgrid/pkg/client/clientset/versioned/fake"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

const (
	admin  = tenancyv1alpha1.MembershipRoleAdmin
	member = tenancyv1alpha1.MembershipRoleMember
)

// fakeKCP is kcp as the resources see it: the Requests of each organization,
// its workspaces, the Addon and APIExports of each add-on workspace, and the
// add-ons each team workspace has bound. It is also the Workspaces the
// tenancy virtual workspace provides.
type fakeKCP struct {
	t      *testing.T
	client *railgridfake.Clientset

	requests   map[string]map[string]*extensionsv1alpha1.Request // org → name
	workspaces map[string]map[string]bool                        // org → workspace
	addons     map[string]*extensionsv1alpha1.Addon              // org/addon
	exports    map[string]map[string]bool                        // org/addon → export
	bindings   map[string]map[string]string                      // org/workspace → addon → export

	// core names the core add-ons. Their Addon and APIExports are kept under
	// the organization "", being no organization's.
	core []string

	// provisionErr fails provisioning an add-on workspace.
	provisionErr error
}

func (f *fakeKCP) CreateAddonRequest(_ context.Context, org string, request *extensionsv1alpha1.Request) (*extensionsv1alpha1.Request, error) {
	if f.requests[org] == nil {
		f.requests[org] = map[string]*extensionsv1alpha1.Request{}
	}
	stored := request.DeepCopy()
	stored.UID, stored.ResourceVersion = types.UID("uid-"+request.Name), "1"
	f.requests[org][request.Name] = stored
	return stored.DeepCopy(), nil
}

func (f *fakeKCP) GetAddonRequest(_ context.Context, org, name string) (*extensionsv1alpha1.Request, error) {
	if r := f.requests[org][name]; r != nil {
		return r.DeepCopy(), nil
	}
	return nil, apierrors.NewNotFound(requestsResource, name)
}

func (f *fakeKCP) ListAddonRequests(_ context.Context, org string) ([]extensionsv1alpha1.Request, error) {
	var out []extensionsv1alpha1.Request
	for _, r := range f.requests[org] {
		out = append(out, *r.DeepCopy())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (f *fakeKCP) SetAddonRequestStatus(ctx context.Context, org, name string, status extensionsv1alpha1.RequestStatus) (*extensionsv1alpha1.Request, error) {
	if _, err := f.GetAddonRequest(ctx, org, name); err != nil {
		return nil, err
	}
	f.requests[org][name].Status = status
	return f.requests[org][name].DeepCopy(), nil
}

func (f *fakeKCP) DeleteAddonRequest(_ context.Context, org, name string) error {
	delete(f.requests[org], name)
	return nil
}

func (f *fakeKCP) CoreAddons() []string { return f.core }

// owner is the organization an add-on's objects are kept under.
func (f *fakeKCP) owner(org, name string) string {
	if kcp.IsAddonWorkspace(name) {
		return org
	}
	return ""
}

func (f *fakeKCP) EnsureAddon(_ context.Context, org, name, displayName string) error {
	if f.addons[org+"/"+name] == nil {
		f.addons[org+"/"+name] = &extensionsv1alpha1.Addon{
			ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("addon-uid-" + name), ResourceVersion: "1"},
			Spec:       extensionsv1alpha1.AddonSpec{DisplayName: displayName},
		}
	}
	return nil
}

func (f *fakeKCP) GetAddon(_ context.Context, org, name string) (*extensionsv1alpha1.Addon, error) {
	org = f.owner(org, name)
	if a := f.addons[org+"/"+name]; a != nil && f.workspaces[org][name] {
		return a.DeepCopy(), nil
	}
	return nil, apierrors.NewNotFound(addonsResource, name)
}

func (f *fakeKCP) AddonExportExists(_ context.Context, org, name, export string) (bool, error) {
	org = f.owner(org, name)
	return f.exports[org+"/"+name][export], nil
}

func (f *fakeKCP) EnsureAddonBinding(_ context.Context, org, ws, addon, export string) error {
	key := org + "/" + ws
	if f.bindings[key] == nil {
		f.bindings[key] = map[string]string{}
	}
	if _, bound := f.bindings[key][addon]; !bound {
		f.bindings[key][addon] = export
	}
	return nil
}

func (f *fakeKCP) GetAddonBinding(_ context.Context, org, ws, addon string) (*kcp.AddonBinding, error) {
	export, bound := f.bindings[org+"/"+ws][addon]
	if !bound {
		return nil, apierrors.NewNotFound(addonBindingsResource, addon)
	}
	return &kcp.AddonBinding{Addon: addon, Export: export, UID: types.UID("binding-uid-" + addon), ResourceVersion: "1", Bound: true}, nil
}

func (f *fakeKCP) ListAddonBindings(ctx context.Context, org, ws string) ([]kcp.AddonBinding, error) {
	var out []kcp.AddonBinding
	for addon := range f.bindings[org+"/"+ws] {
		b, _ := f.GetAddonBinding(ctx, org, ws, addon)
		out = append(out, *b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Addon < out[j].Addon })
	return out, nil
}

func (f *fakeKCP) DeleteAddonBinding(_ context.Context, org, ws, addon string) error {
	delete(f.bindings[org+"/"+ws], addon)
	return nil
}

func (f *fakeKCP) ListChildWorkspaces(_ context.Context, org string) ([]string, error) {
	var out []string
	for name := range f.workspaces[org] {
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

func (f *fakeKCP) GetChildWorkspace(_ context.Context, org, ws string) (*kcp.ChildWorkspace, error) {
	if !f.workspaces[org][ws] {
		return nil, apierrors.NewNotFound(tenancyv1alpha1.Resource("workspaces"), ws)
	}
	return &kcp.ChildWorkspace{Name: ws, Ready: true, ClusterName: "cluster-" + ws}, nil
}

func (f *fakeKCP) ProvisionWorkspace(_ context.Context, org *tenancyv1alpha1.Organization, creator, name, _ string) error {
	if f.provisionErr != nil {
		return f.provisionErr
	}
	f.workspace(org.Name, name)
	f.join(creator, org.Name, name, admin)
	return nil
}

func (f *fakeKCP) RemoveWorkspace(ctx context.Context, org, name string) error {
	indices, err := f.client.TenantsV1alpha1().UserMembershipIndices().List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for i := range indices.Items {
		idx := &indices.Items[i]
		kept := idx.Spec.Entries[:0]
		for _, e := range idx.Spec.Entries {
			if e.OrgUUID != org || e.WorkspaceUUID != name {
				kept = append(kept, e)
			}
		}
		idx.Spec.Entries = kept
		if _, err := f.client.TenantsV1alpha1().UserMembershipIndices().Update(ctx, idx, metav1.UpdateOptions{}); err != nil {
			return err
		}
	}
	delete(f.workspaces[org], name)
	return nil
}

// workspace creates a workspace of org.
func (f *fakeKCP) workspace(org, name string) {
	if f.workspaces[org] == nil {
		f.workspaces[org] = map[string]bool{}
	}
	f.workspaces[org][name] = true
}

// join makes userName a member of org, or of workspace ws of it.
func (f *fakeKCP) join(userName, org, ws, role string) {
	f.t.Helper()
	ctx := context.Background()
	indices := f.client.TenantsV1alpha1().UserMembershipIndices()
	entry := tenancyv1alpha1.MembershipIndexEntry{OrgUUID: org, WorkspaceUUID: ws, Role: role}
	idx, err := indices.Get(ctx, userName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		idx = &tenancyv1alpha1.UserMembershipIndex{ObjectMeta: metav1.ObjectMeta{Name: userName}}
		idx.Spec.Entries = []tenancyv1alpha1.MembershipIndexEntry{entry}
		_, err = indices.Create(ctx, idx, metav1.CreateOptions{})
	} else if err == nil {
		idx.Spec.Entries = append(idx.Spec.Entries, entry)
		_, err = indices.Update(ctx, idx, metav1.UpdateOptions{})
	}
	if err != nil {
		f.t.Fatalf("joining %s to %s/%s: %v", userName, org, ws, err)
	}
}

// publish makes the add-on name of org offered: its Addon names an APIExport
// that exists.
func (f *fakeKCP) publish(org, name, export string) {
	f.addons[org+"/"+name].Spec.Export = &extensionsv1alpha1.AddonExport{Name: export}
	f.exports[org+"/"+name] = map[string]bool{export: true}
}

// coreAddon adds a core add-on, as the hub leaves one at startup: a
// workspace with a draft Addon.
func (f *fakeKCP) coreAddon(name string) {
	f.core = append(f.core, name)
	f.workspace("", name)
	_ = f.EnsureAddon(context.Background(), "", name, name)
}

// env is an extensions virtual workspace over fakes.
type env struct {
	t   *testing.T
	mgr *Manager
	kcp *fakeKCP
}

func newEnv(t *testing.T) *env {
	t.Helper()
	client := railgridfake.NewSimpleClientset()
	fake := &fakeKCP{
		t:          t,
		client:     client,
		requests:   map[string]map[string]*extensionsv1alpha1.Request{},
		workspaces: map[string]map[string]bool{},
		addons:     map[string]*extensionsv1alpha1.Addon{},
		exports:    map[string]map[string]bool{},
		bindings:   map[string]map[string]string{},
	}
	return &env{t: t, mgr: NewManager(client.TenantsV1alpha1(), fake, fake), kcp: fake}
}

func identityOf(userName string) string { return "railgrid:" + userName + "@example.com" }

// user creates an account kcp authenticates as identityOf(name).
func (e *env) user(name string) {
	e.t.Helper()
	u := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       tenancyv1alpha1.UserSpec{Email: name + "@example.com", Name: name, RBACIdentity: identityOf(name)},
	}
	identity.SetRBACIdentityLabel(u)
	if _, err := e.kcp.client.TenantsV1alpha1().Users().Create(context.Background(), u, metav1.CreateOptions{}); err != nil {
		e.t.Fatalf("creating user %s: %v", name, err)
	}
}

// org creates an organization with one team workspace, "team".
func (e *env) org(name string, mutate ...func(*tenancyv1alpha1.Organization)) {
	e.t.Helper()
	o := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "Org " + name, WorkspaceCreation: tenancyv1alpha1.WorkspaceCreationMembers},
	}
	for _, m := range mutate {
		m(o)
	}
	if _, err := e.kcp.client.TenantsV1alpha1().Organizations().Create(context.Background(), o, metav1.CreateOptions{}); err != nil {
		e.t.Fatalf("creating organization %s: %v", name, err)
	}
	e.kcp.workspace(name, "team")
}

// request asks for an add-on as userName and returns its name.
func (e *env) request(userName, org, displayName string) string {
	e.t.Helper()
	obj, err := e.mgr.requests().Create(as(userName, org), &extensionsv1alpha1.Request{
		Spec: extensionsv1alpha1.RequestSpec{DisplayName: displayName},
	}, nil, nil)
	if err != nil {
		e.t.Fatalf("%s asking for add-on %q: %v", userName, displayName, err)
	}
	return obj.(*extensionsv1alpha1.Request).Name
}

// as is a request by userName at the given scope ("org" or "org:ws").
func as(userName, at string) context.Context {
	ctx := genericapirequest.WithUser(context.Background(), &user.DefaultInfo{Name: identityOf(userName)})
	_, _, ctx = resource.Resolver(PathPrefix)(ctx, framework.NewPathMatch(PathPrefix+"/clusters/"+at+"/apis", "", nil))
	return ctx
}

func remove(ctx context.Context, s *resource.Storage, name string) error {
	_, _, err := s.Delete(ctx, name, nil, &metav1.DeleteOptions{})
	return err
}

// wantCode fails unless err is an API error with the HTTP code (0: no error).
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
