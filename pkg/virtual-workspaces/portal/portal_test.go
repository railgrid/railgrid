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
