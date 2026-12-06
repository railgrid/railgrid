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
	"encoding/binary"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
)

func newOrg(displayName string, annotations ...string) *tenancyv1alpha1.Organization {
	o := &tenancyv1alpha1.Organization{Spec: tenancyv1alpha1.OrganizationSpec{DisplayName: displayName}}
	for i := 0; i+1 < len(annotations); i += 2 {
		if o.Annotations == nil {
			o.Annotations = map[string]string{}
		}
		o.Annotations[annotations[i]] = annotations[i+1]
	}
	return o
}

func requestIDAt(t *testing.T, minted time.Time) string {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	var ms [8]byte
	binary.BigEndian.PutUint64(ms[:], uint64(minted.UnixMilli()))
	copy(id[:6], ms[2:])
	return id.String()
}

func TestOrganizationsAreTheCallersOwn(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.user("bob")
	e.org("o1")
	e.org("o2")
	e.org("other")
	e.workspace("o2", "w1")
	e.join("alice", "o1", "", admin)
	e.join("alice", "o2", "", member)
	e.join("alice", "o2", "w1", admin)
	e.join("alice", "gone", "", admin)
	e.join("bob", "other", "", admin)
	orgs := e.mgr.organizations()

	list, err := orgs.List(as("alice"), nil)
	wantCode(t, err, 0)
	var got []string
	for _, o := range list.(*tenancyv1alpha1.OrganizationList).Items {
		got = append(got, o.Name+"="+o.Annotations[tenancyv1alpha1.CallerRoleAnnotation])
		if _, leaked := o.Annotations["kcp.io/cluster"]; leaked {
			t.Errorf("%s: where the object is stored is served", o.Name)
		}
	}
	equal(t, "alice's organizations", got, []string{"o1=admin", "o2=member"})

	_, err = orgs.Get(as("alice"), "o2", nil)
	wantCode(t, err, 0)
	_, err = orgs.Get(as("alice"), "other", nil)
	wantCode(t, err, http.StatusForbidden)

	// Organizations are not addressed through an organization.
	_, err = orgs.List(as("alice", "o1"), nil)
	wantCode(t, err, http.StatusBadRequest)
}

func TestCreateOrganization(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	orgs := e.mgr.organizations()

	in := newOrg("Acme")
	in.Name = "chosen-by-the-caller"
	obj, err := orgs.Create(as("alice"), in, nil, nil)
	wantCode(t, err, 0)
	created := obj.(*tenancyv1alpha1.Organization)
	if created.Name == in.Name || uuid.Validate(created.Name) != nil {
		t.Errorf("name %q: the hub chooses it", created.Name)
	}
	if created.Annotations[tenancyv1alpha1.CallerRoleAnnotation] != admin {
		t.Errorf("creator is served as %q, want admin", created.Annotations[tenancyv1alpha1.CallerRoleAnnotation])
	}
	stored, err := e.client.TenantsV1alpha1().Organizations().Get(t.Context(), created.Name, metav1.GetOptions{})
	wantCode(t, err, 0)
	if stored.Labels[tenancyv1alpha1.OrganizationCreatorLabel] != "alice" ||
		len(stored.Finalizers) != 0 ||
		stored.Spec.WorkspaceCreation != tenancyv1alpha1.WorkspaceCreationMembers || stored.Spec.Personal {
		t.Errorf("stored organization: %+v %+v", stored.ObjectMeta, stored.Spec)
	}

	for name, bad := range map[string]*tenancyv1alpha1.Organization{
		"no display name":            newOrg(""),
		"personal":                   {Spec: tenancyv1alpha1.OrganizationSpec{DisplayName: "Mine", Personal: true}},
		"unknown policy":             {Spec: tenancyv1alpha1.OrganizationSpec{DisplayName: "X", WorkspaceCreation: "anyone"}},
		"request ID not a v7 UUID":   newOrg("X", tenancyv1alpha1.RequestIDAnnotation, uuid.NewString()),
		"request ID expired":         newOrg("X", tenancyv1alpha1.RequestIDAnnotation, requestIDAt(t, time.Now().Add(-requestIDWindow-time.Minute))),
		"request ID from the future": newOrg("X", tenancyv1alpha1.RequestIDAnnotation, requestIDAt(t, time.Now().Add(requestIDWindow+time.Minute))),
	} {
		_, err := orgs.Create(as("alice"), bad, nil, nil)
		t.Run(name, func(t *testing.T) { wantCode(t, err, http.StatusBadRequest) })
	}
}

