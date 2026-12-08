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

package organization

import (
	"context"
	"fmt"
	"maps"
	"sort"
	"sync"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
	"github.com/railgrid/railgrid/pkg/hub/kcp"
)

// fakeKCP is the kcp side as the controllers see it: organization and child
// workspaces, Addons, and the per-user bindings in each workspace. It checks,
// on every kcp write, that the object it is made for already holds its
// finalizer.
type fakeKCP struct {
	t      *testing.T
	client client.Client

	mu sync.Mutex
	// orgs and workspaces exist in kcp; deleting marks one being removed.
	orgs       map[string]bool
	workspaces map[string]bool // org/ws
	deleting   map[string]bool // org, or org/ws
	addons     map[string]string
	bindings   map[string][]string // org/ws → identities
	revoked    []string            // org/ws/identity
	// hubBound are the workspaces the hub's export is bound in, and
	// readyWhenBound records whether each was Ready in status by then.
	hubBound map[string]bool
	// childErr fails EnsureChildWorkspace, syncErr SyncChildWorkspaceAdmins
	// and revokeErr RevokeChildWorkspaceAdmin.
	childErr, syncErr, revokeErr error
	// notReady leaves what is made in kcp not Ready yet.
	notReady bool
	// keepDeleting leaves a deleted workspace in kcp, still going.
	keepDeleting bool
	// serverTokens are the add-on server tokens issued, by org/addon;
	// serverConfigs the kubeconfigs stored in an add-on workspace, by
	// org/addon; serverCopies their copies, by org/ws/addon.
	serverTokens, serverConfigs, serverCopies map[string]string
	// copyTaken makes a copy find a Secret of its name that is not the hub's.
	copyTaken bool
	// owners are the identities of the admin-only binding, by org/ws.
	owners map[string][]string
}

func newFakeKCP(t *testing.T) *fakeKCP {
	return &fakeKCP{t: t, orgs: map[string]bool{}, workspaces: map[string]bool{}, deleting: map[string]bool{}, addons: map[string]string{}, bindings: map[string][]string{}, hubBound: map[string]bool{},
		serverTokens: map[string]string{}, serverConfigs: map[string]string{}, serverCopies: map[string]string{}}
}

func (f *fakeKCP) requireFinalizer(obj client.Object, name, finalizer string) {
	f.t.Helper()
	if err := f.client.Get(context.Background(), types.NamespacedName{Name: name}, obj); err != nil {
		f.t.Fatalf("reading %s before a kcp write: %v", name, err)
	}
	for _, fin := range obj.GetFinalizers() {
		if fin == finalizer {
			return
		}
	}
	f.t.Fatalf("a kcp write for %s happened before its finalizer was stored", name)
}

func (f *fakeKCP) EnsureOrgWorkspace(_ context.Context, org string) (bool, error) {
	f.requireFinalizer(&tenancyv1alpha1.Organization{}, org, tenancyv1alpha1.OrganizationFinalizer)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.orgs[org] = true
	return !f.notReady, nil
}

func (f *fakeKCP) DeleteOrgWorkspace(_ context.Context, org string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.orgs[org] {
		return true, nil
	}
	f.deleting[org] = true
	if f.keepDeleting {
		return false, nil
	}
	delete(f.orgs, org)
	return false, nil
}

func (f *fakeKCP) EnsureChildWorkspace(_ context.Context, org, ws string) (bool, error) {
	f.requireFinalizer(&tenancyv1alpha1.Workspace{}, ws, tenancyv1alpha1.WorkspaceFinalizer)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.childErr != nil {
		return false, f.childErr
	}
	if f.notReady {
		return false, nil
	}
	f.workspaces[org+"/"+ws] = true
	return true, nil
}

