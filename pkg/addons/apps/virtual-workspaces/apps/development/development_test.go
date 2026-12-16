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

package development

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/bindings"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const testCluster = "ws1"

var (
	instanceGVK = schema.GroupVersionKind{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Kind: "Instance"}
	templateGVK = schema.GroupVersionKind{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Kind: "Template"}
)

// call is one call of an infrastructure verb, as the fake export virtual
// workspace saw it.
type call struct {
	Method, Instance, Verb, Component string
	Header                            http.Header
	Body                              []byte
}

// runtimeFake is kcp's export virtual workspace, answering the
// infrastructure verbs the way the sandbox's agent does.
type runtimeFake struct {
	mu     sync.Mutex
	calls  []call
	answer func(c call) (int, string)
}

func (f *runtimeFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/apis/infrastructure.railgrid.ai/v1alpha1/instances/"), "/")
	body, _ := io.ReadAll(r.Body)
	c := call{Method: r.Method, Instance: parts[0], Verb: parts[1], Component: r.URL.Query().Get("component"), Header: r.Header.Clone(), Body: body}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	answer := f.answer
	f.mu.Unlock()
	status, out := http.StatusOK, `{}`
	if answer != nil {
		status, out = answer(c)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(out))
}

func (f *runtimeFake) recorded() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.calls...)
}

type fakeWorkspaces struct{ ws verbs.Workspace }

func (f fakeWorkspaces) For(_ context.Context, cluster string) (verbs.Workspace, error) {
	if cluster != testCluster {
		return verbs.Workspace{}, errors.New("not bound")
	}
	return f.ws, nil
}

type env struct {
	opts    Options
	t       *testing.T
	client  client.Client
	runtime *runtimeFake
	table   verbs.Table
	ws      fakeWorkspaces
}

func newEnv(t *testing.T, opts Options, objects ...client.Object) *env {
	t.Helper()
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, gvk := range []schema.GroupVersionKind{instanceGVK, templateGVK, appsv1alpha1.SchemeGroupVersion.WithKind("Project")} {
		mapper.Add(gvk, meta.RESTScopeRoot)
	}
	c := fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithRESTMapper(mapper).WithObjects(objects...).Build()
	rt := &runtimeFake{}
	server := httptest.NewServer(rt)
	t.Cleanup(server.Close)
	if opts.PreviewProbe == nil {
		opts.PreviewProbe = func(context.Context, string) error { return nil }
	}
	return &env{
		t: t, opts: opts, client: c, runtime: rt, table: New(opts).Table(),
		ws: fakeWorkspaces{ws: verbs.Workspace{Client: c, Config: &rest.Config{Host: server.URL}}},
	}
}

// do sends method to verb on the project shop, with query and an input,
// and returns the answer.
func (e *env) do(method, verb, query string, input any) *httptest.ResponseRecorder {
	return e.doWithHeaders(method, verb, query, nil, input)
}

func (e *env) doWithHeaders(method, verb, query string, headers http.Header, input any) *httptest.ResponseRecorder {
	e.t.Helper()
	var body io.Reader
	if input != nil {
		raw, err := json.Marshal(map[string]any{"input": input})
		if err != nil {
			e.t.Fatal(err)
		}
		body = bytes.NewReader(raw)
	}
	target := "/apis/apps.ai.railgrid.ai/v1alpha1/projects/shop/" + verb
	if query != "" {
		target += "?" + query
	}
	r := httptest.NewRequest(method, target, body)
	for k, vals := range headers {
		for _, v := range vals {
			r.Header.Add(k, v)
		}
	}
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: testCluster, Group: appsv1alpha1.GroupName, Version: appsv1alpha1.Version,
		Resource: verbs.ProjectsResource, Name: "shop", Verb: verb,
	})
	ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "alice"})
	w := httptest.NewRecorder()
	e.table.Serve(w, r.WithContext(ctx), e.ws)
	return w
}