func TestCreateOrganizationQuota(t *testing.T) {
	e := newEnv(t)
	e.mgr.WithOrgsPerUser(1)
	e.user("alice")
	three := int32(3)
	e.user("bob", func(u *tenancyv1alpha1.User) { u.Spec.Quota = &tenancyv1alpha1.UserQuota{Organizations: &three} })
	// A personal organization does not count against the cap.
	e.org("personal", func(o *tenancyv1alpha1.Organization) {
		o.Spec.Personal = true
		o.Labels = map[string]string{tenancyv1alpha1.OrganizationCreatorLabel: "alice"}
	})
	orgs := e.mgr.organizations()

	_, err := orgs.Create(as("alice"), newOrg("One"), nil, nil)
	wantCode(t, err, 0)
	_, err = orgs.Create(as("alice"), newOrg("Two"), nil, nil)
	wantCode(t, err, http.StatusConflict)
	if apierrors.ReasonForError(err) != "QuotaExceeded" {
		t.Errorf("reason %q, want QuotaExceeded", apierrors.ReasonForError(err))
	}
	// The cap on the account wins over the hub's.
	for range 3 {
		_, err = orgs.Create(as("bob"), newOrg("Bob's"), nil, nil)
		wantCode(t, err, 0)
	}
	_, err = orgs.Create(as("bob"), newOrg("Bob's"), nil, nil)
	wantCode(t, err, http.StatusConflict)
}

// A create that carries a request ID can be repeated: the same caller sending
// the same request gets the organization the first attempt made.
func TestCreateOrganizationRetry(t *testing.T) {
	e := newEnv(t)
	e.mgr.WithOrgsPerUser(1)
	e.user("alice")
	e.user("bob")
	orgs := e.mgr.organizations()
	id := requestIDAt(t, time.Now())

	obj, err := orgs.Create(as("alice"), newOrg("Acme", tenancyv1alpha1.RequestIDAnnotation, id), nil, nil)
	wantCode(t, err, 0)
	first := obj.(*tenancyv1alpha1.Organization)
	if _, served := first.Annotations[tenancyv1alpha1.RequestIDAnnotation]; served {
		t.Error("the request ID is served back")
	}
	// What the bootstrap controller does for the creator.
	e.join("alice", first.Name, "", admin)

	// The retry is not a second organization, so the cap of one still holds.
	obj, err = orgs.Create(as("alice"), newOrg("Acme", tenancyv1alpha1.RequestIDAnnotation, id), nil, nil)
	wantCode(t, err, 0)
	if again := obj.(*tenancyv1alpha1.Organization); again.Name != first.Name {
		t.Errorf("retry made %s, want %s again", again.Name, first.Name)
	}

	_, err = orgs.Create(as("alice"), newOrg("Different", tenancyv1alpha1.RequestIDAnnotation, id), nil, nil)
	wantCode(t, err, http.StatusConflict)

	// Someone else's use of the same ID is their own organization.
	obj, err = orgs.Create(as("bob"), newOrg("Acme", tenancyv1alpha1.RequestIDAnnotation, id), nil, nil)
	wantCode(t, err, 0)
	if obj.(*tenancyv1alpha1.Organization).Name == first.Name {
		t.Error("bob's request resolved to alice's organization")
	}

	// The creator label says who made it, not who runs it today.
	e.join("alice", first.Name, "", member)
	_, err = orgs.Create(as("alice"), newOrg("Acme", tenancyv1alpha1.RequestIDAnnotation, id), nil, nil)
	wantCode(t, err, http.StatusForbidden)
}