func (f *fakeKCP) EnsureHubBinding(_ context.Context, org, ws string) error {
	var stored tenancyv1alpha1.Workspace
	if err := f.client.Get(context.Background(), types.NamespacedName{Name: ws}, &stored); err == nil && stored.Status.ClusterName != "" && f.hubBound[org+"/"+ws] {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.workspaces[org+"/"+ws] {
		f.t.Errorf("the hub binding was asked for before the kcp workspace %s/%s existed", org, ws)
	}
	f.hubBound[org+"/"+ws] = true
	return nil
}

func (f *fakeKCP) GetChildWorkspace(_ context.Context, org, ws string) (*kcp.ChildWorkspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.workspaces[org+"/"+ws] {
		return nil, apierrors.NewNotFound(tenancyv1alpha1.Resource("workspaces"), ws)
	}
	return &kcp.ChildWorkspace{Name: ws, Ready: true, ClusterName: "cluster-" + ws}, nil
}

func (f *fakeKCP) SetWorkspaceDisplayName(context.Context, string, string, string) error { return nil }

func (f *fakeKCP) DeleteChildWorkspace(_ context.Context, org, ws string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := org + "/" + ws
	if !f.workspaces[key] {
		return true, nil
	}
	f.deleting[key] = true
	if !f.keepDeleting {
		delete(f.workspaces, key)
	}
	return false, nil
}

func (f *fakeKCP) EnsureAddon(_ context.Context, org, name, displayName string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.addons[org+"/"+name] = displayName
	return nil
}

func (f *fakeKCP) EnsureAddonServerToken(_ context.Context, org, addon string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.workspaces[org+"/"+addon] {
		f.t.Errorf("the server identity of %s/%s was asked for before its workspace existed", org, addon)
	}
	if f.serverTokens[org+"/"+addon] == "" {
		f.serverTokens[org+"/"+addon] = "token-" + addon
	}
	return f.serverTokens[org+"/"+addon], nil
}

func (f *fakeKCP) WriteAddonServerKubeconfig(_ context.Context, org, addon string, kubeconfig []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.serverConfigs[org+"/"+addon] = string(kubeconfig)
	return nil
}

func (f *fakeKCP) CopyAddonServerKubeconfig(_ context.Context, org, ws, addon string, kubeconfig []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.copyTaken {
		return &kcp.KubeconfigSecretRefused{}
	}
	f.serverCopies[org+"/"+ws+"/"+addon] = string(kubeconfig)
	return nil
}

func (f *fakeKCP) RemoveAddonServerKubeconfig(_ context.Context, org, ws, addon string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.serverCopies, org+"/"+ws+"/"+addon)
	return nil
}

func (f *fakeKCP) copies() map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.serverCopies)
}

func (f *fakeKCP) SyncChildWorkspaceAdmins(_ context.Context, org, ws string, ids []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.syncErr != nil {
		return f.syncErr
	}
	if !f.hubBound[org+"/"+ws] {
		f.t.Errorf("bindings written in %s/%s before the hub binding", org, ws)
	}
	f.bindings[org+"/"+ws] = append([]string(nil), ids...)
	return nil
}

func (f *fakeKCP) SyncChildWorkspaceOwners(_ context.Context, org, ws string, ids []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.owners == nil {
		f.owners = map[string][]string{}
	}
	f.owners[org+"/"+ws] = append([]string(nil), ids...)
	return nil
}

func (f *fakeKCP) ownersOf(org, ws string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.owners[org+"/"+ws]...)
}

func (f *fakeKCP) RevokeChildWorkspaceAdmin(_ context.Context, org, ws, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.revokeErr != nil {
		return f.revokeErr
	}
	f.revoked = append(f.revoked, org+"/"+ws+"/"+id)
	return nil
}

func (f *fakeKCP) bound(org, ws string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bindings[org+"/"+ws]
}

func newTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := tenancyv1alpha1.AddToScheme(s); err != nil {
		t.Fatalf("adding tenancy scheme: %v", err)
	}
	return s
}

// harness is the controllers over a fake client and a fake kcp.
type harness struct {
	t      *testing.T
	client client.Client
	kcp    *fakeKCP
	r      *Reconciler
}

func newHarness(t *testing.T, objs ...client.Object) *harness {
	t.Helper()
	c := fake.NewClientBuilder().
		WithScheme(newTestScheme(t)).
		WithObjects(objs...).
		WithStatusSubresource(&tenancyv1alpha1.User{}, &tenancyv1alpha1.Organization{}, &tenancyv1alpha1.UserMembershipIndex{}, &tenancyv1alpha1.Workspace{}, &tenancyv1alpha1.Membership{}).
		Build()
	k := newFakeKCP(t)
	k.client = c
	return &harness{t: t, client: c, kcp: k, r: &Reconciler{client: c, provisioner: k}}
}

func (h *harness) reconcileUser(name string) ctrl.Result {
	h.t.Helper()
	res, err := h.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name}})
	if err != nil {
		h.t.Fatalf("reconciling user %s: %v", name, err)
	}
	return res
}

func (h *harness) reconcileOrg(name string) (ctrl.Result, error) {
	h.t.Helper()
	return (&organizationReconciler{Reconciler: h.r}).Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name}})
}

func (h *harness) reconcileWorkspace(name string) (ctrl.Result, error) {
	h.t.Helper()
	return (&workspaceReconciler{Reconciler: h.r}).Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name}})
}

func (h *harness) get(obj client.Object, name string) error {
	return h.client.Get(context.Background(), types.NamespacedName{Name: name}, obj)
}

func (h *harness) memberships() []string {
	h.t.Helper()
	var list tenancyv1alpha1.MembershipList
	if err := h.client.List(context.Background(), &list); err != nil {
		h.t.Fatal(err)
	}
	var out []string
	for _, m := range list.Items {
		out = append(out, m.Spec.Organization+"/"+m.Spec.Workspace+"/"+m.Spec.User+"="+m.Spec.Role)
	}
	sort.Strings(out)
	return out
}

func newUser(name string) *tenancyv1alpha1.User {
	return &tenancyv1alpha1.User{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name)},
		Spec:       tenancyv1alpha1.UserSpec{Email: name + "@example.com", Name: name, RBACIdentity: "railgrid:" + name},
	}
}

