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

package projects

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const testCluster = "ws1"

var (
	templateGVK = schema.GroupVersionKind{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Kind: "Template"}
	instanceGVK = schema.GroupVersionKind{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Kind: "Instance"}
)

// fixture is one workspace that bound the add-on, and the verbs served in
// it.
type fixture struct {
	t      *testing.T
	client client.Client
	files  *workspace.FileStore
	table  verbs.Table
	// checkouts are the checkout verb calls; checkout answers them.
	checkouts []codecommit.CheckoutRequest
	checkout  codecommit.Checkout
	// server is the verbs' server, its follow timeout shortened.
	server *Server
	// caller is who calls; nil is "alice".
	caller user.Info
}

func (f *fixture) For(_ context.Context, cluster string) (verbs.Workspace, error) {
	if cluster != testCluster {
		return verbs.Workspace{}, errors.New("not bound")
	}
	return verbs.Workspace{Client: f.client, Config: &rest.Config{Host: "http://127.0.0.1:1"}}, nil
}

func newFixture(t *testing.T, objects ...client.Object) *fixture {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{
		templateGVK, instanceGVK, bindings.RepositoryGVK, connectionGVK, repositoryCommitGVK,
		appsv1alpha1.SchemeGroupVersion.WithKind("Project"),
		appsv1alpha1.SchemeGroupVersion.WithKind("SourceWorkspace"),
	} {
		mapper.Add(gvk, meta.RESTScopeRoot)
	}
	f := &fixture{
		t: t,
		client: fake.NewClientBuilder().
			WithScheme(appsscheme.NewScheme()).
			WithRESTMapper(mapper).
			WithObjects(objects...).
			WithStatusSubresource(&appsv1alpha1.Project{}).
			// The API server gives every new object its incarnation and
			// creation time; the fake does not.
			WithInterceptorFuncs(interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if obj.GetUID() == "" {
					obj.SetUID(types.UID("uid-" + obj.GetName()))
				}
				if created := obj.GetCreationTimestamp(); created.IsZero() {
					obj.SetCreationTimestamp(metav1.Now())
				}
				return c.Create(ctx, obj, opts...)
			}}).
			Build(),
		files: workspace.NewFileStore(t.TempDir()),
	}
	f.files.RequireContextLedger()
	f.server = New(Options{
		Files:    f.files,
		Reviewer: &staticReviewer{allow: true},
		Fetch: func(context.Context, string, string) ([]workspace.File, error) {
			return []workspace.File{
				{Path: "index.html", Content: "<h1>hello</h1>\n"},
				{Path: ".github/workflows/build.yaml", Content: "on: push\n"},
				{Path: "README.md", Content: "never seeded\n"},
			}, nil
		},
		Checkout: func(_ context.Context, call verbs.Call, req codecommit.CheckoutRequest) (codecommit.Checkout, error) {
			if call.Cluster != req.Cluster {
				t.Errorf("checkout in %s for a call in %s", req.Cluster, call.Cluster)
			}
			f.checkouts = append(f.checkouts, req)
			return f.checkout, nil
		},
	})
	f.server.followTimeout, f.server.createWaitTimeout = 200*time.Millisecond, 200*time.Millisecond
	f.table = f.server.Table()
	return f
}

// call serves one verb and answers with the recorder.
func (f *fixture) call(method, resource, name, verb, query, body string, header http.Header) *httptest.ResponseRecorder {
	f.t.Helper()
	target := "/apis/apps.ai.railgrid.ai/v1alpha1/" + resource + "/" + name + "/" + verb
	if query != "" {
		target += "?" + query
	}
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	for key, values := range header {
		r.Header[key] = values
	}
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{Cluster: testCluster, Group: appsv1alpha1.GroupName, Version: appsv1alpha1.Version, Resource: resource, Name: name, Verb: verb})
	var caller user.Info = &user.DefaultInfo{Name: "alice"}
	if f.caller != nil {
		caller = f.caller
	}
	r = r.WithContext(genericapirequest.WithUser(ctx, caller))
	w := httptest.NewRecorder()
	f.table.Serve(w, r, f)
	return w
}

// result decodes the envelope's result into out, or fails on an error.
func result(t *testing.T, w *httptest.ResponseRecorder, out any) {
	t.Helper()
	var env verbs.Envelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("answer %d %q: %v", w.Code, w.Body.String(), err)
	}
	if w.Code != http.StatusOK || env.Error != nil {
		t.Fatalf("answer %d %+v", w.Code, env.Error)
	}
	if out != nil {
		if err := json.Unmarshal(env.Result, out); err != nil {
			t.Fatalf("result %s: %v", env.Result, err)
		}
	}
}

// failure is the envelope's error, which there must be.
func failure(t *testing.T, w *httptest.ResponseRecorder) *verbs.Error {
	t.Helper()
	var env verbs.Envelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Error == nil {
		t.Fatalf("answer %d %q is not an error", w.Code, w.Body.String())
	}
	env.Error.Status = w.Code
	return env.Error
}

func input(v any) string {
	raw, _ := json.Marshal(map[string]any{"input": v})
	return string(raw)
}

func (f *fixture) project(name string) *appsv1alpha1.Project {
	f.t.Helper()
	p := &appsv1alpha1.Project{}
	if err := f.client.Get(context.Background(), types.NamespacedName{Name: name}, p); err != nil {
		f.t.Fatalf("Project %s: %v", name, err)
	}
	return p
}

func (f *fixture) uncommitted(name string) []string {
	f.t.Helper()
	ws := f.project(name).Status.Workspace
	if ws == nil {
		return nil
	}
	return ws.UncommittedPaths
}

func (f *fixture) ledgerCtx() context.Context {
	return workspace.ContextWithLedger(context.Background(), projectledger.FromControllerClient(f.client))
}

func previewTemplate(name string, labels map[string]string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"exposure":    "public",
			"displayName": "Web application",
			"schema": map[string]any{"properties": map[string]any{
				"access": map[string]any{"type": "string", "enum": []any{"private", "public"}},
			}},
			"development": map[string]any{
				"components": map[string]any{
					"web": map[string]any{"workspacePath": ".", "port": "http", "devImage": "${railgrid.devImage.node}"},
				},
				"scaffold": map[string]any{"repository": "https://github.com/railgrid/scaffold-application", "ref": "v1"},
				"build":    map[string]any{"workflowPath": ".github/workflows/build.yaml"},
			},
		},
	}}
	obj.SetGroupVersionKind(templateGVK)
	obj.SetName(name)
	obj.SetLabels(labels)
	return obj
}

func validatedConnection(name string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{
		"conditions": []any{map[string]any{"type": "Validated", "status": "True"}},
	}}}
	obj.SetGroupVersionKind(connectionGVK)
	obj.SetName(name)
	return obj
}

func repository(name, connection string, labels map[string]string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"name": name, "connectionRef": connection},
		"status": map[string]any{
			"htmlURL":    "https://github.com/acme/" + name,
			"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
		},
	}}
	obj.SetGroupVersionKind(bindings.RepositoryGVK)
	obj.SetName(name)
	obj.SetUID(types.UID("uid-" + name))
	obj.SetLabels(labels)
	return obj
}