func TestRequestIDFresh(t *testing.T) {
	now := time.Now()
	for offset, want := range map[time.Duration]bool{
		0:                              true,
		-requestIDWindow + time.Minute: true,
		requestIDWindow - time.Minute:  true,
		-requestIDWindow - time.Minute: false,
		requestIDWindow + time.Minute:  false,
		-24 * time.Hour:                false,
	} {
		if got := requestIDFresh(uuid.MustParse(requestIDAt(t, now.Add(offset))), now); got != want {
			t.Errorf("minted %v from now: fresh=%v, want %v", offset, got, want)
		}
	}
}

func TestUpdateOrganization(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.user("bob")
	e.org("o1")
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "", member)
	orgs := e.mgr.organizations()
	rename := func(o *tenancyv1alpha1.Organization) { o.Spec.DisplayName = "Renamed" }

	_, err := update(as("bob"), orgs, "o1", rename)
	wantCode(t, err, http.StatusForbidden)
	_, err = update(as("alice"), orgs, "elsewhere", rename)
	wantCode(t, err, http.StatusForbidden)
	_, err = update(as("alice"), orgs, "o1", func(o *tenancyv1alpha1.Organization) { o.Spec.DisplayName = "" })
	wantCode(t, err, http.StatusBadRequest)
	_, err = update(as("alice"), orgs, "o1", func(o *tenancyv1alpha1.Organization) { o.Spec.WorkspaceCreation = "anyone" })
	wantCode(t, err, http.StatusBadRequest)

	// Only the display name and the policy are the caller's to set.
	got, err := update(as("alice"), orgs, "o1", func(o *tenancyv1alpha1.Organization) {
		o.Spec.DisplayName = "Renamed"
		o.Spec.WorkspaceCreation = tenancyv1alpha1.WorkspaceCreationAdmin
		o.Spec.Personal = true
		o.Labels = map[string]string{tenancyv1alpha1.OrganizationCreatorLabel: "bob"}
		o.Finalizers = nil
		o.Status.DefaultWorkspace = "forged"
	})
	wantCode(t, err, 0)
	if got.Spec.DisplayName != "Renamed" || got.Spec.WorkspaceCreation != tenancyv1alpha1.WorkspaceCreationAdmin {
		t.Errorf("served: %+v", got.Spec)
	}
	stored, err := e.client.TenantsV1alpha1().Organizations().Get(t.Context(), "o1", metav1.GetOptions{})
	wantCode(t, err, 0)
	if stored.Spec.Personal || len(stored.Labels) != 0 || stored.Status.DefaultWorkspace != "" || stored.Annotations["kcp.io/cluster"] != "root-cluster" {
		t.Errorf("the update reached beyond its two fields: %+v %+v %+v", stored.ObjectMeta, stored.Spec, stored.Status)
	}
	if _, stamped := stored.Annotations[tenancyv1alpha1.CallerRoleAnnotation]; stamped {
		t.Error("the caller's role was written to the stored organization")
	}
}

// Deleting an organization deletes the Organization, and only it: its
// workspaces and memberships are the controllers' to remove. It is gone for
// its members at once.
func TestDeleteOrganization(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.user("bob")
	e.org("o1")
	e.org("o2")
	e.org("personal", func(o *tenancyv1alpha1.Organization) { o.Spec.Personal = true })
	e.workspace("o1", "w1")
	e.join("alice", "o1", "", admin)
	e.join("alice", "o2", "", admin)
	e.join("alice", "personal", "", admin)
	e.join("bob", "o1", "", member)
	e.join("bob", "o1", "w1", member)
	orgs := e.mgr.organizations()
	before := e.memberships()

	wantCode(t, remove(as("bob"), orgs, "o1"), http.StatusForbidden)
	wantCode(t, remove(as("alice"), orgs, "personal"), http.StatusBadRequest)
	wantCode(t, remove(as("alice"), orgs, "o1"), 0)
	_, err := e.client.TenantsV1alpha1().Organizations().Get(t.Context(), "o1", metav1.GetOptions{})
	wantCode(t, err, http.StatusNotFound)
	equal(t, "memberships, left to the controllers", e.memberships(), before)
	if _, err := e.client.TenantsV1alpha1().Workspaces().Get(t.Context(), "w1", metav1.GetOptions{}); err != nil {
		t.Errorf("the handler removed a workspace: %v", err)
	}
	// Asking again is done.
	wantCode(t, remove(as("alice"), orgs, "o1"), 0)
}

