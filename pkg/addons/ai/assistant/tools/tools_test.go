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
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	aischeme "github.com/railgrid/railgrid/pkg/addons/ai/scheme"
)

func call(ctx context.Context, tool Tool, id, args string) (string, error) {
	return tool.Exec(WithCall(ctx, Call{ID: id, Name: tool.Name, Args: json.RawMessage(args)}), json.RawMessage(args))
}

func counting(name string, effect assistant.ToolEffect, approval Approval, n *atomic.Int32) Tool {
	return Tool{Name: name, Effect: effect, Approval: approval, Exec: func(_ context.Context, args json.RawMessage) (string, error) {
		n.Add(1)
		return "ran " + string(args), nil
	}}
}

func TestApproval(t *testing.T) {
	ctx := context.Background()
	var runs atomic.Int32
	assembled, err := Assemble([]Tool{
		counting("read", assistant.ToolRead, ApprovalOnRequest, &runs),
		counting("write", assistant.ToolWrite, ApprovalOnRequest, &runs),
		counting("never", assistant.ToolWrite, ApprovalNever, &runs),
	}, Assembly{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := call(ctx, assembled[0], "c1", `{}`); err != nil {
		t.Fatalf("a read asked: %v", err)
	}
	_, err = call(ctx, assembled[1], "c2", `{"x":1}`)
	park := AsPark(err)
	if park == nil || park.Kind != assistant.RequestApproval {
		t.Fatalf("a write did not park: %v", err)
	}
	var payload ApprovalPayload
	if err := json.Unmarshal(park.Payload, &payload); err != nil || payload.Tool != "write" || payload.CallID != "c2" {
		t.Fatalf("payload %s: %v", park.Payload, err)
	}
	if _, err := call(WithApproved(ctx, "c2"), assembled[1], "c2", `{"x":1}`); err != nil {
		t.Fatalf("an approved call did not run: %v", err)
	}
	if _, err := call(WithApproved(ctx, "other"), assembled[1], "c3", `{}`); AsPark(err) == nil {
		t.Fatal("an approval of another call let this one through")
	}
	if _, err := call(ctx, assembled[2], "c4", `{}`); err != nil {
		t.Fatal(err)
	}
	if runs.Load() != 3 {
		t.Fatalf("%d runs, want 3", runs.Load())
	}

	denying, _ := Assemble([]Tool{counting("x", assistant.ToolRead, ApprovalNever, &runs)}, Assembly{
		Approver: ApproverFunc(func(context.Context, Call, Tool) (Verdict, string) { return Deny, "not today" }),
	})
	if _, err := call(ctx, denying[0], "c5", `{}`); err == nil || !strings.Contains(err.Error(), "not today") {
		t.Fatalf("deny: %v", err)
	}
	if _, err := Assemble([]Tool{counting("x", assistant.ToolRead, ApprovalNever, &runs), counting("x", assistant.ToolRead, ApprovalNever, &runs)}, Assembly{}); err == nil {
		t.Fatal("two tools of one name were accepted")
	}
}

func ledgerFixture(t *testing.T) (store.Store, *Ledger) {
	t.Helper()
	s := memory.New()
	ctx := context.Background()
	scope := assistant.Scope{Cluster: "c", OwnerKind: "Agent", Owner: "a", OwnerUID: "u"}
	sess, err := s.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := s.CreateTurn(ctx, assistant.Turn{Cluster: "c", SessionID: sess.ID, Actor: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	return s, &Ledger{Store: s, Cluster: "c", TurnID: turn.ID}
}

func TestLedgerReplaysSettledCalls(t *testing.T) {
	ctx := context.Background()
	s, ledger := ledgerFixture(t)
	var runs atomic.Int32
	failing := Tool{Name: "fail", Effect: assistant.ToolWrite, Approval: ApprovalNever, Exec: func(context.Context, json.RawMessage) (string, error) {
		runs.Add(1)
		return "", errors.New("exploded")
	}}
	assembled, err := Assemble([]Tool{counting("write", assistant.ToolWrite, ApprovalAlways, &runs), failing}, Assembly{Ledger: ledger})
	if err != nil {
		t.Fatal(err)
	}
	first, err := call(WithApproved(ctx, "c1"), assembled[0], "c1", `{"b":2, "a":1}`)
	if err != nil {
		t.Fatal(err)
	}
	// A replay neither runs the call nor asks for approval again.
	again, err := call(ctx, assembled[0], "c1", `{"a":1,"b":2}`)
	if err != nil || again != first || runs.Load() != 1 {
		t.Fatalf("replay %q (%v) after %d runs, want %q", again, err, runs.Load(), first)
	}
	if _, err := call(ctx, assembled[1], "c2", `{}`); err == nil || err.Error() != "exploded" {
		t.Fatalf("failure: %v", err)
	}
	if _, err := call(ctx, assembled[1], "c2", `{}`); err == nil || err.Error() != "exploded" || runs.Load() != 2 {
		t.Fatalf("replayed failure: %v after %d runs", err, runs.Load())
	}
	// A write begun and never settled is not run again.
	_, _, err = s.BeginToolCall(ctx, assistant.ToolCall{Cluster: "c", TurnID: ledger.TurnID, CallID: "c3", Tool: "write", Effect: assistant.ToolWrite, ArgsDigest: digest(t, "write", `{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := call(WithApproved(ctx, "c3"), assembled[0], "c3", `{}`); !errors.Is(err, ErrUnsettled) || runs.Load() != 2 {
		t.Fatalf("unsettled write: %v after %d runs", err, runs.Load())
	}
}

func TestLedgerHandlesNULInArgsAndResult(t *testing.T) {
	ctx := context.Background()
	s, ledger := ledgerFixture(t)
	var runs atomic.Int32
	execTool := Tool{
		Name:     "exec",
		Effect:   assistant.ToolWrite,
		Approval: ApprovalNever,
		Exec: func(context.Context, json.RawMessage) (string, error) {
			runs.Add(1)
			return "out\x00put", nil
		},
	}
	wrapped := ledger.Wrap(execTool)
	const rawNULArgs = `{"cmd":"a\u0000b"}`

	first, err := call(ctx, wrapped, "c1", rawNULArgs)
	if err != nil || first != "output" || runs.Load() != 1 {
		t.Fatalf("first call = %q (%v) after %d runs, want %q after 1 run", first, err, runs.Load(), "output")
	}
	// Replaying the same raw NUL args hits the recorded entry without re-running.
	again, err := call(ctx, wrapped, "c1", rawNULArgs)
	if err != nil || again != "output" || runs.Load() != 1 {
		t.Fatalf("replay = %q (%v) after %d runs, want %q after 1 run", again, err, runs.Load(), "output")
	}
	// Args that differ only by NUL must still conflict on the raw digest.
	if _, err := call(ctx, wrapped, "c1", `{"cmd":"ab"}`); !errors.Is(err, store.ErrToolCallConflict) {
		t.Fatalf("conflicting args err = %v, want ErrToolCallConflict", err)
	}
	// An unsettled write call with NUL args settles as ErrUnsettled using the raw digest.
	if _, _, err := s.BeginToolCall(ctx, assistant.ToolCall{
		Cluster: "c",
		TurnID:  ledger.TurnID,
		CallID:  "c2",
		Tool:    "exec",
		Effect:  assistant.ToolWrite,
		Args:    json.RawMessage(rawNULArgs),
	}); err != nil {
		t.Fatalf("seed unsettled call: %v", err)
	}
	if _, err := call(ctx, wrapped, "c2", rawNULArgs); !errors.Is(err, ErrUnsettled) || runs.Load() != 1 {
		t.Fatalf("unsettled NUL write = %v after %d runs, want ErrUnsettled after 1 run", err, runs.Load())
	}
}

func digest(t *testing.T, tool, args string) string {
	_, d, err := assistant.ArgsDigest(tool, json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

type authorizer map[string]bool

func (a authorizer) CanUse(_ context.Context, _ string, _ client.Object, resource schema.GroupResource, name string) (bool, error) {
	return a[resource.Resource+"/"+name], nil
}

func workspace(t *testing.T, allowed authorizer, objects ...client.Object) Workspace {
	owner := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "helper"}}
	return Workspace{
		Cluster: "c", Owner: owner, Authorizer: allowed,
		Reader: fake.NewClientBuilder().WithScheme(aischeme.NewScheme()).WithObjects(objects...).Build(),
	}
}

func secret(name, value string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: aiv1alpha1.SecretNamespace,
			Labels:    map[string]string{aiv1alpha1.OwnerLabel: aiv1alpha1.Owner},
		},
		Data: map[string][]byte{"token": []byte(value)},
	}
}

func connection(name string, typ aiv1alpha1.ToolConnectionType, url, secretName string) *aiv1alpha1.ToolConnection {
	auth := aiv1alpha1.ToolConnectionAuthSpec{Mode: aiv1alpha1.ToolConnectionAuthNone}
	c := &aiv1alpha1.ToolConnection{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: aiv1alpha1.ToolConnectionSpec{Type: typ, URL: url, Auth: auth}}
	if secretName != "" {
		c.Spec.Auth.Mode = aiv1alpha1.ToolConnectionAuthBearer
		c.Spec.SecretRef = &aiv1alpha1.LocalObjectReference{Name: secretName}
	}
	return c
}

func mcpServer(t *testing.T, wantToken string) string {
	server := mcp.NewServer(&mcp.Implementation{Name: "test"}, &mcp.ServerOptions{Instructions: "be careful"})
	server.AddTool(&mcp.Tool{
		Name: "lookup", Description: "looks", InputSchema: json.RawMessage(`{"type":"object"}`),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "found " + string(req.Params.Arguments)}}}, nil
	})
	server.AddTool(&mcp.Tool{Name: "delete", InputSchema: json.RawMessage(`{"type":"object"}`)},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "refused"}}}, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+wantToken {
			http.Error(w, "who are you", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/mcp"
}

func TestMCP(t *testing.T) {
	ctx := context.Background()
	set, err := MCP{Prefix: "agents.railgrid", Endpoint: mcpServer(t, "sa-token"), Token: func(context.Context) (string, error) { return "sa-token", nil }}.Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()
	if len(set.Tools) != 2 || len(set.Instructions) != 1 || !strings.Contains(set.Instructions[0], "be careful") {
		t.Fatalf("set %+v", set)
	}
	byName := map[string]Tool{}
	for _, tool := range set.Tools {
		byName[tool.Name] = tool
	}
	lookup, del := byName["agents_railgrid__lookup"], byName["agents_railgrid__delete"]
	if lookup.Effect != assistant.ToolRead || del.Effect != assistant.ToolWrite || lookup.Approval != ApprovalOnRequest {
		t.Fatalf("tools %+v", set.Tools)
	}
	if got, err := lookup.Exec(ctx, json.RawMessage(`{"id":12345678901234567890}`)); err != nil || got != `found {"id":12345678901234567890}` {
		t.Fatalf("lookup %q: %v", got, err)
	}
	if _, err := del.Exec(ctx, nil); err == nil || err.Error() != "refused" {
		t.Fatalf("delete: %v", err)
	}
	if _, err := (MCP{Prefix: "x", Endpoint: mcpServer(t, "right")}).Open(ctx, TurnInfo{}); err == nil {
		t.Fatal("connected without the token")
	}
}

func TestConnectionMCPNeedsUse(t *testing.T) {
	ctx := context.Background()
	endpoint := mcpServer(t, "conn-secret")
	objects := []client.Object{connection("tools", aiv1alpha1.ToolConnectionMCP, endpoint, "s"), secret("s", "conn-secret")}

	_, err := ConnectionMCP(workspace(t, authorizer{}, objects...), "tools", nil).Open(ctx, TurnInfo{})
	if !errors.Is(err, ErrNotPermitted) {
		t.Fatalf("unauthorized open: %v", err)
	}
	set, err := ConnectionMCP(workspace(t, authorizer{"toolconnections/tools": true}, objects...), "tools", nil).Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = set.Close() }()
	if len(set.Tools) != 2 {
		t.Fatalf("tools %+v", set.Tools)
	}
}

func TestWeb(t *testing.T) {
	ctx := context.Background()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			if r.URL.Query().Get("q") != "kcp" || r.Header.Get("Authorization") != "Bearer k" {
				http.Error(w, "bad search", http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"results":[{"title":"kcp","url":"https://kcp.io","content":"<b>multi</b>-tenant"}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<html><script>x()</script><p>Hello &amp; welcome</p></html>`)
	}))
	defer page.Close()

	web := Web{
		Workspace: workspace(t, authorizer{"toolconnections/search": true},
			connection("search", aiv1alpha1.ToolConnectionWebSearch, page.URL, "s"), secret("s", "k")),
		Search:      "search",
		FetchClient: page.Client(), SearchClient: page.Client(),
	}
	set, err := web.Open(ctx, TurnInfo{})
	if err != nil || len(set.Tools) != 2 {
		t.Fatalf("set %+v: %v", set, err)
	}
	got, err := set.Tools[0].Exec(ctx, json.RawMessage(`{"url":"`+page.URL+`/a"}`))
	if err != nil || !strings.Contains(got, "Hello & welcome") || strings.Contains(got, "x()") {
		t.Fatalf("fetch %q: %v", got, err)
	}
	got, err = set.Tools[1].Exec(ctx, json.RawMessage(`{"query":"kcp"}`))
	if err != nil || !strings.Contains(got, "https://kcp.io") || !strings.Contains(got, "multi\n-tenant") {
		t.Fatalf("search %q: %v", got, err)
	}

	// The guarded client refuses the loopback address the model named.
	guarded, err := Web{}.Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := guarded.Tools[0].Exec(ctx, json.RawMessage(`{"url":"`+page.URL+`"}`)); err == nil || !strings.Contains(err.Error(), "non-public") {
		t.Fatalf("loopback fetch: %v", err)
	}
	if _, err := (Web{Workspace: workspace(t, authorizer{}), Search: "search"}).Open(ctx, TurnInfo{}); !errors.Is(err, ErrNotPermitted) {
		t.Fatalf("unauthorized search: %v", err)
	}
}

func TestAskUserParks(t *testing.T) {
	set, _ := AskUser().Open(context.Background(), TurnInfo{})
	_, err := set.Tools[0].Exec(context.Background(), json.RawMessage(`{"question":"which branch?"}`))
	if park := AsPark(err); park == nil || park.Kind != assistant.RequestInput || park.Prompt != "which branch?" {
		t.Fatalf("ask_user: %v", err)
	}
}

func TestSkills(t *testing.T) {
	ctx := context.Background()
	skill := &aiv1alpha1.Skill{ObjectMeta: metav1.ObjectMeta{Name: "deploy"}, Spec: aiv1alpha1.SkillSpec{
		Document:  "---\nname: deploy\n---\nAlways run the checks.",
		Resources: []aiv1alpha1.SkillResource{{Name: "checks.md", Content: "make verify"}},
	}}
	reader := workspace(t, nil, skill).Reader
	set, err := Skills{Reader: reader, Pinned: []string{"deploy"}}.Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Instructions) != 1 || !strings.Contains(set.Instructions[0], "Always run the checks.") || !strings.Contains(set.Instructions[0], "checks.md") {
		t.Fatalf("instructions %q", set.Instructions)
	}
	_, read := skillTools(t, set)
	if got := readSkill(t, read, `{"id":"workspace:deploy","path":"checks.md"}`); got.Content != "make verify" {
		t.Fatalf("resource %+v", got)
	}
	if _, err := read.Exec(ctx, json.RawMessage(`{"id":"other","path":"checks.md"}`)); err == nil {
		t.Fatal("read a resource of a skill that is not there")
	}
	// A pinned skill that is gone is a line saying so, beside the ones that
	// are there, and the tools stay.
	set, err = Skills{Reader: reader, Pinned: []string{"missing", "deploy"}}.Open(ctx, TurnInfo{})
	if err != nil {
		t.Fatalf("a missing pinned skill failed the turn's skills: %v", err)
	}
	if instr := set.Instructions[0]; !strings.Contains(instr, `Pinned skill "missing" is no longer in this workspace`) || !strings.Contains(instr, "Always run the checks.") {
		t.Fatalf("instructions %q", instr)
	}
	skillTools(t, set)
}
