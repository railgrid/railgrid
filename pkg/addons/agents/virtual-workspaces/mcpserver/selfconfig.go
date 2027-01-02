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

// A harness agent configures itself over MCP. The harness brings its own
// tools and is offered none of the add-on's, so every harness turn of an
// Agent with spec.selfConfiguration enabled is given one more MCP server
// (engine.HarnessSelfMCP): this mcp resource, reached through kcp with a
// token of the Agent's own ServiceAccount, its URL naming the turn
// (?turn=<id>). kcp authenticates and authorizes it like any request (the
// identity holds create on this resource only when its Agent is a
// self-configuring harness agent); here the caller is mapped back to its
// Agent, and the request is served the self-configuration tools of that
// Agent, and of no other, as the model runtime's turns get them
// (engine.SelfConfig): same scopes, same checks against kcp, the add-on
// writing.
//
// Approval. A harness asks a person before it calls an MCP tool its
// permission mode does not pre-approve, which parks the turn as an approval
// in the agent's inbox. A change spec.selfConfiguration.approval gates is
// applied only when such an approval of exactly this call (the tool, and
// the arguments as asked) was given in the named turn; otherwise it is
// refused, saying it needs one.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/sdk/readtools"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// SelfConfigOptions serves the self-configuration tools to an Agent's
// harness.
type SelfConfigOptions struct {
	// Clusters acts as the add-on in the workspaces that bound it.
	Clusters virtualworkspace.Clusters
	// Review asks kcp what an Agent's identity holds
	// (sdk/workloadidentity.Identities).
	Review engine.AccessReviewer
	// Turns is the assistant store: the turn a request names, and the
	// approvals given in it.
	Turns assistantstore.Store
	// Workspace opens what a harness turn reaches of its workspace
	// (gateway.go). Nil serves a harness none of it.
	Workspace WorkspaceTools
	// SigningKey verifies the per-turn HMAC proof carried on harness MCP
	// requests naming ?turn=<turnID> (engine.ComputeGatewayTurnProof).
	SigningKey []byte
	// Gateways, when non-nil, shares the replica's gateway cache so session
	// visibility promotions can evict stale entries immediately.
	Gateways *GatewayCache
}

// NewHandlerWithSelfConfig is NewHandler, and the self-configuration tools
// for a caller that is a self-configuring Agent's identity, and the
// workspace's tools for a harness that asks for them (gateway.go).
func NewHandlerWithSelfConfig(callers Callers, self SelfConfigOptions, kinds []readtools.Kind) http.Handler {
	return self.withGateway(mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		// A harness asking for its workspace's tools is served those alone.
		if g, ok := gatewayFrom(r.Context()); ok {
			return g.server()
		}
		srv := mcp.NewServer(&mcp.Implementation{Name: "railgrid-agents", Title: "railgrid agents add-on", Version: "0.1.0"}, &mcp.ServerOptions{
			Instructions: "The agents of your railgrid workspace: list_agents shows them and whether each can run; " +
				"run_agent starts an unattended run with a task; list_runs and get_run show how runs went. " +
				"An agent with self-configuration also finds here the tools that change its own prompt, triggers, schedules and memory: " +
				"read self_config_get first; changes take effect from its next turn.",
		})
		registerReads(srv, callers, kinds, r)
		register(srv, callers, r)
		if err := self.register(r.Context(), srv, r); err != nil {
			klog.FromContext(r.Context()).V(2).Info("No self-configuration tools for the caller", "reason", err.Error())
		}
		return srv
	}, &mcp.StreamableHTTPOptions{Stateless: true}))
}

// errNotAnAgent is a caller that is no Agent's identity.
var errNotAnAgent = errors.New("the caller is not an agent's identity")

