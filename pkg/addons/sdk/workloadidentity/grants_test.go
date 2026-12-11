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

	authorizationv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"
)

// usesAnnotation is where a test widget names the Models it uses.
const usesAnnotation = "test/models"

var testModels = schema.GroupResource{Group: "ai.railgrid.ai", Resource: "models"}

// modelsNamed grants use on the Models a widget names, and get on one edge.
func modelsNamed(_ context.Context, _ client.Reader, owner Owner) ([]Grant, error) {
	var names []string
	if v := owner.GetAnnotations()[usesAnnotation]; v != "" {
		names = strings.Split(v, ",")
	}
	return []Grant{
		{Group: testModels.Group, Resource: testModels.Resource, Verbs: []string{"use"}, Names: names},
		{Group: "edges.railgrid.ai", Resource: "linuxservers", Verbs: []string{"get"}, Names: []string{"box"}},
		// Names nothing: no rule.
		{Group: "ai.railgrid.ai", Resource: "toolconnections", Verbs: []string{"use"}},
	}, nil
}

func newGrantsFixture(t *testing.T, objects ...client.Object) *fixture {
	t.Helper()
	ws := newWorkspace(testCluster, objects...)
	r, err := newReconciler(ws, newScheme(), Options{Owner: &widget{}, AddonName: testAddon, Prefix: testPrefix, Uses: modelsNamed})
	if err != nil {
		t.Fatal(err)
	}
	// kcp allows whatever is asked; TestPermissions holds it back.
	ws.allow = func(authorizationv1.SubjectAccessReviewSpec) bool { return true }
	return &fixture{t: t, ws: ws, r: r}
}

// missing is what Identities.Permissions says the widget's identity lacks of
// what it names now.
func (f *fixture) missing(w *widget) string {
	f.t.Helper()
	grants, err := modelsNamed(f.t.Context(), nil, w)
	if err != nil {
		f.t.Fatal(err)
	}
	missing, _, err := NewIdentities(f.ws, testPrefix).Permissions(f.t.Context(), f.ws.client, testCluster, w, grants)
	if err != nil {
		f.t.Fatal(err)
	}
	return missing
}

func usingWidget(name string, uid types.UID, models string) *widget {
	w := newWidget(name, uid)
	w.Annotations = map[string]string{usesAnnotation: models}
	return w
}

func (f *fixture) role(name string) (*rbacv1.ClusterRole, *rbacv1.ClusterRoleBinding) {
	f.t.Helper()
	role := &rbacv1.ClusterRole{}
	if err := f.ws.client.Get(f.t.Context(), client.ObjectKey{Name: name}, role); err != nil {
		f.t.Fatalf("ClusterRole %s: %v", name, err)
	}
	binding := &rbacv1.ClusterRoleBinding{}
	if err := f.ws.client.Get(f.t.Context(), client.ObjectKey{Name: name}, binding); err != nil {
		f.t.Fatalf("ClusterRoleBinding %s: %v", name, err)
	}
	return role, binding
}

// assertGrants checks the role grants use on exactly models, plus the edge,
// every rule naming its objects, and the binding gives it to the widget's
// ServiceAccount alone; both inside the claim and owned by the widget.
func (f *fixture) assertGrants(owner *widget, models ...string) {
	f.t.Helper()
	name := Name(testPrefix, owner.Name, owner.UID)
	role, binding := f.role(name)
	want := []rbacv1.PolicyRule{{APIGroups: []string{"edges.railgrid.ai"}, Resources: []string{"linuxservers"}, ResourceNames: []string{"box"}, Verbs: []string{"get"}}}
	if len(models) > 0 {
		want = append([]rbacv1.PolicyRule{{APIGroups: []string{"ai.railgrid.ai"}, Resources: []string{"models"}, ResourceNames: models, Verbs: []string{"use"}}}, want...)
	}
	if got := role.Rules; len(got) != len(want) || !equalRules(got, want) {
		f.t.Errorf("rules = %+v, want %+v", got, want)
	}
	for _, rule := range role.Rules {
		if len(rule.ResourceNames) == 0 {
			f.t.Errorf("a rule names no object: %+v", rule)
		}
	}
	if binding.RoleRef.Name != name || len(binding.Subjects) != 1 || binding.Subjects[0] != (rbacv1.Subject{Kind: "ServiceAccount", Namespace: Namespace, Name: name}) {
		f.t.Errorf("binding = %+v", binding)
	}
	for _, obj := range []client.Object{role, binding} {
		if obj.GetLabels()[OwnerLabel] != testAddon {
			f.t.Errorf("%T is outside the add-on's claim: %v", obj, obj.GetLabels())
		}
		ref := metav1.GetControllerOf(obj)
		if ref == nil || ref.UID != owner.UID || ref.Kind != "widget" || ref.APIVersion != widgetGV.String() {
			f.t.Errorf("%T is controlled by %+v, want the widget %s", obj, ref, owner.UID)
		}
	}
}

