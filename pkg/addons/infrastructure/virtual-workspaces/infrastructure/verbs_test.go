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

package infrastructure

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const (
	testWorkspace = "tenant-a"
	testNamespace = "tenant-a-default"

	// testUser is the caller the add-on's server authenticated. There is no
	// bearer on a verb past the server: the caller travels in the context.
	testUser = "alice@railgrid.test"
)

// asInstance restamps a template fixture as the flattened Instance kind. That
// is the only resource the data plane serves, so it is the only GVR the
// add-on's client answers on.
func asInstance(object *unstructured.Unstructured) *unstructured.Unstructured {
	out := object.DeepCopy()
	out.SetAPIVersion(instancesGVR.Group + "/" + instancesGVR.Version)
	out.SetKind("Instance")
	return out
}

// fakeCallers is the add-on's reach into one workspace: a client that acts
// as the add-on there and sees objects, and a reviewer that allows what
// allow says.
type fakeCallers struct {
	cluster string
	client  dynamic.Interface
	allow   func(authorizationv1.ResourceAttributes) bool
}

func (f *fakeCallers) For(_ context.Context, cluster string) (dynamic.Interface, error) {
	if cluster != f.cluster {
		return nil, fmt.Errorf("workspace %s is not engaged", cluster)
	}
	return f.client, nil
}

func (f *fakeCallers) Allowed(_ context.Context, cluster string, who user.Info, attrs authorizationv1.ResourceAttributes) (bool, error) {
	if cluster != f.cluster || who.GetName() != testUser || f.allow == nil {
		return false, nil
	}
	return f.allow(attrs), nil
}

// callersIn is the add-on seeing objects in cluster, with testUser allowed
// everything there.
func callersIn(cluster string, objects ...*unstructured.Unstructured) *fakeCallers {
	visible := make([]runtime.Object, 0, len(objects))
	for _, object := range objects {
		visible = append(visible, asInstance(object))
	}
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		instancesGVR:     "InstanceList",
		tenantSecretsGVR: "SecretList",
	}, visible...)
	return &fakeCallers{cluster: cluster, client: client, allow: func(authorizationv1.ResourceAttributes) bool { return true }}
}

type fakeContract struct {
	contract *infrav1alpha1.TemplateDataPlane
	err      error
}

func (f *fakeContract) DataPlane(context.Context, string) (*infrav1alpha1.TemplateDataPlane, error) {
	return f.contract, f.err
}

type fakeRuntime struct {
	host  string
	token string

	gotTokenNamespace string
	gotTokenName      string

	secrets map[string]*corev1.Secret
	putErr  error
	puts    int
	deletes int
}

type activityRuntime struct {
	*fakeRuntime
	calls int
	err   error
}

func (f *activityRuntime) RecordActivity(context.Context, *unstructured.Unstructured) error {
	f.calls++
	return f.err
}

func (f *fakeRuntime) Host() string { return f.host }
func (f *fakeRuntime) Transport() (http.RoundTripper, error) {
	return http.DefaultTransport, nil
}
func (f *fakeRuntime) ControlToken(_ context.Context, namespace, name string) (string, error) {
	f.gotTokenNamespace, f.gotTokenName = namespace, name
	return f.token, nil
}
func (f *fakeRuntime) RecordActivity(context.Context, *unstructured.Unstructured) error { return nil }

// PutSecret and DeleteSecret keep the runtime cluster's Secrets in a map, by
// namespace/name. putErr, when set, fails every write.
func (f *fakeRuntime) PutSecret(_ context.Context, secret *corev1.Secret) error {
	if f.putErr != nil {
		return f.putErr
	}
	if f.secrets == nil {
		f.secrets = map[string]*corev1.Secret{}
	}
	f.secrets[secret.Namespace+"/"+secret.Name] = secret.DeepCopy()
	f.puts++
	return nil
}

func (f *fakeRuntime) DeleteSecret(_ context.Context, namespace, name string) error {
	delete(f.secrets, namespace+"/"+name)
	f.deletes++
	return nil
}

func newTestHandler(t *testing.T, callers *fakeCallers, rt Runtime, options ...serverOption) *Server {
	t.Helper()
	return handlerFor(callers, &fakeContract{contract: sandboxRunnerContract()}, rt, options...)
}

// runnerCallers is the common fixture: one visible Instance in testWorkspace.
func runnerCallers() *fakeCallers {
	return callersIn(testWorkspace, runnerInstance(testNamespace))
}