func TestDevelopmentTemplates(t *testing.T) {
	f := newFixture(t,
		previewTemplate("web", nil),
		previewTemplate("sandbox", map[string]string{platformOwnedLabel: "true"}),
	)
	var out struct {
		Templates []developmentTemplateView `json:"templates"`
	}
	result(t, f.call(http.MethodGet, "studios", "studio", "development-template-list", "", "", nil), &out)
	if len(out.Templates) != 1 {
		t.Fatalf("templates %+v, want web alone (sandbox is the platform's)", out.Templates)
	}
	web := out.Templates[0]
	if web.Name != "web" || !web.BrowserPreview || !web.HasScaffold || web.Components["web"] != "." ||
		web.DisplayName != "Web application" || !slices.Equal(web.PreviewAccessModes, []string{"private", "public"}) ||
		web.InstanceKind != "Instance" || web.RailgridAuthReason != authNotDeclared {
		t.Errorf("web template %+v", web)
	}
}

func TestCreateReadiness(t *testing.T) {
	var out createReadinessView
	result(t, newFixture(t).call(http.MethodGet, "studios", "studio", "create-readiness", "", "", nil), &out)
	if out.GitConnection.Status != gitConnectionMissing || out.GitConnection.Ready {
		t.Errorf("no connection: %+v", out)
	}
	result(t, newFixture(t, validatedConnection("github")).call(http.MethodGet, "studios", "studio", "create-readiness", "", "", nil), &out)
	if !out.GitConnection.Ready || out.GitConnection.ConnectionRef != "github" {
		t.Errorf("a validated connection: %+v", out)
	}
}

func TestImportRepositories(t *testing.T) {
	f := newFixture(t,
		repository("free", "github", nil),
		repository("taken", "github", map[string]string{bindings.ProjectLabel: "shop"}),
	)
	var out struct {
		Repositories []importRepositoryView `json:"repositories"`
	}
	result(t, f.call(http.MethodGet, "studios", "studio", "import-repository-list", "", "", nil), &out)
	if len(out.Repositories) != 2 || out.Repositories[0].Ref != "free" || out.Repositories[1].Ref != "taken" || out.Repositories[0].HTMLURL == "" {
		t.Errorf("repositories %+v, want both repos under N:1 monorepo support", out.Repositories)
	}
}

// Creation with a Template and a validated Connection: the Project carries
// the teardown finalizer, the development binding and the Repository the
// reconciler is to create, and its working copy the scaffold, uncommitted.
func TestCreateProject(t *testing.T) {
	f := newFixture(t, previewTemplate("web", nil), validatedConnection("github"))
	var view projectView
	result(t, f.call(http.MethodPost, "studios", "studio", "create-project", "",
		input(map[string]any{"displayName": "Coffee Shop", "templateName": "web", "prompt": "a shop for coffee"}), nil), &view)

	if view.Name != "coffee-shop" || view.Template != "web" || view.UID == "" {
		t.Errorf("view %+v", view)
	}
	p := f.project("coffee-shop")
	if !slices.Contains(p.Finalizers, appsv1alpha1.ProjectFinalizer) {
		t.Errorf("finalizers %v", p.Finalizers)
	}
	if p.Spec.Repository == nil || p.Spec.Repository.RepositoryRef != "coffee-shop" || p.Spec.Repository.ConnectionRef != "github" || p.Spec.Repository.Adopted {
		t.Errorf("repository binding %+v", p.Spec.Repository)
	}
	if p.Spec.Sharing.Preview.Mode != appsv1alpha1.ProjectSharingModePrivate {
		t.Errorf("sharing %+v, want private", p.Spec.Sharing)
	}
	var dev *appsv1alpha1.ProjectProviderBindingSpec
	for _, env := range p.Spec.Environments {
		for i := range env.Bindings {
			if bindings.IsDevelopment(env.Name, env.Bindings[i]) {
				dev = &env.Bindings[i]
			}
		}
	}
	if dev == nil || dev.ResourceRef == nil || dev.ResourceRef.Name != "coffee-shop-dev" || dev.ResourceRef.Kind != templateinfo.InstanceKind {
		t.Fatalf("development binding %+v", dev)
	}
	values, _ := bindings.Values(*dev)
	if values["railgridMode"] != "development" || values[bindings.AccessField] != bindings.AccessPrivate {
		t.Errorf("development values %v", values)
	}
	// The Project is the one write: its status and its working copy are the
	// reconciler's (controllers/project/seed.go).
	if p.Status.Phase != "" || p.Status.Workspace != nil {
		t.Errorf("the verb wrote status %+v", p.Status)
	}
	if got := f.uncommitted("coffee-shop"); len(got) != 0 {
		t.Errorf("uncommitted %v, want the working copy left to the reconciler", got)
	}
}

func TestCreateProjectStream(t *testing.T) {
	f := newFixture(t, previewTemplate("web", nil))
	w := f.call(http.MethodPost, "studios", "studio", "create-project-stream", "", input(map[string]any{"displayName": "Blog", "templateName": "web"}), nil)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("answer %d %s", w.Code, w.Header().Get("Content-Type"))
	}
	body := w.Body.String()
	for _, want := range []string{"event: status\ndata: {\"message\":\"Preparing project\"}", "Creating project", "event: created\ndata: {"} {
		if !strings.Contains(body, want) {
			t.Errorf("stream lacks %q:\n%s", want, body)
		}
	}
	// Without a Connection the project has no Repository: it is optional.
	if f.project("blog").Spec.Repository != nil {
		t.Errorf("a repository without a connection")
	}

	w = f.call(http.MethodPost, "studios", "studio", "create-project-stream", "", input(map[string]any{"displayName": "Blog", "templateName": "missing"}), nil)
	if !strings.Contains(w.Body.String(), "event: error") {
		t.Errorf("a failed creation streams no error:\n%s", w.Body.String())
	}
}

// The stream follows the reconciler on the Project: its conditions' messages
// are the steps, and SourceSeeded ends it.
func TestCreateProjectStreamFollowsTheReconciler(t *testing.T) {
	f := newFixture(t, previewTemplate("web", nil))
	f.server.followTimeout = 10 * time.Second
	go func() {
		// The reconciler, as far as the stream sees it.
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			p := &appsv1alpha1.Project{}
			if err := f.client.Get(context.Background(), types.NamespacedName{Name: "cafe"}, p); err != nil {
				continue
			}
			meta.SetStatusCondition(&p.Status.Conditions, metav1.Condition{
				Type: appsv1alpha1.ProjectConditionSourceSeeded, Status: metav1.ConditionTrue, Reason: "Seeded",
				Message: "Scaffold attached (2 files)", ObservedGeneration: p.Generation,
			})
			if f.client.Status().Update(context.Background(), p) == nil {
				return
			}
		}
	}()
	started := time.Now()
	w := f.call(http.MethodPost, "studios", "studio", "create-project-stream", "", input(map[string]any{"displayName": "Cafe", "templateName": "web"}), nil)
	body := w.Body.String()
	if !strings.Contains(body, "Scaffold attached (2 files)") || !strings.Contains(body, "event: created") {
		t.Errorf("stream:\n%s", body)
	}
	if time.Since(started) > 8*time.Second {
		t.Errorf("the stream did not end on SourceSeeded")
	}
}

