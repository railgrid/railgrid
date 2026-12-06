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
	"bufio"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/apimachinery/pkg/util/sets"
	genericapifilters "k8s.io/apiserver/pkg/endpoints/filters"
	apirequest "k8s.io/apiserver/pkg/endpoints/request"
	genericfilters "k8s.io/apiserver/pkg/server/filters"
)

var hubRequestInfo = &apirequest.RequestInfoFactory{
	APIPrefixes:          sets.NewString("api", "apis"),
	GrouplessAPIPrefixes: sets.NewString("api"),
}

func TestLongRunning(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		upgrade      bool
		want         bool
	}{
		// A workspace's MCP endpoint, however it is asked.
		{http.MethodPost, "/services/mcp/clusters/2x8lc4bmzzzv1uqn/mcp", false, true},
		{http.MethodGet, "/services/mcp/clusters/2x8lc4bmzzzv1uqn/mcp", false, true},
		{http.MethodDelete, "/services/mcp/clusters/2x8lc4bmzzzv1uqn/mcp", false, true},
		// The console's hot reload.
		{http.MethodGet, "/services/portal/@vite/client", true, true},
		// A watch.
		{http.MethodGet, "/apis/tenancy.railgrid.ai/v1alpha1/organizations?watch=true", false, true},
		// Everything else under /services keeps the deadline.
		{http.MethodGet, "/services/portal/index.html", false, false},
		{http.MethodPost, "/services/authentication/login", false, false},
		{http.MethodGet, "/services/mcp/clusters/root:org:ws/mcp", false, false},
		{http.MethodGet, "/services/mcp/clusters/2x8lc4bmzzzv1uqn/mcp/x", false, false},
		{http.MethodGet, "/services/tenancy/clusters/root/apis/tenancy.railgrid.ai/v1alpha1/organizations", false, false},
		{http.MethodGet, "/services/management/anything", true, false},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.upgrade {
				r.Header.Set("Upgrade", "websocket")
			}
			info, err := hubRequestInfo.NewRequestInfo(r)
			if err != nil {
				t.Fatal(err)
			}
			if got := longRunning(r, info); got != tc.want {
				t.Errorf("long-running = %t, want %t", got, tc.want)
			}
		})
	}
}

// TestDeadlineOnMCPEndpoint runs a stream through the deadline filters of
// the root API server's chain, with a shortened requestTimeout: the MCP
// endpoint streams past it, any other route is cut off at it.
func TestDeadlineOnMCPEndpoint(t *testing.T) {
	const (
		timeout = time.Second
		every   = 200 * time.Millisecond
		ticks   = 10 // twice the deadline
	)
	stream := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := http.NewResponseController(w)
		for i := range ticks {
			time.Sleep(every)
			if _, err := fmt.Fprintf(w, "data: tick %d\n\n", i); err != nil || flusher.Flush() != nil {
				return
			}
		}
	})
	handler := genericfilters.WithTimeoutForNonLongRunningRequests(stream, longRunning)
	handler = genericapifilters.WithRequestDeadline(handler, nil, nil, longRunning, serializer.NewCodecFactory(runtime.NewScheme()), timeout)
	handler = genericapifilters.WithRequestInfo(handler, hubRequestInfo)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	for path, want := range map[string]int{
		"/services/mcp/clusters/2x8lc4bmzzzv1uqn/mcp": ticks,
		"/services/extensions/clusters/root/whatever": 0,
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+path, strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close() //nolint:errcheck
			got := 0
			reader := bufio.NewReader(resp.Body)
			for {
				line, err := reader.ReadString('\n')
				if strings.HasPrefix(line, "data: tick ") {
					got++
				}
				if err != nil {
					break
				}
			}
			if want == ticks && got != ticks {
				t.Fatalf("got %d of %d ticks: the MCP endpoint was cut off at the deadline", got, ticks)
			}
			if want == 0 && got >= ticks {
				t.Fatalf("got all %d ticks past the deadline on a route that should keep it", got)
			}
		})
	}
}