// result decodes the envelope's result into out, failing on an error.
func result(t *testing.T, w *httptest.ResponseRecorder, out any) {
	t.Helper()
	var envelope verbs.Envelope
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("answer %d %q is not an envelope: %v", w.Code, w.Body.String(), err)
	}
	if w.Code != http.StatusOK || envelope.Error != nil {
		t.Fatalf("answer %d %+v, want a result", w.Code, envelope.Error)
	}
	if out != nil {
		if err := json.Unmarshal(envelope.Result, out); err != nil {
			t.Fatal(err)
		}
	}
}

// failure is the envelope's error, checked against status. It is a value,
// so a test may drop it.
func failure(t *testing.T, w *httptest.ResponseRecorder, status int) verbs.Error {
	t.Helper()
	var envelope verbs.Envelope
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("answer %d %q is not an envelope: %v", w.Code, w.Body.String(), err)
	}
	if w.Code != status || envelope.Error == nil {
		t.Fatalf("answer %d %s, want %d with an error", w.Code, w.Body.String(), status)
	}
	return *envelope.Error
}

func rawValues(t *testing.T, v map[string]any) runtime.RawExtension {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return runtime.RawExtension{Raw: raw}
}

// project is a project on the Template application, with its development
// binding.
func project(t *testing.T) *appsv1alpha1.Project {
	return &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-1"},
		Spec: appsv1alpha1.ProjectSpec{
			DisplayName: "Shop",
			Template:    &appsv1alpha1.ProjectTemplateSpec{Name: "application"},
			Environments: []appsv1alpha1.ProjectEnvironmentSpec{{
				Name: bindings.DevelopmentEnvironment,
				Mode: appsv1alpha1.ProjectEnvironmentModeLive,
				Bindings: []appsv1alpha1.ProjectProviderBindingSpec{{
					Name: bindings.DevelopmentBinding, Provider: bindings.DevelopmentProvider,
					Kind: appsv1alpha1.ProjectBindingKindProviderResource,
					ResourceRef: &appsv1alpha1.ProjectProviderResourceReference{
						APIVersion: "infrastructure.railgrid.ai/v1alpha1", Kind: "Instance", Resource: "instances",
					},
					Values: rawValues(t, map[string]any{"name": "shop-dev"}),
				}},
			}},
		},
	}
}

// template is the Template application: an api and a web component, each in
// its own directory, and the platform's access input.
func template() *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"schema": map[string]any{"properties": map[string]any{
				"access": map[string]any{"type": "string", "enum": []any{"private", "public"}},
			}},
			"development": map[string]any{"components": map[string]any{
				"api": map[string]any{"workspacePath": "api", "devImage": "${railgrid.devImage.go}", "startCommand": "go run ."},
				"web": map[string]any{"workspacePath": "web", "devImage": "${railgrid.devImage.node}", "startCommand": "npm run dev"},
			}},
		},
	}}
	obj.SetGroupVersionKind(templateGVK)
	obj.SetName("application")
	return obj
}

func instance(status map[string]any, values map[string]any) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"spec":   map[string]any{"template": "application", "values": values},
		"status": status,
	}}
	obj.SetGroupVersionKind(instanceGVK)
	obj.SetName("shop-dev")
	return obj
}

