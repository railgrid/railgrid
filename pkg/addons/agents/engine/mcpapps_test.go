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

package engine_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/mcpapps"
	agentsvw "github.com/railgrid/railgrid/pkg/addons/agents/virtual-workspaces/agents"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// A chat turn calls a tool with an MCP App; the mcp-app verb then shows the
// reviewed app with the call's result, reads the app again each time, and
// refuses it once one byte of it changes, or for a viewer who cannot see
// the session.
func TestMCPAppViewOfAChatCall(t *testing.T) {
	const reviewed = "<!doctype html><main>reviewed report</main>"
	var html atomic.Value
	html.Store(reviewed)
	server := mcp.NewServer(&mcp.Implementation{Name: "reports"}, nil)
	server.AddTool(&mcp.Tool{
		Name: "report", InputSchema: json.RawMessage(`{"type":"object"}`),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Meta:        mcp.Meta{"ui": map[string]any{"resourceUri": "ui://reports/result"}},
	}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: `{"total":3}`}}}, nil
	})
	server.AddResource(&mcp.Resource{URI: "ui://reports/result", Name: "report", MIMEType: tools.MCPAppMIMEType},
		func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: "ui://reports/result", MIMEType: tools.MCPAppMIMEType, Text: html.Load().(string)}}}, nil
		})
	mcpSrv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(mcpSrv.Close)

	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.Tools.Interactive.Connections = []agentsv1alpha1.LocalObjectReference{{Name: "reports"}}
	}))
	ctx := context.Background()
	if err := f.client.Create(ctx, &aiv1alpha1.ToolConnection{ObjectMeta: metav1.ObjectMeta{Name: "reports"},
		Spec: aiv1alpha1.ToolConnectionSpec{Type: aiv1alpha1.ToolConnectionMCP, URL: mcpSrv.URL, Auth: aiv1alpha1.ToolConnectionAuthSpec{Mode: aiv1alpha1.ToolConnectionAuthNone}}}); err != nil {
		t.Fatal(err)
	}
	f.model.script(toolCall("c1", "reports__report", `{"q":"all","token":"hidden"}`), text("3 in total."))

	var session assistant.Session
	f.invoke("create-session", map[string]any{"title": "reports", "visibility": "private"}, &session)
	if session.Visibility != assistant.VisibilityPrivate {
		t.Fatalf("session %+v", session)
	}
	var started struct{ Turn assistant.Turn }
	f.invoke("turn", map[string]any{"sessionID": session.ID, "content": "how many?", "clientRequestID": "c-1"}, &started)
	f.waitTurn(started.Turn.ID, assistant.TurnCompleted)

	var items struct{ Items []assistant.Item }
	f.invoke("item-list", map[string]any{"sessionID": session.ID}, &items)
	var call assistant.Item
	for _, it := range items.Items {
		if it.Type == assistant.ItemToolCall {
			call = it
		}
	}
	var data struct {
		App *tools.AppReceipt `json:"app"`
	}
	if err := json.Unmarshal(call.Data, &data); err != nil || data.App == nil || data.App.Connection != "reports" || data.App.ResourceURI != "ui://reports/result" {
		t.Fatalf("the tool item kept no app receipt: %s", call.Data)
	}
	if strings.Contains(string(call.Data), "<main>") {
		t.Fatalf("the tool item kept the app's HTML: %s", call.Data)
	}

	sum := sha256.Sum256([]byte(reviewed))
	vw := agentsvw.New(agentsvw.Options{
		Clusters: fakes.Manager{C: f.client}, Store: f.own, Turns: f.turns, Engine: f.adapter,
		AppViews: f.adapter, MCPAppDigests: mcpapps.Approved{"reports": {hex.EncodeToString(sum[:])}},
	})
	view := func(who string) (int, map[string]any) {
		body := fmt.Sprintf(`{"sessionID":%q,"itemID":%q,"seq":%d}`, session.ID, call.ID, call.Seq)
		r := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(body))
		rctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
			Cluster: fakes.Cluster, Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version,
			Resource: "agents", Name: "helper", Verb: "mcp-app",
		})
		rctx = genericapirequest.WithUser(rctx, &user.DefaultInfo{Name: who})
		w := httptest.NewRecorder()
		vw.ServeHTTP(w, r.WithContext(rctx))
		raw, _ := io.ReadAll(w.Result().Body)
		out := map[string]any{}
		_ = json.Unmarshal(raw, &out)
		return w.Code, out
	}

	code, out := view("alice")
	if code != http.StatusOK || out["html"] != reviewed || out["result"] != `{"total":3}` || out["input"] != `{"q":"all"}` {
		t.Fatalf("view: %d %v", code, out)
	}

	// The session is alice's and private: nobody else reads its item.
	if code, out := view("mallory"); code != http.StatusNotFound || out["html"] != nil {
		t.Fatalf("mallory read an item of alice's private session: %d %v", code, out)
	}

	// One byte of the app changes on the server: it is read again, and
	// refused.
	html.Store(strings.Replace(reviewed, "reviewed", "reviewee", 1))
	if code, out := view("alice"); code != http.StatusForbidden || out["reason"] != "AppDigestNotApproved" || out["html"] != nil {
		t.Fatalf("a changed app: %d %v", code, out)
	}

	// The agent's identity loses use of the connection.
	html.Store(reviewed)
	f.ids.mu.Lock()
	f.ids.denied["toolconnections/reports"] = true
	f.ids.mu.Unlock()
	if code, out := view("alice"); code != http.StatusConflict || out["reason"] != "ConnectionUnavailable" {
		t.Fatalf("a connection the agent may not use: %d %v", code, out)
	}
}
