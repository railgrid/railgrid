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

package addon

import (
	"context"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/kcp-dev/virtual-workspace-framework/pkg/rootapiserver"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	extensionsv1alpha1 "github.com/railgrid/railgrid/apis/extensions/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace/vwtest"
)

const widgetCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.dev
spec:
  group: example.dev
  names: {kind: Widget, listKind: WidgetList, plural: widgets, singular: widget}
  scope: Cluster
  versions:
  - name: v1
    served: true
    storage: true
    schema:
      openAPIV3Schema: {type: object}
`

func widgetsAddon(ui *UI) Addon {
	return Addon{
		Name: "widgets", Group: "example.dev", Version: "v1",
		CRDs: fstest.MapFS{"example.dev_widgets.yaml": {Data: []byte(widgetCRD)}},
		UI:   ui,
	}
}

var bundle = fstest.MapFS{UIScript: {Data: []byte("customElements.define('x', class extends HTMLElement {})")}}

// What init installs carries the ui resource exactly when the add-on has a
// UI. Either way the add-on is forwarded to: its kinds give it an MCP
// endpoint of read tools, so it needs --url.
func TestTheUIIsExported(t *testing.T) {
	for _, tc := range []struct {
		name string
		ui   *UI
		want bool
	}{
		{"without a UI", nil, false},
		{"with a UI", &UI{Files: bundle}, true},
	} {
		a := widgetsAddon(tc.ui)
		files, err := a.Generate()
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		export, err := install.LoadAPIExport(files)
		if err != nil {
			t.Fatal(err)
		}
		resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
		got := false
		for _, raw := range resources {
			if raw.(map[string]any)["name"] == install.UIResource {
				got = true
			}
		}
		if got != tc.want || !a.forwarded() {
			t.Errorf("%s: exports ui %v, forwarded %v; want %v and forwarded", tc.name, got, a.forwarded(), tc.want)
		}
	}
}

// A resource route names a kind or declared endpoint of the add-on's own API,
// by its plural, never mcp or ui.
func TestTheUIRoutesNameAnExportedKind(t *testing.T) {
	routes := func(resource string) Addon {
		a := widgetsAddon(&UI{Files: bundle, ResourceRoutes: []extensionsv1alpha1.AddonResourceRoute{{Resource: resource}}})
		a.Endpoints = []Endpoint{{Name: "widget-stats", Handle: func(http.ResponseWriter, *http.Request, Call) {}}}
		a.Verbs = []Verb{{Resource: "widget-stats", Name: "grants", Handle: func(http.ResponseWriter, *http.Request, Call) {}}}
		return a
	}
	for _, resource := range []string{"widgets", "widget-stats"} {
		if _, err := routes(resource).Generate(); err != nil {
			t.Fatalf("a route to %s: %v", resource, err)
		}
	}
	for _, resource := range []string{"widget", "gadgets", "widget-stats/grants", install.MCPResource, install.UIResource} {
		if _, err := routes(resource).Generate(); err == nil {
			t.Errorf("a route to %s generated", resource)
		}
	}
	foreign := widgetsAddon(&UI{Files: bundle, ResourceRoutes: []extensionsv1alpha1.AddonResourceRoute{{Group: "other.example", Resource: "widgets"}}})
	if _, err := foreign.Generate(); err == nil {
		t.Errorf("a route in an unexported group generated")
	}
}

func TestCallTurnContext(t *testing.T) {
	call := Call{turnID: "turn-42", turnToken: "abc123"}
	tc, ok := call.TurnContext()
	if !ok || tc.TurnID != "turn-42" || tc.TurnToken != "abc123" {
		t.Fatalf("unexpected TurnContext: ok=%v tc=%+v", ok, tc)
	}
	if _, ok := (Call{}).TurnContext(); ok {
		t.Fatal("expected empty Call.TurnContext() to report ok=false")
	}
	reqHdr := httptest.NewRequest(http.MethodPost, "/mcp?turn=turn-99", nil)
	reqHdr.Header.Set("X-Railgrid-Turn-Token", "hdr-token")
	if id, tok := extractTurnContext(reqHdr); id != "turn-99" || tok != "hdr-token" {
		t.Fatalf("extractTurnContext header = (%q, %q), want (turn-99, hdr-token)", id, tok)
	}
	reqQuery := httptest.NewRequest(http.MethodPost, "/mcp?turn=turn-77&turnToken=query-token", nil)
	if id, tok := extractTurnContext(reqQuery); id != "turn-77" || tok != "query-token" {
		t.Fatalf("extractTurnContext query fallback = (%q, %q), want (turn-77, query-token)", id, tok)
	}
}

// spec.ui names the add-on's API, its pages, its routes and its dock, and only once
// there is a main.js the console can load.
func TestTheUISpec(t *testing.T) {
	pages := []extensionsv1alpha1.AddonPage{{DisplayName: "Widgets", Path: "widgets"}}
	routes := []extensionsv1alpha1.AddonResourceRoute{{Resource: "widgets"}}
	spec, err := widgetsAddon(&UI{Files: bundle, Section: extensionsv1alpha1.AddonUISectionWork, Pages: pages, ResourceRoutes: routes, Dock: true}).uiSpec()
	if err != nil {
		t.Fatal(err)
	}
	if spec == nil || spec.Group != "example.dev" || spec.Version != "v1" || spec.Section != extensionsv1alpha1.AddonUISectionWork || len(spec.Pages) != 1 || len(spec.ResourceRoutes) != 1 || !spec.Dock {
		t.Fatalf("spec.ui is %+v", spec)
	}
	// A fresh checkout's embedded portal/dist holds only its placeholder.
	spec, err = widgetsAddon(&UI{Files: fstest.MapFS{".gitkeep": {}}, Pages: pages}).uiSpec()
	if err != nil || spec != nil {
		t.Fatalf("without main.js spec.ui is %+v, %v; want none", spec, err)
	}
	if spec, err := widgetsAddon(nil).uiSpec(); err != nil || spec != nil {
		t.Fatalf("without a UI spec.ui is %+v, %v", spec, err)
	}
}

func TestTheUIIsValidated(t *testing.T) {
	for name, a := range map[string]Addon{
		"no files":                 widgetsAddon(&UI{}),
		"invalid section":          widgetsAddon(&UI{Files: bundle, Section: "other"}),
		"a route with no resource": widgetsAddon(&UI{Files: bundle, ResourceRoutes: []extensionsv1alpha1.AddonResourceRoute{{}}}),
		"a route with no {name}":   widgetsAddon(&UI{Files: bundle, ResourceRoutes: []extensionsv1alpha1.AddonResourceRoute{{Resource: "widgets", PathTemplate: "widgets/all"}}}),
		"handler shadowing main":   widgetsAddon(&UI{Files: bundle, Handlers: map[string]UIHandler{UIScript: func(http.ResponseWriter, *http.Request, PublicCall) {}}}),
		"handler with slash":       widgetsAddon(&UI{Files: bundle, Handlers: map[string]UIHandler{"a/b": func(http.ResponseWriter, *http.Request, PublicCall) {}}}),
		"handler needing escaping": widgetsAddon(&UI{Files: bundle, Handlers: map[string]UIHandler{"public share": func(http.ResponseWriter, *http.Request, PublicCall) {}}}),
		"handler too long":         widgetsAddon(&UI{Files: bundle, Handlers: map[string]UIHandler{strings.Repeat("a", 254): func(http.ResponseWriter, *http.Request, PublicCall) {}}}),
		"nil handler":              widgetsAddon(&UI{Files: bundle, Handlers: map[string]UIHandler{"public-share": nil}}),
		"spec.ui written by hand": func() Addon {
			a := widgetsAddon(&UI{Files: bundle})
			a.Spec.UI = &extensionsv1alpha1.AddonUI{Group: "example.dev", Version: "v1"}
			return a
		}(),
	} {
		if err := a.validate(); err == nil {
			t.Errorf("%s: valid", name)
		}
	}
}

// uiReviews knows every bearer by its name and lets alice read anything.
type uiReviews struct{}

func (uiReviews) TokenReview(_ context.Context, _ string, review *authenticationv1.TokenReview) error {
	review.Status = authenticationv1.TokenReviewStatus{Authenticated: true, User: authenticationv1.UserInfo{Username: review.Spec.Token}}
	return nil
}

func (uiReviews) SubjectAccessReview(_ context.Context, _ string, review *authorizationv1.SubjectAccessReview) error {
	review.Status.Allowed = review.Spec.User == "alice"
	return nil
}

// uiServer is the add-on's server as kcp reaches it, serving only what
// workspacesOptions gives it.
func uiServer(t *testing.T, a Addon) func(file string) (int, string) {
	t.Helper()
	certs, err := vwtest.Generate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reviewer := virtualworkspace.NewReviewer(uiReviews{})
	server, err := virtualworkspace.New(virtualworkspace.Options{
		Name:         a.Name,
		ClientCAFile: certs.CAFile,
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			virtualworkspace.Workspaces(a.Name, http.NotFoundHandler(), a.workspacesOptions(nil, reviewer, nil, "")),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := server.Handler()
	return func(file string) (int, string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/clusters/team1/apis/example.dev/v1/ui/"+file, nil)
		r.Header.Set("Authorization", "Bearer alice")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		body, _ := io.ReadAll(rec.Body)
		return rec.Code, string(body)
	}
}

func TestTheUIIsServed(t *testing.T) {
	get := uiServer(t, widgetsAddon(&UI{Files: bundle}))
	want, _ := fs.ReadFile(bundle, UIScript)
	if code, body := get(UIScript); code != http.StatusOK || body != string(want) {
		t.Fatalf("main.js: %d %q", code, body)
	}
	if code, _ := get("other.js"); code != http.StatusNotFound {
		t.Fatalf("a file the bundle does not have: %d, want 404", code)
	}

	// No UI, nothing of ui is served.
	get = uiServer(t, widgetsAddon(nil))
	if code, _ := get(UIScript); code == http.StatusOK {
		t.Fatalf("an add-on without a UI served main.js")
	}
}

// RAILGRID_ADDON_UI_DIR replaces the embedded bundle, and a file rebuilt
// there is served at once, without a new binary.
func TestTheUIDirectoryOverridesTheBundle(t *testing.T) {
	dir := t.TempDir()
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, UIScript), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("first build")
	t.Setenv(EnvUIDir, dir)
	a := widgetsAddon(&UI{Files: bundle})
	get := uiServer(t, a)
	if code, body := get(UIScript); code != http.StatusOK || body != "first build" {
		t.Fatalf("main.js from the directory: %d %q", code, body)
	}
	write("second build, a little longer")
	if code, body := get(UIScript); code != http.StatusOK || body != "second build, a little longer" {
		t.Fatalf("main.js after a rebuild: %d %q", code, body)
	}
	if spec, err := a.uiSpec(); err != nil || spec == nil {
		t.Fatalf("spec.ui from the directory: %+v, %v", spec, err)
	}
	if err := os.Remove(filepath.Join(dir, UIScript)); err != nil {
		t.Fatal(err)
	}
	if spec, err := a.uiSpec(); err != nil || spec != nil {
		t.Fatalf("spec.ui with no main.js in the directory: %+v, %v", spec, err)
	}
}

func TestUIHandlersAreServed(t *testing.T) {
	a := widgetsAddon(&UI{
		Files: bundle,
		Handlers: map[string]UIHandler{
			"public-share": func(w http.ResponseWriter, r *http.Request, call PublicCall) {
				if call.WorkspaceFor == nil {
					http.Error(w, "missing WorkspaceFor", http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Cache-Control", "no-store")
				_, _ = w.Write([]byte(`{"token":"` + r.Header.Get("X-Railgrid-Share-Token") + `"}`))
			},
		},
	})
	if err := a.validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	certs, err := vwtest.Generate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	reviewer := virtualworkspace.NewReviewer(uiReviews{})
	server, err := virtualworkspace.New(virtualworkspace.Options{
		Name:         a.Name,
		ClientCAFile: certs.CAFile,
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			virtualworkspace.Workspaces(a.Name, http.NotFoundHandler(), a.workspacesOptions(nil, reviewer, nil, "addon-own")),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Request routed through the add-on's own workspace succeeds.
	req := httptest.NewRequest(http.MethodGet, "/clusters/addon-own/apis/example.dev/v1/ui/public-share", nil)
	req.Header.Set("Authorization", "Bearer alice")
	req.Header.Set("X-Railgrid-Share-Token", "tok-123")
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"token":"tok-123"}` {
		t.Fatalf("public-share (own cluster): %d %q", rec.Code, rec.Body.String())
	}
	// Direct request against a tenant workspace is rejected with 404.
	tenantReq := httptest.NewRequest(http.MethodGet, "/clusters/team1/apis/example.dev/v1/ui/public-share", nil)
	tenantReq.Header.Set("Authorization", "Bearer alice")
	tenantReq.Header.Set("X-Railgrid-Share-Token", "tok-123")
	tenantRec := httptest.NewRecorder()
	server.Handler().ServeHTTP(tenantRec, tenantReq)
	if tenantRec.Code != http.StatusNotFound {
		t.Fatalf("public-share (tenant cluster): %d %q, want 404", tenantRec.Code, tenantRec.Body.String())
	}
	// Empty ownCluster fails closed with 404.
	failClosedServer, err := virtualworkspace.New(virtualworkspace.Options{
		Name:         a.Name,
		ClientCAFile: certs.CAFile,
		VirtualWorkspaces: []rootapiserver.NamedVirtualWorkspace{
			virtualworkspace.Workspaces(a.Name, http.NotFoundHandler(), a.workspacesOptions(nil, reviewer, nil, "")),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	failClosedReq := httptest.NewRequest(http.MethodGet, "/clusters/addon-own/apis/example.dev/v1/ui/public-share", nil)
	failClosedReq.Header.Set("Authorization", "Bearer alice")
	failClosedReq.Header.Set("X-Railgrid-Share-Token", "tok-123")
	failClosedRec := httptest.NewRecorder()
	failClosedServer.Handler().ServeHTTP(failClosedRec, failClosedReq)
	if failClosedRec.Code != http.StatusNotFound {
		t.Fatalf("public-share (empty ownCluster): %d %q, want 404", failClosedRec.Code, failClosedRec.Body.String())
	}
}
