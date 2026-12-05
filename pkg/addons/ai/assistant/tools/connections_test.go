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

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

func TestConnectionGitHub(t *testing.T) {
	ctx := context.Background()
	endpoint := mcpServer(t, "gh-token")
	objects := func() Workspace {
		return workspace(t, authorizer{"toolconnections/gh": true},
			connection("gh", aiv1alpha1.ToolConnectionGitHub, endpoint, "s"), secret("s", "gh-token"))
	}
	set, err := ConnectionGitHub(objects(), "gh", nil).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()
	names := map[string]bool{}
	for _, tool := range set.Tools {
		names[tool.Name] = true
	}
	if !names["gh__lookup"] || !names["gh__delete"] {
		t.Fatalf("tools %v", names)
	}
	_, err = ConnectionGitHub(workspace(t, authorizer{}, connection("gh", aiv1alpha1.ToolConnectionGitHub, endpoint, "s"), secret("s", "gh-token")), "gh", nil).Open(ctx, TurnInfo{})
	if !errors.Is(err, ErrNotPermitted) {
		t.Fatalf("unauthorized open: %v", err)
	}
	// A connection of another type is not opened as GitHub.
	_, err = ConnectionGitHub(workspace(t, authorizer{"toolconnections/gh": true}, connection("gh", aiv1alpha1.ToolConnectionMCP, endpoint, "s"), secret("s", "gh-token")), "gh", nil).Open(ctx, TurnInfo{})
	if err == nil || !strings.Contains(err.Error(), "not github") {
		t.Fatalf("mcp as github: %v", err)
	}
}

func TestConnectionHTTP(t *testing.T) {
	ctx := context.Background()
	var lastBody string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer api-key" {
			http.Error(w, "who are you", http.StatusUnauthorized)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		lastBody = string(raw)
		switch {
		case r.URL.Path == "/v1/items/1" && r.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"id":1,"q":"`+r.URL.Query().Get("q")+`"}`)
		case r.URL.Path == "/v1/items" && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":2}`)
		case r.URL.Path == "/v1/big":
			_, _ = io.WriteString(w, strings.Repeat("x", httpResultMax+10))
		case r.URL.Path == "/v1/away":
			http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	ws := workspace(t, authorizer{"toolconnections/api": true},
		connection("api", aiv1alpha1.ToolConnectionHTTP, api.URL+"/v1", "s"), secret("s", "api-key"))
	set, err := ConnectionHTTP(ws, "api", api.Client()).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Tools) != 2 || set.Tools[0].Name != "api__get" || set.Tools[1].Name != "api__request" {
		t.Fatalf("tools %+v", set.Tools)
	}
	get, request := set.Tools[0], set.Tools[1]
	if get.Effect != assistant.ToolRead || request.Effect != assistant.ToolWrite {
		t.Fatalf("effects %s, %s", get.Effect, request.Effect)
	}
	for _, tool := range set.Tools {
		if err := tool.Validate(); err != nil {
			t.Fatal(err)
		}
	}

	got, err := get.Exec(ctx, json.RawMessage(`{"path":"/items/1","query":{"q":"a b"}}`))
	if err != nil || !strings.HasPrefix(got, "HTTP 200 GET /v1/items/1") || !strings.Contains(got, `"q":"a b"`) {
		t.Fatalf("get %q: %v", got, err)
	}
	got, err = request.Exec(ctx, json.RawMessage(`{"method":"post","path":"items","body":{"name":"n"}}`))
	if err != nil || !strings.HasPrefix(got, "HTTP 201 POST") || lastBody != `{"name":"n"}` {
		t.Fatalf("post %q (body %q): %v", got, lastBody, err)
	}
	if _, err := request.Exec(ctx, json.RawMessage(`{"method":"GET","path":"items"}`)); err == nil {
		t.Fatal("request took a GET")
	}
	got, err = get.Exec(ctx, json.RawMessage(`{"path":"big"}`))
	if err != nil || !strings.Contains(got, "[cut:") {
		t.Fatalf("big: %v", err)
	}
	got, err = get.Exec(ctx, json.RawMessage(`{"path":"away"}`))
	if err != nil || !strings.HasPrefix(got, "HTTP 302") || !strings.Contains(got, "Location: https://elsewhere.example/") {
		t.Fatalf("redirect followed: %q %v", got, err)
	}
	for _, path := range []string{"../admin", "https://evil.example/x", "//evil.example/x", "items?x=1", ""} {
		if _, err := get.Exec(ctx, json.RawMessage(`{"path":"`+path+`"}`)); err == nil {
			t.Fatalf("path %q was not refused", path)
		}
	}

	// The guarded client reaches a private URL the owner chose, not
	// link-local.
	guarded, err := ConnectionHTTP(ws, "api", nil).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := guarded.Tools[0].Exec(ctx, json.RawMessage(`{"path":"items/1"}`)); err != nil || !strings.HasPrefix(got, "HTTP 200") {
		t.Fatalf("guarded loopback %q: %v", got, err)
	}
	meta := workspace(t, authorizer{"toolconnections/meta": true}, connection("meta", aiv1alpha1.ToolConnectionHTTP, "http://169.254.169.254/latest", ""))
	set, err = ConnectionHTTP(meta, "meta", nil).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set.Tools[0].Exec(ctx, json.RawMessage(`{"path":"meta-data"}`)); err == nil || !strings.Contains(err.Error(), "link-local") {
		t.Fatalf("link-local: %v", err)
	}

	if _, err := ConnectionHTTP(workspace(t, authorizer{}, connection("api", aiv1alpha1.ToolConnectionHTTP, api.URL, "")), "api", nil).Open(ctx, TurnInfo{}); !errors.Is(err, ErrNotPermitted) {
		t.Fatalf("unauthorized open: %v", err)
	}
}
