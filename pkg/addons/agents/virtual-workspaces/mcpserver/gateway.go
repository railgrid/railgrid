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

package mcpserver

// A harness reaches its workspace's tools here.
//
// Every harness turn of an Agent that reaches into its workspace is given
// this mcp resource as an MCP server, its URL naming the turn and asking for
// the workspace's tools (?tools=workspace&turn=<id>, engine
// harness_workspace.go), with a token of the Agent's own ServiceAccount. kcp
// authenticates and authorizes the request like any other; here the caller is
// mapped back to its Agent and the turn checked to be that Agent's and still
// running, as self-configuration does (selfconfig.go). Such a request is
// served the workspace's tools and nothing else of this resource: the tools
// of the add-ons bound in the workspace and its skills, the ones a model
// turn of the same Agent is given, called as the Agent.
//
// Approval is decided here, by the Agent's posture (spec.autonomy, the
// grant's requireApproval), so the harness is told every tool is pre-approved
// and a harness that cannot ask before an MCP tool call, or runs with nobody
// to ask, has the same tools as one that can. A call the posture holds for a
// person runs only when a person approved exactly that call in the turn;
// otherwise it is refused, saying so.
//
// What a turn reaches is opened once and kept for a short while (gateways):
// a harness asks for the tools and then calls them in separate requests, any
// of which may land on any replica, and opening connects to every bound
// add-on.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/klog/v2"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// WorkspaceTools opens what a harness turn reaches of its workspace
// (engine.Adapter.HarnessWorkspaceTools).
type WorkspaceTools interface {
	HarnessWorkspaceTools(ctx context.Context, scope assistant.Scope, turn assistant.Turn) (tools.Set, tools.Approver, error)
}

type projectToolRecorder interface {
	RecordHarnessProjectToolCall(ctx context.Context, scope assistant.Scope, turn assistant.Turn, toolName string, args json.RawMessage, result string)
}

type prToolRecorder interface {
	RecordHarnessPRToolCall(ctx context.Context, scope assistant.Scope, turn assistant.Turn, toolName string, args json.RawMessage, result string)
}

const (
	// gatewayTTL is how long what a turn reaches is served before it is
	// opened again. The add-ons are called with a token of the Agent minted
	// when it was opened, which is good for five minutes at least
	// (workloadidentity.TokenTTL), so this stays under that. It is also how
	// soon a change of the Agent's posture, or of the workspace's add-ons,
	// holds for a running turn.
	gatewayTTL = 3 * time.Minute
	// gatewayOpenTimeout bounds opening: finding the add-ons and connecting
	// to each.
	gatewayOpenTimeout = 60 * time.Second
)

// isGatewayRequest reports a request for the workspace's tools.
func isGatewayRequest(r *http.Request) bool {
	return r.URL.Query().Get(engine.HarnessToolsParam) == engine.HarnessToolsWorkspace
}

// GatewayCache holds per-replica opened workspace tool sets for harness turns
// and allows session visibility promotions to evict stale entries immediately.
type GatewayCache struct {
	kept *gateways
}

// NewGatewayCache returns a new GatewayCache.
func NewGatewayCache() *GatewayCache {
	return &GatewayCache{kept: newGateways()}
}

// InvalidateSession retires any cached workspace tool set belonging to
// sessionID in cluster.
func (c *GatewayCache) InvalidateSession(cluster, sessionID string) {
	if c == nil || c.kept == nil || cluster == "" || sessionID == "" {
		return
	}
	c.kept.invalidateSession(cluster, sessionID)
}

// opened is what one turn reaches, shared by the requests of that turn.
type opened struct {
	// ready is closed once set, approver and err are final.
	ready      chan struct{}
	set        tools.Set
	approver   tools.Approver
	err        error
	at         time.Time
	sessionID  string
	visibility assistant.Visibility
	// refs counts the requests being served from it; retired says no new
	// one will be. It is closed when retired and unreferenced.
	refs    int
	retired bool
}

