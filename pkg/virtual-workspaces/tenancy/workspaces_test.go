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
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clienttesting "k8s.io/client-go/testing"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/resource"
)

func workspaceNames(t *testing.T, s *resource.Storage, userName, org string) []string {
	t.Helper()
	list, err := s.List(as(userName, org), nil)
	wantCode(t, err, 0)
	var out []string
	for _, w := range list.(*tenancyv1alpha1.WorkspaceList).Items {
		out = append(out, w.Name+"="+w.Annotations[tenancyv1alpha1.CallerRoleAnnotation])
	}
	return out
}

func deleting(ws *tenancyv1alpha1.Workspace) {
	now := metav1.Now()
	ws.DeletionTimestamp = &now
	ws.Finalizers = []string{tenancyv1alpha1.WorkspaceFinalizer}
}

func TestWorkspacesSeenByRole(t *testing.T) {
	e := newEnv(t)
	for _, u := range []string{"alice", "bob", "carol"} {
		e.user(u)
	}
	e.org("o1")
	e.org("o2")
	e.workspace("o1", "w1")
	e.workspace("o1", "w2")
	e.workspace("o1", "w3", deleting)
	e.workspace("o2", "w4")
	e.join("alice", "o1", "", admin)
	e.join("alice", "o1", "w2", member)
	e.join("bob", "o1", "", member)
	e.join("bob", "o1", "w1", member)
	e.join("bob", "o1", "w3", member)
	e.join("carol", "o2", "", admin)
	ws := e.mgr.workspaces()

	// An organization admin sees every workspace, a member their own; one
	// being deleted is already gone.
	equal(t, "admin", workspaceNames(t, ws, "alice", "o1"), []string{"w1=admin", "w2=member"})
	equal(t, "member", workspaceNames(t, ws, "bob", "o1"), []string{"w1=member"})

	_, err := ws.List(as("carol", "o1"), nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = ws.Get(as("bob", "o1"), "w2", nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = ws.Get(as("bob", "o1"), "w3", nil)
	wantCode(t, err, http.StatusNotFound)
	// A workspace of another organization is not found through this one.
	_, err = ws.Get(as("alice", "o1"), "w4", nil)
	wantCode(t, err, http.StatusNotFound)
	obj, err := ws.Get(as("bob", "o1"), "w1", nil)
	wantCode(t, err, 0)
	got := obj.(*tenancyv1alpha1.Workspace)
	if got.Spec.DisplayName != "Workspace w1" || got.Status.Phase != tenancyv1alpha1.WorkspacePhaseReady || got.Status.ClusterName != "cluster-w1" || got.ResourceVersion == "" {
		t.Errorf("served workspace: %+v", got)
	}
	if got.Spec.Organization != "" || len(got.Finalizers) != 0 || len(got.OwnerReferences) != 0 {
		t.Errorf("served workspace shows how it is stored: %+v", got)
	}

	// Workspaces belong to an organization: no other address serves them.
	_, err = ws.List(as("alice"), nil)
	wantCode(t, err, http.StatusBadRequest)
	_, err = ws.List(as("alice", "o1:w1"), nil)
	wantCode(t, err, http.StatusBadRequest)
}

// A workspace is served Provisioning, without a cluster, until the hub has
// made it Ready.
func TestWorkspaceIsProvisioningUntilReady(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.org("o1")
	e.workspace("o1", "w1", func(ws *tenancyv1alpha1.Workspace) { ws.Status = tenancyv1alpha1.WorkspaceStatus{} })
	e.workspace("o1", "w2", func(ws *tenancyv1alpha1.Workspace) {
		ws.Status = tenancyv1alpha1.WorkspaceStatus{Phase: tenancyv1alpha1.WorkspacePhaseProvisioning, ClusterName: "cluster-w2"}
	})
	e.join("alice", "o1", "", admin)
	for _, name := range []string{"w1", "w2"} {
		obj, err := e.mgr.workspaces().Get(as("alice", "o1"), name, nil)
		wantCode(t, err, 0)
		if st := obj.(*tenancyv1alpha1.Workspace).Status; st.Phase != tenancyv1alpha1.WorkspacePhaseProvisioning || st.ClusterName != "" {
			t.Errorf("%s: %+v", name, st)
		}
	}
}

// The platform's view of an organization's workspaces is what an organization
// admin is served, without a role, and needs no membership at all.
func TestOrganizationWorkspaces(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.org("o1")
	for _, w := range []string{"w1", "w2", "addon-1"} {
		e.workspace("o1", w)
	}
	e.workspace("o1", "w3", deleting)
	e.join("alice", "o1", "", admin)

	list, err := e.mgr.OrganizationWorkspaces(t.Context(), "o1")
	wantCode(t, err, 0)
	served, err := e.mgr.workspaces().List(as("alice", "o1"), nil)
	wantCode(t, err, 0)
	want := served.(*tenancyv1alpha1.WorkspaceList)
	if len(list.Items) != 3 || len(want.Items) != len(list.Items) {
		t.Fatalf("got %d workspaces, an admin is served %d, want 3", len(list.Items), len(want.Items))
	}
	for i := range list.Items {
		if _, ok := list.Items[i].Annotations[tenancyv1alpha1.CallerRoleAnnotation]; ok {
			t.Errorf("%s carries a caller role", list.Items[i].Name)
		}
		delete(want.Items[i].Annotations, tenancyv1alpha1.CallerRoleAnnotation)
		if !equality.Semantic.DeepEqual(list.Items[i], want.Items[i]) {
			t.Errorf("workspace %d:\n got  %+v\n want %+v", i, list.Items[i], want.Items[i])
		}
	}

	_, err = e.mgr.OrganizationWorkspaces(t.Context(), "missing")
	wantCode(t, err, http.StatusNotFound)
}

// Creating a workspace writes the one Workspace, owned by its organization;
// the hub provisions it and makes the caller its admin.
func TestCreateWorkspace(t *testing.T) {
	e := newEnv(t)
	for _, u := range []string{"alice", "bob", "carol"} {
		e.user(u)
	}
	e.org("o1")
	e.org("locked", func(o *tenancyv1alpha1.Organization) {
		o.Spec.WorkspaceCreation = tenancyv1alpha1.WorkspaceCreationAdmin
	})
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "", member)
	e.join("alice", "locked", "", admin)
	e.join("bob", "locked", "", member)
	ws := e.mgr.workspaces()
	named := func(displayName string) *tenancyv1alpha1.Workspace {
		return &tenancyv1alpha1.Workspace{ObjectMeta: metav1.ObjectMeta{Name: "chosen-by-the-caller"}, Spec: tenancyv1alpha1.WorkspaceSpec{DisplayName: displayName}}
	}

	_, err := ws.Create(as("carol", "o1"), named("X"), nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = ws.Create(as("bob", "o1"), named(""), nil, nil)
	wantCode(t, err, http.StatusBadRequest)
	_, err = ws.Create(as("bob", "locked"), named("X"), nil, nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = ws.Create(as("alice", "locked"), named("X"), nil, nil)
	wantCode(t, err, 0)

	obj, err := ws.Create(as("bob", "o1"), named("Team"), nil, nil)
	wantCode(t, err, 0)
	created := obj.(*tenancyv1alpha1.Workspace)
	if uuid.Validate(created.Name) != nil {
		t.Errorf("name %q: the hub chooses it", created.Name)
	}
	// Nothing provisions it here: it is served as the hub found it.
	if created.Spec.DisplayName != "Team" || created.Annotations[tenancyv1alpha1.CallerRoleAnnotation] != admin || created.Status.Phase != tenancyv1alpha1.WorkspacePhaseProvisioning {
		t.Errorf("served: %+v", created)
	}
	stored, err := e.client.TenantsV1alpha1().Workspaces().Get(t.Context(), created.Name, metav1.GetOptions{})
	wantCode(t, err, 0)
	if stored.Spec.Organization != "o1" || stored.Spec.Creator != "bob" || stored.Spec.Type != tenancyv1alpha1.WorkspaceTypeTeam ||
		stored.Labels[tenancyv1alpha1.MembershipOrganizationLabel] != "o1" ||
		len(stored.OwnerReferences) != 1 || stored.OwnerReferences[0].UID != "uid-o1" {
		t.Errorf("stored: %+v", stored)
	}
	// The creator's admin Membership and the bindings are the controllers'.
	if rows := e.rows("bob"); len(rows) != 2 {
		t.Errorf("the handler wrote index rows: %v", rows)
	}
}

// A create with a request ID is safe to retry: the retry gets the workspace
// the first attempt asked for, and never a second one.
func TestCreateWorkspaceRetry(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.user("bob")
	e.org("o1")
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "", admin)
	ws := e.mgr.workspaces()
	id := uuid.Must(uuid.NewV7()).String()
	in := func(displayName string) *tenancyv1alpha1.Workspace {
		return &tenancyv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{tenancyv1alpha1.RequestIDAnnotation: id}},
			Spec:       tenancyv1alpha1.WorkspaceSpec{DisplayName: displayName},
		}
	}
	first, err := ws.Create(as("alice", "o1"), in("Team"), nil, nil)
	wantCode(t, err, 0)
	again, err := ws.Create(as("alice", "o1"), in("Team"), nil, nil)
	wantCode(t, err, 0)
	if first.(*tenancyv1alpha1.Workspace).Name != again.(*tenancyv1alpha1.Workspace).Name {
		t.Errorf("the retry made a second workspace")
	}
	list, err := e.client.TenantsV1alpha1().Workspaces().List(t.Context(), metav1.ListOptions{})
	wantCode(t, err, 0)
	if len(list.Items) != 1 {
		t.Errorf("got %d stored workspaces, want 1", len(list.Items))
	}
	// The same key with something else is not a retry.
	_, err = ws.Create(as("alice", "o1"), in("Other"), nil, nil)
	wantCode(t, err, http.StatusConflict)
	// Another caller's key resolves to another workspace.
	other, err := ws.Create(as("bob", "o1"), in("Team"), nil, nil)
	wantCode(t, err, 0)
	if other.(*tenancyv1alpha1.Workspace).Name == first.(*tenancyv1alpha1.Workspace).Name {
		t.Error("two callers' keys resolved to one workspace")
	}
	bad := in("Team")
	bad.Annotations[tenancyv1alpha1.RequestIDAnnotation] = "not-a-uuid"
	_, err = ws.Create(as("alice", "o1"), bad, nil, nil)
	wantCode(t, err, http.StatusBadRequest)
}

