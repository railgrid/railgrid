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

package addonrequest

import (
	"context"
	"fmt"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	tenancyv1alpha1 "github.com/railgrid/railgrid/apis/tenancy/v1alpha1"
)

const (
	teamCluster = "team-cluster"
	org         = "o1"
	team        = "w1"
	addonName   = "addon-1"
)

// fakeExtensions is the extensions API as the reconciler sees it.
type fakeExtensions struct {
	users     map[string]string // username → User
	refuse    string            // AdmitAddonRequest's refusal
	stored    map[string]*tenancyv1alpha1.Workspace
	published bool
	bindings  map[string]bool // addon → served
	bindAs    []string
	deleteErr error
	bindErr   error // BindAddon's error once published
	deleted   []string
	unbound   []string
}

func newFakeExtensions() *fakeExtensions {
	return &fakeExtensions{users: map[string]string{"railgrid:alice": "alice"}, stored: map[string]*tenancyv1alpha1.Workspace{}, bindings: map[string]bool{}}
}

func (f *fakeExtensions) UserOf(_ context.Context, username string) (string, error) {
	return f.users[username], nil
}

func (f *fakeExtensions) AdmitAddonRequest(_ context.Context, user, o, t string) (string, error) {
	if user != "alice" || o != org || t != team {
		return "unexpected admission " + user + " " + o + " " + t, nil
	}
	return f.refuse, nil
}

func (f *fakeExtensions) StoreAddonWorkspace(_ context.Context, user, o, name, displayName, t string, meta func(*metav1.ObjectMeta)) (*tenancyv1alpha1.Workspace, error) {
	if existing := f.stored[name]; existing != nil {
		return existing, nil
	}
	ws := &tenancyv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name)},
		Spec: tenancyv1alpha1.WorkspaceSpec{Organization: o, Creator: user, DisplayName: displayName,
			AddonServer: &tenancyv1alpha1.WorkspaceAddonServer{Workspace: t}},
	}
	meta(&ws.ObjectMeta)
	f.stored[name] = ws
	return ws, nil
}

func (f *fakeExtensions) StoredAddonWorkspace(_ context.Context, name string) (*tenancyv1alpha1.Workspace, error) {
	if ws := f.stored[name]; ws != nil {
		return ws, nil
	}
	return nil, apierrors.NewNotFound(tenancyv1alpha1.Resource("workspaces"), name)
}

func (f *fakeExtensions) DeleteAddonWorkspace(_ context.Context, _, name string, _ types.UID) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted = append(f.deleted, name)
	if ws := f.stored[name]; ws != nil {
		now := metav1.Now()
		ws.DeletionTimestamp = &now
	}
	return nil
}

func (f *fakeExtensions) BindAddon(_ context.Context, user, _, _, addon string) (bool, string, error) {
	f.bindAs = append(f.bindAs, user)
	if !f.published {
		return false, "", nil
	}
	if f.bindErr != nil {
		return true, "", f.bindErr
	}
	if _, ok := f.bindings[addon]; !ok {
		f.bindings[addon] = false
	}
	return true, "", nil
}

func (f *fakeExtensions) AddonBinding(_ context.Context, _, _, addon string) (bool, bool, error) {
	served, ok := f.bindings[addon]
	return ok, served, nil
}

func (f *fakeExtensions) UnbindAddon(_ context.Context, _, _, addon string) error {
	f.unbound = append(f.unbound, addon)
	delete(f.bindings, addon)
	return nil
}

type fakeWorkspaces map[string][2]string

func (f fakeWorkspaces) WorkspaceOfCluster(_ context.Context, cluster string) (string, string, bool, error) {
	ws, ok := f[cluster]
	return ws[0], ws[1], ok, nil
}

type harness struct {
	t   *testing.T
	ext *fakeExtensions
	cl  client.Client
	r   *reconciler
}

func newHarness(t *testing.T, objs ...client.Object) *harness {
	ext := newFakeExtensions()
	cl := fake.NewClientBuilder().WithScheme(NewScheme()).WithObjects(objs...).
		WithStatusSubresource(&extensionsv1alpha1.AddonRequest{}).Build()
	r := newReconciler(ext, fakeWorkspaces{teamCluster: {org, team}, "addon-cluster": {org, "addon-x"}})
	r.newName = func() string { return addonName }
	return &harness{t: t, ext: ext, cl: cl, r: r}
}

func request(name, author string, bind bool) *extensionsv1alpha1.AddonRequest {
	ar := &extensionsv1alpha1.AddonRequest{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name)},
		Spec:       extensionsv1alpha1.AddonRequestSpec{DisplayName: "Greetings", Bind: bind},
	}
	if author != "" {
		ar.Annotations = map[string]string{extensionsv1alpha1.AddonRequestAuthorAnnotation: author}
	}
	return ar
}

