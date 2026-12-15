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

package sharing

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

var (
	instanceGVK = schema.GroupVersionKind{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Kind: "Instance"}
	templateGVK = schema.GroupVersionKind{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Kind: "Template"}
)

type fakeWorkspaces struct{ ws verbs.Workspace }

func (f fakeWorkspaces) For(context.Context, string) (verbs.Workspace, error) { return f.ws, nil }

type env struct {
	t      *testing.T
	client client.Client
	table  verbs.Table
}

func newEnv(t *testing.T, objects ...client.Object) *env {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{instanceGVK, templateGVK, appsv1alpha1.SchemeGroupVersion.WithKind("Project"),
		rbacv1.SchemeGroupVersion.WithKind("ClusterRoleBinding"), rbacv1.SchemeGroupVersion.WithKind("ClusterRole")} {
		mapper.Add(gvk, meta.RESTScopeRoot)
	}
	c := fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithRESTMapper(mapper).WithObjects(objects...).Build()
	return &env{t: t, client: c, table: Table(Options{})}
}

func (e *env) do(method, verb string, input any) *httptest.ResponseRecorder {
	e.t.Helper()
	var body io.Reader
	if input != nil {
		raw, _ := json.Marshal(map[string]any{"input": input})
		body = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, "/apis/apps.ai.railgrid.ai/v1alpha1/projects/shop/"+verb, body)
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: "ws1", Group: appsv1alpha1.GroupName, Version: appsv1alpha1.Version, Resource: verbs.ProjectsResource, Name: "shop", Verb: verb,
	})
	ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "railgrid:alice@example.com"})
	w := httptest.NewRecorder()
	e.table.Serve(w, r.WithContext(ctx), fakeWorkspaces{ws: verbs.Workspace{Client: e.client}})
	return w
}

func result(t *testing.T, w *httptest.ResponseRecorder, out any) {
	t.Helper()
	var envelope verbs.Envelope
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || w.Code != http.StatusOK || envelope.Error != nil {
		t.Fatalf("answer %d %s, want a result", w.Code, w.Body)
	}
	if out != nil {
		if err := json.Unmarshal(envelope.Result, out); err != nil {
			t.Fatal(err)
		}
	}
}

func failure(t *testing.T, w *httptest.ResponseRecorder, status int) string {
	t.Helper()
	var envelope verbs.Envelope
	_ = json.Unmarshal(w.Body.Bytes(), &envelope)
	if w.Code != status || envelope.Error == nil {
		t.Fatalf("answer %d %s, want an error %d", w.Code, w.Body, status)
	}
	return envelope.Error.Message
}

func instanceRef(name string) *appsv1alpha1.ProjectProviderResourceReference {
	return &appsv1alpha1.ProjectProviderResourceReference{Name: name, APIVersion: "infrastructure.railgrid.ai/v1alpha1", Kind: "Instance", Resource: "instances"}
}

func binding(name, instance string, values map[string]any) appsv1alpha1.ProjectProviderBindingSpec {
	raw, _ := json.Marshal(values)
	return appsv1alpha1.ProjectProviderBindingSpec{
		Name: name, Provider: bindings.DevelopmentProvider, Kind: appsv1alpha1.ProjectBindingKindProviderResource,
		ResourceRef: instanceRef(instance), Values: k8sruntime.RawExtension{Raw: raw},
	}
}

// project is shop, with a development preview and, when prod, production.
func project(prod bool) *appsv1alpha1.Project {
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "p-uid"},
		Spec: appsv1alpha1.ProjectSpec{
			Template: &appsv1alpha1.ProjectTemplateSpec{Name: "application"},
			Environments: []appsv1alpha1.ProjectEnvironmentSpec{{
				Name: "development", Bindings: []appsv1alpha1.ProjectProviderBindingSpec{binding("dev", "shop-dev", map[string]any{"access": "private"})},
			}},
		},
	}
	if prod {
		p.Spec.Environments = append(p.Spec.Environments, appsv1alpha1.ProjectEnvironmentSpec{
			Name: "production", Bindings: []appsv1alpha1.ProjectProviderBindingSpec{binding("prod", "shop-prod", map[string]any{"access": "private"})},
		})
	}
	return p
}

