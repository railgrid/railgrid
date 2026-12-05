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

package workloadidentity

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"
)

const (
	testCluster = "ws1"
	testAddon   = "agents"
	testPrefix  = "agent"
)

type fixture struct {
	t  *testing.T
	ws *workspace
	r  *Reconciler
}

func newFixture(t *testing.T, objects ...client.Object) *fixture {
	t.Helper()
	ws := newWorkspace(testCluster, objects...)
	r, err := newReconciler(ws, newScheme(), Options{Owner: &widget{}, AddonName: testAddon, Prefix: testPrefix})
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, ws: ws, r: r}
}

func (f *fixture) reconcile(name string) {
	f.t.Helper()
	req := mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: client.ObjectKey{Name: name}}}
	if _, err := f.r.Reconcile(f.t.Context(), req); err != nil {
		f.t.Fatalf("Reconcile %s: %v", name, err)
	}
}

func (f *fixture) widget(name string) *widget {
	f.t.Helper()
	w := &widget{}
	if err := f.ws.client.Get(f.t.Context(), client.ObjectKey{Name: name}, w); err != nil {
		f.t.Fatal(err)
	}
	return w
}

func (f *fixture) account(name string) *corev1.ServiceAccount {
	f.t.Helper()
	sa := &corev1.ServiceAccount{}
	if err := f.ws.client.Get(f.t.Context(), client.ObjectKey{Namespace: Namespace, Name: name}, sa); err != nil {
		f.t.Fatalf("ServiceAccount %s: %v", name, err)
	}
	return sa
}

// assertOwned checks the ServiceAccount is inside the add-on's claim and
// owned by exactly this incarnation of the widget, which is what kcp's
// garbage collector removes it by.
func (f *fixture) assertOwned(sa *corev1.ServiceAccount, owner *widget) {
	f.t.Helper()
	if sa.Labels[OwnerLabel] != testAddon {
		f.t.Errorf("ServiceAccount %s is outside the add-on's claim: labels %v", sa.Name, sa.Labels)
	}
	want := metav1.OwnerReference{APIVersion: widgetGV.String(), Kind: "widget", Name: owner.Name, UID: owner.UID}
	if len(sa.OwnerReferences) != 1 {
		f.t.Fatalf("ServiceAccount %s has owners %+v", sa.Name, sa.OwnerReferences)
	}
	got := sa.OwnerReferences[0]
	if got.APIVersion != want.APIVersion || got.Kind != want.Kind || got.Name != want.Name || got.UID != want.UID || got.Controller == nil || !*got.Controller {
		f.t.Errorf("ServiceAccount %s is owned by %+v, want %+v as controller", sa.Name, got, want)
	}
	if got.BlockOwnerDeletion != nil && *got.BlockOwnerDeletion {
		f.t.Error("blockOwnerDeletion needs update on the owner's finalizers, which the add-on does not claim")
	}
}

func newWidget(name string, uid types.UID) *widget {
	return &widget{ObjectMeta: metav1.ObjectMeta{Name: name, UID: uid}}
}

// A widget gets one ServiceAccount, recorded on its status; reconciling
// again changes nothing.
func TestReconcileCreatesAndRecords(t *testing.T) {
	f := newFixture(t, newWidget("alpha", "uid-1"))
	f.reconcile("alpha")

	name := Name(testPrefix, "alpha", "uid-1")
	sa := f.account(name)
	f.assertOwned(sa, f.widget("alpha"))
	if ns, n := f.widget("alpha").ServiceAccount(); ns != Namespace || n != name {
		t.Fatalf("status records %s/%s, want %s/%s", ns, n, Namespace, name)
	}

	before := f.widget("alpha").ResourceVersion
	f.reconcile("alpha")
	if after := f.widget("alpha").ResourceVersion; after != before {
		t.Errorf("a second reconcile rewrote the widget: %s -> %s", before, after)
	}
	if again := f.account(name); again.ResourceVersion != sa.ResourceVersion {
		t.Errorf("a second reconcile rewrote the ServiceAccount")
	}
	list := &corev1.ServiceAccountList{}
	if err := f.ws.client.List(t.Context(), list); err != nil || len(list.Items) != 1 {
		t.Fatalf("ServiceAccounts = %d, %v; want exactly one", len(list.Items), err)
	}
}