func TestUpdateWorkspace(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.user("bob")
	e.org("o1")
	e.workspace("o1", "w1")
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "", member)
	e.join("bob", "o1", "w1", member)
	ws := e.mgr.workspaces()
	rename := func(w *tenancyv1alpha1.Workspace) { w.Spec.DisplayName = "Renamed" }

	_, err := update(as("bob", "o1"), ws, "w1", rename)
	wantCode(t, err, http.StatusForbidden)
	_, err = update(as("alice", "o1"), ws, "w1", func(w *tenancyv1alpha1.Workspace) { w.Spec.DisplayName = "" })
	wantCode(t, err, http.StatusBadRequest)
	_, err = update(as("alice", "o1"), ws, "missing", rename)
	wantCode(t, err, http.StatusNotFound)
	got, err := update(as("alice", "o1"), ws, "w1", rename)
	wantCode(t, err, 0)
	stored, err := e.client.TenantsV1alpha1().Workspaces().Get(t.Context(), "w1", metav1.GetOptions{})
	wantCode(t, err, 0)
	if got.Spec.DisplayName != "Renamed" || stored.Spec.DisplayName != "Renamed" {
		t.Errorf("not renamed: served %+v, stored %+v", got.Spec, stored.Spec)
	}
}

func TestWorkspaceNavigation(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.user("bob")
	e.org("o1")
	e.workspace("o1", "w1")
	e.workspace("o1", "addon-1", func(ws *tenancyv1alpha1.Workspace) { ws.Spec.Type = tenancyv1alpha1.WorkspaceTypeAddon })
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "", member)
	e.join("bob", "o1", "w1", member)
	ws := e.mgr.workspaces()

	nav := &tenancyv1alpha1.WorkspaceNavigation{
		Sections: []tenancyv1alpha1.WorkspaceNavSection{
			{ID: "workspace", Label: " Platform ", Items: []string{"agents", "code"}},
			{ID: "work", Label: "Daily Work", Items: []string{"agents:projects", "worksuite"}},
			{ID: "custom-ops", Label: "Ops", Items: []string{"edges"}},
		},
		Overflow: []string{"ai"},
	}

	// Members cannot change navigation; add-on workspaces reject updates.
	_, err := update(as("bob", "o1"), ws, "w1", func(w *tenancyv1alpha1.Workspace) { w.Spec.Navigation = nav.DeepCopy() })
	wantCode(t, err, http.StatusForbidden)
	_, err = update(as("alice", "o1"), ws, "addon-1", func(w *tenancyv1alpha1.Workspace) { w.Spec.Navigation = nav.DeepCopy() })
	wantCode(t, err, http.StatusBadRequest)

	// Admin saves navigation; label is trimmed and displayName is preserved.
	got, err := update(as("alice", "o1"), ws, "w1", func(w *tenancyv1alpha1.Workspace) { w.Spec.Navigation = nav.DeepCopy() })
	wantCode(t, err, 0)
	if got.Spec.DisplayName != "Workspace w1" {
		t.Fatalf("displayName changed: %q", got.Spec.DisplayName)
	}
	if got.Spec.Navigation == nil || len(got.Spec.Navigation.Sections) != 3 || got.Spec.Navigation.Sections[0].Label != "Platform" {
		t.Fatalf("unexpected served navigation: %+v", got.Spec.Navigation)
	}

	// Get, List, and OrganizationWorkspaces serve a deep copy of navigation.
	fetched, err := ws.Get(as("bob", "o1"), "w1", nil)
	wantCode(t, err, 0)
	fetchedWS := fetched.(*tenancyv1alpha1.Workspace)
	if !equality.Semantic.DeepEqual(fetchedWS.Spec.Navigation, got.Spec.Navigation) {
		t.Fatalf("Get mismatch: got %+v want %+v", fetchedWS.Spec.Navigation, got.Spec.Navigation)
	}
	fetchedWS.Spec.Navigation.Sections[0].Label = "Mutated"
	listed, err := ws.List(as("bob", "o1"), nil)
	wantCode(t, err, 0)
	if gotLabel := listed.(*tenancyv1alpha1.WorkspaceList).Items[0].Spec.Navigation.Sections[0].Label; gotLabel != "Platform" {
		t.Fatalf("served navigation was not deep-copied: %q", gotLabel)
	}
	orgList, err := e.mgr.OrganizationWorkspaces(t.Context(), "o1")
	wantCode(t, err, 0)
	var foundW1 *tenancyv1alpha1.Workspace
	for i := range orgList.Items {
		if orgList.Items[i].Name == "w1" {
			foundW1 = &orgList.Items[i]
		}
	}
	if foundW1 == nil || !equality.Semantic.DeepEqual(foundW1.Spec.Navigation, got.Spec.Navigation) {
		t.Fatalf("OrganizationWorkspaces mismatch: %+v", foundW1)
	}

	// Patching displayName preserves navigation.
	renamed, err := update(as("alice", "o1"), ws, "w1", func(w *tenancyv1alpha1.Workspace) { w.Spec.DisplayName = "Team One" })
	wantCode(t, err, 0)
	if renamed.Spec.DisplayName != "Team One" || !equality.Semantic.DeepEqual(renamed.Spec.Navigation, got.Spec.Navigation) {
		t.Fatalf("rename dropped navigation: %+v", renamed.Spec)
	}

	// Validation rejects malformed navigation payloads.
	tooManySections := make([]tenancyv1alpha1.WorkspaceNavSection, maxNavSections+1)
	for i := range tooManySections {
		tooManySections[i] = tenancyv1alpha1.WorkspaceNavSection{ID: "s" + string(rune('a'+i%26)) + "-" + strings.Repeat("x", i), Label: "Sec"}
	}
	tooManyItems := make([]string, maxNavItems+1)
	for i := range tooManyItems {
		tooManyItems[i] = "item-" + string(rune('a'+i%26)) + "-" + strings.Repeat("a", i)
	}
	badCases := []struct {
		name string
		nav  *tenancyv1alpha1.WorkspaceNavigation
	}{
		{"duplicate section id", &tenancyv1alpha1.WorkspaceNavigation{Sections: []tenancyv1alpha1.WorkspaceNavSection{{ID: "work", Label: "A"}, {ID: "work", Label: "B"}}}},
		{"invalid section id", &tenancyv1alpha1.WorkspaceNavigation{Sections: []tenancyv1alpha1.WorkspaceNavSection{{ID: "Bad_ID", Label: "A"}}}},
		{"blank label", &tenancyv1alpha1.WorkspaceNavigation{Sections: []tenancyv1alpha1.WorkspaceNavSection{{ID: "work", Label: "   "}}}},
		{"too long label", &tenancyv1alpha1.WorkspaceNavigation{Sections: []tenancyv1alpha1.WorkspaceNavSection{{ID: "work", Label: strings.Repeat("a", maxNavSectionLabelLen+1)}}}},
		{"too many sections", &tenancyv1alpha1.WorkspaceNavigation{Sections: tooManySections}},
		{"too many section items", &tenancyv1alpha1.WorkspaceNavigation{Sections: []tenancyv1alpha1.WorkspaceNavSection{{ID: "work", Label: "Work", Items: tooManyItems}}}},
		{"too many overflow items", &tenancyv1alpha1.WorkspaceNavigation{Overflow: tooManyItems}},
		{"invalid item id", &tenancyv1alpha1.WorkspaceNavigation{Overflow: []string{"Bad/Item"}}},
		{"reserved home", &tenancyv1alpha1.WorkspaceNavigation{Overflow: []string{"home"}}},
		{"reserved threads", &tenancyv1alpha1.WorkspaceNavigation{Sections: []tenancyv1alpha1.WorkspaceNavSection{{ID: "work", Label: "Work", Items: []string{"agents:threads"}}}}},
		{"reserved catalog", &tenancyv1alpha1.WorkspaceNavigation{Overflow: []string{"catalog"}}},
		{"duplicate across sections", &tenancyv1alpha1.WorkspaceNavigation{Sections: []tenancyv1alpha1.WorkspaceNavSection{{ID: "a", Label: "A", Items: []string{"code"}}, {ID: "b", Label: "B", Items: []string{"code"}}}}},
		{"duplicate section and overflow", &tenancyv1alpha1.WorkspaceNavigation{Sections: []tenancyv1alpha1.WorkspaceNavSection{{ID: "a", Label: "A", Items: []string{"code"}}}, Overflow: []string{"code"}}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := update(as("alice", "o1"), ws, "w1", func(w *tenancyv1alpha1.Workspace) { w.Spec.Navigation = tc.nav })
			wantCode(t, err, http.StatusBadRequest)
		})
	}

	// Clearing navigation resets it to nil while preserving displayName.
	cleared, err := update(as("alice", "o1"), ws, "w1", func(w *tenancyv1alpha1.Workspace) { w.Spec.Navigation = nil })
	wantCode(t, err, 0)
	if cleared.Spec.DisplayName != "Team One" || cleared.Spec.Navigation != nil {
		t.Fatalf("clear failed: %+v", cleared.Spec)
	}
}

