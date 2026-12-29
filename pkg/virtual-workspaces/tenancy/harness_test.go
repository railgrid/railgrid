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

package tenancy

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/apiserver/pkg/registry/rest"
	clienttesting "k8s.io/client-go/testing"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	tenancyfake "github.com/railgrid/railgrid/pkg/client/clientset/versioned/fake"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
	"github.com/railgrid/railgrid/pkg/util/identity"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

const (
	admin  = tenancyv1alpha1.MembershipRoleAdmin
	member = tenancyv1alpha1.MembershipRoleMember
)

// fakeOps is kcp as the resources see it: only the Tokens inside a
// workspace. Organizations, Workspaces and Memberships are stored objects.
type fakeOps struct {
	mu sync.Mutex
	// tokens are the workspaces' Tokens, by org/workspace then name.
	tokens map[string]map[string]kcp.WorkspaceToken
	// directoryAuth optionally overrides AuthorizeWorkspaceDirectory in tests.
	directoryAuth func(ctx context.Context, orgUUID, wsUUID, clusterName string, caller user.Info) (bool, error)
}

func newFakeOps() *fakeOps { return &fakeOps{} }

// Tokens, by org/workspace then name.
func (f *fakeOps) tokenKey(org, ws string) string { return org + "/" + ws }

func (f *fakeOps) CreateWorkspaceToken(_ context.Context, org, ws, name, description, createdBy string) (*kcp.WorkspaceToken, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tokens == nil {
		f.tokens = map[string]map[string]kcp.WorkspaceToken{}
	}
	key := f.tokenKey(org, ws)
	if f.tokens[key] == nil {
		f.tokens[key] = map[string]kcp.WorkspaceToken{}
	}
	if _, exists := f.tokens[key][name]; exists {
		return nil, "", apierrors.NewAlreadyExists(tokensResource, name)
	}
	token := kcp.WorkspaceToken{Name: name, Description: description, CreatedBy: createdBy, UID: types.UID("uid-" + name)}
	f.tokens[key][name] = token
	return &token, "bearer-" + name, nil
}

func (f *fakeOps) GetWorkspaceToken(_ context.Context, org, ws, name string) (*kcp.WorkspaceToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	token, ok := f.tokens[f.tokenKey(org, ws)][name]
	if !ok {
		return nil, apierrors.NewNotFound(tokensResource, name)
	}
	return &token, nil
}