func TestCreateProjectRefusals(t *testing.T) {
	f := newFixture(t, previewTemplate("web", nil), previewTemplate("sandbox", map[string]string{platformOwnedLabel: "true"}))
	for name, req := range map[string]map[string]any{
		"a platform template":            {"displayName": "x", "templateName": "sandbox"},
		"a missing template":             {"displayName": "x", "templateName": "nope"},
		"no name at all":                 {"repositoryMode": "none"},
		"a name that is no DNS label":    {"name": "Not A Label", "displayName": "x"},
		"an unknown repository mode":     {"displayName": "x", "repositoryMode": "sometimes"},
		"none and a connection":          {"displayName": "x", "repositoryMode": "none", "connectionRef": "github"},
		"a repository that is not there": {"existingRepositoryRef": "nope"},
	} {
		if verr := failure(t, f.call(http.MethodPost, "studios", "studio", "create-project", "", input(req), nil)); verr.Status != http.StatusBadRequest {
			t.Errorf("%s: %d %s %q, want 400", name, verr.Status, verr.Code, verr.Message)
		}
	}
	// A blank project needs no template.
	result(t, f.call(http.MethodPost, "studios", "studio", "create-project", "", input(map[string]any{"prompt": "create an empty project"}), nil), nil)
}

// An import claims the Repository and loads its tree, which is the
// Repository's own content and so is not uncommitted.
func TestCreateProjectImportsARepository(t *testing.T) {
	f := newFixture(t, previewTemplate("web", nil), repository("legacy", "github", nil), validatedConnection("github"))
	f.checkout = codecommit.Checkout{Ref: "main", CommitSHA: strings.Repeat("a", 40), Files: []codecommit.CheckoutFile{
		{Path: "main.go", Content: "package main\n"},
		{Path: "logo.png", Content: base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', 0}), Encoding: "base64"},
	}}
	var view projectView
	result(t, f.call(http.MethodPost, "studios", "studio", "create-project", "", input(map[string]any{"existingRepositoryRef": "legacy", "templateName": "web"}), nil), &view)
	if view.Name != "legacy" || view.Repository == nil || view.Repository.Status != repositoryReady {
		t.Errorf("view %+v repository %+v", view, view.Repository)
	}
	p := f.project("legacy")
	if p.Spec.Repository == nil || !p.Spec.Repository.Adopted {
		t.Fatalf("binding %+v", p.Spec.Repository)
	}
	// The claim and the tree are the reconciler's: the verb wrote the
	// Project only.
	repo, err := getObject(context.Background(), f.client, bindings.RepositoryGVK, "legacy")
	if err != nil || repo.GetLabels()[bindings.ProjectLabel] != "" {
		t.Errorf("the verb claimed the repository: %v %v", repo.GetLabels(), err)
	}
	if len(f.checkouts) != 0 {
		t.Errorf("the verb checked out %+v", f.checkouts)
	}
	if got := f.uncommitted("legacy"); len(got) != 0 {
		t.Errorf("uncommitted %v", got)
	}
	// Re-importing the same repo at overlapping path "." is rejected with 409 Conflict.
	if verr := failure(t, f.call(http.MethodPost, "studios", "studio", "create-project", "", input(map[string]any{"existingRepositoryRef": "legacy", "name": "again"}), nil)); verr.Status != http.StatusConflict {
		t.Errorf("overlapping repository import: %+v, want 409 Conflict", verr)
	}
}

func createProject(t *testing.T, f *fixture, req map[string]any) *appsv1alpha1.Project {
	t.Helper()
	var view projectView
	result(t, f.call(http.MethodPost, "studios", "studio", "create-project", "", input(req), nil), &view)
	return f.project(view.Name)
}

func TestSetTemplate(t *testing.T) {
	f := newFixture(t, previewTemplate("web", nil), previewTemplate("other", nil))
	p := createProject(t, f, map[string]any{"displayName": "Shop", "templateName": "web", "repositoryMode": "none"})
	instance := &unstructured.Unstructured{}
	instance.SetGroupVersionKind(instanceGVK)
	instance.SetName("shop-dev")
	if err := f.client.Create(context.Background(), instance); err != nil {
		t.Fatal(err)
	}

	var out templateSelectResponse
	result(t, f.call(http.MethodPost, "projects", p.Name, "set-template", "", input(map[string]any{"template": "other"}), nil), &out)
	if out.Template != "other" || out.Components["web"] != "." || len(out.Project) == 0 {
		t.Errorf("answer %+v", out)
	}
	if got := f.project(p.Name).Spec.Template; got == nil || got.Name != "other" {
		t.Errorf("template %+v", got)
	}
	// The Instance is the reconciler's to replace: the verb writes the
	// Project only.
	if err := f.client.Get(context.Background(), types.NamespacedName{Name: "shop-dev"}, instance); err != nil {
		t.Errorf("the verb touched the Instance: %v", err)
	}
	if verr := failure(t, f.call(http.MethodPost, "projects", p.Name, "set-template", "", input(map[string]any{"template": "gone"}), nil)); verr.Status != http.StatusNotFound {
		t.Errorf("a missing template: %+v", verr)
	}
}

func TestSetTemplateAuto(t *testing.T) {
	multiComponentTemplate := func(name string) *unstructured.Unstructured {
		obj := previewTemplate(name, nil)
		_ = unstructured.SetNestedMap(obj.Object, map[string]any{
			"web": map[string]any{"workspacePath": "web", "port": "http", "devImage": "${railgrid.devImage.node}"},
			"api": map[string]any{"workspacePath": "api", "port": "http", "devImage": "${railgrid.devImage.node}"},
		}, "spec", "development", "components")
		return obj
	}

	t.Run("infers template from project files", func(t *testing.T) {
		script := &scriptedModel{replies: []scriptedReply{{
			content: "```json\n{\"templateName\":\"application\",\"reason\":\"Has separate web/ and api/ packages.\"}\n```",
		}}}
		f, _ := planFixture(
			t,
			script,
			&allowing{models: map[string]bool{"fast": true}},
			[]aiv1alpha1.Model{readyModel("fast", true)},
			previewTemplate("simple-webapp", nil),
			multiComponentTemplate("application"),
		)
		p := createProject(t, f, map[string]any{"displayName": "Blank Import", "repositoryMode": "none"})
		scope := workspace.Scope{Cluster: testCluster, ProjectName: p.Name, ProjectUID: string(p.UID)}
		ledCtx := f.ledgerCtx()
		if _, err := f.files.WriteFile(ledCtx, scope, workspace.WriteOptions{Path: "web/package.json", Content: `{"name":"web"}`}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.files.WriteFile(ledCtx, scope, workspace.WriteOptions{Path: "api/package.json", Content: `{"name":"api"}`}); err != nil {
			t.Fatal(err)
		}

		var out templateSelectResponse
		result(t, f.call(http.MethodPost, "projects", p.Name, "set-template", "", input(map[string]any{"auto": true}), nil), &out)
		if out.Template != "application" || out.Source != "inferred" || !strings.Contains(out.Reason, "web/ and api/") {
			t.Fatalf("unexpected auto result: %+v", out)
		}
		if got := f.project(p.Name).Spec.Template; got == nil || got.Name != "application" {
			t.Fatalf("project template = %+v, want application", got)
		}
		if len(script.requests) != 1 || !strings.Contains(script.requests[0].Messages[0].Content, "web/package.json") || !strings.Contains(script.requests[0].Messages[0].Content, "api/package.json") {
			t.Fatalf("expected evidence snippets in model request, got %+v", script.requests)
		}
	})

	t.Run("falls back to simple-webapp when model fails or returns invalid template", func(t *testing.T) {
		for name, tc := range map[string]struct {
			models []aiv1alpha1.Model
			reply  scriptedReply
		}{
			"no model": {
				models: nil,
			},
			"provider error": {
				models: []aiv1alpha1.Model{readyModel("fast", true)},
				reply:  scriptedReply{err: errors.New("boom")},
			},
			"unknown template": {
				models: []aiv1alpha1.Model{readyModel("fast", true)},
				reply:  scriptedReply{content: `{"templateName":"nonexistent","reason":"nope"}`},
			},
		} {
			t.Run(name, func(t *testing.T) {
				script := &scriptedModel{replies: []scriptedReply{tc.reply}}
				f, _ := planFixture(
					t,
					script,
					&allowing{models: map[string]bool{"fast": true}},
					tc.models,
					multiComponentTemplate("application"),
					previewTemplate("simple-webapp", nil),
				)
				p := createProject(t, f, map[string]any{"displayName": "Imported App", "repositoryMode": "none"})
				scope := workspace.Scope{Cluster: testCluster, ProjectName: p.Name, ProjectUID: string(p.UID)}
				ledCtx := f.ledgerCtx()
				if _, err := f.files.WriteFile(ledCtx, scope, workspace.WriteOptions{Path: "package.json", Content: `{"name":"app"}`}); err != nil {
					t.Fatal(err)
				}

				var out templateSelectResponse
				result(t, f.call(http.MethodPost, "projects", p.Name, "set-template", "", input(map[string]any{"auto": true}), nil), &out)
				if out.Template != "simple-webapp" || out.Source != "fallback" {
					t.Fatalf("unexpected fallback result: %+v", out)
				}
				if got := f.project(p.Name).Spec.Template; got == nil || got.Name != "simple-webapp" {
					t.Fatalf("project template = %+v, want simple-webapp", got)
				}
			})
		}
	})

	t.Run("falls back to first non-addon browser-preview template when simple-webapp is absent", func(t *testing.T) {
		script := &scriptedModel{}
		f, _ := planFixture(
			t,
			script,
			&allowing{models: map[string]bool{}},
			nil,
			previewTemplate("addon", nil),
			previewTemplate("custom-web", nil),
		)
		p := createProject(t, f, map[string]any{"displayName": "Custom App", "repositoryMode": "none"})

		var out templateSelectResponse
		result(t, f.call(http.MethodPost, "projects", p.Name, "set-template", "", input(map[string]any{"auto": true}), nil), &out)
		if out.Template != "custom-web" || out.Source != "fallback" {
			t.Fatalf("unexpected fallback result: %+v", out)
		}
	})

	t.Run("skips harness default model and uses another ready chat model", func(t *testing.T) {
		script := &scriptedModel{replies: []scriptedReply{{
			content: `{"templateName":"application","reason":"Separate web and api folders."}`,
		}}}
		f := newFixture(t, previewTemplate("simple-webapp", nil), multiComponentTemplate("application"))
		harnessProvider := &aiv1alpha1.ModelProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "claude"},
			Spec:       aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderClaudeCode, AuthMode: "host"},
		}
		chatProvider := &aiv1alpha1.ModelProvider{
			ObjectMeta: metav1.ObjectMeta{Name: "openai"},
			Spec:       aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderOpenAICompatible, BaseURL: "https://models.example/v1", SecretRef: &aiv1alpha1.SecretKeyRef{Name: "openai-key"}},
		}
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: aiv1alpha1.SecretNamespace, Name: "openai-key"}, Data: map[string][]byte{"apiKey": []byte("sk-test")}}
		harnessModel := aiv1alpha1.Model{
			ObjectMeta: metav1.ObjectMeta{Name: "claude-default"},
			Spec:       aiv1alpha1.ModelSpec{ProviderRef: aiv1alpha1.LocalObjectReference{Name: "claude"}, Model: "claude-sonnet", Default: true},
			Status:     aiv1alpha1.ModelStatus{Conditions: []metav1.Condition{{Type: aiv1alpha1.ConditionReady, Status: metav1.ConditionTrue}}},
		}
		fastModel := readyModel("fast", false)
		reader := fake.NewClientBuilder().WithScheme(modelScheme).WithObjects(harnessProvider, chatProvider, secret, &harnessModel, &fastModel).Build()
		server := New(Options{
			Files:    f.files,
			Fetch:    func(context.Context, string, string) ([]workspace.File, error) { return nil, nil },
			Reviewer: &allowing{models: map[string]bool{"claude-default": true, "fast": true}},
			ModelReader: func(context.Context, verbs.Call) (client.Reader, error) {
				return reader, nil
			},
			PlanModel: func(s resolve.Settings) (PlanModel, error) {
				script.mu.Lock()
				script.settings = append(script.settings, s)
				script.mu.Unlock()
				return script, nil
			},
		})
		server.followTimeout, server.createWaitTimeout = 200*time.Millisecond, 200*time.Millisecond
		f.table = server.Table()

		p := createProject(t, f, map[string]any{"displayName": "Harness Default Import", "repositoryMode": "none"})
		scope := workspace.Scope{Cluster: testCluster, ProjectName: p.Name, ProjectUID: string(p.UID)}
		ledCtx := f.ledgerCtx()
		if _, err := f.files.WriteFile(ledCtx, scope, workspace.WriteOptions{Path: "web/package.json", Content: `{"name":"web"}`}); err != nil {
			t.Fatal(err)
		}

		var out templateSelectResponse
		result(t, f.call(http.MethodPost, "projects", p.Name, "set-template", "", input(map[string]any{"auto": true}), nil), &out)
		if out.Template != "application" || out.Source != "inferred" {
			t.Fatalf("unexpected auto result: %+v", out)
		}
		if len(script.settings) != 1 || script.settings[0].Model != "fast" {
			t.Fatalf("expected non-harness model fast, got %+v", script.settings)
		}
	})

	t.Run("retries optimistic concurrency conflicts on explicit and auto set-template", func(t *testing.T) {
		f := newFixture(t, previewTemplate("simple-webapp", nil), multiComponentTemplate("application"))
		p := createProject(t, f, map[string]any{"displayName": "Conflict App", "repositoryMode": "none"})
		baseClient := f.client
		conflictsRemaining := 1
		f.client = &updateInterceptorClient{
			Client: baseClient,
			update: func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
				if conflictsRemaining > 0 {
					conflictsRemaining--
					latest := &appsv1alpha1.Project{}
					if err := baseClient.Get(ctx, client.ObjectKeyFromObject(obj), latest); err != nil {
						return err
					}
					latest.Spec.Description = "concurrently updated"
					if err := baseClient.Update(ctx, latest); err != nil {
						return err
					}
					return apierrors.NewConflict(schema.GroupResource{Group: appsv1alpha1.GroupName, Resource: "projects"}, obj.GetName(), errors.New("stale resourceVersion"))
				}
				return baseClient.Update(ctx, obj, opts...)
			},
		}
		var out templateSelectResponse
		result(t, f.call(http.MethodPost, "projects", p.Name, "set-template", "", input(map[string]any{"template": "simple-webapp"}), nil), &out)
		if out.Template != "simple-webapp" {
			t.Fatalf("expected simple-webapp after retry, got %+v", out)
		}
		if got := f.project(p.Name); got.Spec.Template == nil || got.Spec.Template.Name != "simple-webapp" || got.Spec.Description != "concurrently updated" {
			t.Fatalf("unexpected project state after conflict retry: %+v", got.Spec)
		}
	})

	t.Run("preserves server error status codes on set-template", func(t *testing.T) {
		f := newFixture(t, previewTemplate("simple-webapp", nil))
		p := createProject(t, f, map[string]any{"displayName": "Server Error App", "repositoryMode": "none"})
		f.client = &updateInterceptorClient{
			Client: f.client,
			update: func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
				return apierrors.NewServiceUnavailable("apiserver temporarily unavailable")
			},
		}
		verr := failure(t, f.call(http.MethodPost, "projects", p.Name, "set-template", "", input(map[string]any{"template": "simple-webapp"}), nil))
		if verr.Status != http.StatusServiceUnavailable {
			t.Fatalf("expected HTTP 503, got %+v", verr)
		}
	})

	t.Run("refreshes project after inference before updating", func(t *testing.T) {
		script := &scriptedModel{replies: []scriptedReply{{
			content: `{"templateName":"application","reason":"Separate web and api folders."}`,
		}}}
		f, _ := planFixture(
			t,
			script,
			&allowing{models: map[string]bool{"fast": true}},
			[]aiv1alpha1.Model{readyModel("fast", true)},
			previewTemplate("simple-webapp", nil),
			multiComponentTemplate("application"),
		)
		p := createProject(t, f, map[string]any{"displayName": "Slow Infer App", "repositoryMode": "none"})
		scope := workspace.Scope{Cluster: testCluster, ProjectName: p.Name, ProjectUID: string(p.UID)}
		ledCtx := f.ledgerCtx()
		if _, err := f.files.WriteFile(ledCtx, scope, workspace.WriteOptions{Path: "web/package.json", Content: `{"name":"web"}`}); err != nil {
			t.Fatal(err)
		}
		origClient := f.client
		mutated := false
		f.client = &updateInterceptorClient{
			Client: origClient,
			update: func(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
				if !mutated {
					mutated = true
					// Simulate an edit arriving while inference ran; fresh re-read should already see it.
					if proj, ok := obj.(*appsv1alpha1.Project); ok && proj.Spec.Description != "from concurrent write" {
						return errors.New("expected autoSelectTemplate to re-read latest project before update")
					}
				}
				return origClient.Update(ctx, obj, opts...)
			},
		}
		reader := fake.NewClientBuilder().WithScheme(modelScheme).WithObjects(
			&aiv1alpha1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: "openai"}, Spec: aiv1alpha1.ModelProviderSpec{Type: aiv1alpha1.ModelProviderOpenAICompatible, BaseURL: "https://models.example/v1", SecretRef: &aiv1alpha1.SecretKeyRef{Name: "k"}}},
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: aiv1alpha1.SecretNamespace, Name: "k"}, Data: map[string][]byte{"apiKey": []byte("sk-test")}},
			func() *aiv1alpha1.Model { m := readyModel("fast", true); return &m }(),
		).Build()
		srv := New(Options{
			Files:       f.files,
			Fetch:       func(context.Context, string, string) ([]workspace.File, error) { return nil, nil },
			Reviewer:    &allowing{models: map[string]bool{"fast": true}},
			ModelReader: func(context.Context, verbs.Call) (client.Reader, error) { return reader, nil },
			PlanModel: func(resolve.Settings) (PlanModel, error) {
				return &mutatingModel{inner: script, mutate: func() {
					latest := &appsv1alpha1.Project{}
					if err := origClient.Get(context.Background(), client.ObjectKey{Name: p.Name}, latest); err == nil {
						latest.Spec.Description = "from concurrent write"
						_ = origClient.Update(context.Background(), latest)
					}
				}}, nil
			},
		})
		srv.followTimeout, srv.createWaitTimeout = 200*time.Millisecond, 200*time.Millisecond
		f.table = srv.Table()

		var out templateSelectResponse
		result(t, f.call(http.MethodPost, "projects", p.Name, "set-template", "", input(map[string]any{"auto": true}), nil), &out)
		if out.Template != "application" || out.Source != "inferred" {
			t.Fatalf("unexpected result: %+v", out)
		}
		if got := f.project(p.Name); got.Spec.Description != "from concurrent write" {
			t.Fatalf("lost concurrent edit: %+v", got.Spec)
		}
	})
}

