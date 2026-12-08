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

package addon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workspaces"
)

// reviews answers a SubjectAccessReview from a table of "<user> <verb>
// <resource>", and records what it was asked.
type reviews struct {
	allowed map[string]bool
	asked   []authorizationv1.SubjectAccessReviewSpec
}

func (r *reviews) TokenReview(context.Context, string, *authenticationv1.TokenReview) error {
	return errors.New("not used")
}

func (r *reviews) SubjectAccessReview(_ context.Context, _ string, review *authorizationv1.SubjectAccessReview) error {
	r.asked = append(r.asked, review.Spec)
	attrs := review.Spec.ResourceAttributes
	review.Status.Allowed = r.allowed[review.Spec.User+" "+attrs.Verb+" "+attrs.Resource]
	return nil
}

// engaged is every workspace, engaged, with a client that reaches nowhere.
type engaged struct{}

type workspace struct{ cluster.Cluster }

func (workspace) GetConfig() *rest.Config { return &rest.Config{Host: "https://kcp.invalid"} }

func (engaged) GetCluster(context.Context, multicluster.ClusterName) (cluster.Cluster, error) {
	return workspace{}, nil
}

// serve is the add-on's handler as the virtual workspace hands it a request:
// the Request it addresses and who the chain decided the caller is.
func serve(a Addon, rv *reviews, req virtualworkspace.Request, who user.Info) *httptest.Server {
	h := a.handler(workspaces.NewDynamic(engaged{}), virtualworkspace.NewReviewer(rv))
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := virtualworkspace.WithRequest(r.Context(), req)
		if who != nil {
			ctx = genericapirequest.WithUser(ctx, who)
		}
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
}

func connect(t *testing.T, url string) *mcp.ClientSession {
	t.Helper()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: url, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func text(result *mcp.CallToolResult) string {
	var parts []string
	for _, c := range result.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, t.Text)
		}
	}
	return strings.Join(parts, "\n")
}

var mcpRequest = virtualworkspace.Request{
	Cluster: "team1", Group: "example.dev", Version: "v1", Resource: install.MCPResource, KubeVerb: "create",
}

// A tool gets the call as a verb does, and asks kcp about its caller with
// Allowed: the answer is the caller's, in the call's workspace.
func TestToolsServeTheCallAndAskAboutTheCaller(t *testing.T) {
	var got Call
	a := Addon{
		Name: "widgets", Group: "example.dev", Version: "v1", CRDs: fstest.MapFS{},
		Tools: []Tool{{
			Name: "make_widget", Description: "Makes a widget.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"size": map[string]any{"type": "integer"}}},
			Handle: func(ctx context.Context, call Call, arguments json.RawMessage) (any, error) {
				got = call
				allowed, err := call.Allowed(ctx, authorizationv1.ResourceAttributes{Group: "example.dev", Resource: "widgets", Verb: "create"})
				if err != nil {
					return nil, err
				}
				if !allowed {
					return nil, errors.New("you may not create widgets")
				}
				var in struct{ Size int }
				if err := json.Unmarshal(arguments, &in); err != nil {
					return nil, err
				}
				return map[string]any{"size": in.Size, "by": call.Caller.GetName()}, nil
			},
		}},
	}
	if err := a.validate(); err != nil {
		t.Fatal(err)
	}
	rv := &reviews{allowed: map[string]bool{"alice create widgets": true}}
	alice := &user.DefaultInfo{Name: "alice", Groups: []string{"members"}}
	server := serve(a, rv, mcpRequest, alice)
	defer server.Close()
	session := connect(t, server.URL)

	var names []string
	for tool, err := range session.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, tool.Name)
	}
	if strings.Join(names, ",") != "make_widget" {
		t.Fatalf("tools %v, want make_widget", names)
	}
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "make_widget", Arguments: map[string]any{"size": 3}})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || text(result) != `{"by":"alice","size":3}` {
		t.Fatalf("make_widget answered %q (error %v)", text(result), result.IsError)
	}
	if got.Cluster != "team1" || got.Caller.GetName() != "alice" || got.Workspace == nil {
		t.Errorf("the tool was called with %+v, want alice's call in team1 with the add-on's client", got.Request)
	}
	if len(rv.asked) != 1 || rv.asked[0].User != "alice" || rv.asked[0].Groups[0] != "members" {
		t.Errorf("kcp was asked %+v, want about alice", rv.asked)
	}

	// Somebody kcp says may not: the tool's refusal, as a failed call.
	bob := serve(a, rv, mcpRequest, &user.DefaultInfo{Name: "bob"})
	defer bob.Close()
	result, err = connect(t, bob.URL).CallTool(t.Context(), &mcp.CallToolParams{Name: "make_widget", Arguments: map[string]any{"size": 1}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || text(result) != "you may not create widgets" {
		t.Errorf("bob's call answered %q (error %v), want the refusal", text(result), result.IsError)
	}
}

// Without tools there is no MCP endpoint, and nothing but the MCP endpoint is
// a workspace resource of the add-on.
func TestToolsAreTheOnlyWorkspaceResource(t *testing.T) {
	tool := Tool{Name: "noop", Handle: func(context.Context, Call, json.RawMessage) (any, error) { return "ok", nil }}
	for name, tc := range map[string]struct {
		tools []Tool
		req   virtualworkspace.Request
	}{
		"mcp with no tools": {req: mcpRequest},
		"another resource":  {tools: []Tool{tool}, req: virtualworkspace.Request{Cluster: "team1", Group: "example.dev", Version: "v1", Resource: "widgets"}},
		"another version":   {tools: []Tool{tool}, req: virtualworkspace.Request{Cluster: "team1", Group: "example.dev", Version: "v2", Resource: install.MCPResource}},
	} {
		a := Addon{Name: "widgets", Group: "example.dev", Version: "v1", Tools: tc.tools}
		server := serve(a, &reviews{}, tc.req, &user.DefaultInfo{Name: "alice"})
		resp, err := http.Post(server.URL, "application/json", strings.NewReader(`{}`))
		server.Close()
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", name, resp.StatusCode)
		}
	}
}

func TestToolsAreValidated(t *testing.T) {
	handle := func(context.Context, Call, json.RawMessage) (any, error) { return nil, nil }
	for name, tools := range map[string][]Tool{
		"no name":             {{Handle: handle}},
		"a name with a space": {{Name: "make widget", Handle: handle}},
		"no handler":          {{Name: "make_widget"}},
		"a schema of a string": {{Name: "make_widget", Handle: handle,
			InputSchema: map[string]any{"type": "string"}}},
		"two of one name": {{Name: "make_widget", Handle: handle}, {Name: "make_widget", Handle: handle}},
	} {
		a := Addon{Name: "widgets", Group: "example.dev", Version: "v1", CRDs: fstest.MapFS{}, Tools: tools}
		if err := a.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	a := Addon{Name: "widgets", Group: "example.dev", Version: "v1", CRDs: fstest.MapFS{}, Tools: []Tool{
		{Name: "make_widget", Handle: handle, InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "list.widgets-2", Handle: handle},
	}}
	if err := a.validate(); err != nil {
		t.Errorf("valid tools refused: %v", err)
	}
}

// A Call made by anything but the add-on's server cannot ask kcp.
func TestAllowedNeedsTheServer(t *testing.T) {
	if _, err := (Call{Caller: &user.DefaultInfo{Name: "alice"}}).Allowed(t.Context(), authorizationv1.ResourceAttributes{}); !errors.Is(err, ErrNoReviewer) {
		t.Errorf("got %v, want ErrNoReviewer", err)
	}
}
