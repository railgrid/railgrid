// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

func TestAddonEndpointsExcludesAgentsMCPIncludesFoldedAppsMCP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []any{
				map[string]any{
					"metadata": map[string]any{"name": "agents"},
					"spec":     map[string]any{"reference": map[string]any{"export": map[string]any{"name": agentsv1alpha1.APIExportName}}},
					"status": map[string]any{
						"phase": "Bound",
						"boundResources": []any{
							map[string]any{"group": agentsv1alpha1.GroupName, "resource": "mcp"},
							map[string]any{"group": appsv1alpha1.GroupName, "resource": "mcp"},
						},
					},
				},
				map[string]any{
					"metadata": map[string]any{"name": "code"},
					"spec":     map[string]any{"reference": map[string]any{"export": map[string]any{"name": "code.providers.railgrid.ai"}}},
					"status": map[string]any{
						"phase": "Bound",
						"boundResources": []any{
							map[string]any{"group": "code.railgrid.ai", "resource": "mcp"},
						},
					},
				},
			},
		})
	}))
	defer srv.Close()

	base, _ := url.Parse(srv.URL)
	d := &addonEndpoints{base: base, client: srv.Client()}
	got, err := d.bindings(context.Background(), "c1", "tok")
	if err != nil {
		t.Fatal(err)
	}
	want := []boundAddon{
		{prefix: "apps", group: appsv1alpha1.GroupName, binding: "agents"},
		{prefix: "code", group: "code.railgrid.ai", binding: "code"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}
