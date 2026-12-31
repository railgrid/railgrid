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
	"fmt"
	"net/http"
	"testing"

	metainternalversion "k8s.io/apimachinery/pkg/apis/meta/internalversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

func searching(q string) *metainternalversion.ListOptions {
	return &metainternalversion.ListOptions{FieldSelector: fields.OneTermEqualSelector(UserSearchField, q)}
}

func found(t *testing.T, s *resource.Storage, userName, q string) []string {
	t.Helper()
	list, err := s.List(as(userName), searching(q))
	wantCode(t, err, 0)
	var out []string
	for _, u := range list.(*tenancyv1alpha1.UserList).Items {
		out = append(out, u.Name)
	}
	return out
}

func TestOwnAccount(t *testing.T) {
	e := newEnv(t)
	e.user("alice", func(u *tenancyv1alpha1.User) {
		three := int32(3)
		u.Spec.Quota, u.Status.PersonalOrg = &tenancyv1alpha1.UserQuota{Organizations: &three}, "personal"
	})
	e.user("bob")
	users := e.mgr.users()

	for _, name := range []string{SelfName, "alice"} {
		obj, err := users.Get(as("alice"), name, nil)
		wantCode(t, err, 0)
		got := obj.(*tenancyv1alpha1.User)
		if got.Name != "alice" || got.Spec.Email != "alice@example.com" || got.Status.PersonalOrg != "personal" || got.Spec.Quota != nil || len(got.Labels) != 0 {
			t.Errorf("served as %s: %+v", name, got)
		}
	}
	_, err := users.Get(as("alice"), "bob", nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = users.Get(as("alice", "o1"), SelfName, nil)
	wantCode(t, err, http.StatusBadRequest)
}

// Users are found by searching, a few at a time: the directory cannot be
// listed, or paged through a letter at a time.
func TestUserSearch(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	for i := range 7 {
		e.user(fmt.Sprintf("carol%d", i))
	}
	e.user("named", func(u *tenancyv1alpha1.User) { u.Spec.Name = "Carolina Reaper" })
	e.user("token", func(u *tenancyv1alpha1.User) {
		u.Spec.Email, u.Spec.Name, u.Spec.RBACIdentity = "", "", "railgrid:static:abcdef0123"
	})
	e.user("invited-pending", func(u *tenancyv1alpha1.User) {
		u.Labels = map[string]string{tenancyv1alpha1.InvitedUserLabel: "true", "internal.example/secret": "drop"}
		u.Spec.Email, u.Spec.Name, u.Spec.RBACIdentity = "pending@example.com", "pending", "railgrid:pending@example.com"
	})
	users := e.mgr.users()

	_, err := users.List(as("alice"), nil)
	wantCode(t, err, http.StatusBadRequest)
	_, err = users.List(as("alice"), &metainternalversion.ListOptions{})
	wantCode(t, err, http.StatusBadRequest)
	_, err = users.List(as("alice"), searching("caro"))
	wantCode(t, err, http.StatusBadRequest)
	_, err = users.List(as("alice", "o1"), searching("carol"))
	wantCode(t, err, http.StatusBadRequest)

	equal(t, "capped", found(t, users, "alice", " CAROL "), []string{"carol0", "carol1", "carol2", "carol3", "carol4"})
	equal(t, "by display name", found(t, users, "alice", "carolina"), []string{"named"})
	equal(t, "never yourself", found(t, users, "alice", "alice"), nil)
	// An account without an email is found by its identity, and only by
	// enough of it.
	equal(t, "static identity", found(t, users, "alice", "static:abcde"), []string{"token"})
	equal(t, "static identity, qualified", found(t, users, "alice", "railgrid:static:abcde"), []string{"token"})
	equal(t, "static prefix alone", found(t, users, "alice", "railgrid:static:"), nil)

	list, err := users.List(as("alice"), searching("carol0"))
	wantCode(t, err, 0)
	got := list.(*tenancyv1alpha1.UserList).Items[0]
	if got.Spec.Email != "carol0@example.com" || got.UID != "" || got.ResourceVersion != "" || len(got.Labels) != 0 {
		t.Errorf("someone else's account is served with more than its public fields: %+v", got)
	}

	pendingList, err := users.List(as("alice"), searching("pending@"))
	wantCode(t, err, 0)
	pendingItems := pendingList.(*tenancyv1alpha1.UserList).Items
	if len(pendingItems) != 1 || pendingItems[0].Labels[tenancyv1alpha1.InvitedUserLabel] != "true" || len(pendingItems[0].Labels) != 1 {
		t.Errorf("pending user search should preserve only %s=true label: %+v", tenancyv1alpha1.InvitedUserLabel, pendingItems)
	}
}

func TestUserSearchIsRateLimitedPerCaller(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.user("bob")
	users := e.mgr.users()

	for i := range userSearchBurst {
		if _, err := users.List(as("alice"), searching("carol")); err != nil {
			t.Fatalf("search %d: %v", i, err)
		}
	}
	_, err := users.List(as("alice"), searching("carol"))
	wantCode(t, err, http.StatusTooManyRequests)
	_, err = users.List(as("bob"), searching("carol"))
	wantCode(t, err, 0)
}

// Deleting an account deletes the User, and only the User: what it held
// elsewhere is the user controller's to remove, driven by its finalizer.
func TestDeleteOwnAccount(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.user("bob", func(u *tenancyv1alpha1.User) { u.Status.PersonalOrg = "personal" })
	e.org("shared")
	e.org("personal", func(o *tenancyv1alpha1.Organization) { o.Spec.Personal = true })
	e.workspace("shared", "w1")
	e.join("alice", "shared", "", admin)
	e.join("bob", "shared", "", member)
	e.join("bob", "shared", "w1", member)
	e.indexRow("bob", tenancyv1alpha1.MembershipIndexEntry{OrgUUID: "personal", Role: admin, Personal: true})
	users := e.mgr.users()
	before := e.memberships()

	wantCode(t, remove(as("alice"), users, "bob"), http.StatusForbidden)
	// A shared organization would be left without its admin.
	wantCode(t, remove(as("alice"), users, SelfName), http.StatusConflict)
	wantCode(t, remove(as("bob"), users, SelfName), 0)

	// An organization being deleted no longer holds its admin back, though
	// its row is still in their index.
	e.user("carol")
	e.org("leaving", func(o *tenancyv1alpha1.Organization) {
		now := metav1.Now()
		o.DeletionTimestamp = &now
		o.Finalizers = []string{"test"}
	})
	e.indexRow("carol", tenancyv1alpha1.MembershipIndexEntry{OrgUUID: "leaving", Role: admin})
	wantCode(t, remove(as("carol"), users, SelfName), 0)

	_, err := e.client.TenantsV1alpha1().Users().Get(t.Context(), "bob", metav1.GetOptions{})
	wantCode(t, err, http.StatusNotFound)
	_, err = e.client.TenantsV1alpha1().Organizations().Get(t.Context(), "personal", metav1.GetOptions{})
	wantCode(t, err, 0)
	equal(t, "memberships, left to the controller", e.memberships(), before)
}

func TestTables(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.org("o1")
	e.join("alice", "o1", "", admin)
	orgs := e.mgr.organizations()

	list, err := orgs.List(as("alice"), nil)
	wantCode(t, err, 0)
	table, err := orgs.ConvertToTable(t.Context(), list, nil)
	wantCode(t, err, 0)
	if len(table.ColumnDefinitions) != 4 || len(table.Rows) != 1 {
		t.Fatalf("table: %+v", table)
	}
	equal(t, "row", []string{fmt.Sprint(table.Rows[0].Cells...)}, []string{"o1Org o1falseadmin"})

	one, err := orgs.Get(as("alice"), "o1", nil)
	wantCode(t, err, 0)
	table, err = orgs.ConvertToTable(t.Context(), one, nil)
	wantCode(t, err, 0)
	if len(table.Rows) != 1 {
		t.Fatalf("table of one: %+v", table)
	}
}
