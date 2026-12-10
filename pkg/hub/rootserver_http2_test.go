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

	"k8s.io/apiserver/pkg/endpoints/responsewriter"
)

type closeNotifierRecorder struct {
	*httptest.ResponseRecorder
}

func (c *closeNotifierRecorder) CloseNotify() <-chan bool {
	return make(chan bool)
}

func TestWithoutAnonymousHTTP2Close(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		protoMajor int
		path       string
		wantClose  bool
	}{
		"strips Connection close for HTTP/2 portal": {
			protoMajor: 2,
			path:       "/services/portal/assets/app.js",
			wantClose:  false,
		},
		"strips Connection close for HTTP/2 authentication": {
			protoMajor: 2,
			path:       "/services/authentication/config",
			wantClose:  false,
		},
		"strips Connection close for HTTP/2 mcp": {
			protoMajor: 2,
			path:       "/services/mcp/clusters/root/ws",
			wantClose:  false,
		},
		"preserves Connection close for HTTP/2 non-anonymous path": {
			protoMajor: 2,
			path:       "/services/tenancy/apis/tenants.railgrid.ai/v1alpha1/organizations",
			wantClose:  true,
		},
		"preserves Connection close for HTTP/1.1 portal": {
			protoMajor: 1,
			path:       "/services/portal/assets/app.js",
			wantClose:  true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			handler := withoutAnonymousHTTP2Close(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, ok := w.(responsewriter.CloseNotifierFlusher); !ok {
					t.Fatalf("wrapped writer does not implement responsewriter.CloseNotifierFlusher")
				}
				// Simulate apiserver's WithAuthentication setting Connection: close inside the chain.
				w.Header().Set("Connection", "close")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("ok"))
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			}))

			req := httptest.NewRequest(http.MethodGet, "https://127.0.0.1:9445"+tc.path, nil)
			req.ProtoMajor = tc.protoMajor

			rec := &closeNotifierRecorder{ResponseRecorder: httptest.NewRecorder()}
			handler.ServeHTTP(rec, req)

			want := ""
			if tc.wantClose {
				want = "close"
			}
			if got := rec.Header().Get("Connection"); got != want {
				t.Fatalf("response Connection header = %q, want %q", got, want)
			}
		})
	}
}
