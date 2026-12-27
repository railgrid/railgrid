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

package membershipindex

import (
	"context"
	"fmt"
	"sort"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/util/identity"
)

func newTestReconciler(t *testing.T, objs ...client.Object) (*Reconciler, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := tenancyv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objs...).
		WithStatusSubresource(&tenancyv1alpha1.UserMembershipIndex{}).
		Build()
	return &Reconciler{client: c}, c
}

func reconcileUser(t *testing.T, r *Reconciler, name string) ctrl.Result {
	t.Helper()
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name}})
	if err != nil {
		t.Fatalf("reconcile %s: %v", name, err)
	}
	return res
}

// rows returns the index of name as "org/workspace=role (org display name /
// workspace display name)", or nil without one.
func rows(t *testing.T, c client.Client, name string) []string {
	t.Helper()
	var idx tenancyv1alpha1.UserMembershipIndex
	if err := c.Get(context.Background(), types.NamespacedName{Name: name}, &idx); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		t.Fatal(err)
	}
	if int(idx.Status.EntryCount) != len(idx.Spec.Entries) {
		t.Errorf("entryCount %d for %d entries", idx.Status.EntryCount, len(idx.Spec.Entries))
	}
	var out []string
	for _, e := range idx.Spec.Entries {
		out = append(out, fmt.Sprintf("%s/%s=%s (%s/%s)", e.OrgUUID, e.WorkspaceUUID, e.Role, e.OrgDisplayName, e.WorkspaceDisplayName))
	}
	sort.Strings(out)
	return out
}

func user(name string) *tenancyv1alpha1.User {
	return &tenancyv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name)}}
}

func org(name string, mutate ...func(*tenancyv1alpha1.Organization)) *tenancyv1alpha1.Organization {
	o := &tenancyv1alpha1.Organization{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: tenancyv1alpha1.OrganizationSpec{DisplayName: "Org " + name}}
	for _, m := range mutate {
		m(o)
	}
	return o
}

func workspace(orgName, name string, mutate ...func(*tenancyv1alpha1.Workspace)) *tenancyv1alpha1.Workspace {
	ws := &tenancyv1alpha1.Workspace{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: tenancyv1alpha1.WorkspaceSpec{DisplayName: "WS " + name, Organization: orgName}}
	for _, m := range mutate {
		m(ws)
	}
	return ws
}

func membership(orgName, ws, userName, role string) *tenancyv1alpha1.Membership {
	return &tenancyv1alpha1.Membership{
		ObjectMeta: metav1.ObjectMeta{Name: tenancyv1alpha1.MembershipName(orgName, ws, userName), Labels: tenancyv1alpha1.MembershipLabels(orgName, ws, userName)},
		Spec:       tenancyv1alpha1.MembershipSpec{User: userName, Role: role, Organization: orgName, Workspace: ws},
	}
}

func going(o client.Object) {
	now := metav1.Now()
	o.SetDeletionTimestamp(&now)
	o.SetFinalizers([]string{"test/keep"})
}