func TestRestartRestartsEveryComponent(t *testing.T) {
	e := newEnv(t, Options{}, project(t), template(), instance(map[string]any{}, nil))
	e.runtime.answer = func(c call) (int, string) { return http.StatusOK, fmt.Sprintf(`{"restarted":%q}`, c.Component) }

	var got map[string]map[string]string
	result(t, e.do(http.MethodPost, "restart-development", "", nil), &got)
	if got["api"]["restarted"] != "api" || got["web"]["restarted"] != "web" {
		t.Errorf("result %v, want each component's answer", got)
	}
	calls := e.runtime.recorded()
	if len(calls) != 2 || calls[0].Verb != "restart" || calls[0].Instance != "shop-dev" || calls[0].Method != http.MethodPost || calls[0].Component != "api" {
		t.Errorf("calls %+v", calls)
	}

	result(t, e.do(http.MethodPost, "restart-development", "component=web", nil), nil)
	if calls := e.runtime.recorded(); len(calls) != 3 || calls[2].Component != "web" {
		t.Errorf("?component=web restarted %+v", calls)
	}
	failure(t, e.do(http.MethodPost, "restart-development", "component=db", nil), http.StatusBadRequest)

	e.runtime.answer = func(call) (int, string) { return http.StatusServiceUnavailable, "agent down" }
	if verr := failure(t, e.do(http.MethodPost, "restart-development", "", nil), http.StatusBadGateway); !strings.Contains(verr.Message, "agent down") {
		t.Errorf("error %q does not carry the sandbox's answer", verr.Message)
	}
}

// A project with no Template, or no Instance yet, is said to be so.
func TestNoSandbox(t *testing.T) {
	bare := project(t)
	bare.Spec.Template = nil
	e := newEnv(t, Options{}, bare)
	if verr := failure(t, e.do(http.MethodPost, "restart-development", "", nil), http.StatusBadRequest); !strings.Contains(verr.Message, "no development template") {
		t.Errorf("error %q", verr.Message)
	}

	e = newEnv(t, Options{}, project(t), template())
	failure(t, e.do(http.MethodGet, "development-status", "", nil), http.StatusNotFound)
	failure(t, e.do(http.MethodPost, "restart-development", "", nil), http.StatusNotFound)
	if calls := e.runtime.recorded(); len(calls) != 0 {
		t.Errorf("the runtime was called for an Instance that is not there: %+v", calls)
	}
	if verr := failure(t, e.do(http.MethodGet, "restart-development", "", nil), http.StatusMethodNotAllowed); verr.Code != "MethodNotAllowed" {
		t.Errorf("error %+v", verr)
	}
}

// Logs are the stream as the sandbox sent it, of the first component unless
// another is named.
func TestLogsStream(t *testing.T) {
	e := newEnv(t, Options{}, project(t), template(), instance(map[string]any{}, nil))
	e.runtime.answer = func(c call) (int, string) { return http.StatusOK, "log of " + c.Component }

	w := e.do(http.MethodGet, "development-logs", "", nil)
	if w.Code != http.StatusOK || w.Body.String() != "log of api" {
		t.Errorf("answer %d %q", w.Code, w.Body.String())
	}
	if calls := e.runtime.recorded(); calls[0].Verb != "log" || calls[0].Method != http.MethodGet {
		t.Errorf("calls %+v", calls)
	}
	if w := e.do(http.MethodGet, "development-logs", "component=web", nil); w.Body.String() != "log of web" {
		t.Errorf("answer %q", w.Body.String())
	}
	failure(t, e.do(http.MethodGet, "development-logs", "component=db", nil), http.StatusBadRequest)
}

func TestStatus(t *testing.T) {
	e := newEnv(t, Options{}, project(t), template(), instance(map[string]any{"phase": "Ready", "url": "https://shop.example"}, nil))
	var got map[string]any
	result(t, e.do(http.MethodGet, "development-status", "", nil), &got)
	if got["phase"] != "Ready" || got["url"] != "https://shop.example" {
		t.Errorf("status %v", got)
	}
	if names, _ := got["developmentComponents"].([]any); len(names) == 0 {
		t.Errorf("status names no development components: %v", got)
	}
}