func (h *harness) reconcile(cluster, name string) *extensionsv1alpha1.AddonRequest {
	h.t.Helper()
	if _, err := h.r.reconcile(context.Background(), h.cl, cluster, name); err != nil {
		h.t.Fatalf("reconcile: %v", err)
	}
	return h.get(name)
}

func (h *harness) get(name string) *extensionsv1alpha1.AddonRequest {
	h.t.Helper()
	var ar extensionsv1alpha1.AddonRequest
	if err := h.cl.Get(context.Background(), client.ObjectKey{Name: name}, &ar); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		h.t.Fatal(err)
	}
	return &ar
}

// readyServer makes the stored add-on workspace Ready with its server's
// kubeconfig written, as the organization controller would.
func (h *harness) readyServer() {
	ws := h.ext.stored[addonName]
	ws.Status.Phase, ws.Status.ClusterName = tenancyv1alpha1.WorkspacePhaseReady, "addon-cluster"
	apimeta.SetStatusCondition(&ws.Status.Conditions, metav1.Condition{
		Type: tenancyv1alpha1.WorkspaceConditionAddonServerKubeconfig, Status: metav1.ConditionTrue,
		Reason: "Written", Message: extensionsv1alpha1.ServerKubeconfigSecretName(addonName),
	})
}

func TestAddonRequestMakesTheAddonForItsAuthor(t *testing.T) {
	h := newHarness(t, request("greetings", "railgrid:alice", true))

	ar := h.reconcile(teamCluster, "greetings")
	if ar.Status.Addon != addonName || ar.Status.Author != "alice" || ar.Status.Phase != extensionsv1alpha1.AddonRequestPhaseProvisioning {
		t.Fatalf("the name is chosen and recorded first: %+v", ar.Status)
	}
	if len(h.ext.stored) != 0 {
		t.Fatal("something was made before the name was recorded")
	}
	if !containsString(ar.Finalizers, extensionsv1alpha1.AddonRequestFinalizer) {
		t.Errorf("no finalizer: %v", ar.Finalizers)
	}

	ar = h.reconcile(teamCluster, "greetings")
	ws := h.ext.stored[addonName]
	if ws == nil || ws.Spec.Creator != "alice" || ws.Spec.AddonServer.Workspace != team || !madeBy(ws, teamCluster, ar) {
		t.Fatalf("the add-on workspace: %+v", ws)
	}
	if ar.Status.Phase != extensionsv1alpha1.AddonRequestPhaseProvisioning || ar.Status.Binding != "" {
		t.Errorf("before the workspace is Ready: %+v", ar.Status)
	}

	h.readyServer()
	res, err := h.r.reconcile(context.Background(), h.cl, teamCluster, "greetings")
	if err != nil {
		t.Fatal(err)
	}
	ar = h.get("greetings")
	if ar.Status.Phase != extensionsv1alpha1.AddonRequestPhaseReady || ar.Status.ClusterName != "addon-cluster" ||
		ar.Status.KubeconfigSecret != extensionsv1alpha1.ServerKubeconfigSecretName(addonName) {
		t.Fatalf("ready: %+v", ar.Status)
	}
	if ar.Status.Binding != extensionsv1alpha1.AddonRequestBindingWaiting || res.RequeueAfter == 0 {
		t.Errorf("an unpublished add-on is waited for: %+v %+v", ar.Status, res)
	}

	h.ext.published = true
	ar = h.reconcile(teamCluster, "greetings")
	if ar.Status.Binding != extensionsv1alpha1.AddonRequestBindingBinding {
		t.Errorf("binding: %+v", ar.Status)
	}
	h.ext.bindings[addonName] = true
	ar = h.reconcile(teamCluster, "greetings")
	if ar.Status.Binding != extensionsv1alpha1.AddonRequestBindingBound || !apimeta.IsStatusConditionTrue(ar.Status.Conditions, extensionsv1alpha1.AddonRequestConditionBound) {
		t.Errorf("bound: %+v", ar.Status)
	}
	for _, who := range h.ext.bindAs {
		if who != "alice" {
			t.Errorf("bound as %q, not the author", who)
		}
	}

	// kcp removing the binding (the hub moving it to the add-on's new
	// export) is waited for without an error: its removal is an event of
	// the binding.
	h.ext.bindErr = apierrors.NewConflict(schema.GroupResource{Group: "apis.kcp.io", Resource: "apibindings"}, addonName, fmt.Errorf("the add-on is still being unbound"))
	ar = h.reconcile(teamCluster, "greetings")
	if ar.Status.Binding != extensionsv1alpha1.AddonRequestBindingBinding || apimeta.IsStatusConditionTrue(ar.Status.Conditions, extensionsv1alpha1.AddonRequestConditionBound) {
		t.Errorf("while the old binding goes: %+v", ar.Status)
	}
	h.ext.bindErr = nil
	ar = h.reconcile(teamCluster, "greetings")
	if ar.Status.Binding != extensionsv1alpha1.AddonRequestBindingBound {
		t.Errorf("bound again: %+v", ar.Status)
	}

	// Not binding any more unbinds it here.
	ar.Spec.Bind = false
	if err := h.cl.Update(context.Background(), ar); err != nil {
		t.Fatal(err)
	}
	ar = h.reconcile(teamCluster, "greetings")
	if ar.Status.Binding != "" || len(h.ext.unbound) != 1 {
		t.Errorf("unbinding: %+v %v", ar.Status, h.ext.unbound)
	}
}

func TestAddonRequestRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, cluster, author, refuse string
	}{
		{name: "no author", cluster: teamCluster},
		{name: "an author with no account", cluster: teamCluster, author: "system:serviceaccount:default:tools"},
		{name: "the rules refuse the author", cluster: teamCluster, author: "railgrid:alice", refuse: "you do not administer the workspace w1"},
		{name: "an add-on's own workspace", cluster: "addon-cluster", author: "railgrid:alice"},
		{name: "no workspace of an organization", cluster: "elsewhere", author: "railgrid:alice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, request("x", tc.author, false))
			h.ext.refuse = tc.refuse
			ar := h.reconcile(tc.cluster, "x")
			if ar.Status.Phase != extensionsv1alpha1.AddonRequestPhaseFailed || ar.Status.Addon != "" || len(h.ext.stored) != 0 {
				t.Fatalf("status: %+v, stored %v", ar.Status, h.ext.stored)
			}
			if tc.refuse != "" && ar.Status.Message != tc.refuse {
				t.Errorf("message %q, want %q", ar.Status.Message, tc.refuse)
			}
			// Failed stays failed.
			h.ext.refuse = ""
			if ar = h.reconcile(tc.cluster, "x"); ar.Status.Phase != extensionsv1alpha1.AddonRequestPhaseFailed || len(h.ext.stored) != 0 {
				t.Errorf("a Failed request was tried again: %+v", ar.Status)
			}
		})
	}
}

func TestAddonRequestNameTakenBySomeoneElse(t *testing.T) {
	h := newHarness(t, request("greetings", "railgrid:alice", false))
	h.reconcile(teamCluster, "greetings")
	h.ext.stored[addonName] = &tenancyv1alpha1.Workspace{ObjectMeta: metav1.ObjectMeta{Name: addonName}}
	if ar := h.reconcile(teamCluster, "greetings"); ar.Status.Phase != extensionsv1alpha1.AddonRequestPhaseFailed {
		t.Errorf("an add-on workspace it did not make was taken for its own: %+v", ar.Status)
	}
}

func TestAddonRequestDeletionRemovesTheAddon(t *testing.T) {
	h := newHarness(t, request("greetings", "railgrid:alice", true))
	h.reconcile(teamCluster, "greetings")
	h.reconcile(teamCluster, "greetings")
	h.readyServer()
	h.ext.published = true
	h.reconcile(teamCluster, "greetings")

	if err := h.cl.Delete(context.Background(), h.get("greetings")); err != nil {
		t.Fatal(err)
	}
	// Bound elsewhere: the deletion waits and says why.
	h.ext.deleteErr = apierrors.NewConflict(tenancyv1alpha1.Resource("workspaces"), addonName, errBoundElsewhere)
	if _, err := h.r.reconcile(context.Background(), h.cl, teamCluster, "greetings"); err == nil {
		t.Fatal("the deletion went ahead while the add-on is bound elsewhere")
	}
	if ar := h.get("greetings"); ar == nil || ar.Status.Message == "" {
		t.Fatalf("the waiting deletion says nothing: %+v", ar)
	}
	if len(h.ext.unbound) == 0 {
		t.Error("the binding here was kept")
	}

	h.ext.deleteErr = nil
	h.reconcile(teamCluster, "greetings")
	if len(h.ext.deleted) != 1 {
		t.Fatalf("deleted: %v", h.ext.deleted)
	}
	if h.get("greetings") == nil {
		t.Fatal("the finalizer went before the add-on workspace did")
	}
	delete(h.ext.stored, addonName)
	h.reconcile(teamCluster, "greetings")
	if ar := h.get("greetings"); ar != nil {
		t.Errorf("the request is still there: %+v", ar)
	}
}

var errBoundElsewhere = apierrors.NewBadRequest("bound in w2")

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