// A ServiceAccount deleted by hand is created again; one relabelled or
// disowned by hand is put back.
func TestReconcileRepairsDrift(t *testing.T) {
	f := newFixture(t, newWidget("alpha", "uid-1"))
	f.reconcile("alpha")
	name := Name(testPrefix, "alpha", "uid-1")

	if err := f.ws.client.Delete(t.Context(), f.account(name)); err != nil {
		t.Fatal(err)
	}
	f.reconcile("alpha")
	f.assertOwned(f.account(name), f.widget("alpha"))

	sa := f.account(name)
	sa.Labels = map[string]string{OwnerLabel: "someone-else", "team": "blue"}
	sa.OwnerReferences = []metav1.OwnerReference{{APIVersion: "v1", Kind: "ConfigMap", Name: "x", UID: "uid-x"}}
	if err := f.ws.client.Update(t.Context(), sa); err != nil {
		t.Fatal(err)
	}
	f.reconcile("alpha")
	repaired := f.account(name)
	f.assertOwned(repaired, f.widget("alpha"))
	if repaired.Labels["team"] != "blue" {
		t.Errorf("a label someone else added was dropped: %v", repaired.Labels)
	}

	// The status pointing elsewhere is put back too.
	w := f.widget("alpha")
	w.SetServiceAccount(Namespace, "elsewhere")
	if err := f.ws.client.Status().Update(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	f.reconcile("alpha")
	if _, n := f.widget("alpha").ServiceAccount(); n != name {
		t.Errorf("status records %s, want %s", n, name)
	}
}

// A ServiceAccount the claim no longer reaches cannot be repaired. kcp
// answers it as not found and refuses to create it again; the reconciler says
// so instead of claiming success.
func TestReconcileReportsAccountOutsideClaim(t *testing.T) {
	f := newFixture(t, newWidget("alpha", "uid-1"))
	f.r.clusters = hidden{f.ws}
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: Namespace, Name: Name(testPrefix, "alpha", "uid-1")}}
	if err := f.ws.client.Create(t.Context(), sa); err != nil {
		t.Fatal(err)
	}
	req := mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: client.ObjectKey{Name: "alpha"}}}
	if _, err := f.r.Reconcile(t.Context(), req); err == nil || !strings.Contains(err.Error(), "outside the add-on's reach") {
		t.Fatalf("Reconcile = %v, want the ServiceAccount reported outside the claim", err)
	}
}

// The owner going is kcp's garbage collector's business: the reconciler
// neither recreates nor touches the ServiceAccount of a widget that is gone
// or going.
func TestReconcileLeavesDeletionToGarbageCollector(t *testing.T) {
	going := newWidget("beta", "uid-2")
	going.Finalizers = []string{"test/hold"}
	f := newFixture(t, newWidget("alpha", "uid-1"), going)
	f.reconcile("alpha")
	f.reconcile("beta")
	alpha := Name(testPrefix, "alpha", "uid-1")
	beta := Name(testPrefix, "beta", "uid-2")

	if err := f.ws.client.Delete(t.Context(), f.widget("alpha")); err != nil {
		t.Fatal(err)
	}
	sa := f.account(alpha)
	f.reconcile("alpha")
	if after := f.account(alpha); after.ResourceVersion != sa.ResourceVersion {
		t.Error("the ServiceAccount of a deleted widget was rewritten")
	}

	if err := f.ws.client.Delete(t.Context(), f.account(beta)); err != nil {
		t.Fatal(err)
	}
	if err := f.ws.client.Delete(t.Context(), f.widget("beta")); err != nil {
		t.Fatal(err)
	}
	f.reconcile("beta")
	if err := f.ws.client.Get(t.Context(), client.ObjectKey{Namespace: Namespace, Name: beta}, &corev1.ServiceAccount{}); !apierrors.IsNotFound(err) {
		t.Errorf("a widget being deleted got its ServiceAccount back: %v", err)
	}
}

// A widget deleted and created again under the same name gets a new
// ServiceAccount. The bindings users wrote name the old one, so they do not
// carry over; the old one is left for the garbage collector.
func TestReconcileRecreatedOwnerGetsFreshAccount(t *testing.T) {
	f := newFixture(t, newWidget("alpha", "uid-1"))
	f.reconcile("alpha")
	old := Name(testPrefix, "alpha", "uid-1")

	if err := f.ws.client.Delete(t.Context(), f.widget("alpha")); err != nil {
		t.Fatal(err)
	}
	if err := f.ws.client.Create(t.Context(), newWidget("alpha", "uid-2")); err != nil {
		t.Fatal(err)
	}
	f.reconcile("alpha")

	fresh := Name(testPrefix, "alpha", "uid-2")
	if fresh == old {
		t.Fatal("two incarnations share a ServiceAccount name")
	}
	f.assertOwned(f.account(fresh), f.widget("alpha"))
	if _, n := f.widget("alpha").ServiceAccount(); n != fresh {
		t.Errorf("status records %s, want %s", n, fresh)
	}
	if stale := f.account(old); stale.OwnerReferences[0].UID != "uid-1" {
		t.Errorf("the old ServiceAccount was taken over: %+v", stale.OwnerReferences)
	}
}