// development-status says whether each component's process runs, with its
// last log lines, and reports an unreachable sandbox instead of failing.
func TestStatusReportsProcesses(t *testing.T) {
	e := newEnv(t, Options{}, project(t), template(), instance(map[string]any{"phase": "Ready"}, nil))
	var log strings.Builder
	for i := range 30 {
		fmt.Fprintf(&log, "line %d\n", i)
	}
	log.WriteString("go: go.mod file not found\nprocess exited: exit status 1\n")
	e.runtime.answer = func(c call) (int, string) {
		switch {
		case c.Component == "web":
			return http.StatusBadGateway, "no endpoints"
		case c.Verb == verbProcess:
			return http.StatusOK, `{"attemptID":2,"configured":true,"running":false,"port":"8080"}`
		case c.Verb == verbLog:
			return http.StatusOK, log.String()
		}
		return http.StatusOK, `{}`
	}
	var got struct {
		Processes map[string]componentProcess `json:"developmentProcesses"`
	}
	result(t, e.do(http.MethodGet, "development-status", "", nil), &got)
	api := got.Processes["api"]
	if !api.Configured || api.Running || api.Attempt != 2 || api.Error != "" {
		t.Errorf("api process %+v", api)
	}
	if lines := strings.Split(api.LogTail, "\n"); len(lines) != processLogTailLines || lines[len(lines)-1] != "process exited: exit status 1" {
		t.Errorf("api log tail %q", api.LogTail)
	}
	if web := got.Processes["web"]; web.Error == "" || web.Running {
		t.Errorf("web process %+v, want an error", web)
	}
}

func TestAuthorizePreview(t *testing.T) {
	probed := errors.New("no certificate yet")
	var probeErr error
	opts := Options{PreviewProbe: func(context.Context, string) error { return probeErr }}

	// Private by policy, private on the Instance, served by the edge.
	e := newEnv(t, opts, project(t), template(), instance(map[string]any{"url": "https://shop.example"}, map[string]any{"access": "private"}))
	var got AuthorizePreviewResponse
	result(t, e.do(http.MethodPost, "authorize-development-preview", "", nil), &got)
	if !got.Ready || got.PreviewURL != "https://shop.example" || !got.AccessConverged || got.DesiredAccess != "private" || got.Target.ResourceName != "shop-dev" {
		t.Errorf("preview %+v", got)
	}

	// The edge does not serve it yet.
	probeErr = probed
	e = newEnv(t, opts, project(t), template(), instance(map[string]any{"url": "https://other.example"}, map[string]any{"access": "private"}))
	result(t, e.do(http.MethodPost, "authorize-development-preview", "", nil), &got)
	if got.Ready || got.Reason != reasonEdgeProvisioning {
		t.Errorf("preview %+v, want edge provisioning", got)
	}

	// The Instance says its gate cannot serve private access: the preview
	// says why, rather than waiting on the edge.
	unservable := map[string]any{"url": "https://fourth.example", "conditions": []any{map[string]any{
		"type": "AccessReady", "status": "False", "reason": "PrivateAccessUnavailable",
		"message": "access is private, which needs the platform's sign-in",
	}}}
	e = newEnv(t, opts, project(t), template(), instance(unservable, map[string]any{"access": "private"}))
	result(t, e.do(http.MethodPost, "authorize-development-preview", "", nil), &got)
	if got.Ready || got.Reason != reasonAccessUnavailable || !strings.Contains(got.Message, "needs the platform's sign-in") {
		t.Errorf("preview %+v, want access unavailable", got)
	}

	// The policy says public and the Instance has not caught up.
	probeErr = nil
	public := project(t)
	public.Spec.Sharing.Preview.Mode = appsv1alpha1.ProjectSharingModePublic
	e = newEnv(t, opts, public, template(), instance(map[string]any{"url": "https://third.example"}, map[string]any{"access": "private"}))
	result(t, e.do(http.MethodPost, "authorize-development-preview", "", nil), &got)
	if got.Ready || got.Reason != "preview_access_updating" || got.AccessConverged {
		t.Errorf("preview %+v, want access updating", got)
	}

	// No Instance yet.
	e = newEnv(t, opts, project(t), template())
	result(t, e.do(http.MethodPost, "authorize-development-preview", "", nil), &got)
	if got.Ready || got.Reason != "development_instance_not_found" {
		t.Errorf("preview %+v", got)
	}

	// Add-on Template projects report no browser preview and skip probing the edge.
	probeCalled := false
	addonTemplate := template()
	addonTemplate.SetName("addon-backend")
	_ = unstructured.SetNestedMap(addonTemplate.Object, map[string]any{
		"railgridAddonServingSecret": map[string]any{"type": "string"},
	}, "spec", "schema", "properties")
	addonProject := project(t)
	addonProject.Spec.Template.Name = "addon-backend"
	e = newEnv(t, Options{PreviewProbe: func(context.Context, string) error {
		probeCalled = true
		return nil
	}}, addonProject, addonTemplate, instance(map[string]any{"url": "https://addon.example"}, nil))
	result(t, e.do(http.MethodPost, "authorize-development-preview", "", nil), &got)
	if got.Ready || got.Reason != reasonAddonNoBrowserPreview || got.Message == "" || !got.Target.Addon || probeCalled {
		t.Errorf("addon preview %+v (probeCalled=%v)", got, probeCalled)
	}
}

