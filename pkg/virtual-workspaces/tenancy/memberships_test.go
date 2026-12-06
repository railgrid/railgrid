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
	"net/http"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

func newMembership(who, role string, annotations ...string) *tenancyv1alpha1.Membership {
	m := &tenancyv1alpha1.Membership{Spec: tenancyv1alpha1.MembershipSpec{User: who, Role: role}}
	if len(annotations) == 2 {
		m.Annotations = map[string]string{annotations[0]: annotations[1]}
	}
	return m
}

func memberNames(t *testing.T, s *resource.Storage, userName, at string) []string {
	t.Helper()
	list, err := s.List(as(userName, at), nil)
	wantCode(t, err, 0)
	var out []string
	for _, m := range list.(*tenancyv1alpha1.MembershipList).Items {
		out = append(out, m.Name+"="+m.Spec.Role)
	}
	return out
}

// membershipEnv: alice admins o1, bob is a member of it and of w1, carol is
// in another organization, dave has no memberships.
func membershipEnv(t *testing.T) (*env, *resource.Storage) {
	e := newEnv(t)
	for _, u := range []string{"alice", "bob", "carol", "dave"} {
		e.user(u)
	}
	e.org("o1")
	e.org("o2")
	e.workspace("o1", "w1")
	e.workspace("o1", "w2")
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "", member)
	e.join("bob", "o1", "w1", member)
	e.join("carol", "o2", "", admin)
	return e, e.mgr.memberships()
}