func equalRules(a, b []rbacv1.PolicyRule) bool {
	for i := range a {
		if strings.Join(a[i].APIGroups, ",") != strings.Join(b[i].APIGroups, ",") ||
			strings.Join(a[i].Resources, ",") != strings.Join(b[i].Resources, ",") ||
			strings.Join(a[i].ResourceNames, ",") != strings.Join(b[i].ResourceNames, ",") ||
			strings.Join(a[i].Verbs, ",") != strings.Join(b[i].Verbs, ",") {
			return false
		}
	}
	return true
}

// A widget gets its role and binding with its ServiceAccount; reconciling
// again writes nothing.
func TestGrantsCreated(t *testing.T) {
	f := newGrantsFixture(t, usingWidget("alpha", "uid-1", "smart,fast"))
	f.reconcile("alpha")
	w := f.widget("alpha")
	f.assertGrants(w, "fast", "smart")

	name := Name(testPrefix, "alpha", "uid-1")
	role, binding := f.role(name)
	f.reconcile("alpha")
	again, againBinding := f.role(name)
	if again.ResourceVersion != role.ResourceVersion || againBinding.ResourceVersion != binding.ResourceVersion {
		t.Error("a second reconcile rewrote the role or binding")
	}
	if missing := f.missing(w); missing != "" {
		t.Errorf("the widget lacks %s", missing)
	}
}