func (f *fakeOps) ListWorkspaceTokens(_ context.Context, org, ws string) ([]kcp.WorkspaceToken, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []kcp.WorkspaceToken
	for _, token := range f.tokens[f.tokenKey(org, ws)] {
		out = append(out, token)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (f *fakeOps) DeleteWorkspaceToken(_ context.Context, org, ws, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.tokens[f.tokenKey(org, ws)], name)
	return nil
}

func (f *fakeOps) AuthorizeWorkspaceDirectory(ctx context.Context, orgUUID, wsUUID, clusterName string, caller user.Info) (bool, error) {
	if f.directoryAuth != nil {
		return f.directoryAuth(ctx, orgUUID, wsUUID, clusterName, caller)
	}
	return false, nil
}

// env is a tenancy virtual workspace over fakes.
type env struct {
	t      *testing.T
	mgr    *Manager
	client *tenancyfake.Clientset
	ops    *fakeOps
	// noProjection stops the emulated index projection: the hub's
	// controllers are not keeping up.
	noProjection bool
}

// project writes user's index from their Memberships, on the tracker, as the
// membership index controller would: a row per Membership, and a member row
// for an organization reached only through one of its workspaces.
func (e *env) project(user string) error {
	tracker := e.client.Tracker()
	list, err := tracker.List(tenancyv1alpha1.SchemeGroupVersion.WithResource("memberships"), tenancyv1alpha1.SchemeGroupVersion.WithKind("Membership"), "")
	if err != nil {
		return err
	}
	var entries []tenancyv1alpha1.MembershipIndexEntry
	orgRow, implied := map[string]bool{}, map[string]bool{}
	for _, m := range list.(*tenancyv1alpha1.MembershipList).Items {
		if m.Spec.User != user {
			continue
		}
		entries = append(entries, tenancyv1alpha1.MembershipIndexEntry{OrgUUID: m.Spec.Organization, WorkspaceUUID: m.Spec.Workspace, Role: m.Spec.Role, OrgDisplayName: "Org " + m.Spec.Organization})
		if m.Spec.Workspace == "" {
			orgRow[m.Spec.Organization] = true
		} else {
			implied[m.Spec.Organization] = true
		}
	}
	for org := range implied {
		if !orgRow[org] {
			entries = append(entries, tenancyv1alpha1.MembershipIndexEntry{OrgUUID: org, Role: tenancyv1alpha1.MembershipRoleMember, OrgDisplayName: "Org " + org})
		}
	}
	gvr := tenancyv1alpha1.SchemeGroupVersion.WithResource("usermembershipindices")
	idx := &tenancyv1alpha1.UserMembershipIndex{ObjectMeta: metav1.ObjectMeta{Name: user}, Spec: tenancyv1alpha1.UserMembershipIndexSpec{Entries: entries}}
	if _, err := tracker.Get(gvr, "", user); apierrors.IsNotFound(err) {
		return tracker.Create(gvr, idx, "")
	}
	return tracker.Update(gvr, idx, "")
}

func newEnv(t *testing.T) *env {
	t.Helper()
	client := tenancyfake.NewSimpleClientset()
	e := &env{t: t}
	// The bootstrap controller is not running here: an organization is
	// created with the access it would have set up already in place.
	client.PrependReactor("create", "organizations", func(action clienttesting.Action) (bool, runtime.Object, error) {
		org := action.(clienttesting.CreateAction).GetObject().(*tenancyv1alpha1.Organization)
		org.Status.Conditions = []metav1.Condition{
			{Type: tenancyv1alpha1.OrganizationConditionMembershipReady, Status: metav1.ConditionTrue},
			{Type: tenancyv1alpha1.OrganizationConditionIndexSynced, Status: metav1.ConditionTrue},
		}
		return false, nil, nil
	})
	// The membership index projection, as far as these tests look at it:
	// every Membership write is applied, then the member's index is made
	// from their Memberships again. It works on the object tracker, never
	// through the client it is a reactor of.
	gvr := tenancyv1alpha1.SchemeGroupVersion.WithResource("memberships")
	tracker := client.Tracker()
	client.PrependReactor("*", "memberships", func(action clienttesting.Action) (bool, runtime.Object, error) {
		var users []string
		var out runtime.Object
		switch action.GetVerb() {
		case "create":
			a := action.(clienttesting.CreateAction)
			m := a.GetObject().(*tenancyv1alpha1.Membership)
			if err := tracker.Create(gvr, m, ""); err != nil {
				return true, nil, err
			}
			users, out = []string{m.Spec.User}, m
		case "update":
			a := action.(clienttesting.UpdateAction)
			m := a.GetObject().(*tenancyv1alpha1.Membership)
			if err := tracker.Update(gvr, m, ""); err != nil {
				return true, nil, err
			}
			users, out = []string{m.Spec.User}, m
		case "delete":
			a := action.(clienttesting.DeleteAction)
			obj, err := tracker.Get(gvr, "", a.GetName())
			if err != nil {
				return true, nil, err
			}
			if err := tracker.Delete(gvr, "", a.GetName()); err != nil {
				return true, nil, err
			}
			users = []string{obj.(*tenancyv1alpha1.Membership).Spec.User}
		case "delete-collection":
			selector := action.(clienttesting.DeleteCollectionAction).GetListRestrictions().Labels
			list, err := tracker.List(gvr, tenancyv1alpha1.SchemeGroupVersion.WithKind("Membership"), "")
			if err != nil {
				return true, nil, err
			}
			for _, m := range list.(*tenancyv1alpha1.MembershipList).Items {
				if selector.Matches(labels.Set(m.Labels)) {
					if err := tracker.Delete(gvr, "", m.Name); err != nil {
						return true, nil, err
					}
					users = append(users, m.Spec.User)
				}
			}
		default:
			return false, nil, nil
		}
		for _, user := range users {
			if e.noProjection {
				break
			}
			if err := e.project(user); err != nil {
				return true, nil, err
			}
		}
		return true, out, nil
	})
	ops := newFakeOps()
	mgr := NewManager(client.TenantsV1alpha1(), ops)
	// No controllers run here: a call waiting for them gives up at once.
	mgr.awaitBudget = time.Millisecond
	e.mgr, e.client, e.ops = mgr, client, ops
	return e
}

// fakePlans is metering as the organization cap sees it: installed or not,
// and the plan of each organization it knows.
type fakePlans struct {
	installed bool
	err       error
	plans     map[string]string
}

func (f *fakePlans) Installed(context.Context) (bool, error) { return f.installed, f.err }

func (f *fakePlans) OrganizationPlan(_ context.Context, org string) (string, error) {
	return f.plans[org], f.err
}

func identityOf(userName string) string { return "railgrid:" + userName + "@example.com" }

// user creates an account kcp authenticates as identityOf(name).
func (e *env) user(name string, mutate ...func(*tenancyv1alpha1.User)) {
	e.t.Helper()
	u := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name), ResourceVersion: "1"},
		Spec:       tenancyv1alpha1.UserSpec{Email: name + "@example.com", Name: name, RBACIdentity: identityOf(name)},
	}
	for _, m := range mutate {
		m(u)
	}
	identity.SetRBACIdentityLabel(u)
	if _, err := e.client.TenantsV1alpha1().Users().Create(context.Background(), u, metav1.CreateOptions{}); err != nil {
		e.t.Fatalf("creating user %s: %v", name, err)
	}
}