type updateInterceptorClient struct {
	client.Client
	update func(context.Context, client.Object, ...client.UpdateOption) error
}

func (c *updateInterceptorClient) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	return c.update(ctx, obj, opts...)
}

type mutatingModel struct {
	inner  PlanModel
	mutate func()
}

func (m *mutatingModel) Stream(ctx context.Context, req model.Request, on func(model.Delta)) (model.Response, error) {
	if m.mutate != nil {
		m.mutate()
	}
	return m.inner.Stream(ctx, req, on)
}

func TestSetRepository(t *testing.T) {
	f := newFixture(t, previewTemplate("web", nil), validatedConnection("github"))
	p := createProject(t, f, map[string]any{"displayName": "Shop", "templateName": "web", "repositoryMode": "none"})

	var view projectView
	result(t, f.call(http.MethodPost, "projects", p.Name, "set-repository", "", input(map[string]any{"connectionRef": "github"}), nil), &view)
	got := f.project(p.Name)
	if got.Spec.Repository == nil || !strings.HasPrefix(got.Spec.Repository.RepositoryRef, "shop-") || got.Spec.Repository.ConnectionRef != "github" {
		t.Fatalf("binding %+v", got.Spec.Repository)
	}
	if got.Annotations[bindings.InitializeRepositoryAnnotation] != got.Spec.Repository.RepositoryRef {
		t.Errorf("the working copy is not asked to be the first commit: %v", got.Annotations)
	}
	if view.Repository == nil || view.Repository.Status != repositoryProvisioning {
		t.Errorf("view repository %+v", view.Repository)
	}
	// The same connection again is an idempotent write; another is refused.
	result(t, f.call(http.MethodPost, "projects", p.Name, "set-repository", "", input(map[string]any{"connectionRef": "github"}), nil), nil)
	if verr := failure(t, f.call(http.MethodPost, "projects", p.Name, "set-repository", "", input(map[string]any{"connectionRef": "gitlab"}), nil)); verr.Status != http.StatusConflict {
		t.Errorf("another connection: %+v", verr)
	}
	if verr := failure(t, f.call(http.MethodPost, "projects", p.Name, "set-repository", "", input(map[string]any{}), nil)); verr.Status != http.StatusBadRequest {
		t.Errorf("no connection: %+v", verr)
	}
}

