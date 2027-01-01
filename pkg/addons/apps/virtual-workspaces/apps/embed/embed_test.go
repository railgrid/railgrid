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

package embed

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/embedmanifest"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

var instanceGVK = schema.GroupVersionKind{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Kind: "Instance"}

type fakeWorkspaces struct{ ws verbs.Workspace }

func (f fakeWorkspaces) For(context.Context, string) (verbs.Workspace, error) { return f.ws, nil }

type fakeReviewer struct {
	fn func(attr authorizationv1.ResourceAttributes) (bool, error)
}

func (f fakeReviewer) Allowed(_ context.Context, _ string, _ user.Info, attr authorizationv1.ResourceAttributes) (bool, error) {
	return f.fn(attr)
}

func callVerb(t *testing.T, tbl verbs.Table, c client.Client, resource, name, verb, query string) (int, verbs.Envelope) {
	t.Helper()
	target := "/apis/apps.ai.railgrid.ai/v1alpha1/" + resource + "/" + name + "/" + verb
	if query != "" {
		target += "?" + query
	}
	r := httptest.NewRequest(http.MethodGet, target, nil)
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster:  "ws1",
		Resource: resource,
		Name:     name,
		Verb:     verb,
	})
	w := httptest.NewRecorder()
	tbl.Serve(w, r.WithContext(genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "alice"})), fakeWorkspaces{ws: verbs.Workspace{Client: c}})
	var env verbs.Envelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode envelope (%d %s): %v", w.Code, w.Body.String(), err)
	}
	return w.Code, env
}

func newFakeClient(objects ...client.Object) client.Client {
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(instanceGVK, meta.RESTScopeRoot)
	mapper.Add(appsv1alpha1.SchemeGroupVersion.WithKind("Project"), meta.RESTScopeRoot)
	return fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithRESTMapper(mapper).WithObjects(objects...).Build()
}

func promotedProject(name, uid, access, mode string, withManifest bool) (*appsv1alpha1.Project, *unstructured.Unstructured) {
	rawVals, _ := json.Marshal(map[string]any{"access": access})
	var embedSpec *appsv1alpha1.ProjectEmbedSpec
	if withManifest {
		m, digest, err := embedmanifest.Parse([]byte(`{"version":1,"widgets":[{"id":"margin","title":"Margin","route":"/margin","defaultHeight":420}]}`))
		if err != nil {
			panic(err)
		}
		embedSpec, err = embedmanifest.ToProjectEmbedSpec(m, digest)
		if err != nil {
			panic(err)
		}
	}
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(uid)},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Project " + name,
			Sharing: appsv1alpha1.ProjectSharingSpec{
				Publishing: appsv1alpha1.ProjectSharingPolicy{Mode: appsv1alpha1.ProjectSharingMode(mode)},
			},
			Embed: embedSpec,
			Environments: []appsv1alpha1.ProjectEnvironmentSpec{{
				Name: "production",
				Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
					Name:     "prod",
					Provider: "infrastructure",
					Kind:     appsv1alpha1.ProjectBindingKindProviderResource,
					ResourceRef: &appsv1alpha1.ProjectProviderResourceReference{
						APIVersion: "infrastructure.railgrid.ai/v1alpha1",
						Kind:       "Instance",
						Resource:   "instances",
						Name:       name + "-prod",
					},
					Values: runtime.RawExtension{Raw: rawVals},
				}},
			}},
		},
	}
	inst := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"values": map[string]any{"access": access},
		},
		"status": map[string]any{
			"phase": "Ready",
			"url":   "https://" + name + ".apps.example.com/",
		},
	}}
	inst.SetGroupVersionKind(instanceGVK)
	inst.SetName(name + "-prod")
	return p, inst
}

