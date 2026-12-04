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
	_, ms := membershipEnv(t)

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

	// By email; the membership is named after the account.
	obj, err := ms.Create(as("alice", "o1"), newMembership("Dave@Example.com", member), nil, nil)
	wantCode(t, err, 0)
	if got := obj.(*tenancyv1alpha1.Membership); got.Name != "dave" || got.Spec.Role != member {
		t.Errorf("served: %+v", got)
	}
	equal(t, "dave's rows", e.rows("dave"), []string{"o1/=member"})
	if e.ops.bound("o1", "w1", "dave") {
		t.Error("an organization member was bound in a workspace they were not added to")
	}

	// Adding a member again changes nothing, whatever role is asked for.
	obj, err = ms.Create(as("alice", "o1"), newMembership("dave", admin), nil, nil)
	wantCode(t, err, 0)
	if got := obj.(*tenancyv1alpha1.Membership); got.Spec.Role != member {
		t.Errorf("re-adding changed the role to %s", got.Spec.Role)
	}

	// A new organization admin can enter every workspace of it.
	_, err = ms.Create(as("alice", "o1"), newMembership("carol", admin), nil, nil)
	wantCode(t, err, 0)
	if !e.ops.bound("o1", "w1", "carol") || !e.ops.bound("o1", "w2", "carol") {
		t.Error("the new organization admin is not bound in its workspaces")
	}
}

