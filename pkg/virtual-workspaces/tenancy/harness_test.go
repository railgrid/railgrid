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

	"github.com/kcp-dev/virtual-workspace-framework/framework"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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

// fakeOps is kcp as the resources see it: organization memberships, the
// workspaces under an organization, and who holds a role binding in each.
type fakeOps struct {
	mu         sync.Mutex
	members    map[string]map[string]string              // org → user → role
	workspaces map[string]map[string]*kcp.ChildWorkspace // org → workspace
	bindings   map[string]map[string]bool                // org/workspace → kcp identity
	// deletedOrgs are the organizations whose own workspace was deleted;
	// deleteOrgErr fails that delete.
	deletedOrgs  []string
	deleteOrgErr error
	// ensureWorkspaceErr fails the creation of a workspace.
	ensureWorkspaceErr error
	// tokens are the workspaces' Tokens, by org/workspace then name.
	tokens map[string]map[string]kcp.WorkspaceToken
}

func newFakeOps() *fakeOps {
	return &fakeOps{
		members:    map[string]map[string]string{},
		workspaces: map[string]map[string]*kcp.ChildWorkspace{},
		bindings:   map[string]map[string]bool{},
	}
}

func (f *fakeOps) EnsureOrgMembership(_ context.Context, org, userName, role string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.members[org] == nil {
		f.members[org] = map[string]string{}
	}
	f.members[org][userName] = role
	return nil
}

func (f *fakeOps) GetOrgMembershipRole(_ context.Context, org, userName string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	role, ok := f.members[org][userName]
	if !ok {
		return "", apierrors.NewNotFound(membershipsResource, userName)
	}
	return role, nil
}

func (f *fakeOps) PatchOrgMembershipRole(_ context.Context, org, userName, role string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.members[org][userName]; !ok {
		return apierrors.NewNotFound(membershipsResource, userName)
	}
	f.members[org][userName] = role
	return nil
}

func (f *fakeOps) DeleteOrgMembership(_ context.Context, org, userName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.members[org], userName)
	return nil
}

func (f *fakeOps) ListOrgMembershipRoles(_ context.Context, org string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]string{}
	for k, v := range f.members[org] {
		out[k] = v
	}
	return out, nil
}

func (f *fakeOps) EnsureChildWorkspace(_ context.Context, org, ws string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ensureWorkspaceErr != nil {
		return f.ensureWorkspaceErr
	}
	if f.workspaces[org] == nil {
		f.workspaces[org] = map[string]*kcp.ChildWorkspace{}
	}
	if f.workspaces[org][ws] == nil {
		f.workspaces[org][ws] = &kcp.ChildWorkspace{Name: ws, UID: types.UID("uid-" + ws), ResourceVersion: "1", Ready: true, ClusterName: "cluster-" + ws}
	}
	return nil
}

func (f *fakeOps) ListChildWorkspaces(_ context.Context, org string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for name := range f.workspaces[org] {
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

func (f *fakeOps) GetChildWorkspace(_ context.Context, org, ws string) (*kcp.ChildWorkspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	found := f.workspaces[org][ws]
	if found == nil {
		return nil, apierrors.NewNotFound(workspacesResource, ws)
	}
	out := *found
	return &out, nil
}

func (f *fakeOps) SetWorkspaceDisplayName(_ context.Context, org, ws, displayName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	found := f.workspaces[org][ws]
	if found == nil {
		return apierrors.NewNotFound(workspacesResource, ws)
	}
	found.DisplayName = displayName
	return nil
}

func (f *fakeOps) DeleteChildWorkspace(_ context.Context, org, ws string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.workspaces[org][ws]
	delete(f.workspaces[org], ws)
	return ok, nil
}

func (f *fakeOps) DeleteOrgWorkspace(_ context.Context, org string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteOrgErr != nil {
		return f.deleteOrgErr
	}
	// kcp takes what is inside with it.
	if _, ok := f.members[org]; ok || f.workspaces[org] != nil {
		f.deletedOrgs = append(f.deletedOrgs, org)
	}
	delete(f.members, org)
	delete(f.workspaces, org)
	return nil
}

func (f *fakeOps) EnsureChildWorkspaceAdmin(_ context.Context, org, ws, rbacIdentity string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bindings[org+"/"+ws] == nil {
		f.bindings[org+"/"+ws] = map[string]bool{}
	}
	f.bindings[org+"/"+ws][rbacIdentity] = true
	return nil
}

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

func (f *fakeOps) RevokeChildWorkspaceAdmin(_ context.Context, org, ws, rbacIdentity string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.bindings[org+"/"+ws], rbacIdentity)
	return nil
}

func (f *fakeOps) bound(org, ws, userName string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bindings[org+"/"+ws][identityOf(userName)]
}

// env is a tenancy virtual workspace over fakes.
type env struct {
	t      *testing.T
	mgr    *Manager
	client *tenancyfake.Clientset
	ops    *fakeOps
}

func newEnv(t *testing.T) *env {
	t.Helper()
	client := tenancyfake.NewSimpleClientset()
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
	// The fake does not generate names.
	generated := 0
	client.PrependReactor("create", "users", func(action clienttesting.Action) (bool, runtime.Object, error) {
		u := action.(clienttesting.CreateAction).GetObject().(*tenancyv1alpha1.User)
		if u.Name == "" {
			generated++
			u.Name = fmt.Sprintf("%s%d", u.GenerateName, generated)
		}
		return false, nil, nil
	})
	ops := newFakeOps()
	return &env{t: t, mgr: NewManager(client.TenantsV1alpha1(), ops), client: client, ops: ops}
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
		ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: map[string]string{"kcp.io/cluster": "root-cluster"}},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "Org " + name, WorkspaceCreation: tenancyv1alpha1.WorkspaceCreationMembers},
	}
	for _, m := range mutate {
		m(o)
	}
	if _, err := e.client.TenantsV1alpha1().Organizations().Create(context.Background(), o, metav1.CreateOptions{}); err != nil {
		e.t.Fatalf("creating organization %s: %v", name, err)
	}
}

// workspace creates a ready workspace in org.
func (e *env) workspace(org, name string) {
	e.t.Helper()
	_ = e.ops.EnsureChildWorkspace(context.Background(), org, name)
	_ = e.ops.SetWorkspaceDisplayName(context.Background(), org, name, "Workspace "+name)
}

// join makes userName a member of org, or of workspace ws of it, the way the
// resources themselves record it.
func (e *env) join(userName, org, ws, role string) {
	e.t.Helper()
	ctx := context.Background()
	entry := tenancyv1alpha1.MembershipIndexEntry{OrgUUID: org, WorkspaceUUID: ws, Role: role, OrgDisplayName: "Org " + org}
	if ws == "" {
		_ = e.ops.EnsureOrgMembership(ctx, org, userName, role)
	} else {
		_ = e.ops.EnsureChildWorkspaceAdmin(ctx, org, ws, identityOf(userName))
	}
	if err := e.mgr.upsertUMIEntry(ctx, userName, entry); err != nil {
		e.t.Fatalf("joining %s to %s/%s: %v", userName, org, ws, err)
	}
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