// A Repository whose name was taken on the git host can be retried under a
// new name; the old one is released.
func TestSetRepositoryRetry(t *testing.T) {
	f := newFixture(t, previewTemplate("web", nil), validatedConnection("github"))
	p := createProject(t, f, map[string]any{"name": "shop", "displayName": "Shop", "templateName": "web"})
	repo := repository("shop", "github", map[string]string{bindings.ProjectLabel: "shop"})
	repo.SetAnnotations(map[string]string{bindings.RepositoryCreateOnlyAnnotation: "true", bindings.RepositoryProjectUIDAnnotation: string(p.UID)})
	repo.SetGeneration(1)
	repo.Object["status"] = map[string]any{"observedGeneration": int64(1), "conditions": []any{
		map[string]any{"type": "Ready", "status": "False", "reason": "RepositoryIdentityConflict"},
	}}
	if err := f.client.Create(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
	var view projectView
	result(t, f.call(http.MethodGet, "projects", "shop", "view", "", "", nil), &view)
	if view.Repository == nil || !view.Repository.CanRetryCreation || view.Repository.Status != repositoryFailed {
		t.Fatalf("view repository %+v", view.Repository)
	}
	if verr := failure(t, f.call(http.MethodPost, "projects", "shop", "set-repository", "", input(map[string]any{"connectionRef": "github", "retryRepositoryRef": "shop", "projectUID": "stale"}), nil)); verr.Status != http.StatusConflict {
		t.Errorf("a retry for another incarnation: %+v", verr)
	}
	result(t, f.call(http.MethodPost, "projects", "shop", "set-repository", "", input(map[string]any{"connectionRef": "github", "retryRepositoryRef": "shop", "projectUID": string(p.UID)}), nil), nil)
	got := f.project("shop")
	if got.Spec.Repository.RepositoryRef == "shop" || got.Annotations[bindings.SupersededRepositoryAnnotation] != "shop" {
		t.Errorf("binding %+v annotations %v", got.Spec.Repository, got.Annotations)
	}
}

func TestView(t *testing.T) {
	f := newFixture(t, previewTemplate("web", nil), repository("shop", "github", nil), validatedConnection("github"))
	commit := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"repositoryRef": "shop", "message": "Update index.html"},
		"status": map[string]any{"phase": "Succeeded", "commitSHA": strings.Repeat("b", 40), "source": map[string]any{"fileCount": int64(2)}},
	}}
	commit.SetGroupVersionKind(repositoryCommitGVK)
	commit.SetName("commit-1")
	commit.SetLabels(map[string]string{repositoryLabel: "shop"})
	if err := f.client.Create(context.Background(), commit); err != nil {
		t.Fatal(err)
	}
	createProject(t, f, map[string]any{"name": "shop", "displayName": "Shop", "templateName": "web", "existingRepositoryRef": "shop"})
	var view projectView
	result(t, f.call(http.MethodGet, "projects", "shop", "view", "", "", nil), &view)
	if view.Repository == nil || view.Repository.Status != repositoryReady || len(view.Repository.Commits) != 1 ||
		view.Repository.Commits[0].FileCount != 2 || view.Repository.Commits[0].Message != "Update index.html" {
		t.Errorf("repository %+v", view.Repository)
	}
	if len(view.Environments) != 1 || view.Environments[0].Name != bindings.DevelopmentEnvironment || len(view.Environments[0].Bindings) != 1 {
		t.Errorf("environments %+v", view.Environments)
	}
	if verr := failure(t, f.call(http.MethodGet, "projects", "nope", "view", "", "", nil)); verr.Status != http.StatusNotFound {
		t.Errorf("a missing project: %+v", verr)
	}
}

