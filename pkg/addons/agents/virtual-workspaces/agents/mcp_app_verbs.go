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

// An attended MCP App result view:
//
//	POST agents/{name}/mcp-app  {"sessionID", "itemID", "seq"}
//
// The one tool item of a session the caller can see, whose call kept an
// AppReceipt (tools/mcpapp.go), shown by the app its tool names. The app's
// HTML is read again from the MCP server now, as the agent, and handed out
// only when its exact SHA-256 is one the operator reviewed for that
// ToolConnection (mcpapps.Approved, the add-on's own configuration). With it
// go the call's result, re-hashed against the receipt, and its recorded
// arguments without credential-like keys, each with the SHA-256 of exactly
// the string sent, which the console checks again before it shows anything.
// Every refusal is its own reason.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/mcpapps"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// AppViews is what the mcp-app verb needs of the engine
// (engine.Adapter).
type AppViews interface {
	// ToolItem is the item at seq of a session viewer can see.
	ToolItem(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, sessionID string, seq int64) (assistant.Item, error)
	// ReadApp reads an app's HTML from a ToolConnection now, as the agent and viewer.
	ReadApp(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, actor, connection, resourceURI string) (tools.MCPApp, error)
}

// mcpAppRequest is the body of agents/{name}/mcp-app.
type mcpAppRequest struct {
	SessionID string `json:"sessionID"`
	ItemID    string `json:"itemID"`
	Seq       int64  `json:"seq"`
}

// mcpAppResponse is a view the operator reviewed, with what it shows.
type mcpAppResponse struct {
	Connection   string `json:"connection"`
	ResourceURI  string `json:"resourceUri"`
	MIMEType     string `json:"mimeType"`
	HTML         string `json:"html"`
	SHA256       string `json:"sha256"`
	Result       string `json:"result"`
	ResultDigest string `json:"resultDigest"`
	Input        string `json:"input,omitempty"`
	InputDigest  string `json:"inputDigest,omitempty"`
}

// toolItemData is what the verb reads of a tool item's data
// (assistant/engine toolData).
type toolItemData struct {
	Arguments string            `json:"arguments"`
	Error     bool              `json:"error"`
	App       *tools.AppReceipt `json:"app"`
}

func (s *Server) mcpApp(w http.ResponseWriter, r *http.Request, c *call) {
	var in mcpAppRequest
	if !decode(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.SessionID) == "" || strings.TrimSpace(in.ItemID) == "" || in.Seq < 1 {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "sessionID, itemID and seq are required")
		return
	}
	if s.opts.AppViews == nil {
		writeStatus(w, http.StatusNotImplemented, "NotImplemented", "this add-on runs without MCP App views")
		return
	}
	who, ok := virtualworkspace.CallerFrom(r.Context())
	if !ok || who.GetName() == "" {
		writeStatus(w, http.StatusForbidden, "Forbidden", "the caller is not known")
		return
	}
	var agent agentsv1alpha1.Agent
	if !read(r.Context(), w, c, &agent) {
		return
	}
	scope := assistant.Scope{Cluster: c.Cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	viewer := assistant.Viewer{User: who.GetName(), Groups: who.GetGroups()}
	item, err := s.opts.AppViews.ToolItem(r.Context(), scope, viewer, in.SessionID, in.Seq)
	switch {
	case errors.Is(err, assistantstore.ErrNotFound):
		writeStatus(w, http.StatusNotFound, "NotFound", "no such item in a session of agent "+agent.Name+" you can see")
		return
	case err != nil:
		writeStatus(w, http.StatusServiceUnavailable, "ServiceUnavailable", "the transcript could not be read; retry later")
		return
	}
	if item.ID != in.ItemID || item.Type != assistant.ItemToolCall {
		writeStatus(w, http.StatusNotFound, "NotFound", "no such item in a session of agent "+agent.Name+" you can see")
		return
	}
	var data toolItemData
	if item.Status != assistant.ItemCompleted || json.Unmarshal(item.Data, &data) != nil || data.Error || data.App == nil {
		writeStatus(w, http.StatusNotFound, "NoAppView", "this call has no app view: only a settled, successful call of a tool that names an MCP App has one")
		return
	}
	receipt := *data.App
	if !slices.Contains(agent.Spec.ToolConnections(), receipt.Connection) {
		writeStatus(w, http.StatusConflict, "ConnectionNotOnAgent", "agent "+agent.Name+" no longer names tool connection "+receipt.Connection)
		return
	}
	// Nothing is asked of the server for an app nobody reviewed.
	if !s.opts.MCPAppDigests.Reviewed(receipt.Connection) {
		writeStatus(w, http.StatusForbidden, "AppNotReviewed", "no app of tool connection "+receipt.Connection+" is reviewed for this add-on (the operator sets "+mcpapps.EnvApprovedDigests+")")
		return
	}
	result, ok := receiptResult(item.Content, receipt)
	if !ok {
		writeStatus(w, http.StatusConflict, "ResultChanged", "the call's result no longer matches its receipt; it is not shown")
		return
	}
	app, err := s.opts.AppViews.ReadApp(r.Context(), c.Cluster, &agent, who.GetName(), receipt.Connection, receipt.ResourceURI)
	switch {
	case errors.Is(err, tools.ErrMCPAppConnection):
		writeStatus(w, http.StatusConflict, "ConnectionUnavailable", "agent "+agent.Name+" may not use tool connection "+receipt.Connection+" now, or it is gone")
		return
	case errors.Is(err, tools.ErrMCPAppNotAdvertised):
		writeStatus(w, http.StatusConflict, "AppNotAdvertised", "no tool of "+receipt.Connection+" names this app now")
		return
	case errors.Is(err, tools.ErrMCPAppInvalid):
		writeStatus(w, http.StatusBadGateway, "AppInvalid", "the server's answer is not a supported MCP App resource")
		return
	case err != nil:
		writeStatus(w, http.StatusBadGateway, "AppUnavailable", "the app could not be read from "+receipt.Connection+"; retry later")
		return
	}
	if app.ResourceURI != receipt.ResourceURI || !s.opts.MCPAppDigests.Approves(receipt.Connection, app.SHA256) {
		writeStatus(w, http.StatusForbidden, "AppDigestNotApproved", "the app "+receipt.Connection+" serves now is not one the operator reviewed; it is not shown")
		return
	}
	out := mcpAppResponse{
		Connection: receipt.Connection, ResourceURI: app.ResourceURI, MIMEType: app.MIMEType, HTML: app.HTML, SHA256: app.SHA256,
		Result: result, ResultDigest: receipt.ResultSHA256,
	}
	if input := mcpapps.ViewInput(data.Arguments); input != "" {
		out.Input, out.InputDigest = input, sha256Hex(input)
	}
	writeJSON(w, http.StatusOK, out)
}

// receiptResult is the result text the receipt names, the head of the
// item's content (citation guidance may follow it): only when it is as
// long as the receipt says, hashes to it, and is bounded UTF-8.
func receiptResult(content string, receipt tools.AppReceipt) (string, bool) {
	if receipt.ResultSize < 0 || receipt.ResultSize > len(content) || receipt.ResultSize > mcpapps.MaxResultBytes {
		return "", false
	}
	result := content[:receipt.ResultSize]
	if !utf8.ValidString(result) || sha256Hex(result) != receipt.ResultSHA256 {
		return "", false
	}
	return result, true
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