// stamped builds the request the way it reaches the handler through the
// add-on's server: the path parsed into a virtualworkspace.Request and the
// authenticated caller in the context. An empty user leaves the request
// without a caller, which the handler must refuse.
func stamped(method, target, who string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, target, body)
	ctx := r.Context()
	if who != "" {
		ctx = genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: who, Groups: []string{"system:authenticated"}})
	}
	if route, ok := parseVerbPath(r.URL.Path); ok {
		ctx = virtualworkspace.WithRequest(ctx, route)
	}
	return r.WithContext(ctx)
}

// parseVerbPath is what the add-on's server makes of
// /clusters/<cluster>/apis/<group>/<version>/<resource>/<name>/<verb>[/<tail>].
func parseVerbPath(path string) (virtualworkspace.Request, bool) {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) < 8 || parts[0] != "clusters" || parts[2] != "apis" {
		return virtualworkspace.Request{}, false
	}
	return virtualworkspace.Request{
		Cluster: parts[1], Group: parts[3], Version: parts[4], Resource: parts[5],
		Name: parts[6], Verb: parts[7], Tail: strings.Join(parts[8:], "/"),
	}, true
}

func doRequest(h http.Handler, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, stamped(method, target, testUser, nil))
	return rec
}

func verbURL(verb string) string {
	return "/clusters/" + testWorkspace + "/apis/" + instancesGVR.Group + "/" + instancesGVR.Version + "/instances/" + testNamespace + "/" + verb
}

func componentURL(cluster, name, component, verb string) string {
	return "/clusters/" + cluster + "/apis/" + instancesGVR.Group + "/" + instancesGVR.Version + "/instances/" + name + "/" + verb + "?" + ComponentQuery + "=" + component
}

func TestHandlerProxiesControlVerb(t *testing.T) {
	var gotPath, gotControlToken, gotAuth string
	var gotIdentity []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotControlToken = r.Header.Get(controlTokenHeader)
		gotAuth = r.Header.Get("Authorization")
		for name := range r.Header {
			if strings.HasPrefix(name, "X-Remote-") || strings.HasPrefix(name, "X-Railgrid-") || name == headerHops {
				gotIdentity = append(gotIdentity, name)
			}
		}
		_, _ = io.WriteString(w, "log line\n")
	}))
	defer upstream.Close()

	rt := &fakeRuntime{host: upstream.URL, token: "control-secret-token"}
	req := stamped(http.MethodGet, verbURL("log"), testUser, nil)
	// Everything kcp might stamp, and the caller's bearer, as it would arrive.
	req.Header.Set(headerRemoteUser, testUser)
	req.Header.Set(headerRemoteExtraPrefix+"Authentication.kcp.io%2Fcluster-name", "somecluster")
	req.Header.Set(headerHops, "2")
	req.Header.Set("Authorization", "Bearer caller-token")
	rec := httptest.NewRecorder()
	newTestHandler(t, runnerCallers(), rt).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "log line\n" {
		t.Errorf("body = %q, want %q", rec.Body.String(), "log line\n")
	}
	wantPath := "/api/v1/namespaces/" + testNamespace + "/services/" + testNamespace + "-control:control/proxy/logs"
	if gotPath != wantPath {
		t.Errorf("upstream path = %q, want %q", gotPath, wantPath)
	}
	if gotControlToken != "control-secret-token" {
		t.Errorf("control token header = %q, want injected token", gotControlToken)
	}
	if gotAuth != "" {
		t.Errorf("an Authorization header reached the runtime: %q", gotAuth)
	}
	if len(gotIdentity) != 0 {
		// The stamped identity is the provider's to read, not the runtime's:
		// a verb never carries the caller past this hop.
		t.Errorf("caller identity headers reached the runtime: %v", gotIdentity)
	}
	if rt.gotTokenName != testNamespace+"-control" || rt.gotTokenNamespace != testNamespace {
		t.Errorf("control token read from %s/%s, want %s/%s-control", rt.gotTokenNamespace, rt.gotTokenName, testNamespace, testNamespace)
	}
}

func TestHandlerProxyVerbAppendsCallerPath(t *testing.T) {
	var gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
	}))
	defer upstream.Close()

	h := newTestHandler(t, runnerCallers(), &fakeRuntime{host: upstream.URL})
	rec := doRequest(h, http.MethodGet, verbURL("proxy")+"/assets/app.js")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	wantPath := "/api/v1/namespaces/" + testNamespace + "/services/" + testNamespace + "-preview:preview/proxy/assets/app.js"
	if gotPath != wantPath {
		t.Errorf("upstream path = %q, want %q", gotPath, wantPath)
	}
}