// A ServiceAccount event reaches its owner only, from the controller
// reference of the add-on's kind.
func TestOwnerOf(t *testing.T) {
	f := newFixture(t)
	ref := func(apiVersion, kind string) metav1.OwnerReference {
		return metav1.OwnerReference{APIVersion: apiVersion, Kind: kind, Name: "alpha", UID: "uid-1", Controller: ptr.To(true)}
	}
	for name, tc := range map[string]struct {
		refs []metav1.OwnerReference
		want bool
	}{
		"owned":             {refs: []metav1.OwnerReference{ref(widgetGV.String(), "widget")}, want: true},
		"other version":     {refs: []metav1.OwnerReference{ref("widgets.railgrid.ai/v1", "widget")}, want: true},
		"other kind":        {refs: []metav1.OwnerReference{ref(widgetGV.String(), "gadget")}},
		"other group":       {refs: []metav1.OwnerReference{ref("gadgets.railgrid.ai/v1alpha1", "widget")}},
		"not as controller": {refs: []metav1.OwnerReference{{APIVersion: widgetGV.String(), Kind: "widget", Name: "alpha", UID: "uid-1"}}},
		"no owner":          {},
	} {
		t.Run(name, func(t *testing.T) {
			sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: Namespace, Name: "x", OwnerReferences: tc.refs}}
			got := f.r.ownerOf(t.Context(), sa)
			if !tc.want {
				if len(got) != 0 {
					t.Fatalf("mapped to %v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Name != "alpha" || got[0].Namespace != "" {
				t.Fatalf("mapped to %v, want the cluster-scoped widget alpha", got)
			}
		})
	}
}

func TestName(t *testing.T) {
	names := map[string]bool{
		Name(testPrefix, "alpha", "uid-1"): true,
		Name(testPrefix, "alpha", "uid-2"): true,
		Name(testPrefix, "beta", "uid-1"):  true,
		Name("project", "alpha", "uid-1"):  true,
	}
	if len(names) != 4 {
		t.Fatalf("names collide: %v", names)
	}
	if got := Name(testPrefix, "alpha", "uid-1"); !strings.HasPrefix(got, "agent-alpha-") {
		t.Errorf("Name = %s, want agent-alpha-<hash>", got)
	}
	long := strings.Repeat("a", 200) + "." + strings.Repeat("b", 52)
	for _, owner := range []string{long, strings.Repeat("a", 239) + "-" + strings.Repeat("c", 13)} {
		got := Name(testPrefix, owner, "uid-1")
		if errs := validation.IsDNS1123Subdomain(got); len(errs) > 0 {
			t.Errorf("Name of a %d-character owner is %q: %v", len(owner), got, errs)
		}
	}
}

// hidden is a workspace as the add-on sees it through its claims: a
// ServiceAccount, role or binding without the add-on's label is not there to
// read.
type hidden struct{ *workspace }

func (h hidden) GetCluster(ctx context.Context, name multicluster.ClusterName) (cluster.Cluster, error) {
	if _, err := h.workspace.GetCluster(ctx, name); err != nil {
		return nil, err
	}
	return engaged{client: claimScoped{Client: h.client}}, nil
}

type claimScoped struct{ client.Client }

func (c claimScoped) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := c.Client.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	switch obj.(type) {
	case *corev1.ServiceAccount, *rbacv1.ClusterRole, *rbacv1.ClusterRoleBinding:
		if obj.GetLabels()[OwnerLabel] != testAddon {
			return apierrors.NewNotFound(corev1.Resource("serviceaccounts"), key.Name)
		}
	}
	return nil
}

// Setup registers on a manager, and on the manager of a later term too.
func TestSetup(t *testing.T) {
	for range 2 {
		skip := true
		mgr, err := mcmanager.New(&rest.Config{Host: "https://127.0.0.1:1"}, nil, manager.Options{
			Scheme:     newScheme(),
			Metrics:    metricsserver.Options{BindAddress: "0"},
			Controller: ctrlconfig.Controller{SkipNameValidation: &skip},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := Setup(mgr, Options{Owner: &widget{}, AddonName: testAddon, Prefix: testPrefix}); err != nil {
			t.Fatal(err)
		}
	}
	mgr, err := mcmanager.New(&rest.Config{Host: "https://127.0.0.1:1"}, nil, manager.Options{Scheme: newScheme(), Metrics: metricsserver.Options{BindAddress: "0"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := Setup(mgr, Options{Owner: &widget{}, AddonName: testAddon, Prefix: "Not_A_Label"}); err == nil {
		t.Error("Setup took a prefix that is not a DNS label")
	}
}