// The index is what the Memberships say: one row per live Membership, an
// implied member row for an organization reached only through a workspace,
// and nothing for an organization, workspace or membership that is going.
func TestIndexIsProjectedFromMemberships(t *testing.T) {
	r, c := newTestReconciler(t,
		user("bob"),
		org("o1"), org("o2"), org("o3"), org("gone", func(o *tenancyv1alpha1.Organization) { going(o) }),
		workspace("o1", "w1"), workspace("o2", "w2"), workspace("o1", "w3", func(ws *tenancyv1alpha1.Workspace) { going(ws) }),
		workspace("o3", "foreign"),
		membership("o1", "", "bob", "admin"),
		membership("o1", "w1", "bob", "member"),
		membership("o1", "w3", "bob", "member"),
		membership("o2", "w2", "bob", "admin"),
		membership("gone", "", "bob", "admin"),
		membership("missing", "", "bob", "admin"),
		// Names a workspace of another organization.
		membership("o1", "foreign", "bob", "admin"),
		func() client.Object { m := membership("o3", "", "bob", "member"); going(m); return m }(),
		membership("o1", "", "alice", "admin"),
	)
	reconcileUser(t, r, "bob")
	want := []string{
		"o1/=admin (Org o1/)",
		"o1/w1=member (Org o1/WS w1)",
		"o2/=member (Org o2/)",
		"o2/w2=admin (Org o2/WS w2)",
	}
	if got := rows(t, c, "bob"); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("rows:\n got  %v\n want %v", got, want)
	}
	var idx tenancyv1alpha1.UserMembershipIndex
	if err := c.Get(context.Background(), types.NamespacedName{Name: "bob"}, &idx); err != nil {
		t.Fatal(err)
	}
	if refs := idx.OwnerReferences; len(refs) != 1 || refs[0].UID != "uid-bob" {
		t.Errorf("the index is not owned by its user: %+v", refs)
	}

	// Revocation is the absence of a Membership; a rename shows at once.
	var m tenancyv1alpha1.Membership
	if err := c.Get(context.Background(), types.NamespacedName{Name: tenancyv1alpha1.MembershipName("o2", "w2", "bob")}, &m); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(context.Background(), &m); err != nil {
		t.Fatal(err)
	}
	var o tenancyv1alpha1.Organization
	if err := c.Get(context.Background(), types.NamespacedName{Name: "o1"}, &o); err != nil {
		t.Fatal(err)
	}
	o.Spec.DisplayName = "Renamed"
	if err := c.Update(context.Background(), &o); err != nil {
		t.Fatal(err)
	}
	reconcileUser(t, r, "bob")
	want = []string{"o1/=admin (Renamed/)", "o1/w1=member (Renamed/WS w1)"}
	if got := rows(t, c, "bob"); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("rows after the change:\n got  %v\n want %v", got, want)
	}
}

// A hand-edited row no Membership justifies is removed.
func TestIndexDriftIsRepaired(t *testing.T) {
	r, c := newTestReconciler(t,
		user("bob"), org("o1"),
		membership("o1", "", "bob", "member"),
		&tenancyv1alpha1.UserMembershipIndex{
			ObjectMeta: metav1.ObjectMeta{Name: "bob", OwnerReferences: []metav1.OwnerReference{{APIVersion: "tenants.railgrid.ai/v1alpha1", Kind: "User", Name: "bob", UID: "uid-bob"}}},
			Spec: tenancyv1alpha1.UserMembershipIndexSpec{Entries: []tenancyv1alpha1.MembershipIndexEntry{
				{OrgUUID: "o1", Role: "admin"}, {OrgUUID: "o9", Role: "admin"},
			}},
		})
	reconcileUser(t, r, "bob")
	if got := rows(t, c, "bob"); fmt.Sprint(got) != fmt.Sprint([]string{"o1/=member (Org o1/)"}) {
		t.Fatalf("rows: %v", got)
	}
}