func TestFiles(t *testing.T) {
	f := newFixture(t, previewTemplate("web", nil))
	p := createProject(t, f, map[string]any{"name": "shop", "displayName": "Shop", "repositoryMode": "none"})
	header := func(kv ...string) http.Header {
		h := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			h.Set(kv[i], kv[i+1])
		}
		return h
	}
	write := func(path, content string, h http.Header) *httptest.ResponseRecorder {
		return f.call(http.MethodPut, "projects", p.Name, "files-content", "path="+url.QueryEscape(path), input(map[string]any{"content": content}), h)
	}

	// A write needs a precondition: create only, or the exact version.
	if verr := failure(t, write("src/app.js", "one", nil)); verr.Status != http.StatusPreconditionRequired {
		t.Errorf("an unconditional write: %+v", verr)
	}
	var created fileWriteView
	result(t, write("src/app.js", "one", header("If-None-Match", "*")), &created)
	if !created.Created || created.Version == "" || created.Path != "src/app.js" {
		t.Errorf("created %+v", created)
	}
	if verr := failure(t, write("src/app.js", "again", header("If-None-Match", "*"))); verr.Status != http.StatusPreconditionFailed {
		t.Errorf("a second create: %+v", verr)
	}
	var read fileContentView
	result(t, f.call(http.MethodGet, "projects", p.Name, "files-content", "path=src/app.js", "", nil), &read)
	if read.Content != "one" || read.Version != created.Version {
		t.Errorf("read %+v", read)
	}
	var replaced fileWriteView
	result(t, write("src/app.js", "two", header("If-Match", `"`+read.Version+`"`)), &replaced)
	if replaced.Created || replaced.Version == read.Version {
		t.Errorf("replaced %+v", replaced)
	}
	if verr := failure(t, write("src/app.js", "three", header("If-Match", `"`+read.Version+`"`))); verr.Status != http.StatusPreconditionFailed ||
		verr.Details == nil || verr.Details.Conflict == nil || verr.Details.Conflict.Code != "stale_source" || !slices.Equal(verr.Details.Conflict.ChangedFiles, []string{"src/app.js"}) {
		t.Errorf("a stale version: %+v (details %+v)", verr, verr.Details)
	}

	// A binary file, as base64, and its raw bytes with the version as ETag.
	binary := []byte{0xff, 0x00, 0x01}
	result(t, f.call(http.MethodPut, "projects", p.Name, "files-content", "path=img/a.png",
		input(map[string]any{"content": base64.StdEncoding.EncodeToString(binary), "encoding": "base64"}), header("If-None-Match", "*")), &created)
	if !created.Binary {
		t.Errorf("binary write %+v", created)
	}
	raw := f.call(http.MethodGet, "projects", p.Name, "files-raw", "path=img/a.png&download=1", "", nil)
	body, _ := io.ReadAll(raw.Body)
	if raw.Code != http.StatusOK || string(body) != string(binary) || raw.Header().Get("Content-Type") != "image/png" ||
		raw.Header().Get("ETag") != `"`+created.Version+`"` || !strings.HasPrefix(raw.Header().Get("Content-Disposition"), "attachment") {
		t.Errorf("raw %d %q %v", raw.Code, body, raw.Header())
	}
	if again := f.call(http.MethodGet, "projects", p.Name, "files-raw", "path=img/a.png", "", header("If-None-Match", `"`+created.Version+`"`)); again.Code != http.StatusNotModified {
		t.Errorf("an unchanged file answered %d", again.Code)
	}

	// Upload: every file or none.
	upload := func(req uploadRequest) *httptest.ResponseRecorder {
		return f.call(http.MethodPost, "projects", p.Name, "files-upload", "", input(req), nil)
	}
	if verr := failure(t, upload(uploadRequest{Dir: "src", Files: []uploadFile{
		{Name: "new.js", fileContent: fileContent{Content: "x"}},
		{Name: "app.js", fileContent: fileContent{Content: "y"}},
	}})); verr.Status != http.StatusConflict || verr.Details == nil || verr.Details.Conflict == nil ||
		verr.Details.Conflict.Code != "target_exists" || !slices.Equal(verr.Details.Conflict.ChangedFiles, []string{"src/app.js"}) {
		t.Errorf("an upload over an existing file without overwrite: %+v", verr)
	}
	if exists, _ := f.files.FileExists(f.ledgerCtx(), scopeOf(context.Background(), verbs.Call{Request: virtualworkspace.Request{Cluster: testCluster}}, p), "src/new.js"); exists {
		t.Errorf("a refused upload wrote a file")
	}
	var uploaded struct {
		Files []fileWriteView `json:"files"`
	}
	result(t, upload(uploadRequest{Dir: "src", Overwrite: true, ExpectedVersions: map[string]string{"src/app.js": replaced.Version}, Files: []uploadFile{
		{Name: "new.js", fileContent: fileContent{Content: "x"}},
		{Name: "app.js", fileContent: fileContent{Content: "y"}},
	}}), &uploaded)
	if len(uploaded.Files) != 2 {
		t.Errorf("uploaded %+v", uploaded)
	}

	var list workspace.FileList
	result(t, f.call(http.MethodGet, "projects", p.Name, "file-list", "", "", nil), &list)
	var paths []string
	for _, file := range list.Files {
		paths = append(paths, file.Path)
	}
	if want := []string{"img/a.png", "src/app.js", "src/new.js"}; !slices.Equal(paths, want) {
		t.Errorf("files %v, want %v", paths, want)
	}
	if got := f.uncommitted(p.Name); !slices.Equal(got, []string{"img/a.png", "src/app.js", "src/new.js"}) {
		t.Errorf("uncommitted %v", got)
	}

	// Delete: the exact version, and the deletion is uncommitted too.
	result(t, f.call(http.MethodGet, "projects", p.Name, "files-content", "path=src/new.js", "", nil), &read)
	if verr := failure(t, f.call(http.MethodDelete, "projects", p.Name, "files-content", "path=src/new.js", "", nil)); verr.Status != http.StatusPreconditionRequired {
		t.Errorf("a delete without a version: %+v", verr)
	}
	result(t, f.call(http.MethodDelete, "projects", p.Name, "files-content", "path=src/new.js", "", header("If-Match", read.Version)), nil)
	if verr := failure(t, f.call(http.MethodGet, "projects", p.Name, "files-content", "path=src/new.js", "", nil)); verr.Status != http.StatusNotFound {
		t.Errorf("a deleted file: %+v", verr)
	}
	// The file never reached git, and nothing consumes deletions (no
	// repository, no sandbox): it is simply no longer uncommitted.
	if got := f.uncommitted(p.Name); slices.Contains(got, "src/new.js") {
		t.Errorf("uncommitted %v", got)
	}

	for name, query := range map[string]string{"no path": "", "an escape": "path=../etc/passwd", "a reserved path": "path=.git/config"} {
		if verr := failure(t, f.call(http.MethodGet, "projects", p.Name, "files-content", query, "", nil)); verr.Status != http.StatusBadRequest {
			t.Errorf("%s: %+v", name, verr)
		}
	}
	if verr := failure(t, f.call(http.MethodPost, "projects", p.Name, "files-content", "path=a", "", nil)); verr.Status != http.StatusMethodNotAllowed {
		t.Errorf("POST on files-content: %+v", verr)
	}
}