// gateways keeps what each turn reaches, per replica. Nothing is kept past
// its ttl: each opening sets a timer that sweeps when it is old, so what a
// turn reached is closed when the turn's harness has gone quiet, with no
// further request needed to notice.
type gateways struct {
	mu      sync.Mutex
	entries map[string]*opened
	ttl     time.Duration
	now     func() time.Time
	// after runs f once d has passed.
	after func(d time.Duration, f func())
}

func newGateways() *gateways {
	return &gateways{
		entries: map[string]*opened{}, ttl: gatewayTTL, now: time.Now,
		after: func(d time.Duration, f func()) { time.AfterFunc(d, f) },
	}
}

// sweep closes what is old and nobody is served from.
func (g *gateways) sweep() {
	g.mu.Lock()
	closing := g.sweepLocked()
	g.mu.Unlock()
	closeAll(context.Background(), closing)
}

// expired reports an entry that is opened and older than the ttl.
func (g *gateways) expired(e *opened) bool {
	return !e.at.IsZero() && g.now().Sub(e.at) >= g.ttl
}

// retireIfPromoted retires key when its cached entry was opened for a private
// session that has since been promoted to shared.
func (g *gateways) retireIfPromoted(key string, live assistant.Visibility) {
	if live != assistant.VisibilityShared {
		return
	}
	g.mu.Lock()
	var closing []*opened
	if e := g.entries[key]; e != nil && e.visibility != assistant.VisibilityShared {
		delete(g.entries, key)
		e.retired = true
		if e.refs == 0 {
			closing = append(closing, e)
		}
	}
	g.mu.Unlock()
	closeAll(context.Background(), closing)
}

// invalidateSession retires all cached entries for sessionID in cluster.
func (g *gateways) invalidateSession(cluster, sessionID string) {
	prefix := cluster + "\x00"
	g.mu.Lock()
	var closing []*opened
	for key, e := range g.entries {
		if !strings.HasPrefix(key, prefix) || e.sessionID != sessionID {
			continue
		}
		delete(g.entries, key)
		e.retired = true
		if e.refs == 0 {
			closing = append(closing, e)
		}
	}
	g.mu.Unlock()
	closeAll(context.Background(), closing)
}

// acquire is what key reaches, opening it when there is none or it is old.
// The caller releases it when its request is served.
func (g *gateways) acquire(ctx context.Context, key, sessionID string, visibility assistant.Visibility, open func(context.Context) (tools.Set, tools.Approver, error)) (*opened, func(), error) {
	g.mu.Lock()
	closing := g.sweepLocked()
	e := g.entries[key]
	opener := e == nil
	if opener {
		e = &opened{ready: make(chan struct{}), sessionID: sessionID, visibility: visibility}
		g.entries[key] = e
	}
	e.refs++
	g.mu.Unlock()
	closeAll(ctx, closing)

	release := func() {
		g.mu.Lock()
		e.refs--
		done := e.retired && e.refs == 0
		g.mu.Unlock()
		if done {
			closeAll(ctx, []*opened{e})
		}
	}
	if opener {
		// Not the request's context: the others waiting on this entry are
		// served by it too, and the connections outlive this request.
		openCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gatewayOpenTimeout)
		set, approver, err := open(openCtx)
		cancel()
		g.mu.Lock()
		e.set, e.approver, e.err, e.at = set, approver, err, g.now()
		if err != nil {
			// A failure is not kept: the next request tries again.
			e.retired = true
			if g.entries[key] == e {
				delete(g.entries, key)
			}
		}
		g.mu.Unlock()
		close(e.ready)
		if err == nil {
			g.after(g.ttl, g.sweep)
		}
	}
	select {
	case <-e.ready:
	case <-ctx.Done():
		release()
		return nil, nil, ctx.Err()
	}
	if e.err != nil {
		release()
		return nil, nil, e.err
	}
	return e, release, nil
}

// sweepLocked retires every expired entry and returns the ones nobody is
// served from, for the caller to close once it has let go of the lock.
func (g *gateways) sweepLocked() []*opened {
	var closing []*opened
	for key, e := range g.entries {
		if !g.expired(e) {
			continue
		}
		delete(g.entries, key)
		e.retired = true
		if e.refs == 0 {
			closing = append(closing, e)
		}
	}
	return closing
}