func newOrg(name string, mutate ...func(*tenancyv1alpha1.Organization)) *tenancyv1alpha1.Organization {
	o := &tenancyv1alpha1.Organization{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name)},
		Spec:       tenancyv1alpha1.OrganizationSpec{DisplayName: "Org " + name},
	}
	for _, m := range mutate {
		m(o)
	}
	return o
}

func newWorkspace(org, name string, mutate ...func(*tenancyv1alpha1.Workspace)) *tenancyv1alpha1.Workspace {
	ws := &tenancyv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			UID:             types.UID("uid-" + name),
			Labels:          map[string]string{tenancyv1alpha1.MembershipOrganizationLabel: org},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: tenancyv1alpha1.SchemeGroupVersion.String(), Kind: "Organization", Name: org, UID: types.UID("uid-" + org)}},
		},
		Spec: tenancyv1alpha1.WorkspaceSpec{DisplayName: "Workspace " + name, Type: tenancyv1alpha1.WorkspaceTypeTeam, Organization: org},
	}
	for _, m := range mutate {
		m(ws)
	}
	return ws
}

func newMember(org, ws, user, role string) *tenancyv1alpha1.Membership {
	scope := tenancyv1alpha1.MembershipScopeOrg
	if ws != "" {
		scope = tenancyv1alpha1.MembershipScopeWorkspace
	}
	return &tenancyv1alpha1.Membership{
		ObjectMeta: metav1.ObjectMeta{Name: tenancyv1alpha1.MembershipName(org, ws, user), Labels: tenancyv1alpha1.MembershipLabels(org, ws, user)},
		Spec:       tenancyv1alpha1.MembershipSpec{User: user, Scope: scope, Role: role, Organization: org, Workspace: ws},
	}
}

func ready(cluster string) func(*tenancyv1alpha1.Workspace) {
	return func(ws *tenancyv1alpha1.Workspace) {
		ws.Status = tenancyv1alpha1.WorkspaceStatus{Phase: tenancyv1alpha1.WorkspacePhaseReady, ClusterName: cluster}
	}
}

func deleted(t *testing.T, h *harness, obj client.Object) {
	t.Helper()
	if err := h.client.Delete(context.Background(), obj); err != nil {
		t.Fatalf("deleting %s: %v", obj.GetName(), err)
	}
}

func ownedByUID(obj metav1.Object, uid types.UID) bool {
	for _, ref := range obj.GetOwnerReferences() {
		if ref.UID == uid {
			return true
		}
	}
	return false
}

// --- Users ---

// A User gets its finalizer, then its personal Organization, owned by it and
// named from its UID, so a retry finds the one it made.
func TestUserGetsAnOwnedPersonalOrganization(t *testing.T) {
	h := newHarness(t, newUser("alice"))
	h.reconcileUser("alice")

	var user tenancyv1alpha1.User
	if err := h.get(&user, "alice"); err != nil {
		t.Fatal(err)
	}
	if len(user.Finalizers) != 1 || user.Finalizers[0] != tenancyv1alpha1.UserFinalizer {
		t.Errorf("finalizers: %v", user.Finalizers)
	}
	if user.Status.PersonalOrg != personalOrgName(&user) {
		t.Fatalf("status.personalOrg = %q, want %q", user.Status.PersonalOrg, personalOrgName(&user))
	}
	var org tenancyv1alpha1.Organization
	if err := h.get(&org, user.Status.PersonalOrg); err != nil {
		t.Fatal(err)
	}
	if !org.Spec.Personal || org.Labels[tenancyv1alpha1.OrganizationPersonalOwnerLabel] != "alice" || !ownedByUID(&org, user.UID) {
		t.Errorf("personal organization: %+v", org.ObjectMeta)
	}

	// Again: still one.
	user.Status.PersonalOrg = ""
	if err := h.client.Status().Update(context.Background(), &user); err != nil {
		t.Fatal(err)
	}
	h.reconcileUser("alice")
	var orgs tenancyv1alpha1.OrganizationList
	if err := h.client.List(context.Background(), &orgs); err != nil {
		t.Fatal(err)
	}
	if len(orgs.Items) != 1 {
		t.Errorf("got %d organizations after a retry, want 1", len(orgs.Items))
	}
}

// The default cluster is the first workspace's, once the bootstrap is done.
func TestUserMirrorsTheDefaultCluster(t *testing.T) {
	user := newUser("alice")
	user.Status.PersonalOrg = "p"
	h := newHarness(t, user,
		newOrg("p", func(o *tenancyv1alpha1.Organization) {
			o.Spec.Personal = true
			o.Labels = map[string]string{tenancyv1alpha1.OrganizationPersonalOwnerLabel: "alice"}
			o.Status.DefaultWorkspace = "w1"
			o.Status.Conditions = []metav1.Condition{{Type: tenancyv1alpha1.OrganizationConditionInitialWorkspaceInitialized, Status: metav1.ConditionTrue, Reason: "Done", LastTransitionTime: metav1.Now()}}
		}),
		newWorkspace("p", "w1", ready("cluster-w1")))
	h.reconcileUser("alice")
	var got tenancyv1alpha1.User
	if err := h.get(&got, "alice"); err != nil {
		t.Fatal(err)
	}
	if got.Status.DefaultWorkspace != "w1" || got.Spec.DefaultCluster != "cluster-w1" {
		t.Errorf("status %+v, defaultCluster %q", got.Status, got.Spec.DefaultCluster)
	}
}