// register adds the caller's Agent's self-configuration tools to srv.
func (o SelfConfigOptions) register(ctx context.Context, srv *mcp.Server, r *http.Request) error {
	if o.Clusters == nil {
		return errors.New("no workspaces")
	}
	req, ok := virtualworkspace.RequestFrom(ctx)
	if !ok {
		return errors.New("no request")
	}
	who, ok := virtualworkspace.CallerFrom(ctx)
	if !ok {
		return errNotAnAgent
	}
	ws, err := o.Clusters.GetCluster(ctx, multicluster.ClusterName(req.Cluster))
	if err != nil {
		return err
	}
	c := ws.GetClient()
	agent, err := agentOf(ctx, c, who.GetName())
	if err != nil {
		return err
	}
	if !agent.Spec.SelfConfigEnabled() {
		return fmt.Errorf("agent %s has self-configuration off", agent.Name)
	}
	turnID := strings.TrimSpace(r.URL.Query().Get(engine.HarnessTurnParam))
	if err := o.verifyTurnProof(req.Cluster, agent, turnID, r); err != nil {
		return err
	}
	turn, err := o.turnOf(ctx, req.Cluster, agent, turnID)
	if err != nil {
		return err
	}
	run, _ := engine.RunOf(turn)
	sc := &engine.SelfConfig{
		C: c, Review: o.Review, Cluster: req.Cluster, Agent: agent.Name, UID: agent.UID,
		By: engine.SelfConfiguredBy(turn.SessionID, turn.ID, run),
	}
	gated := engine.SelfConfigGated(&agent.Spec, engine.Background(turn.Trigger))
	for _, t := range sc.Tools(&agent.Spec) {
		tool := t
		srv.AddTool(&mcp.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.SchemaOrEmpty()},
			func(ctx context.Context, call *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				args := json.RawMessage(`{}`)
				if call.Params != nil && len(call.Params.Arguments) > 0 {
					args = call.Params.Arguments
				}
				if gated && engine.IsSelfConfigMutating(tool.Name) {
					approved, err := o.approved(ctx, agent, turn, tool.Name, args)
					if err != nil {
						return textResult(err.Error(), true), nil
					}
					if !approved {
						return textResult(fmt.Sprintf("%s changes your own configuration, which needs a person's approval (spec.selfConfiguration.approval %s), and none was given for this call: ask for it, then call it again with the same arguments.", tool.Name, agent.Spec.SelfConfigApproval()), true), nil
					}
				}
				out, err := tool.Exec(ctx, args)
				if err != nil {
					return textResult(err.Error(), true), nil
				}
				return textResult(out, false), nil
			})
	}
	return nil
}

func textResult(text string, isError bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: isError}
}

// agentOf is the Agent whose ServiceAccount user is: the ServiceAccount's
// owner, by UID.
func agentOf(ctx context.Context, c client.Reader, user string) (*agentsv1alpha1.Agent, error) {
	rest, ok := strings.CutPrefix(user, "system:serviceaccount:")
	if !ok {
		return nil, errNotAnAgent
	}
	namespace, name, ok := strings.Cut(rest, ":")
	if !ok {
		return nil, errNotAnAgent
	}
	var account corev1.ServiceAccount
	if err := c.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &account); err != nil {
		return nil, fmt.Errorf("%w: %v", errNotAnAgent, err)
	}
	for _, ref := range account.OwnerReferences {
		if ref.Kind != engine.OwnerKind || ref.APIVersion != agentsv1alpha1.SchemeGroupVersion.String() {
			continue
		}
		var agent agentsv1alpha1.Agent
		if err := c.Get(ctx, types.NamespacedName{Name: ref.Name}, &agent); err != nil {
			return nil, err
		}
		if agent.UID != ref.UID {
			return nil, fmt.Errorf("agent %s was created again", ref.Name)
		}
		return &agent, nil
	}
	return nil, errNotAnAgent
}