func closeAll(ctx context.Context, entries []*opened) {
	for _, e := range entries {
		if e.set.Close == nil {
			continue
		}
		if err := e.set.Close(); err != nil {
			klog.FromContext(ctx).V(4).Info("Closing a turn's workspace tools", "err", err.Error())
		}
	}
}

// gateway is one request for the workspace's tools, admitted.
type gateway struct {
	opts    SelfConfigOptions
	cluster string
	agent   *agentsv1alpha1.Agent
	turn    assistant.Turn
	tools   *opened
}

type gatewayKey struct{}

func gatewayFrom(ctx context.Context) (*gateway, bool) {
	g, ok := ctx.Value(gatewayKey{}).(*gateway)
	return g, ok
}

// admit checks a request for the workspace's tools and opens them: the
// caller is an Agent's identity, and the turn named is that Agent's and
// still running.
func (o SelfConfigOptions) admit(r *http.Request, kept *gateways) (*gateway, func(), error) {
	ctx := r.Context()
	if o.Clusters == nil || o.Workspace == nil {
		return nil, nil, errors.New("this add-on serves no workspace tools")
	}
	req, ok := virtualworkspace.RequestFrom(ctx)
	if !ok {
		return nil, nil, errors.New("no request")
	}
	who, ok := virtualworkspace.CallerFrom(ctx)
	if !ok {
		return nil, nil, errNotAnAgent
	}
	ws, err := o.Clusters.GetCluster(ctx, multicluster.ClusterName(req.Cluster))
	if err != nil {
		return nil, nil, err
	}
	agent, err := agentOf(ctx, ws.GetClient(), who.GetName())
	if err != nil {
		return nil, nil, err
	}
	turnID := strings.TrimSpace(r.URL.Query().Get(engine.HarnessTurnParam))
	if err := o.verifyTurnProof(req.Cluster, agent, turnID, r); err != nil {
		return nil, nil, err
	}
	turn, err := o.turnOf(ctx, req.Cluster, agent, turnID)
	if err != nil {
		return nil, nil, err
	}
	scope := assistant.Scope{Cluster: req.Cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	session, err := o.Turns.GetSession(ctx, scope, assistant.Viewer{System: true}, turn.SessionID)
	if err != nil {
		return nil, nil, fmt.Errorf("turn %s's session: %w", turn.ID, err)
	}
	key := req.Cluster + "\x00" + string(agent.UID) + "\x00" + turn.ID
	kept.retireIfPromoted(key, session.Visibility)
	entry, release, err := kept.acquire(ctx, key, session.ID, session.Visibility, func(ctx context.Context) (tools.Set, tools.Approver, error) {
		return o.Workspace.HarnessWorkspaceTools(ctx, scope, turn)
	})
	if err != nil {
		return nil, nil, err
	}
	return &gateway{opts: o, cluster: req.Cluster, agent: agent, turn: turn, tools: entry}, release, nil
}

// server is the MCP server of one admitted request.
func (g *gateway) server() *mcp.Server {
	hasUI := false
	hasFocus := false
	for _, t := range g.tools.set.Tools {
		if t.Name == tools.RenderUIName || t.Name == tools.ReadUIName {
			hasUI = true
		}
		if t.Name == engine.UpdateFocusToolName {
			hasFocus = true
		}
	}
	extras := []string{}
	if hasUI {
		extras = append(extras, "render_ui and read_ui (which render and inspect interactive HTML widgets and prototype mocks in Railgrid)")
	}
	if hasFocus {
		extras = append(extras, `update_focus (live status line; call with {"focus": "<3-8 word present-participle phrase>"})`)
	}
	toolsDesc := "The tools are those of the add-ons bound in the workspace, each named <add-on>__<tool>, and skills_search and skills_read (which find and load the workspace's skills). "
	if len(extras) > 0 {
		toolsDesc = "The tools are those of the add-ons bound in the workspace, each named <add-on>__<tool>, skills_search and skills_read (which find and load the workspace's skills), and " + strings.Join(extras, ", and ") + ". "
	}
	instructions := []string{
		"The railgrid workspace this agent belongs to. " + toolsDesc +
			"They act as this agent, with what its identity is allowed.",
	}
	instructions = append(instructions, g.tools.set.Instructions...)
	srv := mcp.NewServer(&mcp.Implementation{Name: "railgrid-workspace", Title: "railgrid workspace", Version: "0.1.0"},
		&mcp.ServerOptions{Instructions: strings.Join(instructions, "\n\n")})
	yes := true
	for _, t := range g.tools.set.Tools {
		tool := t
		described := &mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.SchemaOrEmpty()}
		if tool.Effect == assistant.ToolRead {
			described.Annotations = &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &yes}
		}
		srv.AddTool(described, func(ctx context.Context, call *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			args := json.RawMessage(`{}`)
			if call.Params != nil && len(call.Params.Arguments) > 0 {
				args = call.Params.Arguments
			}
			return g.call(ctx, tool, args), nil
		})
	}
	return srv
}

