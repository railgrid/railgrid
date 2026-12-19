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
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	"github.com/railgrid/railgrid/pkg/addons/sdk/install"
	"github.com/railgrid/railgrid/pkg/addons/sdk/mcpsources"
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

func TestToolAnnotationsSourcesInstructionsAndSkills(t *testing.T) {
	srcObj := mcpsources.Get(mcpsources.Object{
		Group:    "example.dev",
		Version:  "v1",
		Resource: "widgets",
		Name:     "w-1",
		UID:      "uid-w-1",
	})
	a := Addon{
		Name:            "widgets",
		Group:           "example.dev",
		Version:         "v1",
		CRDs:            fstest.MapFS{},
		MCPInstructions: "Use read_widget before edit_widget.",
		Skills: fstest.MapFS{
			"widget-guide/SKILL.md":            {Data: []byte("---\nname: widget-guide\ndescription: How to craft widgets.\n---\nRead the layout reference first.\n")},
			"widget-guide/reference/layout.md": {Data: []byte("# Layout\nKeep widgets crisp.\n")},
		},
		Tools: []Tool{
			{
				Name:        "read_widget",
				Title:       "Read Widget",
				Description: "Reads a widget.",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
				Handle: func(context.Context, Call, json.RawMessage) (any, error) {
					return ToolResult{
						Value:   map[string]any{"name": "w-1"},
						Sources: []mcpsources.Reference{srcObj},
						Meta:    map[string]any{"custom": "kept"},
					}, nil
				},
			},
		},
	}
	if err := a.validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	server := serve(a, &reviews{}, mcpRequest, &user.DefaultInfo{Name: "alice"})
	defer server.Close()
	session := connect(t, server.URL)

	if init := session.InitializeResult(); init == nil || init.Instructions != a.MCPInstructions {
		t.Fatalf("Instructions = %v, want %q", init, a.MCPInstructions)
	}

	var listed []*mcp.Tool
	for tool, err := range session.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		listed = append(listed, tool)
	}
	if len(listed) != 1 || listed[0].Title != "Read Widget" || listed[0].Annotations == nil || !listed[0].Annotations.ReadOnlyHint {
		t.Fatalf("unexpected listed tool: %+v", listed)
	}

	res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "read_widget"})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || text(res) != `{"name":"w-1"}` {
		t.Fatalf("read_widget = %q (err=%v)", text(res), res.IsError)
	}
	if got := res.Meta["custom"]; got != "kept" {
		t.Errorf("Meta[custom] = %v, want kept", got)
	}
	sources, err := mcpsources.FromMeta(res.Meta)
	if err != nil || len(sources) != 1 || sources[0].Object.UID != "uid-w-1" {
		t.Fatalf("FromMeta = %+v, err=%v", sources, err)
	}

	var uris []string
	for r, err := range session.Resources(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		uris = append(uris, r.URI)
	}
	wantURIs := "railgrid+skill://widgets/widget-guide/SKILL.md,railgrid+skill://widgets/widget-guide/reference/layout.md"
	if strings.Join(uris, ",") != wantURIs {
		t.Fatalf("resources = %v, want %s", uris, wantURIs)
	}
	gotSkill, err := session.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "railgrid+skill://widgets/widget-guide/reference/layout.md"})
	if err != nil || len(gotSkill.Contents) != 1 || !strings.Contains(gotSkill.Contents[0].Text, "Keep widgets crisp") {
		t.Fatalf("ReadResource = %+v, err=%v", gotSkill, err)
	}
}