// The caller's query string must survive the rewrite. The Director replaces
// only URL.Path, so RawQuery rides along on the cloned request — but nothing
// enforced that, and the agents provider's self-hosted search puts its entire
// request in the query (`?q=…&format=json`). Dropping it would turn every
// search into an empty-but-successful response, which reads as "no results"
// rather than as a bug.
func TestHandlerProxyVerbPreservesQueryString(t *testing.T) {
	var gotQuery string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
	}))
	defer upstream.Close()

	h := newTestHandler(t, runnerCallers(), &fakeRuntime{host: upstream.URL})
	rec := doRequest(h, http.MethodGet, verbURL("proxy")+"/search?q=ada+lovelace&format=json")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if gotQuery != "q=ada+lovelace&format=json" {
		t.Errorf("upstream query = %q, want the caller's verbatim", gotQuery)
	}
}

// The component travels as ?component= on the kube path. It addresses the
// object, not the verb, so it must not reach the upstream — while the rest of
// the query string still arrives untouched and in the caller's order.
func TestHandlerStripsComponentFromForwardedQuery(t *testing.T) {
	var gotQuery, gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
	}))
	defer upstream.Close()

	ns := "ws-default"
	h := handlerFor(callersIn("ws", applicationInstance(ns)), &fakeContract{contract: applicationContract()}, &fakeRuntime{host: upstream.URL})
	for raw, want := range map[string]string{
		"?component=frontend&follow=true&tail=50":  "follow=true&tail=50",
		"?follow=true&component=frontend&tail=50":  "follow=true&tail=50",
		"?follow=true&tail=50&component=frontend":  "follow=true&tail=50",
		"?component=frontend":                      "",
		"?%63omponent=frontend&z=1&a=2":            "z=1&a=2",
		"?component=frontend&component=frontend&x": "", // refused by the parser: no route, 400
	} {
		target := "/clusters/ws/apis/" + instancesGVR.Group + "/" + instancesGVR.Version + "/instances/shop/log" + raw
		rec := doRequest(h, http.MethodGet, target)
		if strings.Count(raw, "component=") > 1 {
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s: status = %d, want 400 for a repeated component", raw, rec.Code)
			}
			continue
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200 (body %q)", raw, rec.Code, rec.Body.String())
		}
		if gotQuery != want {
			t.Errorf("%s: upstream query = %q, want %q", raw, gotQuery, want)
		}
		if wantPath := "/api/v1/namespaces/" + ns + "/services/shop-frontend-control:control/proxy/logs"; gotPath != wantPath {
			t.Errorf("%s: upstream path = %q, want %q", raw, gotPath, wantPath)
		}
	}
}

func TestHandlerProxiesSandboxPreviewWithoutRouteGate(t *testing.T) {
	// The public preview HTTPRoute is now created declaratively by the
	// SandboxRunner RGD (same as the application template), so the data-plane
	// proxy has no per-request route-reconciliation gate — a sandbox proxy
	// request reverse-proxies straight to the runtime preview Service.
	var gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
	}))
	defer upstream.Close()

	h := newTestHandler(t, runnerCallers(), &fakeRuntime{host: upstream.URL})
	rec := doRequest(h, http.MethodGet, verbURL("proxy")+"/assets/app.js")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if gotPath == "" {
		t.Fatal("request was not proxied")
	}
}