func instance(name, access string, extra map[string]any) *unstructured.Unstructured {
	values := map[string]any{"access": access, "expose": map[string]any{"fqdn": name + ".apps.example.test"}}
	for k, v := range extra {
		values[k] = v
	}
	u := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"template": "application", "values": values},
		"status": map[string]any{"url": "https://" + name + ".apps.example.test", "phase": "Ready"},
	}}
	u.SetGroupVersionKind(instanceGVK)
	u.SetName(name)
	u.SetUID(types.UID(name + "-uid"))
	return u
}

func TestGrantObjects(t *testing.T) {
	p := project(true)
	rt := runtime{target: TargetView{APIVersion: "infrastructure.railgrid.ai/v1alpha1", Kind: "Instance", Resource: "instances", Name: "shop-prod", UID: "shop-prod-uid"}}
	write := Grant(p, rt, "railgrid:bob@example.com", "")
	role, b := write.ClusterRole, write.ClusterRoleBinding
	if role.Kind != "ClusterRole" || role.APIVersion != "rbac.authorization.k8s.io/v1" {
		t.Errorf("role type %s/%s", role.APIVersion, role.Kind)
	}
	want := rbacv1.PolicyRule{APIGroups: []string{"infrastructure.railgrid.ai"}, Resources: []string{"instances/access"}, ResourceNames: []string{"shop-prod"}, Verbs: []string{"get"}}
	entry := rbacv1.PolicyRule{NonResourceURLs: []string{"/"}, Verbs: []string{"access"}}
	if len(role.Rules) != 2 || !equalRule(role.Rules[0], want) || !equalRule(role.Rules[1], entry) {
		t.Errorf("the role grants %+v, want only %+v and the workspace's entry gate", role.Rules, want)
	}
	for _, obj := range []metav1.Object{role, b} {
		if obj.GetLabels()[ownerLabel] != appsv1alpha1.Owner || obj.GetLabels()[AccessLabel] != "shop-prod" {
			t.Errorf("%s is labelled %v", obj.GetName(), obj.GetLabels())
		}
		owners := obj.GetOwnerReferences()
		if len(owners) != 1 || owners[0].Kind != "Instance" || owners[0].UID != "shop-prod-uid" || owners[0].Controller != nil {
			t.Errorf("%s is owned by %+v, want the Instance and not as its controller", obj.GetName(), owners)
		}
	}
	if b.RoleRef.Name != role.Name || b.RoleRef.Kind != "ClusterRole" || len(b.Subjects) != 1 ||
		b.Subjects[0] != (rbacv1.Subject{APIGroup: rbacv1.GroupName, Kind: "User", Name: "railgrid:bob@example.com"}) {
		t.Errorf("the binding is %+v %+v", b.RoleRef, b.Subjects)
	}
	if other := Grant(p, rt, "railgrid:carol@example.com", "").ClusterRoleBinding.Name; other == b.Name {
		t.Error("two people's grants share a name")
	}
	if !strings.HasPrefix(b.Name, "apps-access-shop-prod-") || len(b.Name) > 253 {
		t.Errorf("binding name %q", b.Name)
	}
	if got := AccessLabelValue(strings.Repeat("a", 80)); len(got) > 63 {
		t.Errorf("a long Instance name makes the label %q", got)
	}
}

func equalRule(a, b rbacv1.PolicyRule) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return bytes.Equal(ja, jb)
}