// An organization being deleted, its finalizer still running, is gone for its
// members already.
func TestOrganizationBeingDeletedIsGone(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	now := metav1.Now()
	e.org("o1", func(o *tenancyv1alpha1.Organization) {
		o.DeletionTimestamp = &now
		o.Finalizers = []string{tenancyv1alpha1.OrganizationFinalizer}
	})
	e.org("o2")
	e.join("alice", "o1", "", admin)
	e.join("alice", "o2", "", admin)
	orgs := e.mgr.organizations()

	list, err := orgs.List(as("alice"), nil)
	wantCode(t, err, 0)
	if items := list.(*tenancyv1alpha1.OrganizationList).Items; len(items) != 1 || items[0].Name != "o2" {
		t.Errorf("listed: %+v", items)
	}
	_, err = orgs.Get(as("alice"), "o1", nil)
	wantCode(t, err, http.StatusForbidden)
}

// Where metering is installed a user may run only so many organizations on
// the free plan: the ones they administer today, on any plan but a paid one.
func TestCreateOrganizationFreeQuota(t *testing.T) {
	e := newEnv(t)
	plans := &fakePlans{plans: map[string]string{}}
	e.mgr.WithFreeOrganizations(1, "free", plans)
	for _, u := range []string{"alice", "bob", "carol", "dave"} {
		e.user(u)
	}
	zero := int32(0)
	e.user("erin", func(u *tenancyv1alpha1.User) { u.Spec.Quota = &tenancyv1alpha1.UserQuota{FreeOrganizations: &zero} })
	orgs := e.mgr.organizations()
	create := func(user string) (*tenancyv1alpha1.Organization, error) {
		obj, err := orgs.Create(as(user), newOrg("Org"), nil, nil)
		if err != nil {
			return nil, err
		}
		org := obj.(*tenancyv1alpha1.Organization)
		// What the bootstrap controller does for the creator.
		e.join(user, org.Name, "", admin)
		return org, nil
	}
	wantFreeQuota := func(err error) {
		t.Helper()
		wantCode(t, err, http.StatusConflict)
		if apierrors.ReasonForError(err) != "QuotaExceeded" || !strings.Contains(err.Error(), "free plan") {
			t.Errorf("got %v, want the free plan QuotaExceeded", err)
		}
	}

	// Without metering there is no free cap.
	_, err := create("alice")
	wantCode(t, err, 0)
	_, err = create("alice")
	wantCode(t, err, 0)

	plans.installed = true
	// A personal organization and one somebody else administers are free on
	// top of the cap.
	e.org("personal", func(o *tenancyv1alpha1.Organization) { o.Spec.Personal = true })
	e.join("bob", "personal", "", admin)
	e.org("theirs")
	e.join("bob", "theirs", "", member)
	first, err := create("bob")
	wantCode(t, err, 0)
	// One metering has not been told about yet counts as free.
	_, err = create("bob")
	wantFreeQuota(err)
	// On a paid plan it no longer does.
	plans.plans[first.Name] = "team"
	_, err = create("bob")
	wantCode(t, err, 0)

	// An organization counts for its creator before their index names it.
	_, err = orgs.Create(as("carol"), newOrg("Unsynced"), nil, nil)
	wantCode(t, err, 0)
	list, err := e.client.TenantsV1alpha1().Organizations().List(t.Context(), metav1.ListOptions{LabelSelector: tenancyv1alpha1.OrganizationCreatorLabel + "=carol"})
	wantCode(t, err, 0)
	unsynced := list.Items[0].DeepCopy()
	unsynced.Status.Conditions = nil
	_, err = e.client.TenantsV1alpha1().Organizations().Update(t.Context(), unsynced, metav1.UpdateOptions{})
	wantCode(t, err, 0)
	_, err = create("carol")
	wantFreeQuota(err)

	// A cap of zero on the account wins over the hub's.
	_, err = create("erin")
	wantFreeQuota(err)

	// Metering that cannot be asked denies the create.
	plans.err = errors.New("metering is away")
	_, err = create("dave")
	if err == nil {
		t.Error("an organization was created while its creator's free organizations could not be counted")
	}
}