func TestPreviewAccess(t *testing.T) {
	e := newEnv(t, Options{}, project(t), template(), instance(map[string]any{}, map[string]any{"access": "private"}))
	var got PreviewAccessResponse
	result(t, e.do(http.MethodGet, "preview", "", nil), &got)
	if got.Mode != "restricted" || !got.Supported || !got.Converged {
		t.Errorf("preview %+v", got)
	}

	result(t, e.do(http.MethodPost, "preview", "", PreviewAccessRequest{Mode: "public"}), &got)
	if got.Mode != "public" || got.Converged {
		t.Errorf("preview %+v, want public and not converged", got)
	}
	stored := &appsv1alpha1.Project{}
	if err := e.client.Get(t.Context(), client.ObjectKey{Name: "shop"}, stored); err != nil {
		t.Fatal(err)
	}
	if stored.Spec.Sharing.Preview.Mode != appsv1alpha1.ProjectSharingModePublic {
		t.Errorf("stored policy %q", stored.Spec.Sharing.Preview.Mode)
	}

	// An empty request keeps the mode; never widens it.
	result(t, e.do(http.MethodPost, "preview", "", nil), &got)
	if got.Mode != "public" {
		t.Errorf("an empty request changed the mode to %q", got.Mode)
	}
	failure(t, e.do(http.MethodPost, "preview", "", PreviewAccessRequest{Mode: "everyone"}), http.StatusBadRequest)

	result(t, e.do(http.MethodDelete, "preview", "", nil), &got)
	if got.Mode != "restricted" || !got.Converged {
		t.Errorf("reset preview %+v", got)
	}
}

// sync-development asks the development reconciler for a sync, as a token
// on the Project, and answers with what the reconciler recorded for it; it
// never reaches the sandbox itself.
func TestSyncDevelopmentAsksTheReconciler(t *testing.T) {
	e := newEnv(t, Options{}, project(t), template(), instance(map[string]any{}, nil))
	go func() {
		// The reconciler, as far as the verb sees it.
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			p := &appsv1alpha1.Project{}
			if err := e.client.Get(context.Background(), client.ObjectKey{Name: "shop"}, p); err != nil {
				continue
			}
			token := p.Annotations[appsv1alpha1.ProjectSyncRequestAnnotation]
			if token == "" {
				continue
			}
			p.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{ObservedSyncRequest: token, SyncedRevision: 3}
			if e.client.Update(context.Background(), p) == nil {
				return
			}
		}
	}()
	var got SyncResponse
	result(t, e.do(http.MethodPost, "sync-development", "", nil), &got)
	if got.Target.ResourceName != "shop-dev" || got.Development == nil || got.Development.SyncedRevision != 3 {
		t.Errorf("answer %+v", got)
	}
	if calls := e.runtime.recorded(); len(calls) != 0 {
		t.Errorf("the verb reached the sandbox: %+v", calls)
	}
}