func TestNormalizeUser(t *testing.T) {
	for in, want := range map[string]string{
		"bob@example.com":           "railgrid:bob@example.com",
		" railgrid:bob@example.com": "railgrid:bob@example.com",
		"railgrid:static:abc123":    "railgrid:static:abc123",
	} {
		if got, err := NormalizeUser(in); err != nil || got != want {
			t.Errorf("NormalizeUser(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "bob", "bob@localhost", "a b@example.com", "system:anonymous", "system:serviceaccount:default:x", "system:authenticated", "bob@x.io\nother"} {
		if got, err := NormalizeUser(in); err == nil {
			t.Errorf("NormalizeUser(%q) = %q, want a refusal", in, got)
		}
	}
}

// grantObject is a grant the console wrote.
func grantObject(p *appsv1alpha1.Project, instanceName, user string) *rbacv1.ClusterRoleBinding {
	rt := runtime{target: TargetView{APIVersion: "infrastructure.railgrid.ai/v1alpha1", Kind: "Instance", Resource: "instances", Name: instanceName, UID: instanceName + "-uid"}}
	return Grant(p, rt, user, "").ClusterRoleBinding
}

func TestGrantOwnerOption(t *testing.T) {
	p := project(true)
	rt := runtime{target: TargetView{APIVersion: "infrastructure.railgrid.ai/v1alpha1", Kind: "Instance", Resource: "instances", Name: "shop-prod", UID: "shop-prod-uid"}}
	write := Grant(p, rt, "railgrid:bob@example.com", "agents")
	if got := write.ClusterRole.Labels[ownerLabel]; got != "agents" {
		t.Fatalf("ClusterRole owner label = %q, want agents", got)
	}
	if got := write.ClusterRoleBinding.Labels[ownerLabel]; got != "agents" {
		t.Fatalf("ClusterRoleBinding owner label = %q, want agents", got)
	}

	e := newEnv(t, p, instance("shop-dev", "private", nil), instance("shop-prod", "private", nil), write.ClusterRoleBinding)
	e.table = Table(Options{Owner: "agents"})

	var list GrantsResponse
	result(t, e.do(http.MethodGet, "publishing-grants", nil), &list)
	if len(list.Items) != 1 || list.Items[0].User != "railgrid:bob@example.com" {
		t.Fatalf("publishing-grants with agents owner = %+v, want bob", list.Items)
	}

	var plan GrantPlan
	result(t, e.do(http.MethodPost, "publishing-grants", map[string]string{"user": "dave@example.com"}), &plan)
	if plan.Write.ClusterRole.Labels[ownerLabel] != "agents" || plan.Write.ClusterRoleBinding.Labels[ownerLabel] != "agents" {
		t.Fatalf("planned grant owner labels = role:%v binding:%v, want agents", plan.Write.ClusterRole.Labels, plan.Write.ClusterRoleBinding.Labels)
	}

	var pub PublishingResponse
	result(t, e.do(http.MethodGet, "publishing", nil), &pub)
	if !pub.Published || pub.Publication == nil || pub.Publication.Mode != "restricted" || len(pub.Grants) != 1 {
		t.Fatalf("publishing with agents owner = %+v (publication=%+v)", pub, pub.Publication)
	}
}

func TestGrantVerbs(t *testing.T) {
	p := project(true)
	stray := grantObject(p, "shop-prod", "railgrid:mallory@example.com")
	stray.Name = "stray"
	stray.RoleRef.Name = "cluster-admin"
	e := newEnv(t, p, instance("shop-dev", "private", nil), instance("shop-prod", "private", nil),
		grantObject(p, "shop-prod", "railgrid:bob@example.com"), grantObject(p, "shop-dev", "railgrid:carol@example.com"), stray)

	var list GrantsResponse
	result(t, e.do(http.MethodGet, "publishing-grants", nil), &list)
	if len(list.Items) != 1 || list.Items[0].User != "railgrid:bob@example.com" || list.Items[0].Email != "bob@example.com" || list.Items[0].Publication != "shop-prod" {
		t.Errorf("publishing-grants = %+v, want bob's alone (not the preview's, not a binding of another role)", list.Items)
	}
	result(t, e.do(http.MethodGet, "preview-grants", nil), &list)
	if len(list.Items) != 1 || list.Items[0].User != "railgrid:carol@example.com" {
		t.Errorf("preview-grants = %+v", list.Items)
	}
	result(t, e.do(http.MethodGet, "authentication-grants", nil), &list)
	if len(list.Items) != 1 || list.Items[0].User != "railgrid:bob@example.com" {
		t.Errorf("authentication-grants = %+v, want production's", list.Items)
	}

	var plan GrantPlan
	result(t, e.do(http.MethodPost, "preview-grants", map[string]string{"user": "dave@example.com"}), &plan)
	if plan.Exists || plan.Grant.User != "railgrid:dave@example.com" || plan.Write.ClusterRoleBinding.Subjects[0].Name != "railgrid:dave@example.com" ||
		plan.Write.ClusterRole.Rules[0].ResourceNames[0] != "shop-dev" || len(plan.Items) != 1 {
		t.Errorf("plan %+v", plan)
	}
	result(t, e.do(http.MethodPost, "publishing-grants", map[string]string{"user": "railgrid:bob@example.com"}), &plan)
	if !plan.Exists || plan.Grant.Phase != "Active" {
		t.Errorf("an existing grant is planned again: %+v", plan.Grant)
	}
	// The add-on writes nothing: the console does.
	bindingsThere := &rbacv1.ClusterRoleBindingList{}
	_ = e.client.List(context.Background(), bindingsThere)
	if len(bindingsThere.Items) != 3 {
		t.Errorf("there are %d bindings after the plans, want the 3 written before", len(bindingsThere.Items))
	}

	failure(t, e.do(http.MethodPost, "publishing-grants", map[string]string{"user": "system:anonymous"}), http.StatusBadRequest)
	failure(t, e.do(http.MethodPost, "publishing-grants", map[string]string{"user": ""}), http.StatusBadRequest)
}

func TestGrantNeedsPrivateAndADeployment(t *testing.T) {
	p := project(false)
	p.Spec.Sharing.Preview.Mode = appsv1alpha1.ProjectSharingModePublic
	e := newEnv(t, p, instance("shop-dev", "public", nil))
	if msg := failure(t, e.do(http.MethodPost, "preview-grants", map[string]string{"user": "bob@example.com"}), http.StatusBadRequest); !strings.Contains(msg, "public") {
		t.Errorf("a public preview takes a grant: %s", msg)
	}
	failure(t, e.do(http.MethodPost, "publishing-grants", map[string]string{"user": "bob@example.com"}), http.StatusBadRequest)
	var list GrantsResponse
	result(t, e.do(http.MethodGet, "publishing-grants", nil), &list)
	if len(list.Items) != 0 {
		t.Errorf("an undeployed production lists %v", list.Items)
	}
}

func TestPublishing(t *testing.T) {
	p := project(true)
	e := newEnv(t, p, instance("shop-dev", "private", nil), instance("shop-prod", "private", nil))
	var got PublishingResponse
	result(t, e.do(http.MethodGet, "publishing", nil), &got)
	if got.Published || got.Publication == nil || got.Publication.Mode != "private" || !got.Publication.Ready || got.Publication.URL == "" {
		t.Errorf("a never-published private production: %+v %+v", got, got.Publication)
	}

	result(t, e.do(http.MethodPost, "publishing", map[string]string{"mode": "public"}), &got)
	stored := &appsv1alpha1.Project{}
	_ = e.client.Get(context.Background(), client.ObjectKey{Name: "shop"}, stored)
	if stored.Spec.Sharing.Publishing.Mode != appsv1alpha1.ProjectSharingModePublic {
		t.Errorf("POST public stored %q", stored.Spec.Sharing.Publishing.Mode)
	}
	// The Instance has not caught up: published, public, pending.
	if !got.Published || got.Publication.Mode != "public" || got.Publication.Ready || got.Publication.Phase != "Pending" {
		t.Errorf("just published: %+v", got.Publication)
	}

	result(t, e.do(http.MethodPost, "publishing", map[string]string{"mode": "restricted"}), &got)
	_ = e.client.Get(context.Background(), client.ObjectKey{Name: "shop"}, stored)
	if stored.Spec.Sharing.Publishing.Mode != appsv1alpha1.ProjectSharingModeShared || !got.Published || got.Publication.Mode != "restricted" {
		t.Errorf("restricted stored %q, answered %+v", stored.Spec.Sharing.Publishing.Mode, got.Publication)
	}

	// Unpublishing keeps the grants, for the console to offer removing.
	if err := e.client.Create(context.Background(), grantObject(p, "shop-prod", "railgrid:bob@example.com")); err != nil {
		t.Fatal(err)
	}
	result(t, e.do(http.MethodDelete, "publishing", nil), &got)
	_ = e.client.Get(context.Background(), client.ObjectKey{Name: "shop"}, stored)
	if stored.Spec.Sharing.Publishing.Mode != appsv1alpha1.ProjectSharingModePrivate || len(got.Grants) != 1 {
		t.Errorf("DELETE stored %q and answered grants %v", stored.Spec.Sharing.Publishing.Mode, got.Grants)
	}
	// With a grant still there it reads as shared: the console removes them.
	if !got.Published || got.Publication.Mode != "restricted" {
		t.Errorf("unpublished with a grant left: %+v", got)
	}

	failure(t, e.do(http.MethodPost, "publishing", map[string]string{"mode": "everyone"}), http.StatusBadRequest)
}

func TestPublishingNeedsProduction(t *testing.T) {
	e := newEnv(t, project(false), instance("shop-dev", "private", nil))
	var got PublishingResponse
	result(t, e.do(http.MethodGet, "publishing", nil), &got)
	if got.Published || got.Publication != nil {
		t.Errorf("no production, and %+v", got)
	}
	failure(t, e.do(http.MethodPost, "publishing", map[string]string{"mode": "public"}), http.StatusBadRequest)
}

func TestPublishingReportsTheGate(t *testing.T) {
	prod := instance("shop-prod", "private", nil)
	_ = unstructured.SetNestedSlice(prod.Object, []any{map[string]any{"type": "AccessReady", "status": "False", "message": "no sign-in configured"}}, "status", "conditions")
	e := newEnv(t, project(true), instance("shop-dev", "private", nil), prod)
	var got PublishingResponse
	result(t, e.do(http.MethodGet, "publishing", nil), &got)
	if got.Publication.Ready || got.Publication.Error != "no sign-in configured" {
		t.Errorf("a gate that cannot serve: %+v", got.Publication)
	}
}

func template(declared bool, ready bool, capability bool) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{}, "status": map[string]any{"observedGeneration": int64(2)}}}
	u.SetGroupVersionKind(templateGVK)
	u.SetName("application")
	u.SetGeneration(2)
	if declared {
		_ = unstructured.SetNestedField(u.Object, "v1", "spec", "railgridAuth", "version")
	}
	status := "False"
	if ready {
		status = "True"
	}
	_ = unstructured.SetNestedSlice(u.Object, []any{map[string]any{"type": "Ready", "status": status, "observedGeneration": int64(2)}}, "status", "conditions")
	if capability {
		_ = unstructured.SetNestedSlice(u.Object, []any{map[string]any{"name": "railgrid-auth", "version": "v1"}}, "status", "capabilities")
	}
	return u
}