// call runs one call of a tool, once the Agent's posture lets it.
func (g *gateway) call(ctx context.Context, tool tools.Tool, args json.RawMessage) *mcp.CallToolResult {
	call := tools.Call{ID: callID(), Name: tool.Name, Args: args}
	approver := g.tools.approver
	if approver == nil {
		approver = tools.DefaultApprover
	}
	switch verdict, reason := approver.Approve(ctx, call, tool); verdict {
	case tools.Allow:
	case tools.Ask:
		approved, err := g.opts.approved(ctx, g.agent, g.turn, tool.Name, args)
		if err != nil {
			return textResult(err.Error(), true)
		}
		if !approved {
			return textResult(fmt.Sprintf("%s was not run: this agent's approval posture (spec.autonomy %s, and the tools its grant holds for approval) keeps it for a person, and nobody approved this call in this turn. "+
				"Do not retry it. Say what you wanted to do and with which arguments, so a person can do it or change the agent's posture.", tool.Name, autonomyOf(g.agent)), true)
		}
	default:
		if reason == "" {
			reason = "the agent may not call it"
		}
		return textResult(fmt.Sprintf("%s was not run: %s.", tool.Name, reason), true)
	}
	receipts := tools.NewReceipts()
	out, err := tool.Exec(tools.WithReceipts(tools.WithCall(ctx, call), receipts), args)
	switch {
	case tools.AsPark(err) != nil:
		// Nothing here stops a harness's turn to wait for a person.
		return textResult(fmt.Sprintf("%s needs a person's answer, which a harness turn cannot wait for here.", tool.Name), true)
	case err != nil:
		return textResult(err.Error(), true)
	}
	if receipt, ok := receipts.Take(call.ID); ok && receipt.UI != nil && g.opts.Turns != nil {
		if persistErr := g.persistUIReceipt(ctx, call.ID, args, out, receipt.UI); persistErr != nil {
			klog.V(2).ErrorS(persistErr, "persisting render_ui receipt from harness MCP gateway", "turnID", g.turn.ID, "callID", call.ID)
			return textResult("render_ui failed to persist UI artifact: "+persistErr.Error(), true)
		}
	}
	if recorder, ok := g.opts.Workspace.(projectToolRecorder); ok {
		scope := assistant.Scope{Cluster: g.cluster, OwnerKind: engine.OwnerKind, Owner: g.agent.Name, OwnerUID: string(g.agent.UID)}
		recorder.RecordHarnessProjectToolCall(ctx, scope, g.turn, tool.Name, args, out)
	}
	if recorder, ok := g.opts.Workspace.(prToolRecorder); ok {
		scope := assistant.Scope{Cluster: g.cluster, OwnerKind: engine.OwnerKind, Owner: g.agent.Name, OwnerUID: string(g.agent.UID)}
		recorder.RecordHarnessPRToolCall(ctx, scope, g.turn, tool.Name, args, out)
	}
	return textResult(out, false)
}

