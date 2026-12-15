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
	"net/http"
	"net/http/httptest"
	"testing"
)

type fakeServices struct{ host string }

func (f fakeServices) SystemWorkspaceKubeconfig(context.Context, string) ([]byte, error) {
	return nil, nil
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