// Deleting a workspace deletes its Workspace; the hub removes the rest.
func TestDeleteWorkspace(t *testing.T) {
	e := newEnv(t)
	for _, u := range []string{"alice", "bob", "carol"} {
		e.user(u)
	}
	e.org("o1")
	e.workspace("o1", "w1")
	e.workspace("o1", "w2")
	e.join("alice", "o1", "", admin)
	e.join("bob", "o1", "", member)
	e.join("bob", "o1", "w1", member)
	e.join("bob", "o1", "w2", member)
	e.join("carol", "o1", "", member)
	e.join("carol", "o1", "w1", admin)
	ws := e.mgr.workspaces()
	gone := func(name string) bool {
		_, err := e.client.TenantsV1alpha1().Workspaces().Get(t.Context(), name, metav1.GetOptions{})
		return apierrors.IsNotFound(err)
	}

	wantCode(t, remove(as("bob", "o1"), ws, "w1"), http.StatusForbidden)
	wantCode(t, remove(as("carol", "o1"), ws, "w2"), http.StatusForbidden)
	wantCode(t, remove(as("carol", "o1"), ws, "w1"), 0)
	if !gone("w1") || gone("w2") {
		t.Error("w1, and only w1, should be deleted")
	}
	// An organization admin needs no row of their own.
	wantCode(t, remove(as("alice", "o1"), ws, "w2"), 0)
	if !gone("w2") {
		t.Error("w2 is still there")
	}
}