// Deleting a User removes what it held elsewhere, found from the Memberships
// that name it: the role bindings each reached (an org admin's in every
// workspace of the org, a member's in theirs), the Memberships, the personal
// Organization (waited for) and the index, then the finalizer.
func TestDeletedUserIsCleanedUpFromItsMemberships(t *testing.T) {
	user := newUser("bob")
	user.Finalizers = []string{tenancyv1alpha1.UserFinalizer}
	user.Status.PersonalOrg = "personal"
	personal := newOrg("personal", func(o *tenancyv1alpha1.Organization) {
		o.Spec.Personal = true
		o.Labels = map[string]string{tenancyv1alpha1.OrganizationPersonalOwnerLabel: "bob"}
		o.Finalizers = []string{tenancyv1alpha1.OrganizationFinalizer}
	})
	h := newHarness(t, user, personal,
		newOrg("shared"), newOrg("other"),
		newWorkspace("shared", "s1", ready("c-s1")), newWorkspace("shared", "s2", ready("c-s2")),
		newWorkspace("shared", "s3"), // no cluster yet: nothing bound there
		newWorkspace("other", "o1", ready("c-o1")), newWorkspace("other", "o2", ready("c-o2")),
		newMember("shared", "", "bob", "admin"),
		newMember("other", "o1", "bob", "member"),
		newMember("shared", "", "alice", "admin"),
		&tenancyv1alpha1.UserMembershipIndex{ObjectMeta: metav1.ObjectMeta{Name: "bob"}},
	)
	deleted(t, h, user)

	// The personal Organization is asked to go and waited for.
	h.reconcileUser("bob")
	sort.Strings(h.kcp.revoked)
	if fmt.Sprint(h.kcp.revoked) != fmt.Sprint([]string{"other/o1/railgrid:bob", "shared/s1/railgrid:bob", "shared/s2/railgrid:bob"}) {
		t.Errorf("revoked: %v", h.kcp.revoked)
	}
	if got := h.memberships(); fmt.Sprint(got) != fmt.Sprint([]string{"shared//alice=admin"}) {
		t.Errorf("memberships left: %v", got)
	}
	var org tenancyv1alpha1.Organization
	if err := h.get(&org, "personal"); err != nil || org.DeletionTimestamp == nil {
		t.Fatalf("the personal organization is not being deleted: %v %+v", err, org.ObjectMeta)
	}
	var got tenancyv1alpha1.User
	if err := h.get(&got, "bob"); err != nil {
		t.Fatalf("the user went before its personal organization: %v", err)
	}

	// Once the Organization is gone, the index goes and the User with it.
	org.Finalizers = nil
	if err := h.client.Update(context.Background(), &org); err != nil {
		t.Fatal(err)
	}
	h.reconcileUser("bob")
	if err := h.get(&tenancyv1alpha1.UserMembershipIndex{}, "bob"); !apierrors.IsNotFound(err) {
		t.Errorf("the index is still there: %v", err)
	}
	if err := h.get(&got, "bob"); !apierrors.IsNotFound(err) {
		t.Errorf("the user is still there: %v", err)
	}
}

// --- Organizations ---

func sharedOrg(name, creator string) *tenancyv1alpha1.Organization {
	return newOrg(name, func(o *tenancyv1alpha1.Organization) {
		o.Labels = map[string]string{tenancyv1alpha1.OrganizationCreatorLabel: creator}
	})
}