func TestInviteByEmail(t *testing.T) {
	e, ms := membershipEnv(t)
	invite := []string{tenancyv1alpha1.InviteAnnotation, "true"}

	_, err := ms.Create(as("alice", "o1"), newMembership("not-an-email", member, invite...), nil, nil)
	wantCode(t, err, http.StatusBadRequest)

	obj, err := ms.Create(as("alice", "o1"), newMembership("New.Person@Example.com", member, invite...), nil, nil)
	wantCode(t, err, 0)
	got := obj.(*tenancyv1alpha1.Membership)
	invited, err := e.client.TenantsV1alpha1().Users().Get(t.Context(), got.Name, metav1.GetOptions{})
	wantCode(t, err, 0)
	if invited.Spec.Email != "new.person@example.com" || invited.Spec.RBACIdentity != "railgrid:new.person@example.com" {
		t.Errorf("invited account: %+v", invited.Spec)
	}
	equal(t, "the invited account's rows", e.rows(got.Name), []string{"o1/=member"})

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
	// Someone new to the organization joins it as a member, so the
	// workspace shows up for them.
	equal(t, "dave's rows", e.rows("dave"), []string{"o1/=member", "o1/w2=admin"})
	if !e.ops.bound("o1", "w2", "dave") || e.ops.bound("o1", "w1", "dave") {
		t.Error("dave should be bound in w2 and only there")
	}

	_, err = ms.Create(as("alice", "o1:missing"), newMembership("dave", member), nil, nil)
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

	// Promoted: bound in every workspace.
	got, err := update(as("alice", "o1"), ms, "bob", to(admin))
	wantCode(t, err, 0)
	if got.Spec.Role != admin || got.Status.Email != "bob@example.com" {
		t.Errorf("served: %+v", got)
	}
	equal(t, "bob's rows", e.rows("bob"), []string{"o1/=admin", "o1/w1=member"})
	if !e.ops.bound("o1", "w1", "bob") || !e.ops.bound("o1", "w2", "bob") {
		t.Error("the promoted admin is not bound in every workspace")
	}

	// Demoted: bound only where a workspace membership remains.
	_, err = update(as("alice", "o1"), ms, "bob", to(member))
	wantCode(t, err, 0)
	equal(t, "bob's rows", e.rows("bob"), []string{"o1/=member", "o1/w1=member"})
	if !e.ops.bound("o1", "w1", "bob") || e.ops.bound("o1", "w2", "bob") {
		t.Error("the demoted admin should keep w1 and lose w2")
	}

	// A workspace role is the hub's own distinction.
	_, err = update(as("alice", "o1:w1"), ms, "bob", to(admin))
	wantCode(t, err, 0)
	equal(t, "bob's rows", e.rows("bob"), []string{"o1/=member", "o1/w1=admin"})
	if role, _ := e.ops.GetOrgMembershipRole(t.Context(), "o1", "bob"); role != member {
		t.Errorf("a workspace role change reached the organization membership: %s", role)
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
	equal(t, "bob's rows", e.rows("bob"), []string{"o1/=member", "o1/w1=member", "o2/=member"})
	if e.ops.bound("o1", "w2", "bob") || !e.ops.bound("o1", "w1", "bob") {
		t.Error("bob should have lost w2 and kept w1")
	}

	// Out of the organization: out of its workspaces too, and nowhere else.
	wantCode(t, remove(as("alice", "o1"), ms, "bob"), 0)
	equal(t, "bob's rows", e.rows("bob"), []string{"o2/=member"})
	if e.ops.bound("o1", "w1", "bob") {
		t.Error("bob is still bound in a workspace of the organization he was removed from")
	}
	if _, err := e.ops.GetOrgMembershipRole(t.Context(), "o1", "bob"); err == nil {
		t.Error("bob's organization membership is still there")
	}

	// Anyone may leave.
	wantCode(t, remove(as("dave", "o1"), ms, "dave"), 0)
	equal(t, "dave's rows", e.rows("dave"), nil)
}

// An organization admin who leaves one workspace's member list still
// administers it.
func TestOrganizationAdminKeepsWorkspaceAccess(t *testing.T) {
	e, ms := membershipEnv(t)
	e.join("alice", "o1", "w1", member)

	wantCode(t, remove(as("alice", "o1:w1"), ms, "alice"), 0)
	equal(t, "alice's rows", e.rows("alice"), []string{"o1/=admin"})
	if !e.ops.bound("o1", "w1", "alice") {
		t.Error("the organization admin lost access to a workspace")
	}
}

// While an organization's first workspace is being set up, the bootstrap
// controller owns its creator's access.
func TestMembershipChangesWaitForInitialAccess(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.user("bob")
	e.org("o1", func(o *tenancyv1alpha1.Organization) {
		o.Labels = map[string]string{tenancyv1alpha1.OrganizationCreatorLabel: "alice"}
		o.Annotations[tenancyv1alpha1.OrganizationBootstrapAnnotation] = tenancyv1alpha1.OrganizationBootstrapVersion
		o.Status.DefaultWorkspace = "w1"
	})
	e.workspace("o1", "w1")
	e.workspace("o1", "w2")
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "", admin)
	ms := e.mgr.memberships()
	demote := func(m *tenancyv1alpha1.Membership) { m.Spec.Role = member }

	_, err := update(as("bob", "o1"), ms, "alice", demote)
	wantCode(t, err, http.StatusConflict)
	wantCode(t, remove(as("bob", "o1"), ms, "alice"), http.StatusConflict)
	_, err = ms.Create(as("bob", "o1:w1"), newMembership("alice", member), nil, nil)
	wantCode(t, err, http.StatusConflict)
	// Other workspaces, and adding other people, are not the controller's.
	_, err = ms.Create(as("alice", "o1:w2"), newMembership("bob", member), nil, nil)
	wantCode(t, err, 0)

	org, err := e.client.TenantsV1alpha1().Organizations().Get(t.Context(), "o1", metav1.GetOptions{})
	wantCode(t, err, 0)
	org.Status.Conditions = []metav1.Condition{{Type: tenancyv1alpha1.OrganizationConditionInitialWorkspaceAccessInitialized, Status: metav1.ConditionTrue}}
	_, err = e.client.TenantsV1alpha1().Organizations().Update(t.Context(), org, metav1.UpdateOptions{})
	wantCode(t, err, 0)
	_, err = update(as("bob", "o1"), ms, "alice", demote)
	wantCode(t, err, 0)
}