func TestUploadLargeTextFileAndHeadRawVersion(t *testing.T) {
	f := newFixture(t, previewTemplate("web", nil))
	p := createProject(t, f, map[string]any{"name": "shop", "displayName": "Shop", "repositoryMode": "none"})
	upload := func(req uploadRequest) *httptest.ResponseRecorder {
		return f.call(http.MethodPost, "projects", p.Name, "files-upload", "", input(req), nil)
	}

	const filePath = "evaluation-2026-09-13/templates.json"
	largeText := strings.Repeat("a", 300<<10)
	var uploaded struct {
		Files []fileWriteView `json:"files"`
	}
	result(t, upload(uploadRequest{Files: []uploadFile{
		{Name: filePath, fileContent: fileContent{Content: largeText}},
	}}), &uploaded)
	if len(uploaded.Files) != 1 || uploaded.Files[0].Binary || uploaded.Files[0].Version == "" {
		t.Fatalf("large text upload = %+v", uploaded.Files)
	}
	firstVersion := uploaded.Files[0].Version

	var read fileContentView
	result(t, f.call(http.MethodGet, "projects", p.Name, "files-content", "path="+url.QueryEscape(filePath), "", nil), &read)
	if !read.Truncated || read.Version != "" || read.Binary || read.Size != int64(len(largeText)) {
		t.Fatalf("truncated read = %+v", read)
	}

	head := f.call(http.MethodHead, "projects", p.Name, "files-raw", "path="+url.QueryEscape(filePath), "", nil)
	headBody, _ := io.ReadAll(head.Body)
	if head.Code != http.StatusOK || len(headBody) != 0 || head.Header().Get("ETag") != `"`+firstVersion+`"` {
		t.Fatalf("HEAD files-raw = %d body=%d etag=%q, want 200 empty %q", head.Code, len(headBody), head.Header().Get("ETag"), `"`+firstVersion+`"`)
	}

	updatedText := strings.Repeat("b", 300<<10)
	var overwritten struct {
		Files []fileWriteView `json:"files"`
	}
	result(t, upload(uploadRequest{
		Overwrite:        true,
		ExpectedVersions: map[string]string{filePath: etagValue(head.Header().Get("ETag"))},
		Files: []uploadFile{
			{Name: filePath, fileContent: fileContent{Content: updatedText}},
		},
	}), &overwritten)
	if len(overwritten.Files) != 1 || overwritten.Files[0].Version == "" || overwritten.Files[0].Version == firstVersion {
		t.Fatalf("overwrite result = %+v", overwritten.Files)
	}

	oversized := strings.Repeat("c", workspace.MaxTextFileBytes+1)
	if verr := failure(t, upload(uploadRequest{Files: []uploadFile{
		{Name: "too-big.json", fileContent: fileContent{Content: oversized}},
	}})); verr.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized text upload = %+v, want 413", verr)
	}
}

func TestRawContentTypeImages(t *testing.T) {
	cases := map[string]string{
		"a.png":  "image/png",
		"b.jpg":  "image/jpeg",
		"c.jpeg": "image/jpeg",
		"d.gif":  "image/gif",
		"e.webp": "image/webp",
		"f.avif": "image/avif",
		"g.bmp":  "image/bmp",
		"h.svg":  "image/svg+xml",
		"i.ico":  "image/vnd.microsoft.icon",
	}
	for name, want := range cases {
		if got := rawContentType(name); got != want {
			t.Errorf("rawContentType(%q) = %q, want %q", name, got, want)
		}
	}
}