// A new Organization gets its finalizer before its kcp workspace (the fake
// kcp checks), then its creator's admin Membership and its first Workspace,
// both owned by it. It is ready once the projections have caught up.
func TestOrganizationBootstrap(t *testing.T) {
	h := newHarness(t, newUser("alice"), sharedOrg("o1", "alice"))
	if _, err := h.reconcileOrg("o1"); err != nil {
		t.Fatal(err)
	}
	var org tenancyv1alpha1.Organization
	if err := h.get(&org, "o1"); err != nil {
		t.Fatal(err)
	}
	if !h.kcp.orgs["o1"] {
		t.Fatal("no kcp workspace")
	}
	if fmt.Sprint(h.memberships()) != fmt.Sprint([]string{"o1//alice=admin"}) {
		t.Errorf("memberships: %v", h.memberships())
	}
	var m tenancyv1alpha1.Membership
	if err := h.get(&m, tenancyv1alpha1.MembershipName("o1", "", "alice")); err != nil || !ownedByUID(&m, org.UID) {
		t.Errorf("the creator's membership is not owned by the organization: %v %+v", err, m.OwnerReferences)
	}
	if !apimeta.IsStatusConditionTrue(org.Status.Conditions, tenancyv1alpha1.OrganizationConditionMembershipReady) {
		t.Error("MembershipReady is not True")
	}
	if apimeta.IsStatusConditionTrue(org.Status.Conditions, tenancyv1alpha1.OrganizationConditionIndexSynced) {
		t.Error("IndexSynced before the index shows the organization")
	}
	var ws tenancyv1alpha1.Workspace
	if err := h.get(&ws, org.Status.DefaultWorkspace); err != nil {
		t.Fatalf("no first workspace: %v", err)
	}
	if ws.Spec.Organization != "o1" || ws.Spec.Creator != "alice" || ws.Spec.DisplayName != defaultWorkspaceDisplayName || !ownedByUID(&ws, org.UID) {
		t.Errorf("first workspace: %+v", ws)
	}

	// The projections catch up: the index shows it, the workspace is Ready.
	if err := h.client.Create(context.Background(), &tenancyv1alpha1.UserMembershipIndex{
		ObjectMeta: metav1.ObjectMeta{Name: "alice"},
		Spec:       tenancyv1alpha1.UserMembershipIndexSpec{Entries: []tenancyv1alpha1.MembershipIndexEntry{{OrgUUID: "o1", Role: "admin"}}},
	}); err != nil {
		t.Fatal(err)
	}
	ws.Status = tenancyv1alpha1.WorkspaceStatus{Phase: tenancyv1alpha1.WorkspacePhaseReady, ClusterName: "c"}
	if err := h.client.Status().Update(context.Background(), &ws); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reconcileOrg("o1"); err != nil {
		t.Fatal(err)
	}
	if err := h.get(&org, "o1"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{tenancyv1alpha1.OrganizationConditionIndexSynced, tenancyv1alpha1.OrganizationConditionDefaultWorkspaceReady, tenancyv1alpha1.OrganizationConditionInitialWorkspaceAccessInitialized, tenancyv1alpha1.OrganizationConditionInitialWorkspaceInitialized, tenancyv1alpha1.OrganizationConditionReady} {
		if !apimeta.IsStatusConditionTrue(org.Status.Conditions, c) {
			t.Errorf("%s is not True: %+v", c, org.Status.Conditions)
		}
	}

	// After the bootstrap, what the creator removes stays removed.
	if err := h.client.Delete(context.Background(), &m); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reconcileOrg("o1"); err != nil {
		t.Fatal(err)
	}
	if got := h.memberships(); len(got) != 0 {
		t.Errorf("the bootstrap wrote the creator's membership again: %v", got)
	}
}

// Deleting an Organization removes its kcp workspace, and the Organization
// stays until kcp no longer has it.
func TestOrganizationDeletionWaitsForItsWorkspace(t *testing.T) {
	org := sharedOrg("o1", "alice")
	org.Finalizers = []string{tenancyv1alpha1.OrganizationFinalizer}
	h := newHarness(t, newUser("alice"), org)
	h.kcp.orgs["o1"] = true
	h.kcp.keepDeleting = true
	deleted(t, h, org)

	res, err := h.reconcileOrg("o1")
	if err != nil || res.RequeueAfter == 0 {
		t.Fatalf("got %+v %v, want a requeue while kcp deletes", res, err)
	}
	if !h.kcp.deleting["o1"] {
		t.Fatal("the kcp workspace was not asked to go")
	}
	if err := h.get(&tenancyv1alpha1.Organization{}, "o1"); err != nil {
		t.Fatalf("the organization went before its workspace: %v", err)
	}

	h.kcp.keepDeleting = false
	delete(h.kcp.orgs, "o1")
	if _, err := h.reconcileOrg("o1"); err != nil {
		t.Fatal(err)
	}
	if err := h.get(&tenancyv1alpha1.Organization{}, "o1"); !apierrors.IsNotFound(err) {
		t.Fatalf("the organization is still there: %v", err)
	}
}

// --- Workspaces ---

// A Workspace gets its finalizer before its kcp workspace (the fake kcp
// checks); its creator is made admin once; its bindings are its members and
// the organization's admins, nobody else; it is Ready with its cluster.
func TestWorkspaceProvisionsAndProjectsAccess(t *testing.T) {
	gone := newUser("gone-soon")
	gone.Finalizers = []string{tenancyv1alpha1.UserFinalizer}
	h := newHarness(t,
		newUser("alice"), newUser("bob"), newUser("carol"), newUser("dave"), gone,
		&tenancyv1alpha1.User{ObjectMeta: metav1.ObjectMeta{Name: "pending"}},
		newOrg("o1"),
		newWorkspace("o1", "w1", func(ws *tenancyv1alpha1.Workspace) { ws.Spec.Creator = "alice" }),
		newWorkspace("o1", "w2"),
		newMember("o1", "", "bob", "admin"),    // an org admin: bound everywhere
		newMember("o1", "", "carol", "member"), // an org member: not here
		newMember("o1", "w1", "dave", "member"),
		newMember("o1", "w2", "carol", "member"), // another workspace's
		newMember("o1", "w1", "gone-soon", "member"),
		newMember("o1", "w1", "pending", "member"), // not signed in yet
		newMember("o1", "w1", "missing", "member"),
	)
	deleted(t, h, gone)
	if _, err := h.reconcileWorkspace("w1"); err != nil {
		t.Fatal(err)
	}
	var ws tenancyv1alpha1.Workspace
	if err := h.get(&ws, "w1"); err != nil {
		t.Fatal(err)
	}
	if ws.Status.Phase != tenancyv1alpha1.WorkspacePhaseReady || ws.Status.ClusterName != "cluster-w1" {
		t.Errorf("status: %+v", ws.Status)
	}
	if !apimeta.IsStatusConditionTrue(ws.Status.Conditions, tenancyv1alpha1.WorkspaceConditionCreatorAdmitted) {
		t.Error("the creator was not admitted")
	}
	var m tenancyv1alpha1.Membership
	if err := h.get(&m, tenancyv1alpha1.MembershipName("o1", "w1", "alice")); err != nil || m.Spec.Role != "admin" || !ownedByUID(&m, ws.UID) {
		t.Errorf("the creator's membership: %v %+v", err, m)
	}
	if got := h.kcp.bound("o1", "w1"); fmt.Sprint(got) != fmt.Sprint([]string{"railgrid:alice", "railgrid:bob", "railgrid:dave"}) {
		t.Errorf("bound: %v", got)
	}
	// Only the admins hold the admin-only role: the creator and the
	// organization's admin, not the workspace's member.
	if got := h.kcp.ownersOf("o1", "w1"); fmt.Sprint(got) != fmt.Sprint([]string{"railgrid:alice", "railgrid:bob"}) {
		t.Errorf("owners: %v", got)
	}

	// The creator removed after that stays removed.
	if err := h.client.Delete(context.Background(), &m); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reconcileWorkspace("w1"); err != nil {
		t.Fatal(err)
	}
	if got := h.kcp.bound("o1", "w1"); fmt.Sprint(got) != fmt.Sprint([]string{"railgrid:bob", "railgrid:dave"}) {
		t.Errorf("bound after the creator was removed: %v", got)
	}
	if err := h.get(&m, tenancyv1alpha1.MembershipName("o1", "w1", "alice")); !apierrors.IsNotFound(err) {
		t.Errorf("the creator was admitted again: %v", err)
	}
}

func TestAddonWorkspaceGetsItsAddon(t *testing.T) {
	h := newHarness(t, newOrg("o1"), newWorkspace("o1", "addon-x", func(ws *tenancyv1alpha1.Workspace) {
		ws.Spec.Type = tenancyv1alpha1.WorkspaceTypeAddon
		ws.Spec.DisplayName = "Widgets"
	}))
	if _, err := h.reconcileWorkspace("addon-x"); err != nil {
		t.Fatal(err)
	}
	if h.kcp.addons["o1/addon-x"] != "Widgets" {
		t.Errorf("addons: %v", h.kcp.addons)
	}
}

// A workspace the plan refuses is Failed, saying why, and not retried.
func TestWorkspaceRefusedByThePlanFails(t *testing.T) {
	h := newHarness(t, newOrg("o1"), newWorkspace("o1", "w1"))
	h.kcp.childErr = fmt.Errorf("ensuring Workspace w1: admission webhook denied the request: metering: workspaces limit exceeded for account o1 (limit 3)")
	if _, err := h.reconcileWorkspace("w1"); err != nil {
		t.Fatalf("a refusal is not retried: %v", err)
	}
	var ws tenancyv1alpha1.Workspace
	if err := h.get(&ws, "w1"); err != nil {
		t.Fatal(err)
	}
	if ws.Status.Phase != tenancyv1alpha1.WorkspacePhaseFailed || ws.Status.Message == "" {
		t.Errorf("status: %+v", ws.Status)
	}
	// Any other error is retried, and the workspace stays Provisioning.
	h2 := newHarness(t, newOrg("o1"), newWorkspace("o1", "w1"))
	h2.kcp.childErr = fmt.Errorf("kcp is away")
	if _, err := h2.reconcileWorkspace("w1"); err == nil {
		t.Fatal("a failure was not retried")
	}
	if err := h2.get(&ws, "w1"); err != nil {
		t.Fatal(err)
	}
	if ws.Status.Phase != tenancyv1alpha1.WorkspacePhaseProvisioning {
		t.Errorf("status: %+v", ws.Status)
	}
}

// Deleting a Workspace removes its kcp workspace first; one whose
// Organization is going is let go at once, the Organization's finalizer
// taking the whole tree.
func TestWorkspaceDeletion(t *testing.T) {
	ws := newWorkspace("o1", "w1", ready("cluster-w1"))
	ws.Finalizers = []string{tenancyv1alpha1.WorkspaceFinalizer}
	h := newHarness(t, newOrg("o1"), ws)
	h.kcp.workspaces["o1/w1"] = true
	h.kcp.keepDeleting = true
	deleted(t, h, ws)
	res, err := h.reconcileWorkspace("w1")
	if err != nil || res.RequeueAfter == 0 || !h.kcp.deleting["o1/w1"] {
		t.Fatalf("got %+v %v, want the kcp workspace asked to go and a requeue", res, err)
	}
	h.kcp.keepDeleting = false
	delete(h.kcp.workspaces, "o1/w1")
	if _, err := h.reconcileWorkspace("w1"); err != nil {
		t.Fatal(err)
	}
	if err := h.get(&tenancyv1alpha1.Workspace{}, "w1"); !apierrors.IsNotFound(err) {
		t.Fatalf("still there: %v", err)
	}

	// Its organization going.
	ws = newWorkspace("o2", "w2", ready("cluster-w2"))
	ws.Finalizers = []string{tenancyv1alpha1.WorkspaceFinalizer}
	h = newHarness(t, ws)
	h.kcp.workspaces["o2/w2"] = true
	deleted(t, h, ws)
	if _, err := h.reconcileWorkspace("w2"); err != nil {
		t.Fatal(err)
	}
	if err := h.get(&tenancyv1alpha1.Workspace{}, "w2"); !apierrors.IsNotFound(err) || h.kcp.deleting["o2/w2"] {
		t.Fatalf("got %v, deleting=%v; want it let go without touching kcp", err, h.kcp.deleting)
	}
}

// Who a Membership or a User change reaches.
func TestWorkspaceWatchMappings(t *testing.T) {
	h := newHarness(t, newOrg("o1"), newWorkspace("o1", "w1"), newWorkspace("o1", "w2"), newWorkspace("o2", "w3"),
		newMember("o1", "", "bob", "admin"), newMember("o2", "w3", "bob", "member"))
	w := &workspaceReconciler{Reconciler: h.r}
	names := func(reqs []ctrl.Request) []string {
		var out []string
		for _, r := range reqs {
			out = append(out, r.Name)
		}
		sort.Strings(out)
		return out
	}
	if got := names(w.mapMembershipToWorkspaces(context.Background(), newMember("o1", "", "x", "member"))); fmt.Sprint(got) != "[w1 w2]" {
		t.Errorf("an organization membership maps to %v", got)
	}
	if got := names(w.mapMembershipToWorkspaces(context.Background(), newMember("o2", "w3", "x", "member"))); fmt.Sprint(got) != "[w3]" {
		t.Errorf("a workspace membership maps to %v", got)
	}
	if got := names(w.mapUserToWorkspaces(context.Background(), newUser("bob"))); fmt.Sprint(got) != "[w1 w2 w3]" {
		t.Errorf("bob maps to %v", got)
	}
}

// A workspace kcp has not made Ready yet is looked at again, not waited for.
func TestWorkspaceNotReadyIsRequeued(t *testing.T) {
	h := newHarness(t, newOrg("o1"), newWorkspace("o1", "w1"))
	h.kcp.notReady = true
	res, err := h.reconcileWorkspace("w1")
	if err != nil || res.RequeueAfter == 0 {
		t.Fatalf("got %+v %v, want a requeue", res, err)
	}
	var ws tenancyv1alpha1.Workspace
	if err := h.get(&ws, "w1"); err != nil {
		t.Fatal(err)
	}
	if ws.Status.Phase != tenancyv1alpha1.WorkspacePhaseProvisioning || ws.Status.ClusterName != "" {
		t.Errorf("status: %+v", ws.Status)
	}
	if h.kcp.hubBound["o1/w1"] {
		t.Error("the hub binding was made in a workspace that is not Ready")
	}
}

// A Ready workspace whose bindings fail to sync stays Ready with its
// cluster: the failure is in its message, and retried.
func TestReadyWorkspaceStaysReadyWhenASyncFails(t *testing.T) {
	ws := newWorkspace("o1", "w1", ready("cluster-w1"))
	ws.Finalizers = []string{tenancyv1alpha1.WorkspaceFinalizer}
	h := newHarness(t, newOrg("o1"), ws, newUser("bob"), newMember("o1", "w1", "bob", "member"))
	h.kcp.workspaces["o1/w1"] = true
	h.kcp.syncErr = fmt.Errorf("kcp is away")
	if _, err := h.reconcileWorkspace("w1"); err == nil {
		t.Fatal("a failed sync was not retried")
	}
	var got tenancyv1alpha1.Workspace
	if err := h.get(&got, "w1"); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != tenancyv1alpha1.WorkspacePhaseReady || got.Status.ClusterName != "cluster-w1" || got.Status.Message != "kcp is away" {
		t.Errorf("status: %+v", got.Status)
	}
	// The access controller fails the same way, and recovers.
	if _, err := (&accessReconciler{Reconciler: h.r}).Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "w1"}}); err == nil {
		t.Fatal("the access controller swallowed the failure")
	}
	h.kcp.syncErr = nil
	if _, err := h.reconcileWorkspace("w1"); err != nil {
		t.Fatal(err)
	}
	if err := h.get(&got, "w1"); err != nil {
		t.Fatal(err)
	}
	if got.Status.Message != "" || fmt.Sprint(h.kcp.bound("o1", "w1")) != "[railgrid:bob]" {
		t.Errorf("after recovery: %+v, bound %v", got.Status, h.kcp.bound("o1", "w1"))
	}
}

