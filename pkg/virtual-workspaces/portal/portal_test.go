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
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
		"bare address serves the application without a redirect": {"", "<html>console</html>"},
		"root":                             {"/", "<html>console</html>"},
		"existing asset":                   {"/assets/app.js", "console.log(1)"},
		"client-side route falls back":     {"/org-1/ws-1/settings", "<html>console</html>"},
		"missing asset falls back":         {"/assets/gone.js", "<html>console</html>"},
		"traversal stays inside the build": {"/../../etc/passwd", "<html>console</html>"},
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
	// The add-ons' micro-frontends do not depend on the console's build.
	handler, err := New(Options{AddonUI: func(context.Context, string) (*AddonUIFiles, error) { return nil, nil }})
	if err != nil {
		t.Fatalf("with add-ons to serve: %v", err)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "http://kcp/", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("the console without a build: %d, want 503", recorder.Code)
	}
}

// An add-on's micro-frontend is read from kcp, as the hub, and served from
// the console's own path. Only single files of the add-on's ui resource are
// reachable, only by reading, nothing about the caller goes upstream, and
// what kcp says about anything that is not a file stays with the hub.
func TestAddonUI(t *testing.T) {
	t.Parallel()
	var seen http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		switch r.URL.Path {
		case "/clusters/root:addons:edges/apis/edges.railgrid.ai/v1alpha1/ui/main.js":
			w.Header().Set("Content-Type", "text/javascript")
			w.Header().Set("Set-Cookie", "a=b")
			w.Header().Set("ETag", `W/"abc123"`)
			w.Header().Set("Vary", "Accept-Encoding")
			if r.Header.Get("If-None-Match") == `W/"abc123"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				w.Header().Set("Content-Encoding", "gzip")
				gw := gzip.NewWriter(w)
				_, _ = gw.Write([]byte("bundle"))
				_ = gw.Close()
				return
			}
			_, _ = w.Write([]byte("bundle"))
		case "/clusters/root:addons:edges/apis/edges.railgrid.ai/v1alpha1/ui/oauth-start":
			http.Redirect(w, r, "https://github.example/authorize?"+r.URL.RawQuery, http.StatusFound)
		case "/clusters/root:addons:edges/apis/edges.railgrid.ai/v1alpha1/ui/oauth-callback":
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte("result for " + r.URL.Query().Get("state")))
		case "/clusters/root:addons:edges/apis/edges.railgrid.ai/v1alpha1/ui/broken.js":
			http.Error(w, `{"kind":"Status","message":"internal detail"}`, http.StatusInternalServerError)
		default:
			http.Error(w, `{"kind":"Status","message":"forbidden detail"}`, http.StatusForbidden)
		}
	}))
	t.Cleanup(upstream.Close)
	base, err := url.Parse(upstream.URL + "/clusters/root:addons:edges/apis/edges.railgrid.ai/v1alpha1/ui")
	if err != nil {
		t.Fatal(err)
	}
	// The hub's own credential, added by its transport.
	asHub := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer hub")
		return http.DefaultTransport.RoundTrip(r)
	})

	handler, err := New(Options{DevURL: "http://127.0.0.1:1", AddonUI: func(_ context.Context, name string) (*AddonUIFiles, error) {
		if name != "edges" {
			return nil, nil
		}
		return &AddonUIFiles{URL: base, Transport: asHub}, nil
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
	if seen.Get("Authorization") != "Bearer hub" || seen.Get("Cookie") != "" {
		t.Fatalf("kcp was asked with %v, want the hub's credential and none of the caller's", seen)
	}
	if got.Header().Get("Set-Cookie") != "" || got.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("response headers: %v", got.Header())
	}
	if got.Header().Get("ETag") != `W/"abc123"` || got.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatalf("missing ETag/Vary headers: %v", got.Header())
	}
	req304 := httptest.NewRequest(http.MethodGet, "http://kcp"+AddonsPrefix+"edges/main.js", nil)
	req304.Header.Set("If-None-Match", `W/"abc123"`)
	req304.Header.Set("Accept-Encoding", "gzip")
	rec304 := httptest.NewRecorder()
	handler.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match = %d, want 304", rec304.Code)
	}
	reqGz := httptest.NewRequest(http.MethodGet, "http://kcp"+AddonsPrefix+"edges/main.js", nil)
	reqGz.Header.Set("Accept-Encoding", "gzip")
	recGz := httptest.NewRecorder()
	handler.ServeHTTP(recGz, reqGz)
	if recGz.Code != http.StatusOK || recGz.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("gzip pass-through = %d enc=%q", recGz.Code, recGz.Header().Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(recGz.Body)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	gunzipped, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil || string(gunzipped) != "bundle" {
		t.Fatalf("gzip body = %q, err=%v", string(gunzipped), err)
	}
	// An object that is not a file gets its query, and may redirect the
	// browser; one the add-on says not to store is not.
	if got := get(http.MethodGet, AddonsPrefix+"edges/oauth-start?state=s1"); got.Code != http.StatusFound || got.Header().Get("Location") != "https://github.example/authorize?state=s1" {
		t.Fatalf("oauth-start: %d to %q", got.Code, got.Header().Get("Location"))
	}
	if got := get(http.MethodGet, AddonsPrefix+"edges/oauth-callback?state=s1&code=c"); got.Body.String() != "result for s1" || got.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("oauth-callback: %d %q %v", got.Code, got.Body.String(), got.Header())
	}
	for path, want := range map[string]int{
		AddonsPrefix + "edges/missing.js":      http.StatusNotFound,
		AddonsPrefix + "edges/broken.js":       http.StatusBadGateway,
		AddonsPrefix + "edges/":                http.StatusNotFound,
		AddonsPrefix + "edges/assets/a.css":    http.StatusNotFound,
		AddonsPrefix + "edges/../main.js":      http.StatusNotFound,
		AddonsPrefix + "edges/a/../../healthz": http.StatusNotFound,
		AddonsPrefix + "widgets/main.js":       http.StatusNotFound,
		AddonsPrefix + "Edges:other/main.js":   http.StatusNotFound,
	} {
		got := get(http.MethodGet, path)
		if got.Code != want || strings.Contains(got.Body.String(), "detail") {
			t.Errorf("GET %s = %d %q, want %d and nothing kcp said", path, got.Code, got.Body.String(), want)
		}
	}
	if code := get(http.MethodPost, AddonsPrefix+"edges/main.js").Code; code != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d, want 405", code)
	}
}

func TestDevURLZeroLengthBody(t *testing.T) {
	t.Parallel()
	var seenBody string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read upstream body: %v", err)
		}
		seenBody = string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(upstream.Close)

	handler, err := New(Options{DevURL: upstream.URL})
	if err != nil {
		t.Fatalf("New(DevURL): %v", err)
	}

	// Zero-length non-nil body (as HTTP/2 server requests deliver) succeeds.
	req := httptest.NewRequest(http.MethodGet, "https://kcp/assets/app.js", io.NopCloser(strings.NewReader("")))
	req.ProtoMajor = 2
	req.ContentLength = 0
	req.GetBody = nil
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "ok" {
		t.Fatalf("zero-length GET = %d %q, want 200 ok", rec.Code, rec.Body.String())
	}

	// Non-empty body still streams through.
	postReq := httptest.NewRequest(http.MethodPost, "https://kcp/api", strings.NewReader("hello"))
	postRec := httptest.NewRecorder()
	handler.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK || seenBody != "hello" {
		t.Fatalf("POST = %d body=%q, want 200 hello", postRec.Code, seenBody)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
