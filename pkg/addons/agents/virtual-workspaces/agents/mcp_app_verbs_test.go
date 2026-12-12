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

package agents

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/mcpapps"
	"github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

const (
	appHTML   = "<!doctype html><main>reviewed</main>"
	appURI    = "ui://reports/result"
	appResult = `{"total":3}`
)

func hexSum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// appViews is one session alice can see, with its items by sequence, and an
// MCP server that answers app, or err.
type appViews struct {
	items map[int64]assistant.Item
	app   tools.MCPApp
	err   error
	reads int
}

func (v *appViews) ToolItem(_ context.Context, scope assistant.Scope, viewer assistant.Viewer, sessionID string, seq int64) (assistant.Item, error) {
	if scope.Owner != "helper" || viewer.User != "alice" || sessionID != "s1" {
		return assistant.Item{}, assistantstore.ErrNotFound
	}
	item, ok := v.items[seq]
	if !ok {
		return assistant.Item{}, assistantstore.ErrNotFound
	}
	return item, nil
}

func (v *appViews) ReadApp(_ context.Context, _ string, _ *agentsv1alpha1.Agent, _, connection, uri string) (tools.MCPApp, error) {
	v.reads++
	if v.err != nil {
		return tools.MCPApp{}, v.err
	}
	return v.app, nil
}

func toolItem(id string, data map[string]any, content string, status assistant.ItemStatus) assistant.Item {
	raw, _ := json.Marshal(data)
	return assistant.Item{ID: id, Type: assistant.ItemToolCall, Status: status, Content: content, Data: raw}
}

func appReceiptData(result string) map[string]any {
	return map[string]any{
		"callID": "c1", "name": "reports__report",
		"arguments": `{"query":"q","apiKey":"must-not-enter-frame","nested":{"token":"hidden","n":2}}`,
		"app":       tools.AppReceipt{Connection: "reports", ResourceURI: appURI, ResultSize: len(result), ResultSHA256: hexSum(result)},
	}
}

func appAgent(connections ...string) *agentsv1alpha1.Agent {
	a := agent()
	for _, c := range connections {
		a.Spec.Tools.Interactive.Connections = append(a.Spec.Tools.Interactive.Connections, agentsv1alpha1.LocalObjectReference{Name: c})
	}
	return a
}

func appFixture(views *appViews, approved mcpapps.Approved, a *agentsv1alpha1.Agent) fixture {
	c := fakes.Client(a)
	turns := assistantmemory.New()
	return fixture{server: New(Options{
		Clusters: fakes.Manager{C: c}, Store: memory.New(), Turns: turns,
		AppViews: views, MCPAppDigests: approved,
	}), client: c, turns: turns}
}

func defaultViews() *appViews {
	content := appResult + "\n\nWorkspace objects this call read:\n- x"
	return &appViews{
		items: map[int64]assistant.Item{
			7: toolItem("t-turn-c1", appReceiptData(appResult), content, assistant.ItemCompleted),
			8: toolItem("t-turn-c2", map[string]any{"callID": "c2", "name": "reports__plain"}, "ok", assistant.ItemCompleted),
			9: toolItem("t-turn-c3", appReceiptData(appResult), "error: boom", assistant.ItemFailed),
			10: func() assistant.Item {
				it := toolItem("t-turn-c4", appReceiptData(appResult), "", assistant.ItemInProgress)
				return it
			}(),
			11: toolItem("t-turn-c5", appReceiptData(appResult), `{"total":4}`, assistant.ItemCompleted),
		},
		app: tools.MCPApp{ResourceURI: appURI, MIMEType: tools.MCPAppMIMEType, HTML: appHTML, SHA256: hexSum(appHTML)},
	}
}

func appBody(item string, seq int64) string {
	return fmt.Sprintf(`{"sessionID":"s1","itemID":%q,"seq":%d}`, item, seq)
}

