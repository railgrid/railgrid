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

package deletion

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
)

type fakeProvisioner struct {
	members   map[string][]string // org → member user names
	children  map[string][]string // org → child workspaces
	orgGone   map[string]bool     // org workspace deleted
	deleteErr error               // returned by DeleteOrgWorkspace
	calls     []string
}

func (f *fakeProvisioner) ListChildWorkspaces(_ context.Context, org string) ([]string, error) {
	return f.children[org], nil
}

func (f *fakeProvisioner) DeleteChildWorkspace(_ context.Context, org, ws string) (bool, error) {
	f.calls = append(f.calls, "child:"+org+"/"+ws)
	return true, nil
}

func (f *fakeProvisioner) ListOrgMemberships(_ context.Context, org string) ([]string, error) {
	return f.members[org], nil
}

func (f *fakeProvisioner) DeleteOrgMemberships(_ context.Context, org string) error {
	f.calls = append(f.calls, "memberships:"+org)
	return nil
}

func (f *fakeProvisioner) DeleteOrgWorkspace(_ context.Context, org string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.calls = append(f.calls, "org:"+org)
	f.orgGone[org] = true
	return nil
}

func newReconciler(t *testing.T, prov *fakeProvisioner, objs ...client.Object) (*Reconciler, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := tenancyv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	return &Reconciler{client: c, provisioner: prov}, c
}

func request(name string) ctrl.Request {
	return ctrl.Request{NamespacedName: types.NamespacedName{Name: name}}
}

func index(user string, entries ...tenancyv1alpha1.MembershipIndexEntry) *tenancyv1alpha1.UserMembershipIndex {
	return &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: user},
		Spec:       tenancyv1alpha1.UserMembershipIndexSpec{Entries: entries},
	}
}

func rowsOf(t *testing.T, c client.Client, user string) []tenancyv1alpha1.MembershipIndexEntry {
	t.Helper()
	var idx tenancyv1alpha1.UserMembershipIndex
	if err := c.Get(context.Background(), types.NamespacedName{Name: user}, &idx); err != nil {
		t.Fatal(err)
	}
	return idx.Spec.Entries
}

// A live object without the finalizer gets it, so a later delete cannot skip
// the cleanup.
func TestLiveObjectsGetTheFinalizer(t *testing.T) {
	org := &tenancyv1alpha1.Organization{ObjectMeta: metav1.ObjectMeta{Name: "org-a"}}
	user := &tenancyv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "alice"}}
	prov := &fakeProvisioner{orgGone: map[string]bool{}}
	r, c := newReconciler(t, prov, org, user)
	ctx := context.Background()

	if _, err := r.reconcileOrganization(ctx, request("org-a")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reconcileUser(ctx, request("alice")); err != nil {
		t.Fatal(err)
	}
	var gotOrg tenancyv1alpha1.Organization
	var gotUser tenancyv1alpha1.User
	if err := c.Get(ctx, types.NamespacedName{Name: "org-a"}, &gotOrg); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Name: "alice"}, &gotUser); err != nil {
		t.Fatal(err)
	}
	if len(gotOrg.Finalizers) != 1 || len(gotUser.Finalizers) != 1 {
		t.Fatalf("finalizers: org %v, user %v", gotOrg.Finalizers, gotUser.Finalizers)
	}
	if len(prov.calls) != 0 {
		t.Fatalf("a live object must not be cleaned up: %v", prov.calls)
	}
}

