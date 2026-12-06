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
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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

func TestWorkspacesSeenByRole(t *testing.T) {
	e := newEnv(t)
	for _, u := range []string{"alice", "bob", "carol"} {
		e.user(u)
	}
	e.org("o1")
	e.org("o2")
	for _, w := range []string{"w1", "w2", "w3"} {
		e.workspace("o1", w)
	}
	e.ops.workspaces["o1"]["w3"].Terminating = true
	e.join("alice", "o1", "", admin)
	e.join("alice", "o1", "w2", member)
	e.join("bob", "o1", "", member)
	e.join("bob", "o1", "w1", member)
	e.join("bob", "o1", "w3", member)
	e.join("carol", "o2", "", admin)
	ws := e.mgr.workspaces()

	// An organization admin sees every workspace, a member their own; one
	// kcp is still removing is already gone.
	equal(t, "admin", workspaceNames(t, ws, "alice", "o1"), []string{"w1=admin", "w2=member"})
	equal(t, "member", workspaceNames(t, ws, "bob", "o1"), []string{"w1=member"})

	_, err := ws.List(as("carol", "o1"), nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = ws.Get(as("bob", "o1"), "w2", nil)
	wantCode(t, err, http.StatusForbidden)
	_, err = ws.Get(as("bob", "o1"), "w3", nil)
	wantCode(t, err, http.StatusNotFound)
	obj, err := ws.Get(as("bob", "o1"), "w1", nil)
	wantCode(t, err, 0)
	got := obj.(*tenancyv1alpha1.Workspace)
	if got.Spec.DisplayName != "Workspace w1" || got.Status.Phase != tenancyv1alpha1.WorkspacePhaseReady || got.Status.ClusterName != "cluster-w1" || got.ResourceVersion == "" {
		t.Errorf("served workspace: %+v", got)
	}

	// Workspaces belong to an organization: no other address serves them.
	_, err = ws.List(as("alice"), nil)
	wantCode(t, err, http.StatusBadRequest)
	_, err = ws.List(as("alice", "o1:w1"), nil)
	wantCode(t, err, http.StatusBadRequest)
}

// The platform's view of an organization's workspaces is what an organization
// admin is served, without a role, and needs no membership at all.
func TestOrganizationWorkspaces(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.org("o1")
	for _, w := range []string{"w1", "w2", "w3", "addon-1"} {
		e.workspace("o1", w)
	}
	e.ops.workspaces["o1"]["w3"].Terminating = true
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

// An organization's first workspace is shown, but not entered, until the
// bootstrap controller has granted access to it.
func TestFirstWorkspaceIsProvisioningUntilInitialized(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.org("o1", func(o *tenancyv1alpha1.Organization) { o.Status.DefaultWorkspace = "w1" })
	e.workspace("o1", "w1")
	e.workspace("o1", "w2")
	e.join("alice", "o1", "", admin)
	ws := e.mgr.workspaces()

	phase := func(name string) (string, string) {
		obj, err := ws.Get(as("alice", "o1"), name, nil)
		wantCode(t, err, 0)
		return obj.(*tenancyv1alpha1.Workspace).Status.Phase, obj.(*tenancyv1alpha1.Workspace).Status.ClusterName
	}
	if p, c := phase("w1"); p != tenancyv1alpha1.WorkspacePhaseProvisioning || c != "" {
		t.Errorf("first workspace before handoff: %s %q", p, c)
	}
	if p, c := phase("w2"); p != tenancyv1alpha1.WorkspacePhaseReady || c == "" {
		t.Errorf("another workspace: %s %q", p, c)
	}

	org, err := e.client.TenantsV1alpha1().Organizations().Get(t.Context(), "o1", metav1.GetOptions{})
	wantCode(t, err, 0)
	org.Status.Conditions = []metav1.Condition{{Type: tenancyv1alpha1.OrganizationConditionInitialWorkspaceInitialized, Status: metav1.ConditionTrue}}
	_, err = e.client.TenantsV1alpha1().Organizations().Update(t.Context(), org, metav1.UpdateOptions{})
	wantCode(t, err, 0)
	if p, c := phase("w1"); p != tenancyv1alpha1.WorkspacePhaseReady || c == "" {
		t.Errorf("first workspace after handoff: %s %q", p, c)
	}

	// kcp has not finished making it yet.
	e.ops.workspaces["o1"]["w2"].Ready = false
	if p, c := phase("w2"); p != tenancyv1alpha1.WorkspacePhaseProvisioning || c != "" {
		t.Errorf("workspace kcp is still preparing: %s %q", p, c)
	}
}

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
	if created.Spec.DisplayName != "Team" || created.Annotations[tenancyv1alpha1.CallerRoleAnnotation] != admin {
		t.Errorf("served: %+v", created)
	}
	// The creator administers it, and so does every organization admin.
	want := []string{"locked/=member", "o1/=member", "o1/" + created.Name + "=admin"}
	sort.Strings(want)
	equal(t, "bob's rows", e.rows("bob"), want)
	for _, who := range []string{"alice", "bob"} {
		if !e.ops.bound("o1", created.Name, who) {
			t.Errorf("%s has no role binding in the new workspace", who)
		}
	}
	if e.ops.bound("o1", created.Name, "carol") {
		t.Error("carol was bound in a workspace of an organization she is not in")
	}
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
	if got.Spec.DisplayName != "Renamed" || e.ops.workspaces["o1"]["w1"].DisplayName != "Renamed" {
		t.Errorf("not renamed: %+v", got)
	}
}

// Deleting a workspace is final: it is gone, and so is every member's row.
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

	wantCode(t, remove(as("bob", "o1"), ws, "w1"), http.StatusForbidden)
	wantCode(t, remove(as("carol", "o1"), ws, "w2"), http.StatusForbidden)
	wantCode(t, remove(as("carol", "o1"), ws, "w1"), 0)
	if _, still := e.ops.workspaces["o1"]["w1"]; still {
		t.Error("the workspace is still there")
	}
	equal(t, "bob's rows", e.rows("bob"), []string{"o1/=member", "o1/w2=member"})
	equal(t, "carol's rows", e.rows("carol"), []string{"o1/=member"})
	// An organization admin needs no row of their own.
	wantCode(t, remove(as("alice", "o1"), ws, "w2"), 0)
	equal(t, "bob's rows", e.rows("bob"), []string{"o1/=member"})
}