func TestMCPAppViewServesTheReviewedApp(t *testing.T) {
	views := defaultViews()
	f := appFixture(views, mcpapps.Approved{"reports": {hexSum(appHTML)}}, appAgent("reports"))
	w := f.call(t, http.MethodPost, "agents", "helper", "mcp-app", "", appBody("t-turn-c1", 7))
	if w.Code != http.StatusOK {
		t.Fatalf("view: %d %s", w.Code, w.Body)
	}
	var out mcpAppResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.HTML != appHTML || out.SHA256 != hexSum(appHTML) || out.Connection != "reports" || out.ResourceURI != appURI || out.MIMEType != tools.MCPAppMIMEType {
		t.Fatalf("app %+v", out)
	}
	// The result is the receipt's, without the guidance that followed it.
	if out.Result != appResult || out.ResultDigest != hexSum(appResult) {
		t.Fatalf("result %q %s", out.Result, out.ResultDigest)
	}
	if out.Input != `{"nested":{"n":2},"query":"q"}` || out.InputDigest != hexSum(out.Input) {
		t.Fatalf("input %q %s", out.Input, out.InputDigest)
	}
	for _, leaked := range []string{"apiKey", "must-not-enter-frame", "token", "hidden"} {
		if strings.Contains(w.Body.String(), leaked) {
			t.Fatalf("%q was handed to the app: %s", leaked, w.Body)
		}
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control %q", w.Header().Get("Cache-Control"))
	}
}