// An add-on workspace is a workspace of the organization like any other to
// look at, but it exists through its add-on request, not through this
// resource.
func TestAddonWorkspaceIsServedNotManaged(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.org("o1")
	e.workspace("o1", "w1")
	e.workspace("o1", "addon-1", func(ws *tenancyv1alpha1.Workspace) { ws.Spec.Type = tenancyv1alpha1.WorkspaceTypeAddon })
	e.join("alice", "o1", "", admin)
	ws := e.mgr.workspaces()

	list, err := ws.List(as("alice", "o1"), nil)
	wantCode(t, err, 0)
	var types []string
	for _, w := range list.(*tenancyv1alpha1.WorkspaceList).Items {
		types = append(types, w.Name+"="+w.Spec.Type)
	}
	equal(t, "types", types, []string{"addon-1=Addon", "w1=Team"})

	_, err = ws.Create(as("alice", "o1"), &tenancyv1alpha1.Workspace{
		Spec: tenancyv1alpha1.WorkspaceSpec{DisplayName: "Mine", Type: tenancyv1alpha1.WorkspaceTypeAddon},
	}, nil, nil)
	wantCode(t, err, http.StatusBadRequest)
	_, err = update(as("alice", "o1"), ws, "addon-1", func(w *tenancyv1alpha1.Workspace) { w.Spec.DisplayName = "Renamed" })
	wantCode(t, err, http.StatusBadRequest)
	wantCode(t, remove(as("alice", "o1"), ws, "addon-1"), http.StatusBadRequest)
	if _, err := e.client.TenantsV1alpha1().Workspaces().Get(t.Context(), "addon-1", metav1.GetOptions{}); err != nil {
		t.Fatalf("the add-on workspace after the refused delete: %v", err)
	}
}

