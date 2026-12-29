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
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/railgrid/railgrid/pkg/virtual-workspaces/portal"
)

func TestOrganizationPublicHandlerUIFiltersDevAddons(t *testing.T) {
	t.Parallel()

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"path":"` + r.URL.Path + `"}`))
	}))
	t.Cleanup(upstream.Close)

	base, err := url.Parse(upstream.URL + "/clusters/root:org1:addon-prod/apis/app.example.com/v1/ui")
	if err != nil {
		t.Fatal(err)
	}

	var resolveCalls atomic.Int32
	resolver := organizationPublicHandlerUI(
		func(_ context.Context, org, name string) (*portal.AddonUIFiles, error) {
			resolveCalls.Add(1)
			return &portal.AddonUIFiles{URL: base, Transport: http.DefaultTransport}, nil
		},
		func(_ context.Context, _ string, name string) (bool, error) {
			if name == "addon-err" {
				return false, errors.New("kcp unavailable")
			}
			return strings.HasSuffix(name, "-dev"), nil
		},
	)

	handler, err := portal.New(portal.Options{
		DevURL:          "http://127.0.0.1:1",
		PublicHandlerUI: resolver,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Production org add-on is served on /public/<org>/<addon>/<handler>.
	prodRec := httptest.NewRecorder()
	handler.ServeHTTP(prodRec, httptest.NewRequest(http.MethodGet, "http://console/public/org1/addon-prod/webhook", nil))
	if prodRec.Code != http.StatusOK || !strings.Contains(prodRec.Body.String(), "/ui/webhook") {
		t.Fatalf("production addon /public: %d %q, want 200", prodRec.Code, prodRec.Body.String())
	}

	// Development sandbox add-on (<project>-dev) is refused with 404 before resolve is called.
	callsBefore := resolveCalls.Load()
	devRec := httptest.NewRecorder()
	handler.ServeHTTP(devRec, httptest.NewRequest(http.MethodGet, "http://console/public/org1/addon-myapp-dev/webhook", nil))
	if devRec.Code != http.StatusNotFound {
		t.Fatalf("dev addon /public: %d %q, want 404", devRec.Code, devRec.Body.String())
	}
	if devRec.Header().Get("Cache-Control") != "no-store" || devRec.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("dev addon 404 missing public headers: %v", devRec.Header())
	}
	if resolveCalls.Load() != callsBefore {
		t.Fatalf("dev addon invoked underlying resolve (%d -> %d)", callsBefore, resolveCalls.Load())
	}

	// isDev lookup failure fails closed (502) and never calls resolve.
	errRec := httptest.NewRecorder()
	handler.ServeHTTP(errRec, httptest.NewRequest(http.MethodGet, "http://console/public/org1/addon-err/webhook", nil))
	if errRec.Code != http.StatusBadGateway {
		t.Fatalf("isDev error /public: %d %q, want 502", errRec.Code, errRec.Body.String())
	}
	if resolveCalls.Load() != callsBefore {
		t.Fatalf("isDev error invoked underlying resolve (%d -> %d)", callsBefore, resolveCalls.Load())
	}
}