// The access controller binds in Ready workspaces only; a workspace still
// being made is bound by its own reconciler before it is called Ready.
func TestAccessFollowsMembershipsOfReadyWorkspaces(t *testing.T) {
	ws := newWorkspace("o1", "w1", ready("cluster-w1"))
	h := newHarness(t, newOrg("o1"), ws, newWorkspace("o1", "w2"), newUser("bob"),
		newMember("o1", "w1", "bob", "member"), newMember("o1", "w2", "bob", "member"))
	h.kcp.hubBound["o1/w1"] = true
	access := &accessReconciler{Reconciler: h.r}
	for _, name := range []string{"w1", "w2"} {
		if _, err := access.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: name}}); err != nil {
			t.Fatal(err)
		}
	}
	if fmt.Sprint(h.kcp.bound("o1", "w1")) != "[railgrid:bob]" || h.kcp.bound("o1", "w2") != nil {
		t.Errorf("bound: w1 %v, w2 %v", h.kcp.bound("o1", "w1"), h.kcp.bound("o1", "w2"))
	}
}

// A failing revoke holds the User, with its Memberships, until it succeeds.
func TestDeletedUserWaitsForItsRevocations(t *testing.T) {
	user := newUser("bob")
	user.Finalizers = []string{tenancyv1alpha1.UserFinalizer}
	h := newHarness(t, user, newOrg("shared"), newWorkspace("shared", "s1", ready("c-s1")), newMember("shared", "s1", "bob", "member"))
	deleted(t, h, user)
	h.kcp.revokeErr = fmt.Errorf("kcp is away")
	if _, err := h.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "bob"}}); err == nil {
		t.Fatal("a failed revoke was not retried")
	}
	if got := h.memberships(); len(got) != 1 {
		t.Errorf("memberships went before their bindings: %v", got)
	}
	if err := h.get(&tenancyv1alpha1.User{}, "bob"); err != nil {
		t.Fatalf("the user went before its bindings: %v", err)
	}
	h.kcp.revokeErr = nil
	h.reconcileUser("bob")
	if err := h.get(&tenancyv1alpha1.User{}, "bob"); !apierrors.IsNotFound(err) {
		t.Errorf("the user is still there: %v", err)
	}
}