// A widget that names another Model: the old one leaves the role, the new
// one enters.
func TestGrantsFollowTheSpec(t *testing.T) {
	f := newGrantsFixture(t, usingWidget("alpha", "uid-1", "smart"))
	f.reconcile("alpha")
	w := f.widget("alpha")
	w.Annotations[usesAnnotation] = "fast"
	if err := f.ws.client.Update(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	f.reconcile("alpha")
	w = f.widget("alpha")
	f.assertGrants(w, "fast")
	if missing := f.missing(w); missing != "" {
		t.Errorf("after the swap the widget lacks %s", missing)
	}

	// Naming nothing leaves a role without that rule, never one without
	// names.
	w.Annotations[usesAnnotation] = ""
	if err := f.ws.client.Update(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	f.reconcile("alpha")
	f.assertGrants(f.widget("alpha"))
}

// A role or binding edited or deleted by hand is put back.
func TestGrantsRepairDrift(t *testing.T) {
	f := newGrantsFixture(t, usingWidget("alpha", "uid-1", "smart"))
	f.reconcile("alpha")
	w := f.widget("alpha")
	name := Name(testPrefix, "alpha", "uid-1")

	role, binding := f.role(name)
	role.Rules = append(role.Rules, rbacv1.PolicyRule{APIGroups: []string{"*"}, Resources: []string{"*"}, Verbs: []string{"*"}})
	role.OwnerReferences = nil
	if err := f.ws.client.Update(t.Context(), role); err != nil {
		t.Fatal(err)
	}
	binding.Subjects = append(binding.Subjects, rbacv1.Subject{Kind: "User", Name: "mallory"})
	if err := f.ws.client.Update(t.Context(), binding); err != nil {
		t.Fatal(err)
	}
	f.reconcile("alpha")
	f.assertGrants(w, "smart")

	if err := f.ws.client.Delete(t.Context(), binding); err != nil {
		t.Fatal(err)
	}
	if missing := f.missing(w); !strings.Contains(missing, "ClusterRoleBinding") {
		t.Errorf("without a binding the widget lacks %q", missing)
	}
	f.reconcile("alpha")
	f.assertGrants(w, "smart")
}

// A role the claim no longer reaches (its label taken off by hand) is
// reported, not taken over: kcp answers it as not found and refuses to
// create it again.
func TestGrantsReportRoleOutsideClaim(t *testing.T) {
	f := newGrantsFixture(t, usingWidget("alpha", "uid-1", "smart"))
	f.reconcile("alpha")
	f.r.clusters = hidden{f.ws}
	name := Name(testPrefix, "alpha", "uid-1")
	role, _ := f.role(name)
	role.Labels = map[string]string{"team": "blue"}
	if err := f.ws.client.Update(t.Context(), role); err != nil {
		t.Fatal(err)
	}
	req := mcreconcile.Request{ClusterName: testCluster, Request: reconcile.Request{NamespacedName: client.ObjectKey{Name: "alpha"}}}
	if _, err := f.r.Reconcile(t.Context(), req); err == nil || !strings.Contains(err.Error(), "outside the add-on's reach") {
		t.Fatalf("Reconcile = %v, want the role reported outside the claim", err)
	}
	if after, _ := f.role(name); after.Labels[OwnerLabel] != "" {
		t.Errorf("the relabelled role was taken over: %v", after.Labels)
	}
}

// The owner going is kcp's garbage collector's business: the role and
// binding of a widget being deleted are neither rewritten nor recreated.
func TestGrantsLeaveDeletionToGarbageCollector(t *testing.T) {
	going := usingWidget("alpha", "uid-1", "smart")
	going.Finalizers = []string{"test/hold"}
	f := newGrantsFixture(t, going)
	f.reconcile("alpha")
	name := Name(testPrefix, "alpha", "uid-1")
	_, binding := f.role(name)
	if err := f.ws.client.Delete(t.Context(), binding); err != nil {
		t.Fatal(err)
	}
	if err := f.ws.client.Delete(t.Context(), f.widget("alpha")); err != nil {
		t.Fatal(err)
	}
	f.reconcile("alpha")
	if err := f.ws.client.Get(t.Context(), client.ObjectKey{Name: name}, &rbacv1.ClusterRoleBinding{}); !apierrors.IsNotFound(err) {
		t.Errorf("a widget being deleted got its binding back: %v", err)
	}
}

// Permissions is what the role and binding grant, written for this
// incarnation, and what kcp says: each missing piece is named.
func TestPermissions(t *testing.T) {
	f := newGrantsFixture(t, usingWidget("alpha", "uid-1", "smart"))
	w := f.widget("alpha")
	if missing := f.missing(w); !strings.Contains(missing, "ServiceAccount") {
		t.Errorf("before any reconcile the widget lacks %q", missing)
	}
	f.reconcile("alpha")
	w = f.widget("alpha")
	if missing := f.missing(w); missing != "" {
		t.Errorf("reconciled, the widget lacks %q", missing)
	}

	// Named but not in the role yet: the reconciler has not caught up.
	w.Annotations[usesAnnotation] = "smart,fast"
	if missing := f.missing(w); !strings.Contains(missing, "does not grant what is named") {
		t.Errorf("a new Model not in the role: %q", missing)
	}

	// Written, and kcp's authorizer has not seen it yet.
	w.Annotations[usesAnnotation] = "smart"
	f.ws.allow = func(spec authorizationv1.SubjectAccessReviewSpec) bool {
		return spec.ResourceAttributes.Resource != "linuxservers"
	}
	if missing := f.missing(w); !strings.Contains(missing, `get linuxservers "box"`) {
		t.Errorf("kcp denying: %q", missing)
	}

	// Another incarnation's role is not this one's grant.
	f.ws.allow = func(authorizationv1.SubjectAccessReviewSpec) bool { return true }
	successor := usingWidget("alpha", "uid-2", "smart")
	if missing := f.missing(successor); missing == "" {
		t.Error("a recreated widget is granted by its predecessor's role")
	}
}

func TestRules(t *testing.T) {
	rules := Rules([]Grant{
		{Group: "ai.railgrid.ai", Resource: "models", Verbs: []string{"use"}, Names: []string{"b", " a ", "b", ""}},
		{Group: "ai.railgrid.ai", Resource: "models", Verbs: []string{"use"}, Names: []string{"c"}},
		{Group: "edges.railgrid.ai", Resource: "linuxservers/harness", Verbs: []string{"update", "get", "create"}, Names: []string{"box"}},
		{Group: "ai.railgrid.ai", Resource: "toolconnections", Verbs: []string{"use"}},
		{Group: "ai.railgrid.ai", Resource: "skills", Names: []string{"x"}},
		FindAddons,
	})
	want := []rbacv1.PolicyRule{
		{APIGroups: []string{"ai.railgrid.ai"}, Resources: []string{"models"}, ResourceNames: []string{"a", "b", "c"}, Verbs: []string{"use"}},
		{APIGroups: []string{"apis.kcp.io"}, Resources: []string{"apibindings"}, Verbs: []string{"get", "list"}},
		{APIGroups: []string{"edges.railgrid.ai"}, Resources: []string{"linuxservers/harness"}, ResourceNames: []string{"box"}, Verbs: []string{"create", "get", "update"}},
	}
	if len(rules) != len(want) || !equalRules(rules, want) {
		t.Errorf("Rules = %+v, want %+v", rules, want)
	}
}

// accessAnnotation is where a test widget says whether it wants the
// workspace's access role; anything but "off" wants it.
const accessAnnotation = "test/access"

func accessUses(ctx context.Context, c client.Reader, owner Owner) ([]Grant, error) {
	grants, err := modelsNamed(ctx, c, owner)
	if err != nil {
		return nil, err
	}
	if owner.GetAnnotations()[accessAnnotation] != "off" {
		grants = append(grants, WorkspaceAccess)
	}
	return grants, nil
}

// A Grant with Role set binds a role the hub keeps, with a binding of its
// own beside the widget's role: written and owned like the rest, reported by
// Permissions until it is, and emptied when the widget stops asking for it.
func TestRoleGrantsBindAHubRole(t *testing.T) {
	ws := newWorkspace(testCluster, usingWidget("alpha", "uid-1", "smart"))
	r, err := newReconciler(ws, newScheme(), Options{Owner: &widget{}, AddonName: testAddon, Prefix: testPrefix, Uses: accessUses})
	if err != nil {
		t.Fatal(err)
	}
	ws.allow = func(authorizationv1.SubjectAccessReviewSpec) bool { return true }
	f := &fixture{t: t, ws: ws, r: r}
	f.reconcile("alpha")
	w := f.widget("alpha")
	f.assertGrants(w, "smart")

	name := Name(testPrefix, "alpha", "uid-1")
	bindingName := RoleBindingName(name, WorkspaceAccessRoleName)
	if bindingName != name+"-railgrid-workspace-access" {
		t.Errorf("binding name %s", bindingName)
	}
	binding := &rbacv1.ClusterRoleBinding{}
	if err := ws.client.Get(t.Context(), client.ObjectKey{Name: bindingName}, binding); err != nil {
		t.Fatalf("the access binding: %v", err)
	}
	want := rbacv1.Subject{Kind: "ServiceAccount", Namespace: Namespace, Name: name}
	if binding.RoleRef.Name != WorkspaceAccessRoleName || len(binding.Subjects) != 1 || binding.Subjects[0] != want {
		t.Errorf("binding = %+v", binding)
	}
	if binding.Labels[OwnerLabel] != testAddon || metav1.GetControllerOf(binding) == nil || metav1.GetControllerOf(binding).UID != w.UID {
		t.Errorf("the binding is not the widget's inside the claim: %+v", binding.ObjectMeta)
	}
	// The role is the hub's: Rules carries nothing of it.
	if rules := Rules([]Grant{WorkspaceAccess}); len(rules) != 0 {
		t.Errorf("a role grant made rules: %+v", rules)
	}
	grants, _ := accessUses(t.Context(), nil, w)
	if missing, _, err := NewIdentities(ws, testPrefix).Permissions(t.Context(), ws.client, testCluster, w, grants); err != nil || missing != "" {
		t.Errorf("Permissions: %q, %v", missing, err)
	}

	// Taken away by hand: put back.
	binding.Subjects = nil
	if err := ws.client.Update(t.Context(), binding); err != nil {
		t.Fatal(err)
	}
	if missing, _, _ := NewIdentities(ws, testPrefix).Permissions(t.Context(), ws.client, testCluster, w, grants); !strings.Contains(missing, bindingName) {
		t.Errorf("Permissions with the binding emptied: %q", missing)
	}
	f.reconcile("alpha")
	if err := ws.client.Get(t.Context(), client.ObjectKey{Name: bindingName}, binding); err != nil || len(binding.Subjects) != 1 {
		t.Errorf("the binding was not put back: %+v, %v", binding.Subjects, err)
	}

	// Turned off: the binding stays, with nobody in it.
	w.Annotations[accessAnnotation] = "off"
	if err := ws.client.Update(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	f.reconcile("alpha")
	if err := ws.client.Get(t.Context(), client.ObjectKey{Name: bindingName}, binding); err != nil {
		t.Fatalf("after turning access off: %v", err)
	}
	if len(binding.Subjects) != 0 {
		t.Errorf("the binding still grants: %+v", binding.Subjects)
	}
	f.assertGrants(f.widget("alpha"), "smart")
}
