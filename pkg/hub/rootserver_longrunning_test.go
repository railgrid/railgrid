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

	"k8s.io/apimachinery/pkg/util/sets"
	apirequest "k8s.io/apiserver/pkg/endpoints/request"
)

var hubRequestInfo = &apirequest.RequestInfoFactory{
	APIPrefixes:          sets.NewString("api", "apis"),
	GrouplessAPIPrefixes: sets.NewString("api"),
}

// TestLongRunning: a watch outlives requestTimeout, everything else the root
// API server serves keeps the deadline.
func TestLongRunning(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		method, path string
		upgrade      bool
		want         bool
	}{
		// A watch.
		{http.MethodGet, "/apis/tenancy.railgrid.ai/v1alpha1/organizations?watch=true", false, true},
		// Everything else under /services keeps the deadline.
		{http.MethodGet, "/services/tenancy/clusters/root/apis/tenancy.railgrid.ai/v1alpha1/organizations", false, false},
		{http.MethodGet, "/services/management/anything", true, false},
		{http.MethodPost, "/services/extensions/clusters/root/whatever", false, false},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			t.Parallel()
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