func TestSkillsValidationRejectsBadPackages(t *testing.T) {
	for name, fsys := range map[string]fstest.MapFS{
		"missing SKILL.md": {
			"broken/reference/a.md": {Data: []byte("hi")},
		},
		"authority frontmatter": {
			"bad/SKILL.md": {Data: []byte("---\nname: bad\ndescription: bad\nagent: root\n---\nhi\n")},
		},
		"oversized SKILL.md": {
			"big/SKILL.md": {Data: append([]byte("---\nname: big\ndescription: big\n---\n"), make([]byte, maxSkillMDBytes+1)...)},
		},
		"percent path": {
			"ok/SKILL.md":           {Data: []byte("---\nname: ok\ndescription: ok\n---\nhi\n")},
			"ok/reference/100%a.md": {Data: []byte("bad")},
		},
		"duplicate yaml key": {
			"dup/SKILL.md": {Data: []byte("---\nname: dup\nname: dup2\ndescription: d\n---\nhi\n")},
		},
		"multiline description": {
			"multi/SKILL.md": {Data: []byte("---\nname: multi\ndescription: \"line1\\nline2\"\n---\nhi\n")},
		},
		"slash in name": {
			"slash/SKILL.md": {Data: []byte("---\nname: bad/name\ndescription: ok\n---\nhi\n")},
		},
		"non-standalone delimiter": {
			"badfm/SKILL.md": {Data: []byte("---\nname: badfm\ndescription: ok\n---foo\n---\nhi\n")},
		},
	} {
		a := Addon{Name: "widgets", Group: "example.dev", Version: "v1", CRDs: fstest.MapFS{}, Skills: fsys}
		if err := a.validate(); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
}

func TestSkillsOnlyAddonGenerateExportsMCP(t *testing.T) {
	a := Addon{
		Name:    "guides",
		Group:   "guides.example.dev",
		Version: "v1",
		CRDs:    fstest.MapFS{},
		Skills: fstest.MapFS{
			"hello/SKILL.md": {Data: []byte("---\nname: hello\ndescription: Say hello cleanly.\n---\n# Hello\n")},
		},
	}
	files, err := a.Generate()
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if _, err := fs.ReadFile(files, "apiresourceschema-mcp.guides.example.dev.yaml"); err != nil {
		t.Fatalf("expected MCP APIResourceSchema for skills-only addon: %v", err)
	}
}

// Every kind of the add-on gets a list and a get tool beside the add-on's
// own, and a tool the add-on names like one of them is the add-on's.
func TestKindsGetReadTools(t *testing.T) {
	a := Addon{
		Name: "widgets", Group: "example.dev", Version: "v1",
		CRDs: fstest.MapFS{"example.dev_widgets.yaml": {Data: []byte(widgetCRD)}},
		Tools: []Tool{{
			Name: "get_widget", Description: "The add-on's own.",
			Handle: func(context.Context, Call, json.RawMessage) (any, error) { return "mine", nil },
		}},
	}
	if err := a.validate(); err != nil {
		t.Fatal(err)
	}
	if mcp, err := a.servesMCP(); err != nil || !mcp {
		t.Fatalf("servesMCP = %v, %v", mcp, err)
	}
	// Nobody is allowed anything: the read tool refuses, and says so.
	rv := &reviews{allowed: map[string]bool{}}
	server := serve(a, rv, mcpRequest, &user.DefaultInfo{Name: "alice"})
	defer server.Close()
	session := connect(t, server.URL)
	var names []string
	for tool, err := range session.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, tool.Name)
	}
	if strings.Join(names, ",") != "get_widget,list_widgets" {
		t.Fatalf("tools %v, want get_widget,list_widgets", names)
	}
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_widget", Arguments: map[string]any{"name": "w"}})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError || text(result) != "mine" {
		t.Errorf("get_widget answered %q (error %v), want the add-on's own", text(result), result.IsError)
	}
	result, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_widgets", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(text(result), "you may not list widgets of example.dev") {
		t.Errorf("list_widgets answered %q (error %v), want the refusal", text(result), result.IsError)
	}
	if len(rv.asked) != 1 || rv.asked[0].User != "alice" || rv.asked[0].ResourceAttributes.Verb != "list" || rv.asked[0].ResourceAttributes.Resource != "widgets" {
		t.Errorf("kcp was asked %+v, want whether alice may list widgets", rv.asked)
	}

	// What init installs has the MCP endpoint, tools of its own or not.
	files, err := Addon{Name: "widgets", Group: "example.dev", Version: "v1", CRDs: a.CRDs}.Generate()
	if err != nil {
		t.Fatal(err)
	}
	export, err := install.LoadAPIExport(files)
	if err != nil {
		t.Fatal(err)
	}
	resources, _, _ := unstructured.NestedSlice(export.Object, "spec", "resources")
	exported := false
	for _, raw := range resources {
		if raw.(map[string]any)["name"] == install.MCPResource {
			exported = true
		}
	}
	if !exported {
		t.Error("an add-on with a kind and no tools of its own exports no mcp resource")
	}
}

// A tool's images follow its text, as MCP image content.
func TestToolResultImages(t *testing.T) {
	got, err := toolResult(ToolResult{Value: map[string]string{"slide": "s1"}, Images: []ToolImage{{MediaType: "image/png", Data: []byte("PNG")}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Content) != 2 {
		t.Fatalf("content %+v", got.Content)
	}
	text, isText := got.Content[0].(*mcp.TextContent)
	image, isImage := got.Content[1].(*mcp.ImageContent)
	if !isText || !isImage || text.Text != `{"slide":"s1"}` || image.MIMEType != "image/png" || string(image.Data) != "PNG" {
		t.Fatalf("content %+v", got.Content)
	}
	// Without images a result is its text, as before; a pointer is the same.
	for _, result := range []any{"plain", ToolResult{Value: "plain"}, &ToolResult{Value: "plain"}} {
		got, err := toolResult(result, nil)
		if err != nil || len(got.Content) != 1 || got.Content[0].(*mcp.TextContent).Text != "plain" {
			t.Fatalf("%T: %+v, %v", result, got, err)
		}
	}
}