// verifyTurnProof checks the per-turn HMAC proof supplied via
// X-Railgrid-Turn-Proof header or ?turnProof= query parameter.
func (o SelfConfigOptions) verifyTurnProof(cluster string, agent *agentsv1alpha1.Agent, turnID string, r *http.Request) error {
	if turnID == "" {
		return errors.New("the request names no turn")
	}
	if len(o.SigningKey) == 0 {
		return errors.New("turn proof verification is not configured")
	}
	proof := strings.TrimSpace(r.Header.Get(engine.HarnessTurnProofHeader))
	if proof == "" {
		proof = strings.TrimSpace(r.URL.Query().Get(engine.HarnessTurnProofParam))
	}
	if !engine.VerifyGatewayTurnProof(o.SigningKey, cluster, string(agent.UID), turnID, proof) {
		return errors.New("invalid or missing turn proof")
	}
	return nil
}

// turnOf is the active turn turnID of agent's: the one a harness launch
// was given the server for.
func (o SelfConfigOptions) turnOf(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, turnID string) (assistant.Turn, error) {
	if turnID == "" || o.Turns == nil {
		return assistant.Turn{}, errors.New("the request names no turn")
	}
	turn, err := o.Turns.GetTurn(ctx, cluster, turnID)
	if err != nil {
		return assistant.Turn{}, fmt.Errorf("turn %s: %w", turnID, err)
	}
	scope := assistant.Scope{Cluster: cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	if _, err := o.Turns.GetSession(ctx, scope, assistant.Viewer{System: true}, turn.SessionID); err != nil {
		return assistant.Turn{}, fmt.Errorf("turn %s is not agent %s's: %w", turnID, agent.Name, err)
	}
	if !turn.Status.Active() {
		return assistant.Turn{}, fmt.Errorf("turn %s has ended", turnID)
	}
	return turn, nil
}

// approved reports whether a person approved exactly this call in the
// turn: the harness's permission prompt for the tool, with these
// arguments.
func (o SelfConfigOptions) approved(ctx context.Context, agent *agentsv1alpha1.Agent, turn assistant.Turn, tool string, args json.RawMessage) (bool, error) {
	scope := assistant.Scope{Cluster: turn.Cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	requests, err := o.Turns.ListRequests(ctx, scope, assistantstore.RequestFilter{SessionID: turn.SessionID, State: assistant.RequestResolved})
	if err != nil {
		return false, fmt.Errorf("reading the turn's approvals: %w", err)
	}
	for _, request := range requests {
		if request.TurnID != turn.ID || request.Kind != assistant.RequestApproval {
			continue
		}
		var response struct {
			Approved bool `json:"approved"`
		}
		if json.Unmarshal(request.Response, &response) != nil || !response.Approved {
			continue
		}
		var payload struct {
			Tool  string          `json:"tool"`
			Input json.RawMessage `json:"input"`
		}
		if json.Unmarshal(request.Payload, &payload) != nil || !sameTool(payload.Tool, tool) {
			continue
		}
		if sameArgs(payload.Input, args) {
			return true, nil
		}
	}
	return false, nil
}

// sameTool reports whether a harness's name for an MCP tool is name: Claude
// Code says mcp__<server>__<tool>, Codex <server>.<tool>.
func sameTool(harnessName, name string) bool {
	if harnessName == name {
		return true
	}
	for _, sep := range []string{"__", ".", ":", "/"} {
		if strings.HasSuffix(harnessName, sep+name) {
			return true
		}
	}
	return false
}

// sameArgs compares arguments as JSON values; the harness may carry them
// as a JSON string.
func sameArgs(a, b json.RawMessage) bool {
	decode := func(raw json.RawMessage) any {
		var v any
		if json.Unmarshal(raw, &v) != nil {
			return nil
		}
		if s, ok := v.(string); ok {
			var inner any
			if json.Unmarshal([]byte(s), &inner) == nil {
				return inner
			}
		}
		if v == nil {
			return map[string]any{}
		}
		return v
	}
	return reflect.DeepEqual(decode(a), decode(b))
}
