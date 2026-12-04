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

package portal

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSPAHandler(t *testing.T) {
	t.Parallel()
	dist := fstest.MapFS{
		"index.html":    {Data: []byte("<html>console</html>")},
		"assets/app.js": {Data: []byte("console.log(1)")},
	}
	handler := spaHandler(dist)

	for name, tc := range map[string]struct {
		path string
		want string
	}{
		"bare prefix serves the application without a redirect": {PathPrefix, "<html>console</html>"},
		"prefix root":                      {PathPrefix + "/", "<html>console</html>"},
		"existing asset":                   {PathPrefix + "/assets/app.js", "console.log(1)"},
		"client-side route falls back":     {PathPrefix + "/org-1/ws-1/settings", "<html>console</html>"},
		"missing asset falls back":         {PathPrefix + "/assets/gone.js", "<html>console</html>"},
		"traversal stays inside the build": {PathPrefix + "/../../etc/passwd", "<html>console</html>"},
	} {
		t.Run(name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://kcp"+tc.path, nil))
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d (Location %q), want 200", recorder.Code, recorder.Header().Get("Location"))
			}
			if got := strings.TrimSpace(recorder.Body.String()); got != tc.want {
				t.Fatalf("body = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNewWithoutBuildOrDevURLFails(t *testing.T) {
	t.Parallel()
	if _, err := embeddedDist(); err == nil {
		t.Skip("built with portal_embed")
	}
	if _, err := New(Options{}); err == nil {
		t.Fatal("expected an error when no console is available")
	}
}

// An add-on's micro-frontend is fetched from the add-on and served from the
// console's own path. Only the files below the add-on's UI address are
// reachable, only by reading, and nothing about the caller goes upstream.
func TestAddonUI(t *testing.T) {
	t.Parallel()
	var seen http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		if r.URL.Path != "/ui/main.js" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/javascript")
		w.Header().Set("Set-Cookie", "a=b")
		_, _ = w.Write([]byte("bundle"))
	}))
	t.Cleanup(upstream.Close)

	handler, err := New(Options{DevURL: "http://127.0.0.1:1", AddonUI: func(_ context.Context, name string) (string, bool, error) {
		return upstream.URL + "/ui", name == "edges", nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	get := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://kcp"+path, nil)
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("Cookie", "session=secret")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}

	got := get(http.MethodGet, AddonsPrefix+"edges/main.js")
	if got.Code != http.StatusOK || got.Body.String() != "bundle" {
		t.Fatalf("the bundle: %d %q", got.Code, got.Body.String())
	}
	if seen.Get("Authorization") != "" || seen.Get("Cookie") != "" {
		t.Fatalf("the caller's credentials went to the add-on: %v", seen)
	}
	if got.Header().Get("Set-Cookie") != "" || got.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("response headers: %v", got.Header())
	}
	for path, want := range map[string]int{
		AddonsPrefix + "edges/missing.js":      http.StatusNotFound,
		AddonsPrefix + "edges/":                http.StatusNotFound,
		AddonsPrefix + "edges/../main.js":      http.StatusNotFound,
		AddonsPrefix + "edges/a/../../healthz": http.StatusNotFound,
		AddonsPrefix + "widgets/main.js":       http.StatusNotFound,
		AddonsPrefix + "Edges:other/main.js":   http.StatusNotFound,
	} {
		if code := get(http.MethodGet, path).Code; code != want {
			t.Errorf("GET %s = %d, want %d", path, code, want)
		}
	}
	if code := get(http.MethodPost, AddonsPrefix+"edges/main.js").Code; code != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d, want 405", code)
	}
}