func TestGetProjectEmbedAccessAndZeroLeakage(t *testing.T) {
	p, inst := promotedProject("pricing", "uid-pricing", "private", "restricted", true)
	c := newFakeClient(p, inst)

	// 1. Authorized caller receives URL, canonical origin, and widgets.
	allowTbl := New(Options{Reviewer: fakeReviewer{fn: func(attr authorizationv1.ResourceAttributes) (bool, error) {
		return attr.Resource == "instances" && attr.Subresource == "access" && attr.Name == "pricing-prod" && attr.Verb == "get", nil
	}}}).Table()
	status, env := callVerb(t, allowTbl, c, verbs.ProjectsResource, "pricing", "embed", "expectedUID=uid-pricing")
	if status != http.StatusOK || env.Error != nil {
		t.Fatalf("unexpected status %d %+v", status, env.Error)
	}
	var got ProjectEmbedResponse
	if err := json.Unmarshal(env.Result, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Promoted || !got.Ready || !got.AccessAllowed || got.URL != "https://pricing.apps.example.com" || got.Origin != "https://pricing.apps.example.com" || len(got.Widgets) != 1 {
		t.Fatalf("unexpected allowed response: %+v", got)
	}

	// 2. Denied caller gets accessAllowed=false and strictly NO url/origin/widgets.
	denyTbl := New(Options{Reviewer: fakeReviewer{fn: func(authorizationv1.ResourceAttributes) (bool, error) {
		return false, nil
	}}}).Table()
	status, env = callVerb(t, denyTbl, c, verbs.ProjectsResource, "pricing", "embed", "")
	if status != http.StatusOK || env.Error != nil {
		t.Fatalf("unexpected status %d %+v", status, env.Error)
	}
	var denied ProjectEmbedResponse
	if err := json.Unmarshal(env.Result, &denied); err != nil {
		t.Fatal(err)
	}
	if !denied.Promoted || denied.Ready || denied.AccessAllowed || denied.AccessReason != "forbidden" {
		t.Fatalf("expected denied state, got %+v", denied)
	}
	if denied.URL != "" || denied.Origin != "" || len(denied.Widgets) != 0 || denied.ManifestDigest != "" {
		t.Fatalf("denied response leaked sensitive fields: %+v", denied)
	}

	// 3. UID mismatch returns 409 Conflict.
	status, env = callVerb(t, allowTbl, c, verbs.ProjectsResource, "pricing", "embed", "expectedUID=wrong-uid")
	if status != http.StatusConflict || env.Error == nil || env.Error.Code != "uid_mismatch" {
		t.Fatalf("expected 409 uid_mismatch, got %d %+v", status, env.Error)
	}
}

func TestGetProjectEmbedPublicAndUnpromoted(t *testing.T) {
	pubProj, pubInst := promotedProject("public-app", "uid-pub", "public", "public", false)
	unpromoted := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "draft-app", UID: "uid-draft"},
		Spec:       appsv1alpha1.ProjectSpec{DisplayName: "Draft App"},
	}
	c := newFakeClient(pubProj, pubInst, unpromoted)
	// Reviewer errors if called for public instance; verifies public skips instances/access SAR.
	tbl := New(Options{Reviewer: fakeReviewer{fn: func(authorizationv1.ResourceAttributes) (bool, error) {
		return false, errors.New("should not be called for public app")
	}}}).Table()

	status, env := callVerb(t, tbl, c, verbs.ProjectsResource, "public-app", "embed", "")
	if status != http.StatusOK {
		t.Fatalf("public app status %d %+v", status, env.Error)
	}
	var pub ProjectEmbedResponse
	_ = json.Unmarshal(env.Result, &pub)
	if !pub.Promoted || !pub.Ready || !pub.AccessAllowed || pub.PublishingMode != "public" || pub.URL == "" {
		t.Fatalf("unexpected public response: %+v", pub)
	}

	status, env = callVerb(t, tbl, c, verbs.ProjectsResource, "draft-app", "embed", "")
	if status != http.StatusOK {
		t.Fatalf("draft app status %d %+v", status, env.Error)
	}
	var draft ProjectEmbedResponse
	_ = json.Unmarshal(env.Result, &draft)
	if draft.Promoted || draft.Ready || draft.AccessAllowed || draft.AccessReason != "not_promoted" {
		t.Fatalf("unexpected draft response: %+v", draft)
	}
}

func TestListEmbeddableProjectsFiltersAndZeroLeakage(t *testing.T) {
	pAllowed, instAllowed := promotedProject("alpha", "uid-a", "private", "restricted", true)
	pDeniedInst, instDenied := promotedProject("beta", "uid-b", "private", "restricted", true)
	pHiddenProj, instHidden := promotedProject("gamma", "uid-g", "private", "restricted", true)
	pDraft := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "zeta-draft", UID: "uid-z"},
		Spec:       appsv1alpha1.ProjectSpec{DisplayName: "Zeta Draft"},
	}
	c := newFakeClient(pAllowed, instAllowed, pDeniedInst, instDenied, pHiddenProj, instHidden, pDraft)

	tbl := New(Options{Reviewer: fakeReviewer{fn: func(attr authorizationv1.ResourceAttributes) (bool, error) {
		if attr.Resource == "projects" && attr.Verb == "get" {
			return attr.Name != "gamma", nil
		}
		if attr.Resource == "instances" && attr.Subresource == "access" {
			return attr.Name == "alpha-prod", nil
		}
		return false, nil
	}}}).Table()

	status, env := callVerb(t, tbl, c, verbs.StudiosResource, appsv1alpha1.StudioName, "embeddable-project-list", "")
	if status != http.StatusOK || env.Error != nil {
		t.Fatalf("unexpected status %d %+v", status, env.Error)
	}
	var resp EmbeddableProjectsResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Items) != 3 {
		t.Fatalf("expected 3 visible projects (gamma filtered), got %d: %+v", len(resp.Items), resp.Items)
	}
	if resp.Items[0].ProjectName != "alpha" || !resp.Items[0].AccessAllowed || resp.Items[0].WidgetCount != 1 {
		t.Fatalf("unexpected alpha item: %+v", resp.Items[0])
	}
	if resp.Items[1].ProjectName != "beta" || resp.Items[1].AccessAllowed || resp.Items[1].URL != "" || resp.Items[1].WidgetCount != 0 {
		t.Fatalf("beta leaked fields or allowed access: %+v", resp.Items[1])
	}
	if resp.Items[2].ProjectName != "zeta-draft" || resp.Items[2].Promoted {
		t.Fatalf("unexpected draft item: %+v", resp.Items[2])
	}
}