func TestMembershipsSeenByMembers(t *testing.T) {
	e, ms := membershipEnv(t)

	equal(t, "organization, by a member", memberNames(t, ms, "bob", "o1"), []string{"alice=admin", "bob=member"})
	equal(t, "workspace, by a member", memberNames(t, ms, "bob", "o1:w1"), []string{"bob=member"})
	// An organization admin is admin in every workspace, row or not.
	equal(t, "workspace, by the organization admin", memberNames(t, ms, "alice", "o1:w2"), nil)

	_, err := ms.List(as("carol", "o1"), nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = ms.List(as("bob", "o1:w2"), nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = ms.List(as("bob"), nil)
	wantCode(t, err, http.StatusBadRequest)

	obj, err := ms.Get(as("bob", "o1"), "alice", nil)
	wantCode(t, err, 0)
	got := obj.(*tenancyv1alpha1.Membership)
	if got.Spec.Scope != tenancyv1alpha1.MembershipScopeOrg || got.Status.Email != "alice@example.com" || got.Status.RBACIdentity != identityOf("alice") {
		t.Errorf("served membership: %+v", got)
	}
	// A patch is refused for an object without these.
	if got.UID == "" || got.ResourceVersion == "" {
		t.Errorf("no UID or resourceVersion: %+v", got.ObjectMeta)
	}
	_, err = ms.Get(as("bob", "o1"), "dave", nil)
	wantCode(t, err, http.StatusNotFound)

	// Someone in one of the organization's workspaces only is a member of
	// the organization.
	e.join("dave", "o1", "w2", member)
	equal(t, "organization, with a workspace-only member", memberNames(t, ms, "alice", "o1"), []string{"alice=admin", "bob=member", "dave=member"})
}

func TestAddOrganizationMember(t *testing.T) {
	e, ms := membershipEnv(t)

	_, err := ms.Create(as("bob", "o1"), newMembership("dave", member), nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = ms.Create(as("carol", "o1"), newMembership("dave", member), nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = ms.Create(as("alice", "o1"), newMembership("dave", "owner"), nil, nil)
	wantCode(t, err, http.StatusBadRequest)
	_, err = ms.Create(as("alice", "o1"), newMembership("", member), nil, nil)
	wantCode(t, err, http.StatusBadRequest)
	_, err = ms.Create(as("alice", "o1"), newMembership("nobody@example.com", member), nil, nil)
	wantCode(t, err, http.StatusNotFound)

	// By email; the membership is named after the account. It is the one
	// object written, owned by the organization.
	obj, err := ms.Create(as("alice", "o1"), newMembership("Dave@Example.com", member), nil, nil)
	wantCode(t, err, 0)
	if got := obj.(*tenancyv1alpha1.Membership); got.Name != "dave" || got.Spec.Role != member {
		t.Errorf("served: %+v", got)
	}
	equal(t, "stored memberships", e.memberships(), []string{"o1//alice=admin", "o1//bob=member", "o1//dave=member", "o1/w1/bob=member", "o2//carol=admin"})
	stored, err := e.client.TenantsV1alpha1().Memberships().Get(t.Context(), tenancyv1alpha1.MembershipName("o1", "", "dave"), metav1.GetOptions{})
	wantCode(t, err, 0)
	if refs := stored.OwnerReferences; len(refs) != 1 || refs[0].Kind != "Organization" || refs[0].UID != "uid-o1" {
		t.Errorf("owner: %+v", refs)
	}
	if stored.Labels[tenancyv1alpha1.MembershipUserLabel] != "dave" || stored.Labels[tenancyv1alpha1.MembershipOrganizationLabel] != "o1" {
		t.Errorf("labels: %v", stored.Labels)
	}
	equal(t, "dave's rows, once projected", e.rows("dave"), []string{"o1/=member"})

	// Adding a member again changes nothing, whatever role is asked for.
	obj, err = ms.Create(as("alice", "o1"), newMembership("dave", admin), nil, nil)
	wantCode(t, err, 0)
	if got := obj.(*tenancyv1alpha1.Membership); got.Spec.Role != member {
		t.Errorf("re-adding changed the role to %s", got.Spec.Role)
	}

	// Not into an organization being deleted.
	org, err := e.client.TenantsV1alpha1().Organizations().Get(t.Context(), "o2", metav1.GetOptions{})
	wantCode(t, err, 0)
	now := metav1.Now()
	org.DeletionTimestamp = &now
	_, err = e.client.TenantsV1alpha1().Organizations().Update(t.Context(), org, metav1.UpdateOptions{})
	wantCode(t, err, 0)
	_, err = ms.Create(as("carol", "o2"), newMembership("dave", member), nil, nil)
	wantCode(t, err, http.StatusNotFound)
}

// An invitation is the Membership alone: it names the pending account the
// hub creates from it, so nothing is left behind when the write fails and
// two invitations of one address name one account.
func TestInviteByEmail(t *testing.T) {
	e, ms := membershipEnv(t)
	invite := []string{tenancyv1alpha1.InviteAnnotation, "true"}

	_, err := ms.Create(as("alice", "o1"), newMembership("not-an-email", member, invite...), nil, nil)
	wantCode(t, err, http.StatusBadRequest)

	obj, err := ms.Create(as("alice", "o1"), newMembership("New.Person@Example.com", member, invite...), nil, nil)
	wantCode(t, err, 0)
	got := obj.(*tenancyv1alpha1.Membership)
	if want := tenancyv1alpha1.InvitedUserName("new.person@example.com"); got.Name != want || got.Status.Email != "new.person@example.com" {
		t.Errorf("served invitation: %s %+v, want named %s", got.Name, got.Status, want)
	}
	users, err := e.client.TenantsV1alpha1().Users().List(t.Context(), metav1.ListOptions{})
	wantCode(t, err, 0)
	if len(users.Items) != 4 {
		t.Errorf("the invitation created an account in the request: %d users", len(users.Items))
	}
	stored, err := e.client.TenantsV1alpha1().Memberships().Get(t.Context(), tenancyv1alpha1.MembershipName("o1", "", got.Name), metav1.GetOptions{})
	wantCode(t, err, 0)
	if stored.Annotations[tenancyv1alpha1.InviteEmailAnnotation] != "new.person@example.com" {
		t.Errorf("the invitation does not carry the address: %v", stored.Annotations)
	}
	// Invited again, in a workspace, under the same name.
	obj, err = ms.Create(as("alice", "o1:w2"), newMembership("new.person@example.com", member, invite...), nil, nil)
	wantCode(t, err, 0)
	if obj.(*tenancyv1alpha1.Membership).Name != got.Name {
		t.Errorf("a second invitation of one address named %s, want %s", obj.(*tenancyv1alpha1.Membership).Name, got.Name)
	}
	// Listed with the address while the account does not exist yet.
	equal(t, "members with an invitation", memberNames(t, ms, "alice", "o1"), []string{"alice=admin", "bob=member", got.Name + "=member"})

	// Inviting someone who has an account adds that account.
	obj, err = ms.Create(as("alice", "o1"), newMembership("dave@example.com", member, invite...), nil, nil)
	wantCode(t, err, 0)
	if obj.(*tenancyv1alpha1.Membership).Name != "dave" {
		t.Errorf("invite of an existing account made %s", obj.(*tenancyv1alpha1.Membership).Name)
	}
}

func TestAddWorkspaceMember(t *testing.T) {
	e, ms := membershipEnv(t)
	e.join("bob", "o1", "w2", admin)

	// A workspace member cannot add; a workspace admin can, organization
	// admin or not.
	_, err := ms.Create(as("bob", "o1:w1"), newMembership("dave", member), nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = ms.Create(as("bob", "o1:missing"), newMembership("dave", member), nil, nil)
	wantCode(t, err, http.StatusForbidden)
	obj, err := ms.Create(as("bob", "o1:w2"), newMembership("dave", admin), nil, nil)
	wantCode(t, err, 0)
	if got := obj.(*tenancyv1alpha1.Membership); got.Spec.Scope != tenancyv1alpha1.MembershipScopeWorkspace || got.Spec.Role != admin {
		t.Errorf("served: %+v", got.Spec)
	}
	// One Membership, owned by the workspace; being in the organization
	// follows from it.
	stored, err := e.client.TenantsV1alpha1().Memberships().Get(t.Context(), tenancyv1alpha1.MembershipName("o1", "w2", "dave"), metav1.GetOptions{})
	wantCode(t, err, 0)
	if refs := stored.OwnerReferences; len(refs) != 1 || refs[0].Kind != "Workspace" || refs[0].UID != "uid-w2" {
		t.Errorf("owner: %+v", refs)
	}
	if stored.Labels[tenancyv1alpha1.MembershipWorkspaceLabel] != "w2" {
		t.Errorf("labels: %v", stored.Labels)
	}
	if _, err := e.client.TenantsV1alpha1().Memberships().Get(t.Context(), tenancyv1alpha1.MembershipName("o1", "", "dave"), metav1.GetOptions{}); err == nil {
		t.Error("adding to a workspace wrote an organization membership too")
	}

	_, err = ms.Create(as("alice", "o1:missing"), newMembership("dave", member), nil, nil)
	wantCode(t, err, http.StatusNotFound)
	// A workspace of another organization is not one of this one's.
	e.workspace("o2", "w3")
	_, err = ms.Create(as("alice", "o1:w3"), newMembership("dave", member), nil, nil)
	wantCode(t, err, http.StatusNotFound)
}

func TestChangeRole(t *testing.T) {
	e, ms := membershipEnv(t)
	to := func(role string) func(*tenancyv1alpha1.Membership) {
		return func(m *tenancyv1alpha1.Membership) { m.Spec.Role = role }
	}

	_, err := update(as("bob", "o1"), ms, "alice", to(member))
	wantCode(t, err, http.StatusForbidden)
	_, err = update(as("alice", "o1"), ms, "bob", to("owner"))
	wantCode(t, err, http.StatusBadRequest)
	_, err = update(as("alice", "o1"), ms, "dave", to(admin))
	wantCode(t, err, http.StatusNotFound)

	got, err := update(as("alice", "o1"), ms, "bob", to(admin))
	wantCode(t, err, 0)
	if got.Spec.Role != admin || got.Status.Email != "bob@example.com" {
		t.Errorf("served: %+v", got)
	}
	equal(t, "stored after the promotion", e.memberships(), []string{"o1//alice=admin", "o1//bob=admin", "o1/w1/bob=member", "o2//carol=admin"})

	// A workspace role is that workspace's Membership.
	_, err = update(as("alice", "o1:w1"), ms, "bob", to(admin))
	wantCode(t, err, 0)
	equal(t, "stored after the workspace change", e.memberships(), []string{"o1//alice=admin", "o1//bob=admin", "o1/w1/bob=admin", "o2//carol=admin"})

	// A member through a workspace only becomes one in their own right.
	e.join("dave", "o1", "w2", member)
	_, err = update(as("alice", "o1"), ms, "dave", to(admin))
	wantCode(t, err, 0)
	stored, err := e.client.TenantsV1alpha1().Memberships().Get(t.Context(), tenancyv1alpha1.MembershipName("o1", "", "dave"), metav1.GetOptions{})
	wantCode(t, err, 0)
	if stored.Spec.Role != admin || len(stored.OwnerReferences) != 1 || stored.OwnerReferences[0].UID != "uid-o1" {
		t.Errorf("dave's organization membership: %+v", stored)
	}
}

func TestRemoveMember(t *testing.T) {
	e, ms := membershipEnv(t)
	e.join("bob", "o1", "w2", member)
	e.join("bob", "o2", "", member)
	e.join("dave", "o1", "", member)

	wantCode(t, remove(as("bob", "o1"), ms, "dave"), http.StatusForbidden)
	// Leaving takes being a member.
	wantCode(t, remove(as("carol", "o1"), ms, "carol"), http.StatusForbidden)

	// Out of one workspace.
	wantCode(t, remove(as("alice", "o1:w2"), ms, "bob"), 0)
	equal(t, "stored after the workspace removal", e.memberships(), []string{"o1//alice=admin", "o1//bob=member", "o1//dave=member", "o1/w1/bob=member", "o2//bob=member", "o2//carol=admin"})

	// Out of the organization: out of its workspaces too, and nowhere else.
	wantCode(t, remove(as("alice", "o1"), ms, "bob"), 0)
	equal(t, "stored after the organization removal", e.memberships(), []string{"o1//alice=admin", "o1//dave=member", "o2//bob=member", "o2//carol=admin"})

	// Anyone may leave.
	wantCode(t, remove(as("dave", "o1"), ms, "dave"), 0)
	equal(t, "stored after dave left", e.memberships(), []string{"o1//alice=admin", "o2//bob=member", "o2//carol=admin"})
}

// A change the hub has not applied by the time the call gives up is
// answered as such: recorded, still being applied, not a success.
func TestMembershipChangeTimesOutHonestly(t *testing.T) {
	e, ms := membershipEnv(t)
	e.noProjection = true
	wantCode(t, remove(as("alice", "o1"), ms, "bob"), http.StatusGatewayTimeout)
	_, err := update(as("alice", "o1"), ms, "alice", func(m *tenancyv1alpha1.Membership) { m.Spec.Role = member })
	wantCode(t, err, http.StatusGatewayTimeout)
	_, err = ms.Create(as("alice", "o1"), newMembership("dave", member), nil, nil)
	wantCode(t, err, http.StatusGatewayTimeout)
	// The writes themselves are done.
	equal(t, "stored", e.memberships(), []string{"o1//alice=member", "o1//dave=member", "o2//carol=admin"})
}