func (g *gateway) persistUIReceipt(ctx context.Context, id string, args json.RawMessage, content string, ui *tools.UIReceipt) error {
	data, err := json.Marshal(struct {
		CallID    string           `json:"callID"`
		Name      string           `json:"name"`
		Arguments string           `json:"arguments"`
		UI        *tools.UIReceipt `json:"ui"`
	}{
		CallID:    id,
		Name:      tools.RenderUIName,
		Arguments: tools.RedactRenderUIArguments(string(args)),
		UI:        ui,
	})
	if err != nil {
		return err
	}
	item := assistant.Item{
		Cluster:   g.turn.Cluster,
		SessionID: g.turn.SessionID,
		TurnID:    g.turn.ID,
		ID:        "t-" + g.turn.ID + "-" + id,
		Type:      assistant.ItemToolCall,
		Status:    assistant.ItemCompleted,
		Content:   content,
		Data:      data,
	}
	saved, err := g.opts.Turns.AppendItem(ctx, item)
	if err != nil {
		return err
	}
	evData, err := json.Marshal(map[string]any{"item": saved})
	if err != nil {
		klog.V(2).ErrorS(err, "marshaling render_ui completion event after item append", "turnID", g.turn.ID, "itemID", saved.ID)
		return nil
	}
	if _, err := g.opts.Turns.AppendEvent(ctx, assistant.Event{
		Cluster:   g.turn.Cluster,
		SessionID: g.turn.SessionID,
		TurnID:    g.turn.ID,
		ItemID:    saved.ID,
		Type:      assistant.EventItemCompleted,
		Data:      evData,
	}); err != nil {
		klog.V(2).ErrorS(err, "appending render_ui completion event after item append", "turnID", g.turn.ID, "itemID", saved.ID)
	}
	return nil
}

func autonomyOf(agent *agentsv1alpha1.Agent) string {
	if agent.Spec.Autonomy == "" {
		return "unset"
	}
	return agent.Spec.Autonomy
}

// callID names a call for the tool's wrappers; a harness's own id for it
// does not reach an MCP server.
func callID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "harness-" + hex.EncodeToString(b[:])
}

// withGateway serves a request for the workspace's tools from what its turn
// reaches, rejects Agent requests naming ?turn= with an invalid/missing proof,
// and serves every other request with next.
func (o SelfConfigOptions) withGateway(next http.Handler) http.Handler {
	var kept *gateways
	if o.Gateways != nil {
		kept = o.Gateways.kept
	}
	if kept == nil {
		kept = newGateways()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isGatewayRequest(r) {
			if turnID := strings.TrimSpace(r.URL.Query().Get(engine.HarnessTurnParam)); turnID != "" && o.Clusters != nil {
				ctx := r.Context()
				if req, ok := virtualworkspace.RequestFrom(ctx); ok {
					if who, ok := virtualworkspace.CallerFrom(ctx); ok {
						if ws, err := o.Clusters.GetCluster(ctx, multicluster.ClusterName(req.Cluster)); err == nil {
							if agent, err := agentOf(ctx, ws.GetClient(), who.GetName()); err == nil {
								if err := o.verifyTurnProof(req.Cluster, agent, turnID, r); err != nil {
									klog.FromContext(ctx).V(2).Info("Rejected self-config MCP request with invalid turn proof", "reason", err.Error())
									http.Error(w, "invalid or missing turn proof: "+err.Error(), http.StatusForbidden)
									return
								}
							}
						}
					}
				}
			}
			next.ServeHTTP(w, r)
			return
		}
		g, release, err := o.admit(r, kept)
		if err != nil {
			klog.FromContext(r.Context()).V(2).Info("No workspace tools for the caller", "reason", err.Error())
			http.Error(w, "the workspace's tools are served to a harness agent's own running turn: "+err.Error(), http.StatusForbidden)
			return
		}
		defer release()
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), gatewayKey{}, g)))
	})
}