// Deleting an organization removes its workspaces, memberships and its own
// workspace, strips it from every member's index while leaving their other
// organizations alone, and then lets the object go.
func TestOrganizationCleanup(t *testing.T) {
	org := &tenancyv1alpha1.Organization{ObjectMeta: metav1.ObjectMeta{Name: "org-a", Finalizers: []string{tenancyv1alpha1.CleanupFinalizer}}}
	prov := &fakeProvisioner{
		members:  map[string][]string{"org-a": {"alice", "bob"}},
		children: map[string][]string{"org-a": {"ws-1", "ws-2"}},
		orgGone:  map[string]bool{},
	}
	r, c := newReconciler(t, prov, org,
		index("alice",
			tenancyv1alpha1.MembershipIndexEntry{OrgUUID: "org-a", Role: "admin"},
			tenancyv1alpha1.MembershipIndexEntry{OrgUUID: "org-a", WorkspaceUUID: "ws-1", Role: "admin"},
			tenancyv1alpha1.MembershipIndexEntry{OrgUUID: "org-other", Role: "member"},
		),
		index("bob", tenancyv1alpha1.MembershipIndexEntry{OrgUUID: "org-a", WorkspaceUUID: "ws-2", Role: "member"}),
	)
	ctx := context.Background()
	if err := c.Delete(ctx, org); err != nil {
		t.Fatal(err)
	}

	// A failure late in the cleanup keeps the organization, and the retry
	// finishes the job.
	prov.deleteErr = errors.New("kcp unavailable")
	if _, err := r.reconcileOrganization(ctx, request("org-a")); err == nil {
		t.Fatal("expected the failed workspace delete to be returned")
	}
	if err := c.Get(ctx, types.NamespacedName{Name: "org-a"}, &tenancyv1alpha1.Organization{}); err != nil {
		t.Fatalf("organization released before its cleanup finished: %v", err)
	}
	prov.deleteErr = nil
	if _, err := r.reconcileOrganization(ctx, request("org-a")); err != nil {
		t.Fatal(err)
	}

	if err := c.Get(ctx, types.NamespacedName{Name: "org-a"}, &tenancyv1alpha1.Organization{}); !apierrors.IsNotFound(err) {
		t.Fatalf("organization still exists: %v", err)
	}
	if !prov.orgGone["org-a"] {
		t.Fatalf("organization workspace not deleted: %v", prov.calls)
	}
	if rows := rowsOf(t, c, "alice"); len(rows) != 1 || rows[0].OrgUUID != "org-other" {
		t.Fatalf("alice's rows: %#v", rows)
	}
	if rows := rowsOf(t, c, "bob"); len(rows) != 0 {
		t.Fatalf("bob's rows: %#v", rows)
	}
}

// Deleting a user deletes their personal organization, waits for it to be
// gone, then removes their index and lets the user go.
func TestUserCleanup(t *testing.T) {
	user := &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "alice", Finalizers: []string{tenancyv1alpha1.CleanupFinalizer}},
		Status:     tenancyv1alpha1.UserStatus{PersonalOrg: "personal"},
	}
	personal := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: "personal", Finalizers: []string{tenancyv1alpha1.CleanupFinalizer}},
		Spec:       tenancyv1alpha1.OrganizationSpec{Personal: true},
	}
	prov := &fakeProvisioner{members: map[string][]string{"personal": {"alice"}}, orgGone: map[string]bool{}}
	r, c := newReconciler(t, prov, user, personal, index("alice", tenancyv1alpha1.MembershipIndexEntry{OrgUUID: "personal", Role: "admin", Personal: true}))
	ctx := context.Background()
	if err := c.Delete(ctx, user); err != nil {
		t.Fatal(err)
	}

	// First pass: the personal organization is deleted, the user waits.
	res, err := r.reconcileUser(ctx, request("alice"))
	if err != nil || res.RequeueAfter == 0 {
		t.Fatalf("expected a requeue while the personal organization terminates: %v %v", res, err)
	}
	if err := c.Get(ctx, types.NamespacedName{Name: "alice"}, &tenancyv1alpha1.User{}); err != nil {
		t.Fatalf("user released before its personal organization was gone: %v", err)
	}
	if _, err := r.reconcileOrganization(ctx, request("personal")); err != nil {
		t.Fatal(err)
	}
	// Second pass: nothing left to wait for.
	if _, err := r.reconcileUser(ctx, request("alice")); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, types.NamespacedName{Name: "alice"}, &tenancyv1alpha1.User{}); !apierrors.IsNotFound(err) {
		t.Fatalf("user still exists: %v", err)
	}
	if err := c.Get(ctx, types.NamespacedName{Name: "alice"}, &tenancyv1alpha1.UserMembershipIndex{}); !apierrors.IsNotFound(err) {
		t.Fatalf("membership index still exists: %v", err)
	}
}