func TestTemplateAuthSupport(t *testing.T) {
	for want, tmpl := range map[string]*unstructured.Unstructured{
		AuthSupported:   template(true, true, true),
		AuthNotDeclared: template(false, true, false),
		AuthPending:     template(true, false, true),
		AuthInvalid:     template(true, true, false),
	} {
		if got := TemplateAuthSupport(tmpl); got != want {
			t.Errorf("TemplateAuthSupport = %s, want %s", got, want)
		}
	}
	stale := template(true, true, true)
	_ = unstructured.SetNestedField(stale.Object, int64(1), "status", "observedGeneration")
	if got := TemplateAuthSupport(stale); got != AuthPending {
		t.Errorf("a stale status reads %s", got)
	}
	v2 := template(true, true, true)
	_ = unstructured.SetNestedField(v2.Object, "v2", "spec", "railgridAuth", "version")
	if got := TemplateAuthSupport(v2); got != AuthUnknown {
		t.Errorf("v2 reads %s", got)
	}
}

func TestAuthentication(t *testing.T) {
	p := project(true)
	devInstance := instance("shop-dev", "private", map[string]any{
		"railgridAuth": true, "railgridAuthAppID": "p-uid/development", "railgridAuthEnvironment": "development", "railgridAuthInstanceUID": "shop-dev-uid",
	})
	e := newEnv(t, p, template(true, true, true), devInstance, instance("shop-prod", "private", nil))

	var got AuthenticationResponse
	result(t, e.do(http.MethodGet, "authentication", nil), &got)
	if got.Enabled || !got.Supported || got.SupportReason != AuthSupported || got.AppID != "p-uid/production" || len(got.Environments) != 2 {
		t.Fatalf("authentication %+v", got)
	}
	result(t, e.do(http.MethodPost, "authentication", map[string]bool{"enabled": true}), &got)
	stored := &appsv1alpha1.Project{}
	_ = e.client.Get(context.Background(), client.ObjectKey{Name: "shop"}, stored)
	if !stored.Spec.Authentication.Enabled || !got.Enabled {
		t.Fatal("POST enabled did not turn it on")
	}
	for _, env := range got.Environments {
		switch env.Environment {
		case "development":
			if !env.Configured || !env.RuntimeReady {
				t.Errorf("development, which carries it: %+v", env)
			}
		case "production":
			if env.Configured || env.RuntimeReady || env.Reason != "configuring" {
				t.Errorf("production, which does not yet: %+v", env)
			}
		}
	}

	// Approving someone for production sign-in.
	failure(t, e.do(http.MethodPost, "authentication-grants", map[string]string{"user": "bob@example.com", "appId": "p-uid/development"}), http.StatusBadRequest)
	var plan GrantPlan
	result(t, e.do(http.MethodPost, "authentication-grants", map[string]string{"user": "bob@example.com", "appId": "p-uid/production"}), &plan)
	if plan.Write.ClusterRole.Rules[0].ResourceNames[0] != "shop-prod" {
		t.Errorf("authentication grant on %v", plan.Write.ClusterRole.Rules[0].ResourceNames)
	}

	failure(t, e.do(http.MethodPost, "authentication", map[string]any{}), http.StatusBadRequest)
	result(t, e.do(http.MethodPost, "authentication", map[string]bool{"enabled": false}), &got)
	if got.Enabled {
		t.Error("turning it off did not")
	}
	failure(t, e.do(http.MethodPost, "authentication-grants", map[string]string{"user": "bob@example.com", "appId": "p-uid/production"}), http.StatusBadRequest)
}

func TestAuthenticationRefusedWithoutSupport(t *testing.T) {
	e := newEnv(t, project(false), template(false, true, false), instance("shop-dev", "private", nil))
	msg := failure(t, e.do(http.MethodPost, "authentication", map[string]bool{"enabled": true}), http.StatusBadRequest)
	if !strings.Contains(msg, "does not declare") {
		t.Errorf("refusal %q", msg)
	}
	p := project(false)
	p.Spec.Template = nil
	e = newEnv(t, p)
	var got AuthenticationResponse
	result(t, e.do(http.MethodGet, "authentication", nil), &got)
	if got.SupportReason != AuthNotSelected {
		t.Errorf("no template reads %s", got.SupportReason)
	}
	p = project(false)
	p.Spec.Template.Name = "gone"
	e = newEnv(t, p)
	result(t, e.do(http.MethodGet, "authentication", nil), &got)
	if got.SupportReason != AuthMissing {
		t.Errorf("a missing template reads %s", got.SupportReason)
	}
}