// An index left by an earlier User of the same name is replaced, not
// inherited.
func TestIndexOfAnEarlierUserIsReplaced(t *testing.T) {
	r, c := newTestReconciler(t,
		user("bob"), org("o1"),
		&tenancyv1alpha1.UserMembershipIndex{
			ObjectMeta: metav1.ObjectMeta{Name: "bob", UID: "idx-uid", OwnerReferences: []metav1.OwnerReference{{APIVersion: "tenants.railgrid.ai/v1alpha1", Kind: "User", Name: "bob", UID: "uid-old-bob"}}},
			Spec:       tenancyv1alpha1.UserMembershipIndexSpec{Entries: []tenancyv1alpha1.MembershipIndexEntry{{OrgUUID: "o1", Role: "admin"}}},
		})
	reconcileUser(t, r, "bob")
	if err := c.Get(context.Background(), types.NamespacedName{Name: "bob"}, &tenancyv1alpha1.UserMembershipIndex{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the earlier user's index is still there: %v", err)
	}
	reconcileUser(t, r, "bob")
	var idx tenancyv1alpha1.UserMembershipIndex
	if err := c.Get(context.Background(), types.NamespacedName{Name: "bob"}, &idx); err != nil {
		t.Fatal(err)
	}
	if len(idx.Spec.Entries) != 0 || len(idx.OwnerReferences) != 1 || idx.OwnerReferences[0].UID != "uid-bob" {
		t.Errorf("index: %+v", idx)
	}
}

// A User being deleted is not indexed again.
func TestDeletingUserIsNotIndexed(t *testing.T) {
	u := user("bob")
	going(u)
	r, c := newTestReconciler(t, u, org("o1"), membership("o1", "", "bob", "admin"))
	reconcileUser(t, r, "bob")
	if got := rows(t, c, "bob"); got != nil {
		t.Errorf("rows: %v", got)
	}
}

// An invitation creates the pending User it names, once, however many
// invitations name it; a Membership naming a missing User without one
// creates nothing.
func TestInvitationCreatesThePendingUser(t *testing.T) {
	email := "new.person@example.com"
	name := tenancyv1alpha1.InvitedUserName(email)
	invite := func(orgName, ws string) *tenancyv1alpha1.Membership {
		m := membership(orgName, ws, name, "member")
		m.Annotations = map[string]string{tenancyv1alpha1.InviteEmailAnnotation: email}
		return m
	}
	r, c := newTestReconciler(t, org("o1"), org("o2"), invite("o1", ""), invite("o2", ""), membership("o1", "", "nobody", "member"))
	reconcileUser(t, r, name)
	reconcileUser(t, r, name)
	var u tenancyv1alpha1.User
	if err := c.Get(context.Background(), types.NamespacedName{Name: name}, &u); err != nil {
		t.Fatalf("the invited user: %v", err)
	}
	if u.Spec.Email != email || u.Spec.RBACIdentity != "railgrid:"+email || u.Labels[tenancyv1alpha1.InvitedUserLabel] != "true" ||
		u.Labels[identity.LabelRBACIdentity] != identity.RBACIdentityHash("railgrid:"+email) || u.Labels[identity.LabelSubject] != "" {
		t.Errorf("invited user: %+v", u)
	}
	reconcileUser(t, r, "nobody")
	if err := c.Get(context.Background(), types.NamespacedName{Name: "nobody"}, &tenancyv1alpha1.User{}); !apierrors.IsNotFound(err) {
		t.Errorf("a user was made without an invitation: %v", err)
	}

	// Once it exists it is indexed like anyone.
	reconcileUser(t, r, name)
	if got := rows(t, c, name); len(got) != 2 {
		t.Errorf("rows of the invited user: %v", got)
	}
}

// What an organization or workspace change reaches.
func TestMappings(t *testing.T) {
	r, _ := newTestReconciler(t,
		membership("o1", "", "alice", "admin"), membership("o1", "w1", "bob", "member"), membership("o1", "w1", "alice", "member"),
		membership("o2", "", "carol", "admin"))
	names := func(reqs []ctrl.Request) []string {
		var out []string
		for _, req := range reqs {
			out = append(out, req.Name)
		}
		sort.Strings(out)
		return out
	}
	if got := names(r.mapToMembers(tenancyv1alpha1.MembershipOrganizationLabel)(context.Background(), org("o1"))); fmt.Sprint(got) != "[alice bob]" {
		t.Errorf("o1 maps to %v", got)
	}
	if got := names(r.mapToMembers(tenancyv1alpha1.MembershipWorkspaceLabel)(context.Background(), workspace("o1", "w1"))); fmt.Sprint(got) != "[alice bob]" {
		t.Errorf("w1 maps to %v", got)
	}
	if got := names(mapMembershipToUser(context.Background(), membership("o2", "", "carol", "admin"))); fmt.Sprint(got) != "[carol]" {
		t.Errorf("a membership maps to %v", got)
	}
}

func signedIn(name, email string) *tenancyv1alpha1.User {
	u := user(name)
	u.Labels = map[string]string{identity.LabelSubject: "sub-" + name}
	u.Spec = tenancyv1alpha1.UserSpec{Email: email, RBACIdentity: "railgrid:" + email}
	return u
}

func inviteFor(orgName, ws, email string) *tenancyv1alpha1.Membership {
	m := membership(orgName, ws, tenancyv1alpha1.InvitedUserName(email), "member")
	m.Annotations = map[string]string{tenancyv1alpha1.InviteEmailAnnotation: email}
	m.OwnerReferences = []metav1.OwnerReference{{APIVersion: "tenants.railgrid.ai/v1alpha1", Kind: "Organization", Name: orgName, UID: types.UID("uid-" + orgName)}}
	return m
}

// Signed in before the invitation was settled: no second account with their
// identity is made; the invitation becomes their account's membership.
func TestInvitationOfSomeoneWithAnAccountIsTheirs(t *testing.T) {
	email := "late@example.com"
	pending := tenancyv1alpha1.InvitedUserName(email)
	r, c := newTestReconciler(t, org("o1"), signedIn("user-late", "Late@Example.com"), inviteFor("o1", "", email))
	reconcileUser(t, r, pending)
	if err := c.Get(context.Background(), types.NamespacedName{Name: pending}, &tenancyv1alpha1.User{}); !apierrors.IsNotFound(err) {
		t.Fatalf("a pending account was made beside the existing one: %v", err)
	}
	var moved tenancyv1alpha1.Membership
	if err := c.Get(context.Background(), types.NamespacedName{Name: tenancyv1alpha1.MembershipName("o1", "", "user-late")}, &moved); err != nil {
		t.Fatalf("the invitation did not become the account's membership: %v", err)
	}
	if moved.Spec.User != "user-late" || moved.Labels[tenancyv1alpha1.MembershipUserLabel] != "user-late" || len(moved.OwnerReferences) != 1 {
		t.Errorf("moved membership: %+v", moved)
	}
	if err := c.Get(context.Background(), types.NamespacedName{Name: tenancyv1alpha1.MembershipName("o1", "", pending)}, &tenancyv1alpha1.Membership{}); !apierrors.IsNotFound(err) {
		t.Errorf("the invitation is still there: %v", err)
	}
	reconcileUser(t, r, "user-late")
	if got := rows(t, c, "user-late"); len(got) != 1 {
		t.Errorf("rows of the account: %v", got)
	}
}

// An account that appears beside a pending one with its address (a sign-in
// that did not adopt it) takes over its memberships, and the pending account
// goes: never two accounts with one identity.
func TestPendingAccountIsMergedIntoTheAccountWithItsAddress(t *testing.T) {
	email := "twin@example.com"
	pendingName := tenancyv1alpha1.InvitedUserName(email)
	pending := user(pendingName)
	pending.Labels = map[string]string{tenancyv1alpha1.InvitedUserLabel: "true"}
	pending.Spec = tenancyv1alpha1.UserSpec{Email: email, RBACIdentity: "railgrid:" + email}
	r, c := newTestReconciler(t, org("o1"), pending, signedIn("user-twin", email), inviteFor("o1", "", email))

	// The new account's event reaches the pending one too.
	if got := mapUser(context.Background(), signedIn("user-twin", email)); len(got) != 2 || got[1].Name != pendingName {
		t.Fatalf("mapUser: %v", got)
	}
	reconcileUser(t, r, pendingName)
	if err := c.Get(context.Background(), types.NamespacedName{Name: pendingName}, &tenancyv1alpha1.User{}); !apierrors.IsNotFound(err) {
		t.Errorf("the pending account is still there: %v", err)
	}
	if err := c.Get(context.Background(), types.NamespacedName{Name: tenancyv1alpha1.MembershipName("o1", "", "user-twin")}, &tenancyv1alpha1.Membership{}); err != nil {
		t.Errorf("the membership was not handed over: %v", err)
	}

	// A pending account nobody else has the address of stays.
	alone := user(tenancyv1alpha1.InvitedUserName("alone@example.com"))
	alone.Labels = map[string]string{tenancyv1alpha1.InvitedUserLabel: "true"}
	alone.Spec = tenancyv1alpha1.UserSpec{Email: "alone@example.com", RBACIdentity: "railgrid:alone@example.com"}
	r, c = newTestReconciler(t, org("o1"), alone, inviteFor("o1", "", "alone@example.com"))
	reconcileUser(t, r, alone.Name)
	if err := c.Get(context.Background(), types.NamespacedName{Name: alone.Name}, &tenancyv1alpha1.User{}); err != nil {
		t.Errorf("a pending account was removed: %v", err)
	}
}