// An add-on workspace is a workspace of the organization like any other to
// look at, but it exists through its add-on request, not through this
// resource.
func TestAddonWorkspaceIsServedNotManaged(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.org("o1")
	e.workspace("o1", "w1")
	e.workspace("o1", "addon-1")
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
	if _, err := e.ops.GetChildWorkspace(t.Context(), "o1", "addon-1"); err != nil {
		t.Fatalf("the add-on workspace after the refused delete: %v", err)
	}
}

// A workspace metering refuses is answered as the plan's limit, not as kcp's
// admission sentence.
func TestCreateWorkspacePlanLimit(t *testing.T) {
	e := newEnv(t)
	e.user("alice")
	e.org("o1")
	e.join("alice", "o1", "", admin)
	in := &tenancyv1alpha1.Workspace{Spec: tenancyv1alpha1.WorkspaceSpec{DisplayName: "Team"}}

	e.ops.ensureWorkspaceErr = fmt.Errorf("ensuring Workspace x in org o1: %w", errors.New(
		`admission webhook "enforce.metering.railgrid.ai" denied the request: metering: workspaces limit exceeded for account o1 (limit 3)`))
	_, err := e.mgr.workspaces().Create(as("alice", "o1"), in, nil, nil)
	wantCode(t, err, http.StatusConflict)
	var status apierrors.APIStatus
	if !errors.As(err, &status) || status.Status().Reason != "QuotaExceeded" ||
		status.Status().Details == nil || status.Status().Details.Kind != "workspaces" ||
		!strings.Contains(err.Error(), "(3)") || strings.Contains(err.Error(), "admission webhook") {
		t.Errorf("got %v", err)
	}

	// Any other failure is passed on as it is.
	e.ops.ensureWorkspaceErr = errors.New("kcp is away")
	_, err = e.mgr.workspaces().Create(as("alice", "o1"), in, nil, nil)
	if err == nil || apierrors.ReasonForError(err) == "QuotaExceeded" {
		t.Errorf("got %v", err)
	}
}