func TestHandlerStatusVerbServedFromCR(t *testing.T) {
	h := newTestHandler(t, runnerCallers(), &fakeRuntime{host: "http://unused"})
	rec := doRequest(h, http.MethodGet, verbURL("runtime-status"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "runtimeNamespace") {
		t.Errorf("status body missing runtimeNamespace: %s", rec.Body.String())
	}
}

func TestHandlerRecordsActivityAfterAuthorization(t *testing.T) {
	rt := &activityRuntime{fakeRuntime: &fakeRuntime{host: "http://unused"}}
	h := handlerFor(runnerCallers(), &fakeContract{contract: sandboxRunnerContract()}, rt)
	rec := doRequest(h, http.MethodGet, verbURL("runtime-status"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if rt.calls != 1 {
		t.Fatalf("activity calls = %d, want 1", rt.calls)
	}
}

func TestHandlerFailsClosedWhenActivityMarkerCannotBeWritten(t *testing.T) {
	rt := &activityRuntime{fakeRuntime: &fakeRuntime{host: "http://unused"}, err: context.DeadlineExceeded}
	h := handlerFor(runnerCallers(), &fakeContract{contract: sandboxRunnerContract()}, rt)
	rec := doRequest(h, http.MethodGet, verbURL("runtime-status"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (body %q)", rec.Code, rec.Body.String())
	}
	if rt.calls != 1 {
		t.Fatalf("activity calls = %d, want 1", rt.calls)
	}
}

// A request with no stamped caller has nobody to authorize. Anonymous is not
// a fallback and the provider's own identity is never a substitute.
func TestHandlerRejectsMissingCaller(t *testing.T) {
	h := newTestHandler(t, runnerCallers(), &fakeRuntime{host: "http://unused"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, stamped(http.MethodGet, verbURL("log"), "", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

// A request that did not come through the add-on's server carries no parsed
// route, and nothing else is entitled to say what it addresses: not even a
// well-formed URL.
func TestHandlerRefusesRequestWithoutRoute(t *testing.T) {
	h := newTestHandler(t, runnerCallers(), &fakeRuntime{host: "http://unused"})
	req := httptest.NewRequest(http.MethodGet, verbURL("log"), nil)
	req = req.WithContext(genericapirequest.WithUser(req.Context(), &user.DefaultInfo{Name: testUser}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

// A gate failure is a 404 whatever refused and whatever the underlying
// Kubernetes status was. A caller who may not use a verb must not be able to
// tell an object that exists from one that does not: the whole point of the
// contract's non-disclosing default.
func TestHandlerDeniesWithoutDisclosure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		callers *fakeCallers
		user    string
		path    string
	}{
		{
			name:    "no such instance",
			callers: callersIn(testWorkspace),
			user:    testUser,
			path:    verbURL("log"),
		},
		{
			name:    "instance belongs to another workspace",
			callers: callersIn("otherworkspace", runnerInstance(testNamespace)),
			user:    testUser,
			path:    verbURL("log"),
		},
		{
			name:    "resource is not served",
			callers: runnerCallers(),
			user:    testUser,
			path:    "/clusters/" + testWorkspace + "/apis/" + instancesGVR.Group + "/" + instancesGVR.Version + "/sandboxrunners/" + testNamespace + "/log",
		},
		{
			name:    "group is not ours",
			callers: runnerCallers(),
			user:    testUser,
			path:    "/clusters/" + testWorkspace + "/apis/other.railgrid.ai/" + instancesGVR.Version + "/instances/" + testNamespace + "/log",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHandler(t, tc.callers, &fakeRuntime{host: "http://unused"})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, stamped(http.MethodGet, tc.path, tc.user, nil))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404 (body %q)", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), testNamespace) {
				t.Errorf("denial body names the object: %q", rec.Body.String())
			}
		})
	}
}

// An object on its way out is denied: a verb must not run against something
// already being deleted, and the answer is the same non-disclosing 404.
func TestHandlerDeniesDeletingInstance(t *testing.T) {
	instance := runnerInstance(testNamespace)
	if err := unstructured.SetNestedField(instance.Object, "2026-01-01T00:00:00Z", "metadata", "deletionTimestamp"); err != nil {
		t.Fatal(err)
	}
	h := newTestHandler(t, callersIn(testWorkspace, instance), &fakeRuntime{host: "http://unused"})
	rec := doRequest(h, http.MethodGet, verbURL("runtime-status"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body %q)", rec.Code, rec.Body.String())
	}
}

func TestHandlerMethodNotAllowed(t *testing.T) {
	h := newTestHandler(t, runnerCallers(), &fakeRuntime{host: "http://unused"})
	rec := doRequest(h, http.MethodPost, verbURL("log")) // log is GET-only
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestHandlerNamespaceEscapeIsConflict(t *testing.T) {
	instance := runnerInstance(testNamespace)
	unstructured.SetNestedField(instance.Object, "kube-system", "status", "controlServiceRef", "namespace") //nolint:errcheck
	h := newTestHandler(t, callersIn(testWorkspace, instance), &fakeRuntime{host: "http://unused"})
	rec := doRequest(h, http.MethodGet, verbURL("log"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
}

func TestHandlerUnknownVerb(t *testing.T) {
	h := newTestHandler(t, runnerCallers(), &fakeRuntime{host: "http://unused"})
	rec := doRequest(h, http.MethodGet, verbURL("exec"))
	// exec is a reserved component-only capability and never falls through to
	// the generic endpoint method resolver.
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestHandlerUnavailableWhenDepsNil(t *testing.T) {
	h := New(Options{})
	rec := doRequest(h, http.MethodGet, verbURL("log"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestHandlerProxiesComponentVerb(t *testing.T) {
	var gotPath, gotControlToken string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotControlToken = r.Header.Get(controlTokenHeader)
	}))
	defer upstream.Close()

	ns := "ws-default"
	rt := &fakeRuntime{host: upstream.URL, token: "control-secret-token"}
	callers := callersIn("ws", applicationInstance(ns))
	h := handlerFor(callers, &fakeContract{contract: applicationContract()}, rt)

	rec := doRequest(h, http.MethodPost, componentURL("ws", "shop", "backend", "sync"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	wantPath := "/api/v1/namespaces/" + ns + "/services/shop-backend-control:control/proxy/sync"
	if gotPath != wantPath {
		t.Errorf("upstream path = %q, want %q", gotPath, wantPath)
	}
	if gotControlToken != "control-secret-token" {
		t.Errorf("control token header = %q, want injected token", gotControlToken)
	}

	// Method allowlist applies per component verb.
	rec = doRequest(h, http.MethodGet, componentURL("ws", "shop", "backend", "sync"))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET component sync: status = %d, want 405", rec.Code)
	}

	// Unknown component is a conflict (contract mismatch), not a proxy.
	rec = doRequest(h, http.MethodPost, componentURL("ws", "shop", "worker", "sync"))
	if rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusConflict {
		t.Errorf("unknown component: status = %d, want 405/409", rec.Code)
	}

	// The old path spelling is not a component address: kcp would route
	// "components" as a subresource of its own, and this handler never sees
	// it as anything but a verb it does not serve.
	rec = doRequest(h, http.MethodPost, "/clusters/ws/apis/"+instancesGVR.Group+"/"+instancesGVR.Version+"/instances/shop/components/backend/sync")
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusConflict && rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("path-form component: status = %d, want a refusal", rec.Code)
	}
}

func TestDataPlaneFromTemplate(t *testing.T) {
	tmpl := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "sandbox-runner"},
		"spec": map[string]any{
			"instanceCRD": map[string]any{"resource": "sandboxrunners"},
			"dataPlane": map[string]any{
				"runtimeNamespacePath": "status.runtimeNamespace",
				"tokenSecretPath":      "status.controlSecretRef",
				"endpoints": map[string]any{
					"log":            map[string]any{"servicePath": "status.controlServiceRef", "port": "control", "upstreamPath": "/logs", "methods": []any{"GET"}, "stream": true},
					"runtime-status": map[string]any{"fromStatus": true},
				},
			},
		},
	}}
	got, err := dataPlaneFromTemplate(tmpl)
	if err != nil {
		t.Fatalf("dataPlaneFromTemplate error: %v", err)
	}
	if got == nil {
		t.Fatal("dataPlaneFromTemplate returned nil contract")
	}
	if got.RuntimeNamespacePath != "status.runtimeNamespace" || got.TokenSecretPath != "status.controlSecretRef" {
		t.Errorf("contract paths = %q / %q", got.RuntimeNamespacePath, got.TokenSecretPath)
	}
	logEp, ok := got.Endpoints["log"]
	if !ok || logEp.Port != "control" || !logEp.Stream || logEp.UpstreamPath != "/logs" {
		t.Errorf("log endpoint decoded wrong: %+v", logEp)
	}
	if st, ok := got.Endpoints["runtime-status"]; !ok || !st.FromStatus {
		t.Errorf("status endpoint decoded wrong: %+v", st)
	}
}

func TestDataPlaneFromTemplateAbsent(t *testing.T) {
	tmpl := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "redis"},
		"spec":     map[string]any{"instanceCRD": map[string]any{"resource": "redises"}},
	}}
	got, err := dataPlaneFromTemplate(tmpl)
	if err != nil {
		t.Fatalf("dataPlaneFromTemplate error: %v", err)
	}
	if got != nil {
		t.Errorf("expected nil contract for a template with no dataPlane, got %+v", got)
	}
}

// handlerFor is the server acting through callers, which both reads as the
// add-on and reviews the caller.
func handlerFor(callers *fakeCallers, contracts *fakeContract, rt Runtime, options ...serverOption) *Server {
	s := &Server{workspaces: callers, reviewer: callers, templates: fakeTemplates{fakeContract: contracts}, runtime: rt}
	for _, option := range options {
		option(s)
	}
	return s
}

// serverOption sets what a test needs beyond handlerFor's defaults.
type serverOption func(*Server)

func withExec(executor Executor) serverOption {
	return func(s *Server) { s.executor = executor }
}

func withDevelopment(development *fakeDevelopment) serverOption {
	return func(s *Server) {
		t := s.templates.(fakeTemplates)
		t.fakeDevelopment = development
		s.templates = t
	}
}

// fakeTemplates is the catalog: a contract, and a development component
// (an empty one unless a test sets it).
type fakeTemplates struct {
	*fakeContract
	*fakeDevelopment
}