// A sync the reconciler failed is the verb's failure.
func TestSyncDevelopmentReportsAFailedSync(t *testing.T) {
	e := newEnv(t, Options{}, project(t), template(), instance(map[string]any{}, nil))
	go func() {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			p := &appsv1alpha1.Project{}
			if err := e.client.Get(context.Background(), client.ObjectKey{Name: "shop"}, p); err != nil || p.Annotations[appsv1alpha1.ProjectSyncRequestAnnotation] == "" {
				continue
			}
			p.Status.Development = &appsv1alpha1.ProjectDevelopmentStatus{ObservedSyncRequest: p.Annotations[appsv1alpha1.ProjectSyncRequestAnnotation], LastSyncError: "package.json is not valid JSON"}
			if e.client.Update(context.Background(), p) == nil {
				return
			}
		}
	}()
	if verr := failure(t, e.do(http.MethodPost, "sync-development", "", nil), http.StatusBadGateway); !strings.Contains(verr.Message, "package.json") {
		t.Errorf("error %q", verr.Message)
	}
}

func singleComponentTemplate() *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"development": map[string]any{"components": map[string]any{
				"app": map[string]any{"workspacePath": ".", "devImage": "${railgrid.devImage.go}", "startCommand": "go run ."},
			}},
		},
	}}
	obj.SetGroupVersionKind(templateGVK)
	obj.SetName("application")
	return obj
}