// A workspace being deleted takes its bindings with it: a deleted User's
// cleanup does not reach into it.
func TestDeletedUserSkipsWorkspacesBeingDeleted(t *testing.T) {
	user := newUser("bob")
	user.Finalizers = []string{tenancyv1alpha1.UserFinalizer}
	going := newWorkspace("shared", "s1", ready("c-s1"))
	going.Finalizers = []string{tenancyv1alpha1.WorkspaceFinalizer}
	h := newHarness(t, user, newOrg("shared"), going, newMember("shared", "", "bob", "admin"))
	deleted(t, h, going)
	deleted(t, h, user)
	h.kcp.revokeErr = fmt.Errorf("refused: the workspace is going")
	h.reconcileUser("bob")
	if err := h.get(&tenancyv1alpha1.User{}, "bob"); !apierrors.IsNotFound(err) {
		t.Errorf("the user is held by a workspace being deleted: %v", err)
	}
}

// An Organization whose kcp workspace is not Ready yet is looked at again.
func TestOrganizationWorkspaceNotReadyIsRequeued(t *testing.T) {
	h := newHarness(t, newUser("alice"), sharedOrg("o1", "alice"))
	h.kcp.notReady = true
	res, err := h.reconcileOrg("o1")
	if err != nil || res.RequeueAfter == 0 {
		t.Fatalf("got %+v %v, want a requeue", res, err)
	}
	var org tenancyv1alpha1.Organization
	if err := h.get(&org, "o1"); err != nil {
		t.Fatal(err)
	}
	if c := apimeta.FindStatusCondition(org.Status.Conditions, tenancyv1alpha1.OrganizationConditionWorkspaceReady); c == nil || c.Status != metav1.ConditionFalse || c.Reason != reasonAwaitingWorkspace {
		t.Errorf("WorkspaceReady: %+v", c)
	}
	// The creator's access is published before kcp is done.
	if !apimeta.IsStatusConditionTrue(org.Status.Conditions, tenancyv1alpha1.OrganizationConditionMembershipReady) {
		t.Error("MembershipReady waits on kcp")
	}
}