// A project on its way out takes no write.
func TestFilesRefuseADeletingProject(t *testing.T) {
	f := newFixture(t, previewTemplate("web", nil))
	p := createProject(t, f, map[string]any{"name": "shop", "displayName": "Shop", "repositoryMode": "none"})
	if err := f.client.Delete(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	w := f.call(http.MethodPut, "projects", p.Name, "files-content", "path=a.txt", input(map[string]any{"content": "x"}), http.Header{"If-None-Match": {"*"}})
	if verr := failure(t, w); verr.Status != http.StatusConflict {
		t.Errorf("a write to a deleting project: %+v", verr)
	}
}

func TestFilesWithoutAStore(t *testing.T) {
	f := newFixture(t, previewTemplate("web", nil))
	p := createProject(t, f, map[string]any{"name": "shop", "displayName": "Shop", "repositoryMode": "none"})
	f.table = New(Options{}).Table()
	if verr := failure(t, f.call(http.MethodGet, "projects", p.Name, "file-list", "", "", nil)); verr.Status != http.StatusServiceUnavailable {
		t.Errorf("files without a store: %+v", verr)
	}
}

func TestScaffold(t *testing.T) {
	noScaffold := previewTemplate("bare", nil)
	unstructured.RemoveNestedField(noScaffold.Object, "spec", "development", "scaffold")
	f := newFixture(t, previewTemplate("web", nil), noScaffold)
	p := createProject(t, f, map[string]any{"name": "shop", "displayName": "Shop", "repositoryMode": "none"})
	if verr := failure(t, f.call(http.MethodPost, "projects", p.Name, "scaffold", "", "", nil)); verr.Status != http.StatusBadRequest {
		t.Errorf("a project without a template: %+v", verr)
	}
	result(t, f.call(http.MethodPost, "projects", p.Name, "set-template", "", input(map[string]any{"template": "bare"}), nil), nil)
	if verr := failure(t, f.call(http.MethodPost, "projects", p.Name, "scaffold", "", "", nil)); verr.Status != http.StatusUnprocessableEntity || verr.Code != "NoScaffold" {
		t.Errorf("a template without a scaffold: %+v", verr)
	}
	result(t, f.call(http.MethodPost, "projects", p.Name, "set-template", "", input(map[string]any{"template": "web"}), nil), nil)
	// set-template wrote the Project only; scaffold seeds the empty working
	// copy, and has nothing left to add after.
	var out map[string]any
	result(t, f.call(http.MethodPost, "projects", p.Name, "scaffold", "", "", nil), &out)
	if out["seeded"] != float64(2) || out["template"] != "web" {
		t.Errorf("scaffold %v", out)
	}
	result(t, f.call(http.MethodPost, "projects", p.Name, "scaffold", "", "", nil), &out)
	if out["seeded"] != float64(0) {
		t.Errorf("scaffold again %v", out)
	}
	if got := f.uncommitted(p.Name); !slices.Contains(got, "index.html") {
		t.Errorf("uncommitted %v", got)
	}
}

func TestHydrateAndRestore(t *testing.T) {
	sha := strings.Repeat("c", 40)
	f := newFixture(t, previewTemplate("web", nil), repository("shop", "github", nil), validatedConnection("github"))
	f.checkout = codecommit.Checkout{Ref: "main", CommitSHA: sha, Files: []codecommit.CheckoutFile{{Path: "a.txt", Content: "from git"}},
		Skipped: []string{"big.bin (file too large)"}}
	p := createProject(t, f, map[string]any{"name": "shop", "displayName": "Shop", "existingRepositoryRef": "shop"})
	// A local edit, then a hydrate: git's files overwrite, local ones stay.
	w := f.call(http.MethodPut, "projects", p.Name, "files-content", "path=local.txt", input(map[string]any{"content": "mine"}), http.Header{"If-None-Match": {"*"}})
	result(t, w, nil)
	var hydrated hydrateResponse
	result(t, f.call(http.MethodPost, "projects", p.Name, "hydrate-workspace", "", input(map[string]any{"ref": "main"}), nil), &hydrated)
	if hydrated.CommitSHA != sha || hydrated.RepositoryRef != "shop" || !slices.Equal(hydrated.Skipped, []string{"big.bin (file too large)"}) {
		t.Errorf("hydrated %+v", hydrated)
	}
	if f.checkouts[len(f.checkouts)-1].Ref != "main" {
		t.Errorf("checkout %+v", f.checkouts)
	}
	var list workspace.FileList
	result(t, f.call(http.MethodGet, "projects", p.Name, "file-list", "", "", nil), &list)
	if len(list.Files) != 2 {
		t.Errorf("files after hydrate %+v", list.Files)
	}

	// Restore: only to a commit the project made, at the revision read.
	var view projectView
	result(t, f.call(http.MethodGet, "projects", p.Name, "view", "", "", nil), &view)
	restore := func(sha string, revision any) *httptest.ResponseRecorder {
		return f.call(http.MethodPost, "projects", p.Name, "restore-workspace", "", input(map[string]any{"commitSHA": sha, "expectedSourceRevision": revision}), nil)
	}
	if verr := failure(t, restore(sha, view.SourceRevision)); verr.Status != http.StatusBadRequest {
		t.Errorf("a commit the project did not make: %+v", verr)
	}
	commit := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"repositoryRef": "shop"},
		"status": map[string]any{"phase": "Succeeded", "commitSHA": sha},
	}}
	commit.SetGroupVersionKind(repositoryCommitGVK)
	commit.SetName("commit-c")
	commit.SetLabels(map[string]string{repositoryLabel: "shop"})
	if err := f.client.Create(context.Background(), commit); err != nil {
		t.Fatal(err)
	}
	if verr := failure(t, restore(sha, view.SourceRevision+1)); verr.Status != http.StatusConflict {
		t.Errorf("a stale revision: %+v", verr)
	}
	if verr := failure(t, restore("abc", view.SourceRevision)); verr.Status != http.StatusBadRequest {
		t.Errorf("a short sha: %+v", verr)
	}
	var restored restoreResponse
	// The revision may come quoted.
	result(t, restore(sha, jsonNumber(view.SourceRevision)), &restored)
	if restored.CommitSHA != sha || !slices.Equal(restored.Deleted, []string{"local.txt"}) {
		t.Errorf("restored %+v", restored)
	}
}

func jsonNumber(v uint64) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestSkippedPaths(t *testing.T) {
	paths, complete := skippedPaths([]string{"a.png (binary)", "b.zip (file too large)"})
	if !complete || !slices.Equal(paths, []string{"a.png", "b.zip"}) {
		t.Errorf("%v %v", paths, complete)
	}
	if _, complete := skippedPaths([]string{"(more paths skipped)"}); complete {
		t.Errorf("an entry without a path counts as complete")
	}
}

func TestPromptDefersImplementation(t *testing.T) {
	for prompt, want := range map[string]bool{
		"Create an empty project.":                       true,
		"create a blank project called Shop":             true,
		"Don't write code yet":                           true,
		"a site where users can create an empty project": false,
		"build a todo app":                               false,
	} {
		if got := promptDefersImplementation(prompt); got != want {
			t.Errorf("%q: %v, want %v", prompt, got, want)
		}
	}
}

func TestVerbs(t *testing.T) {
	got := Verbs()
	if want := []string{"create-project", "create-project-stream", "create-readiness", "development-template-list", "discover-monorepo", "import-repository-list", "plan"}; !slices.Equal(got[verbs.StudiosResource], want) {
		t.Errorf("studio verbs %v", got[verbs.StudiosResource])
	}
	if len(got[verbs.ProjectsResource]) != 12 {
		t.Errorf("project verbs %v", got[verbs.ProjectsResource])
	}
}