// org creates an organization that finished bootstrapping.
func (e *env) org(name string, mutate ...func(*tenancyv1alpha1.Organization)) {
	e.t.Helper()
	o := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name), Annotations: map[string]string{"kcp.io/cluster": "root-cluster"}},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "Org " + name, WorkspaceCreation: tenancyv1alpha1.WorkspaceCreationMembers},
	}
	for _, m := range mutate {
		m(o)
	}
	if _, err := e.client.TenantsV1alpha1().Organizations().Create(context.Background(), o, metav1.CreateOptions{}); err != nil {
		e.t.Fatalf("creating organization %s: %v", name, err)
	}
}

// workspace stores a Ready workspace of org, as the workspace controller
// leaves it.
func (e *env) workspace(org, name string, mutate ...func(*tenancyv1alpha1.Workspace)) {
	e.t.Helper()
	ws := &tenancyv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			UID:             types.UID("uid-" + name),
			ResourceVersion: "1",
			Labels:          map[string]string{tenancyv1alpha1.MembershipOrganizationLabel: org},
			OwnerReferences: []metav1.OwnerReference{{Kind: "Organization", Name: org, UID: types.UID("uid-" + org)}},
		},
		Spec:   tenancyv1alpha1.WorkspaceSpec{DisplayName: "Workspace " + name, Type: tenancyv1alpha1.WorkspaceTypeTeam, Organization: org},
		Status: tenancyv1alpha1.WorkspaceStatus{Phase: tenancyv1alpha1.WorkspacePhaseReady, ClusterName: "cluster-" + name},
	}
	for _, m := range mutate {
		m(ws)
	}
	if _, err := e.client.TenantsV1alpha1().Workspaces().Create(context.Background(), ws, metav1.CreateOptions{}); err != nil {
		e.t.Fatalf("creating workspace %s: %v", name, err)
	}
}

// join makes userName a member of org, or of workspace ws of it: the stored
// Membership, which the emulated projection indexes.
func (e *env) join(userName, org, ws, role string) {
	e.t.Helper()
	ctx := context.Background()
	m := &tenancyv1alpha1.Membership{
		ObjectMeta: metav1.ObjectMeta{Name: tenancyv1alpha1.MembershipName(org, ws, userName), Labels: tenancyv1alpha1.MembershipLabels(org, ws, userName)},
		Spec:       tenancyv1alpha1.MembershipSpec{User: userName, Role: role, Organization: org, Workspace: ws, Scope: tenancyv1alpha1.MembershipScopeOrg},
	}
	if ws != "" {
		m.Spec.Scope = tenancyv1alpha1.MembershipScopeWorkspace
	}
	memberships := e.client.TenantsV1alpha1().Memberships()
	_, err := memberships.Create(ctx, m, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		_, err = memberships.Update(ctx, m, metav1.UpdateOptions{})
	}
	if err != nil {
		e.t.Fatalf("joining %s to %s/%s: %v", userName, org, ws, err)
	}
}