func TestGetProjectEmbedNotReadyPendingInstanceAndDisplayNameFallback(t *testing.T) {
	p, inst := promotedProject("unnamed", "uid-u", "public", "public", false)
	p.Spec.DisplayName = ""
	_ = unstructured.SetNestedField(inst.Object, "Pending", "status", "phase")
	c := newFakeClient(p, inst)
	tbl := New(Options{Reviewer: fakeReviewer{fn: func(authorizationv1.ResourceAttributes) (bool, error) {
		return true, nil
	}}}).Table()

	status, env := callVerb(t, tbl, c, verbs.ProjectsResource, "unnamed", "embed", "")
	if status != http.StatusOK || env.Error != nil {
		t.Fatalf("unexpected status %d %+v", status, env.Error)
	}
	var got ProjectEmbedResponse
	if err := json.Unmarshal(env.Result, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Promoted || !got.AccessAllowed || got.Ready || got.URL != "" || got.Origin != "" {
		t.Fatalf("pending instance must not report ready or URL: %+v", got)
	}
	if got.DisplayName != "unnamed" {
		t.Fatalf("expected displayName fallback to p.Name, got %q", got.DisplayName)
	}
}

func TestListEmbeddableProjectsPropagatesReviewerError(t *testing.T) {
	p, inst := promotedProject("alpha", "uid-a", "public", "public", false)
	c := newFakeClient(p, inst)
	tbl := New(Options{Reviewer: fakeReviewer{fn: func(authorizationv1.ResourceAttributes) (bool, error) {
		return false, errors.New("sar unavailable")
	}}}).Table()

	status, env := callVerb(t, tbl, c, verbs.StudiosResource, appsv1alpha1.StudioName, "embeddable-project-list", "")
	if status == http.StatusOK || env.Error == nil {
		t.Fatalf("expected error response when reviewer fails, got %d %+v", status, env)
	}
}

type failingInstanceGetClient struct {
	client.Client
	failName string
	err      error
}

func (f failingInstanceGetClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if key.Name == f.failName {
		return f.err
	}
	return f.Client.Get(ctx, key, obj, opts...)
}

func TestListEmbeddableProjectsSkipsBrokenProjects(t *testing.T) {
	pHealthy, instHealthy := promotedProject("healthy", "uid-h", "public", "public", true)
	pBadJSON, _ := promotedProject("bad-json", "uid-j", "public", "public", false)
	pBadJSON.Spec.Environments[0].Bindings[0].Values = runtime.RawExtension{Raw: []byte(`"not-an-object"`)}
	pBadGVK, _ := promotedProject("bad-gvk", "uid-g", "public", "public", false)
	pBadGVK.Spec.Environments[0].Bindings[0].ResourceRef = &appsv1alpha1.ProjectProviderResourceReference{
		APIVersion: "unknown.railgrid.ai/v1",
		Kind:       "MissingKind",
		Resource:   "missingkinds",
		Name:       "bad-gvk-prod",
	}

	c := failingInstanceGetClient{
		Client:   newFakeClient(pHealthy, instHealthy, pBadJSON, pBadGVK),
		failName: "bad-gvk-prod",
		err:      errors.New("no matches for kind MissingKind"),
	}
	tbl := New(Options{Reviewer: fakeReviewer{fn: func(authorizationv1.ResourceAttributes) (bool, error) {
		return true, nil
	}}}).Table()

	status, env := callVerb(t, tbl, c, verbs.StudiosResource, appsv1alpha1.StudioName, "embeddable-project-list", "")
	if status != http.StatusOK || env.Error != nil {
		t.Fatalf("expected 200 skipping broken projects, got %d %+v", status, env.Error)
	}
	var resp EmbeddableProjectsResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Items) != 1 || resp.Items[0].ProjectName != "healthy" {
		t.Fatalf("expected only healthy project returned, got %+v", resp.Items)
	}
}