func TestDevelopmentExec(t *testing.T) {
	// Single-component template auto-selects component and forwards payload + Idempotency-Key.
	single := newEnv(t, Options{}, project(t), singleComponentTemplate(), instance(map[string]any{}, nil))
	single.runtime.answer = func(call) (int, string) {
		return http.StatusOK, `{"requestID":"req-1","state":"succeeded","exitCode":0,"stdout":"ok"}`
	}
	var got map[string]any
	result(t, single.do(http.MethodPost, "development-exec", "", map[string]any{
		"argv":           []string{"go", "test", "./..."},
		"workdir":        "sub",
		"timeoutSeconds": 45,
		"idempotencyKey": "idem-1",
	}), &got)
	if got["component"] != "app" || got["state"] != "succeeded" || got["stdout"] != "ok" {
		t.Fatalf("unexpected exec result: %+v", got)
	}
	if _, hasHint := got["hint"]; hasHint {
		t.Fatalf("terminal succeeded state should not set hint: %+v", got)
	}
	calls := single.runtime.recorded()
	if len(calls) != 1 || calls[0].Verb != "exec" || calls[0].Instance != "shop-dev" || calls[0].Component != "app" {
		t.Fatalf("unexpected runtime calls: %+v", calls)
	}
	if calls[0].Header.Get("Idempotency-Key") != "idem-1" {
		t.Fatalf("Idempotency-Key = %q, want idem-1", calls[0].Header.Get("Idempotency-Key"))
	}
	var forwarded map[string]any
	if err := json.Unmarshal(calls[0].Body, &forwarded); err != nil {
		t.Fatal(err)
	}
	if forwarded["action"] != "run" || forwarded["workdir"] != "sub" || forwarded["timeoutSeconds"] != float64(45) {
		t.Fatalf("unexpected forwarded exec body: %+v", forwarded)
	}

	// Non-terminal running state populates actionable hint with requestID.
	single.runtime.answer = func(call) (int, string) {
		return http.StatusOK, `{"requestID":"req-long","state":"running"}`
	}
	got = nil
	result(t, single.do(http.MethodPost, "development-exec", "", map[string]any{
		"argv": []string{"go", "test", "./..."},
	}), &got)
	hint, _ := got["hint"].(string)
	if !strings.Contains(hint, "req-long") || !strings.Contains(hint, "exec_development") {
		t.Fatalf("expected running hint mentioning req-long and exec_development, got %q", hint)
	}

	// Multi-component template requires explicit component.
	multi := newEnv(t, Options{}, project(t), template(), instance(map[string]any{}, nil))
	multi.runtime.answer = func(call) (int, string) {
		return http.StatusOK, `{"requestID":"req-2","state":"succeeded","exitCode":0}`
	}
	if verr := failure(t, multi.do(http.MethodPost, "development-exec", "", map[string]any{
		"argv": []string{"npm", "test"},
	}), http.StatusBadRequest); !strings.Contains(verr.Message, "api, web") {
		t.Fatalf("expected multi-component error listing components, got %q", verr.Message)
	}
	got = nil
	result(t, multi.do(http.MethodPost, "development-exec", "", map[string]any{
		"component": "web",
		"argv":      []string{"npm", "test"},
	}), &got)
	if got["component"] != "web" {
		t.Fatalf("expected component web, got %+v", got)
	}

	// Validation & upstream status mapping.
	failure(t, single.do(http.MethodPost, "development-exec", "", map[string]any{}), http.StatusBadRequest)
	failure(t, single.do(http.MethodPost, "development-exec", "", map[string]any{
		"argv":           []string{"echo"},
		"timeoutSeconds": -1,
	}), http.StatusBadRequest)

	single.runtime.answer = func(call) (int, string) {
		return http.StatusConflict, "no applied source revision"
	}
	if verr := failure(t, single.do(http.MethodPost, "development-exec", "", map[string]any{
		"argv": []string{"echo"},
	}), http.StatusConflict); verr.Code != "Conflict" {
		t.Fatalf("error code = %q, want Conflict", verr.Code)
	}

	single.runtime.answer = func(call) (int, string) {
		return http.StatusBadRequest, "bad timeout"
	}
	if verr := failure(t, single.do(http.MethodPost, "development-exec", "", map[string]any{
		"argv": []string{"echo"},
	}), http.StatusBadRequest); verr.Code != "BadRequest" {
		t.Fatalf("error code = %q, want BadRequest", verr.Code)
	}

	// Internal auth/permission failures from the add-on's upstream call map to 502.
	single.runtime.answer = func(call) (int, string) {
		return http.StatusForbidden, "instances/exec forbidden"
	}
	failure(t, single.do(http.MethodPost, "development-exec", "", map[string]any{
		"argv": []string{"echo"},
	}), http.StatusBadGateway)

	// Null JSON from upstream must not panic and maps to 502.
	single.runtime.answer = func(call) (int, string) {
		return http.StatusOK, "null"
	}
	failure(t, single.do(http.MethodPost, "development-exec", "", map[string]any{
		"argv": []string{"echo"},
	}), http.StatusBadGateway)

	// HTTP header Idempotency-Key fallback is forwarded when body omits it.
	single.runtime.answer = func(call) (int, string) {
		return http.StatusOK, `{"requestID":"req-hdr","state":"succeeded"}`
	}
	result(t, single.doWithHeaders(http.MethodPost, "development-exec", "", http.Header{"Idempotency-Key": []string{"idem-hdr"}}, map[string]any{
		"argv": []string{"echo"},
	}), &got)
	allCalls := single.runtime.recorded()
	if last := allCalls[len(allCalls)-1]; last.Header.Get("Idempotency-Key") != "idem-hdr" {
		t.Fatalf("Idempotency-Key fallback = %q, want idem-hdr", last.Header.Get("Idempotency-Key"))
	}

	single.runtime.answer = func(call) (int, string) {
		return http.StatusServiceUnavailable, "agent down"
	}
	failure(t, single.do(http.MethodPost, "development-exec", "", map[string]any{
		"argv": []string{"echo"},
	}), http.StatusBadGateway)
}