// indexRow adds a row to userName's index, as the projection would.
func (e *env) indexRow(userName string, row tenancyv1alpha1.MembershipIndexEntry) {
	e.t.Helper()
	indices := e.client.TenantsV1alpha1().UserMembershipIndices()
	idx, err := indices.Get(context.Background(), userName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = indices.Create(context.Background(), &tenancyv1alpha1.UserMembershipIndex{
			ObjectMeta: metav1.ObjectMeta{Name: userName},
			Spec:       tenancyv1alpha1.UserMembershipIndexSpec{Entries: []tenancyv1alpha1.MembershipIndexEntry{row}},
		}, metav1.CreateOptions{})
	} else if err == nil {
		kept := idx.Spec.Entries[:0]
		for _, e := range idx.Spec.Entries {
			if e.OrgUUID != row.OrgUUID || e.WorkspaceUUID != row.WorkspaceUUID {
				kept = append(kept, e)
			}
		}
		idx.Spec.Entries = append(kept, row)
		_, err = indices.Update(context.Background(), idx, metav1.UpdateOptions{})
	}
	if err != nil {
		e.t.Fatalf("indexing %s: %v", userName, err)
	}
}

// memberships returns the stored Memberships as "org/workspace/user=role".
func (e *env) memberships() []string {
	e.t.Helper()
	list, err := e.client.TenantsV1alpha1().Memberships().List(context.Background(), metav1.ListOptions{})
	if err != nil {
		e.t.Fatalf("listing memberships: %v", err)
	}
	var out []string
	for _, m := range list.Items {
		if m.Name != tenancyv1alpha1.MembershipName(m.Spec.Organization, m.Spec.Workspace, m.Spec.User) {
			e.t.Errorf("membership %s is not named after what it says", m.Name)
		}
		out = append(out, m.Spec.Organization+"/"+m.Spec.Workspace+"/"+m.Spec.User+"="+m.Spec.Role)
	}
	sort.Strings(out)
	return out
}

// rows returns userName's index rows as "org/workspace=role".
func (e *env) rows(userName string) []string {
	e.t.Helper()
	idx, err := e.client.TenantsV1alpha1().UserMembershipIndices().Get(context.Background(), userName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		e.t.Fatalf("reading index of %s: %v", userName, err)
	}
	var out []string
	for _, r := range idx.Spec.Entries {
		out = append(out, r.OrgUUID+"/"+r.WorkspaceUUID+"="+r.Role)
	}
	sort.Strings(out)
	return out
}

// as is a request by userName at the given scope ("", "org" or "org:ws").
func as(userName string, at ...string) context.Context {
	ctx := genericapirequest.WithUser(context.Background(), &user.DefaultInfo{Name: identityOf(userName)})
	path := PathPrefix + "/apis"
	if len(at) > 0 && at[0] != "" {
		path = PathPrefix + "/clusters/" + at[0] + "/apis"
	}
	_, _, ctx = resource.Resolver(PathPrefix)(ctx, framework.NewPathMatch(path, "", nil))
	return ctx
}

// change is an update that applies mutate to the served object, as a patch
// would.
func change[T runtime.Object](mutate func(T)) rest.UpdatedObjectInfo {
	return rest.DefaultUpdatedObjectInfo(nil, func(_ context.Context, _, current runtime.Object) (runtime.Object, error) {
		out := current.DeepCopyObject().(T)
		mutate(out)
		return out, nil
	})
}

func update[T runtime.Object](ctx context.Context, s *resource.Storage, name string, mutate func(T)) (T, error) {
	obj, _, err := s.Update(ctx, name, change(mutate), nil, nil, false, &metav1.UpdateOptions{})
	out, _ := obj.(T)
	return out, err
}

func remove(ctx context.Context, s *resource.Storage, name string) error {
	_, _, err := s.Delete(ctx, name, nil, &metav1.DeleteOptions{})
	return err
}

// wantCode fails unless err is an API error with the HTTP code (0: no error).
func wantCode(t *testing.T, err error, code int32) {
	t.Helper()
	if code == 0 || code == http.StatusOK {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return
	}
	if err == nil {
		t.Fatalf("got no error, want %d", code)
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
