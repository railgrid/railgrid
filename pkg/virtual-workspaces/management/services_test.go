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

package management

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/hub/kcp"
)

type fakeServices struct {
	host    string
	exports []kcp.ServiceExport
}

func (f fakeServices) SystemWorkspaceKubeconfig(context.Context, string) ([]byte, error) {
	return nil, nil
}
func (f fakeServices) SystemServiceExports(context.Context, string) ([]kcp.ServiceExport, error) {
	return f.exports, nil
}
func (f fakeServices) KCPHost() string                          { return f.host }
func (f fakeServices) KCPTransport() (http.RoundTripper, error) { return http.DefaultTransport, nil }

// The hub answers the console's cross-origin request itself. kcp, which
// allows the console's origin as well, must neither see the Origin nor have
// its CORS headers reach the browser: two Access-Control-Allow-Origin
// headers make the browser refuse the response ("Failed to fetch").
func TestProxyServiceAnswersCORSOnce(t *testing.T) {
	const console = "https://console.example.com"
	var gotOrigin, gotAuth, gotPath string
	kcpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotOrigin, gotAuth, gotPath = r.Header.Get("Origin"), r.Header.Get("Authorization"), r.URL.Path
		w.Header().Set("Access-Control-Allow-Origin", console)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"APIGroupList"}`))
	}))
	defer kcpServer.Close()

	h := &Handler{services: fakeServices{host: kcpServer.URL}}
	req := httptest.NewRequest(http.MethodGet, PathServices+"/switchboard/proxy/apis", nil)
	req.Header.Set("Origin", console)
	req.Header.Set("Authorization", "Bearer user-token")
	rec := httptest.NewRecorder()
	// What the hub's own CORS filter has set before the handler runs.
	rec.Header().Set("Access-Control-Allow-Origin", console)

	h.proxyService(rec, req, "switchboard", "/apis")

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if gotOrigin != "" {
		t.Errorf("kcp was sent Origin %q", gotOrigin)
	}
	if gotAuth != "" {
		t.Errorf("kcp was sent the caller's Authorization %q", gotAuth)
	}
	if want := "/clusters/root:railgrid:system:services:switchboard/apis"; gotPath != want {
		t.Errorf("kcp path = %q, want %q", gotPath, want)
	}
	if got := rec.Header().Values("Access-Control-Allow-Origin"); len(got) != 1 {
		t.Errorf("Access-Control-Allow-Origin = %q, want exactly one", got)
	}
	if got := rec.Header().Values("Access-Control-Allow-Credentials"); len(got) != 0 {
		t.Errorf("kcp's Access-Control-Allow-Credentials reached the response: %q", got)
	}
}

// exportShard stands in for an export's virtual workspace on one shard and
// records what reached it.
type exportShard struct {
	*httptest.Server
	method, path, origin, auth string
}

func newExportShard(t *testing.T) *exportShard {
	t.Helper()
	s := &exportShard{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.method, s.path, s.origin, s.auth = r.Method, r.URL.Path, r.Header.Get("Origin"), r.Header.Get("Authorization")
		w.Header().Set("Access-Control-Allow-Origin", "https://console.example.com")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"List"}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func TestListServiceExports(t *testing.T) {
	h := &Handler{services: fakeServices{exports: []kcp.ServiceExport{
		{Name: "switchboard.railgrid.ai", Endpoints: []string{"https://shard-a/services/apiexport/x/switchboard.railgrid.ai", "https://shard-b/services/apiexport/x/switchboard.railgrid.ai"}},
		{Name: "pending", Endpoints: []string{}},
	}}}
	rec := httptest.NewRecorder()
	h.listServiceExports(rec, httptest.NewRequest(http.MethodGet, PathServices+"/switchboard/exports", nil), "switchboard")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var got serviceExportList
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := []serviceExportItem{{Name: "switchboard.railgrid.ai", Endpoints: 2}, {Name: "pending", Endpoints: 0}}
	if len(got.Items) != len(want) || got.Items[0] != want[0] || got.Items[1] != want[1] {
		t.Errorf("items = %+v, want %+v", got.Items, want)
	}
	if strings.Contains(rec.Body.String(), "shard-a") {
		t.Errorf("the shard URLs reached the manager: %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	h.listServiceExports(rec, httptest.NewRequest(http.MethodPost, PathServices+"/switchboard/exports", nil), "switchboard")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST status = %d, want 405", rec.Code)
	}
}

func TestProxyServiceExport(t *testing.T) {
	a, b := newExportShard(t), newExportShard(t)
	h := &Handler{services: fakeServices{exports: []kcp.ServiceExport{
		{Name: "switchboard.railgrid.ai", Endpoints: []string{
			a.URL + "/services/apiexport/root-cluster/switchboard.railgrid.ai",
			b.URL + "/services/apiexport/root-cluster/switchboard.railgrid.ai/",
		}},
	}}}
	const export = "switchboard.railgrid.ai"

	for _, tc := range []struct {
		name        string
		method      string
		contentType string
		rest        string
		code        int
		shard       *exportShard
		wantPath    string
	}{
		{
			name: "wildcard list on the first shard", method: http.MethodGet,
			rest: export + "/endpoints/0/clusters/*/apis/switchboard.railgrid.ai/v1alpha1/requests",
			code: http.StatusOK, shard: a,
			wantPath: "/services/apiexport/root-cluster/switchboard.railgrid.ai/clusters/*/apis/switchboard.railgrid.ai/v1alpha1/requests",
		},
		{
			name: "update in one workspace on the second shard", method: http.MethodPut,
			rest: export + "/endpoints/1/clusters/2abc9x/apis/switchboard.railgrid.ai/v1alpha1/namespaces/default/requests/free",
			code: http.StatusOK, shard: b,
			wantPath: "/services/apiexport/root-cluster/switchboard.railgrid.ai/clusters/2abc9x/apis/switchboard.railgrid.ai/v1alpha1/namespaces/default/requests/free",
		},
		{
			name: "delete", method: http.MethodDelete,
			rest: export + "/endpoints/0/clusters/2abc9x/apis/switchboard.railgrid.ai/v1alpha1/namespaces/default/requests/free",
			code: http.StatusOK, shard: a,
			wantPath: "/services/apiexport/root-cluster/switchboard.railgrid.ai/clusters/2abc9x/apis/switchboard.railgrid.ai/v1alpha1/namespaces/default/requests/free",
		},
		{
			name: "merge patch", method: http.MethodPatch, contentType: "application/merge-patch+json",
			rest: export + "/endpoints/0/clusters/2abc9x/apis/switchboard.railgrid.ai/v1alpha1/namespaces/default/requests/free",
			code: http.StatusOK, shard: a,
			wantPath: "/services/apiexport/root-cluster/switchboard.railgrid.ai/clusters/2abc9x/apis/switchboard.railgrid.ai/v1alpha1/namespaces/default/requests/free",
		},
		{
			name: "server-side apply is refused: it creates", method: http.MethodPatch, contentType: "application/apply-patch+yaml",
			rest: export + "/endpoints/0/clusters/2abc9x/apis/switchboard.railgrid.ai/v1alpha1/namespaces/default/requests/new",
			code: http.StatusUnsupportedMediaType,
		},
		{name: "create is refused", method: http.MethodPost, rest: export + "/endpoints/0/clusters/2abc9x/apis/switchboard.railgrid.ai/v1alpha1/namespaces/default/requests", code: http.StatusMethodNotAllowed},
		{name: "unknown export", method: http.MethodGet, rest: "other/endpoints/0/clusters/*/apis", code: http.StatusNotFound},
		{name: "endpoint out of range", method: http.MethodGet, rest: export + "/endpoints/2/clusters/*/apis", code: http.StatusNotFound},
		{name: "endpoint not a number", method: http.MethodGet, rest: export + "/endpoints/x/clusters/*/apis", code: http.StatusBadRequest},
		{name: "cluster path, not a cluster name", method: http.MethodGet, rest: export + "/endpoints/0/clusters/root:org/apis", code: http.StatusBadRequest},
		{name: "outside the API", method: http.MethodGet, rest: export + "/endpoints/0/clusters/*/metrics", code: http.StatusBadRequest},
		{name: "dot segment", method: http.MethodGet, rest: export + "/endpoints/0/clusters/*/apis/../metrics", code: http.StatusBadRequest},
		{name: "missing clusters", method: http.MethodGet, rest: export + "/endpoints/0/apis", code: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a.path, b.path = "", ""
			req := httptest.NewRequest(tc.method, PathServices+"/switchboard/exports/"+tc.rest, nil)
			req.Header.Set("Origin", "https://console.example.com")
			req.Header.Set("Authorization", "Bearer user-token")
			req.Header.Set("Impersonate-User", "someone")
			if tc.contentType != "" {
				req.Header.Set("Content-Type", tc.contentType)
			}
			rec := httptest.NewRecorder()
			rec.Header().Set("Access-Control-Allow-Origin", "https://console.example.com")

			h.proxyServiceExport(rec, req, "switchboard", tc.rest)

			if rec.Code != tc.code {
				t.Fatalf("status = %d, want %d, body %s", rec.Code, tc.code, rec.Body.String())
			}
			if tc.shard == nil {
				if a.path != "" || b.path != "" {
					t.Errorf("a refused request reached a shard: %q %q", a.path, b.path)
				}
				return
			}
			if tc.shard.path != tc.wantPath || tc.shard.method != tc.method {
				t.Errorf("shard got %s %s, want %s %s", tc.shard.method, tc.shard.path, tc.method, tc.wantPath)
			}
			if tc.shard.origin != "" || tc.shard.auth != "" {
				t.Errorf("shard was sent Origin %q, Authorization %q", tc.shard.origin, tc.shard.auth)
			}
			if got := rec.Header().Values("Access-Control-Allow-Origin"); len(got) != 1 {
				t.Errorf("Access-Control-Allow-Origin = %q, want exactly one", got)
			}
		})
	}
}
