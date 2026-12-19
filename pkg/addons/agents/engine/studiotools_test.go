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

package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/railgrid/railgrid/pkg/addons/agents/scheme"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsbackend "github.com/railgrid/railgrid/pkg/addons/apps/backend"
)

func studio(search, browser string) *appsv1alpha1.Studio {
	st := &appsv1alpha1.Studio{ObjectMeta: metav1.ObjectMeta{Name: appsv1alpha1.StudioName}}
	if search != "" {
		st.Status.Search = &appsv1alpha1.StudioServiceStatus{Instance: appsv1alpha1.SearchInstanceName, Phase: search}
	}
	if browser != "" {
		st.Status.Browser = &appsv1alpha1.StudioServiceStatus{Instance: appsv1alpha1.BrowserInstanceName, Phase: browser}
	}
	return st
}

func TestStudioToolsGating(t *testing.T) {
	config := &rest.Config{Host: "https://hub.example/clusters/abc"}
	cases := []struct {
		name                  string
		studio                *appsv1alpha1.Studio
		wantSearch, wantBrows bool
	}{
		{name: "no studio"},
		{name: "both ready", studio: studio(appsv1alpha1.StudioServiceReady, appsv1alpha1.StudioServiceReady), wantSearch: true, wantBrows: true},
		{name: "search pending", studio: studio(appsv1alpha1.StudioServicePending, appsv1alpha1.StudioServiceReady), wantBrows: true},
		{name: "browser disabled", studio: studio(appsv1alpha1.StudioServiceReady, appsv1alpha1.StudioServiceDisabled), wantSearch: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := fake.NewClientBuilder().WithScheme(scheme.NewScheme())
			if tc.studio != nil {
				b = b.WithObjects(tc.studio)
			}
			search, browser := studioTools(context.Background(), b.Build(), config, appsbackend.Backends{})
			if got := search != nil; got != tc.wantSearch {
				t.Fatalf("search offered = %v, want %v", got, tc.wantSearch)
			}
			if got := browser != nil; got != tc.wantBrows {
				t.Fatalf("browser offered = %v, want %v", got, tc.wantBrows)
			}
			if search != nil && search.Endpoint != "https://hub.example/clusters/abc/apis/infrastructure.railgrid.ai/v1alpha1/instances/apps-search/proxy" {
				t.Fatalf("search endpoint = %q", search.Endpoint)
			}
			if mcp, ok := browser.(tools.MCP); ok {
				if mcp.Endpoint != "https://hub.example/clusters/abc/apis/infrastructure.railgrid.ai/v1alpha1/instances/apps-browser/proxy" || !mcp.NoRoots {
					t.Fatalf("browser = %+v", mcp)
				}
			}
		})
	}
}

// Services the operator provides are reached at their own addresses, and
// never with the add-on's credential.
func TestStudioToolsProvided(t *testing.T) {
	var gotPath, gotAuth string
	searxng := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]string{{"title": "Railgrid", "url": "https://railgrid.ai", "content": "platform"}}})
	}))
	defer searxng.Close()
	backends, err := appsbackend.FromEnv(func(name string) string {
		return map[string]string{
			appsbackend.EnvSearchURL:  searxng.URL,
			appsbackend.EnvBrowserURL: "http://browser.example:8931/mcp",
		}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme.NewScheme()).
		WithObjects(studio(appsv1alpha1.StudioServiceReady, appsv1alpha1.StudioServiceReady)).Build()
	config := &rest.Config{Host: "https://hub.example/clusters/abc", BearerToken: "addon-token"}
	shared, browser := studioTools(context.Background(), c, config, backends)
	mcp, ok := browser.(tools.MCP)
	if !ok || mcp.Endpoint != "http://browser.example:8931/mcp" || !mcp.NoRoots {
		t.Fatalf("browser = %+v", browser)
	}
	set, err := tools.Web{Shared: shared}.Open(context.Background(), tools.TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range set.Tools {
		if set.Tools[i].Name != "web_search" {
			continue
		}
		if _, err := set.Tools[i].Exec(context.Background(), json.RawMessage(`{"query":"railgrid"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if gotPath != "/search" || gotAuth != "" {
		t.Fatalf("search path %q, Authorization %q", gotPath, gotAuth)
	}
}

// The shared search goes through the instance proxy as the add-on: the
// add-on's credential, not the agent's, and no connection named.
func TestStudioSearchThroughProxy(t *testing.T) {
	var gotPath, gotQuery, gotAuth string
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotAuth = r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]string{{"title": "Railgrid", "url": "https://railgrid.ai", "content": "platform"}}})
	}))
	defer hub.Close()
	config := &rest.Config{Host: hub.URL + "/clusters/abc", BearerToken: "addon-token"}
	c := fake.NewClientBuilder().WithScheme(scheme.NewScheme()).
		WithObjects(studio(appsv1alpha1.StudioServiceReady, "")).Build()
	shared, _ := studioTools(context.Background(), c, config, appsbackend.Backends{})
	set, err := tools.Web{Shared: shared}.Open(context.Background(), tools.TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	var searchTool *tools.Tool
	for i := range set.Tools {
		if set.Tools[i].Name == "web_search" {
			searchTool = &set.Tools[i]
		}
	}
	if searchTool == nil {
		t.Fatalf("no web_search in %d tools", len(set.Tools))
	}
	out, err := searchTool.Exec(context.Background(), json.RawMessage(`{"query":"railgrid"}`))
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/clusters/abc/apis/infrastructure.railgrid.ai/v1alpha1/instances/apps-search/proxy/search" {
		t.Fatalf("path = %q", gotPath)
	}
	if !strings.Contains(gotQuery, "format=json") || !strings.Contains(gotQuery, "q=railgrid") {
		t.Fatalf("query = %q", gotQuery)
	}
	if gotAuth != "Bearer addon-token" {
		t.Fatalf("authorization = %q", gotAuth)
	}
	if !strings.Contains(out, "https://railgrid.ai") {
		t.Fatalf("output = %q", out)
	}
}