func TestMCPAppViewRefusals(t *testing.T) {
	approved := mcpapps.Approved{"reports": {hexSum(appHTML)}}
	for _, tc := range []struct {
		name     string
		views    func() *appViews
		approved mcpapps.Approved
		agent    *agentsv1alpha1.Agent
		who      string
		body     string
		code     int
		reason   string
		// read is whether the MCP server may be asked at all.
		read bool
	}{
		{name: "missing fields", body: `{"sessionID":"s1"}`, code: http.StatusBadRequest, reason: "BadRequest"},
		{name: "unknown field", body: `{"sessionID":"s1","itemID":"t-turn-c1","seq":7,"html":"x"}`, code: http.StatusBadRequest, reason: "BadRequest"},
		{name: "session the caller cannot see", who: "mallory", body: appBody("t-turn-c1", 7), code: http.StatusNotFound, reason: "NotFound"},
		{name: "no such item", body: appBody("t-turn-c1", 99), code: http.StatusNotFound, reason: "NotFound"},
		{name: "item id of another sequence", body: appBody("t-turn-c2", 7), code: http.StatusNotFound, reason: "NotFound"},
		{name: "tool without an app", body: appBody("t-turn-c2", 8), code: http.StatusNotFound, reason: "NoAppView"},
		{name: "failed call", body: appBody("t-turn-c3", 9), code: http.StatusNotFound, reason: "NoAppView"},
		{name: "call still running", body: appBody("t-turn-c4", 10), code: http.StatusNotFound, reason: "NoAppView"},
		{name: "connection no longer on the agent", agent: appAgent("other"), body: appBody("t-turn-c1", 7), code: http.StatusConflict, reason: "ConnectionNotOnAgent"},
		{name: "unreviewed connection is not framed", approved: mcpapps.Approved{}, body: appBody("t-turn-c1", 7), code: http.StatusForbidden, reason: "AppNotReviewed"},
		{name: "another connection reviewed", approved: mcpapps.Approved{"other": {hexSum(appHTML)}}, body: appBody("t-turn-c1", 7), code: http.StatusForbidden, reason: "AppNotReviewed"},
		{name: "result no longer matches its receipt", body: appBody("t-turn-c5", 11), code: http.StatusConflict, reason: "ResultChanged"},
		{name: "connection not usable now", views: func() *appViews { v := defaultViews(); v.err = tools.ErrMCPAppConnection; return v }, body: appBody("t-turn-c1", 7), code: http.StatusConflict, reason: "ConnectionUnavailable", read: true},
		{name: "app not advertised now", views: func() *appViews { v := defaultViews(); v.err = tools.ErrMCPAppNotAdvertised; return v }, body: appBody("t-turn-c1", 7), code: http.StatusConflict, reason: "AppNotAdvertised", read: true},
		{name: "invalid resource", views: func() *appViews { v := defaultViews(); v.err = tools.ErrMCPAppInvalid; return v }, body: appBody("t-turn-c1", 7), code: http.StatusBadGateway, reason: "AppInvalid", read: true},
		{name: "server unavailable", views: func() *appViews { v := defaultViews(); v.err = tools.ErrMCPAppUnavailable; return v }, body: appBody("t-turn-c1", 7), code: http.StatusBadGateway, reason: "AppUnavailable", read: true},
		{name: "one byte changed", views: func() *appViews {
			v := defaultViews()
			changed := strings.Replace(appHTML, "reviewed", "reviewee", 1)
			v.app = tools.MCPApp{ResourceURI: appURI, MIMEType: tools.MCPAppMIMEType, HTML: changed, SHA256: hexSum(changed)}
			return v
		}, body: appBody("t-turn-c1", 7), code: http.StatusForbidden, reason: "AppDigestNotApproved", read: true},
		{name: "digest reviewed for another connection only", approved: mcpapps.Approved{"reports": {strings.Repeat("a", 64)}, "other": {hexSum(appHTML)}},
			body: appBody("t-turn-c1", 7), code: http.StatusForbidden, reason: "AppDigestNotApproved", read: true},
		{name: "another resource answered", views: func() *appViews {
			v := defaultViews()
			v.app.ResourceURI = "ui://reports/other"
			return v
		}, body: appBody("t-turn-c1", 7), code: http.StatusForbidden, reason: "AppDigestNotApproved", read: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			views := defaultViews()
			if tc.views != nil {
				views = tc.views()
			}
			allowed := approved
			if tc.approved != nil {
				allowed = tc.approved
			}
			a := tc.agent
			if a == nil {
				a = appAgent("reports")
			}
			who := tc.who
			if who == "" {
				who = "alice"
			}
			f := appFixture(views, allowed, a)
			w := f.as(t, who, http.MethodPost, "agents", "helper", "mcp-app", "", "", bytes.NewBufferString(tc.body), "application/json")
			var got status
			_ = json.Unmarshal(w.Body.Bytes(), &got)
			if w.Code != tc.code || got.Reason != tc.reason {
				t.Fatalf("%d %s, want %d %s", w.Code, w.Body, tc.code, tc.reason)
			}
			if strings.Contains(w.Body.String(), "<main>") {
				t.Fatalf("a refusal carried HTML: %s", w.Body)
			}
			if !tc.read && views.reads != 0 {
				t.Fatalf("the MCP server was asked %d times before the refusal", views.reads)
			}
		})
	}

	// Without the engine's views the verb is not served.
	f := newFixture(appAgent("reports"))
	if w := f.call(t, http.MethodPost, "agents", "helper", "mcp-app", "", appBody("t-turn-c1", 7)); w.Code != http.StatusNotImplemented {
		t.Fatalf("without AppViews: %d %s", w.Code, w.Body)
	}
	// It is a POST.
	g := appFixture(defaultViews(), approved, appAgent("reports"))
	if w := g.call(t, http.MethodGet, "agents", "helper", "mcp-app", "", ""); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", w.Code)
	}
}

func TestReceiptResultBounds(t *testing.T) {
	big := strings.Repeat("a", mcpapps.MaxResultBytes+1)
	for name, tc := range map[string]struct {
		content string
		receipt tools.AppReceipt
	}{
		"longer than the content": {content: "ab", receipt: tools.AppReceipt{ResultSize: 3, ResultSHA256: hexSum("abc")}},
		"negative":                {content: "ab", receipt: tools.AppReceipt{ResultSize: -1}},
		"over the bound":          {content: big, receipt: tools.AppReceipt{ResultSize: len(big), ResultSHA256: hexSum(big)}},
		"not UTF-8":               {content: "\xff", receipt: tools.AppReceipt{ResultSize: 1, ResultSHA256: hexSum("\xff")}},
		"cut inside a rune":       {content: "é", receipt: tools.AppReceipt{ResultSize: 1, ResultSHA256: hexSum("é"[:1])}},
	} {
		if _, ok := receiptResult(tc.content, tc.receipt); ok {
			t.Errorf("%s: accepted", name)
		}
	}
}