// A workspace metering refuses is answered as the plan's limit, not as kcp's
// admission sentence, and is not kept.
func TestCreateWorkspacePlanLimit(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.org("o1")
	e.join("alice", "o1", "", admin)
	in := &tenancyv1alpha1.Workspace{Spec: tenancyv1alpha1.WorkspaceSpec{DisplayName: "Team"}}
	refusal := "ensuring Workspace x in org o1: " +
		`admission webhook "enforce.metering.railgrid.ai" denied the request: metering: workspaces limit exceeded for account o1 (limit 3)`
	// The workspace controller records kcp's refusal as it would.
	e.client.PrependReactor("create", "workspaces", func(action clienttesting.Action) (bool, runtime.Object, error) {
		ws := action.(clienttesting.CreateAction).GetObject().(*tenancyv1alpha1.Workspace)
		ws.Status = tenancyv1alpha1.WorkspaceStatus{Phase: tenancyv1alpha1.WorkspacePhaseFailed, Message: refusal}
		return false, nil, nil
	})

	_, err := e.mgr.workspaces().Create(as("alice", "o1"), in, nil, nil)
	wantCode(t, err, http.StatusConflict)
	var status apierrors.APIStatus
	if !errors.As(err, &status) || status.Status().Reason != "QuotaExceeded" ||
		status.Status().Details == nil || status.Status().Details.Kind != "workspaces" ||
		!strings.Contains(err.Error(), "(3)") || strings.Contains(err.Error(), "admission webhook") {
		t.Errorf("got %v", err)
	}
	list, err := e.client.TenantsV1alpha1().Workspaces().List(t.Context(), metav1.ListOptions{})
	wantCode(t, err, 0)
	if len(list.Items) != 0 {
		t.Errorf("the refused workspace was kept: %+v", list.Items)
	}

	// Any other refusal is passed on as it is.
	refusal = "kcp is away"
	_, err = e.mgr.workspaces().Create(as("alice", "o1"), in, nil, nil)
	if err == nil || apierrors.ReasonForError(err) == "QuotaExceeded" {
		t.Errorf("got %v", err)
	}
}

// A caller that goes away while a create waits gets an error, never a
// workspace that was not read.
func TestAwaitWorkspaceOnACancelledContext(t *testing.T) {
	e := newEnv(t)
	e.org("o1")
	e.workspace("o1", "w1")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ws, err := AwaitWorkspace(ctx, e.client.TenantsV1alpha1(), "w1", time.Minute, func(*tenancyv1alpha1.Workspace) bool { return false })
	if err == nil || ws != nil {
		t.Fatalf("got %v, %v; want an error and no workspace", ws, err)
	}
	if err := e.mgr.awaitIndex(ctx, "nobody", func([]tenancyv1alpha1.MembershipIndexEntry) bool { return false }); err == nil {
		t.Fatal("awaiting an index on a cancelled context reported success")
	}
}
