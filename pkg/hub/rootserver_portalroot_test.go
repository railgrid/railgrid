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

package hub

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWithPortalRoot(t *testing.T) {
	passed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	handler := withPortalRoot(passed)
	tests := map[string]struct {
		method, path string
		wantStatus   int
		wantLocation string
	}{
		"a browser's GET of the root goes to the portal": {http.MethodGet, "/", http.StatusFound, "/services/portal/"},
		"HEAD of the root too":                           {http.MethodHead, "/", http.StatusFound, "/services/portal/"},
		"a POST to the root is the server's":             {http.MethodPost, "/", http.StatusTeapot, ""},
		"the portal itself is untouched":                 {http.MethodGet, "/services/portal/", http.StatusTeapot, ""},
		"a kcp path is untouched":                        {http.MethodGet, "/clusters/root/version", http.StatusTeapot, ""},
		"a root with a query is still the root":          {http.MethodGet, "/?x=1", http.StatusFound, "/services/portal/"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, nil))
			if rec.Code != tt.wantStatus {
				t.Fatalf("status %d, want %d", rec.Code, tt.wantStatus)
			}
			if got := rec.Header().Get("Location"); got != tt.wantLocation {
				t.Fatalf("Location %q, want %q", got, tt.wantLocation)
			}
		})
	}
}
