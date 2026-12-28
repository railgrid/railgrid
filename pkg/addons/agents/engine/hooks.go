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
	"errors"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	sharedverbs "github.com/railgrid/railgrid/pkg/addons/ai/assistant/verbs"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// defaultMaxNotes is how many memory notes go into a turn when the agent
// does not say.
const defaultMaxNotes = 20

// ErrAgentGone is a turn whose Agent was deleted, or deleted and created
// again: the scope's UID is not the Agent's.
var ErrAgentGone = errors.New("the agent is gone")

// ErrUseDenied is a turn on a Model or ToolConnection the Agent's
// ServiceAccount may not `use`.
var ErrUseDenied = errors.New("the agent may not use it")

// Identities is what an Agent's workload identity gives a turn
// (sdk/workloadidentity.Identities).
type Identities interface {
	Mint(ctx context.Context, cluster string, owner client.Object) (string, time.Time, error)
	CanUse(ctx context.Context, cluster string, owner client.Object, resource schema.GroupResource, name string) (bool, error)
}

// Hooks is the agents add-on's side of every turn of an Agent: what the
// engine asks before a turn and tells after it.
type Hooks struct {
	// Clusters reaches the workspaces that bound the add-on, as the add-on.
	Clusters virtualworkspace.Clusters
	// DirectSharedSkills reads the platform's skills straight from the
	// workspace instead of through the add-on's cache, which cannot hold
	// them: kcp serves them one workspace at a time, and that cache lists
	// across all of them. Set wherever the add-on runs against kcp.
	DirectSharedSkills bool
	// Identities are the Agents' ServiceAccounts.
	Identities Identities
	// Store is the add-on's own: memory notes, and what a run was asked
	// beyond its input.
	Store store.Store
	// Turns is the assistant store, which says whether a failed turn of a
	// Run did anything before it failed (a retry). Nil retries nothing.
	Turns assistantstore.Store
	// Attachments are the files attached to chats: read into a turn's model
	// requests, and read_chat_attachment. Nil runs turns without them.
	Attachments *attachments.Service
	// Repositories prepares and settles repository runs; nil refuses them.
	Repositories Repositories
}

// TurnPlan is what one turn of an Agent runs with, built from its spec. The
// Adapter makes the engine's Plan of it (plan.go).
type TurnPlan struct {
	// Agent is the Agent as it is now.
	Agent *agentsv1alpha1.Agent
	// Background is a turn nobody watches: it runs on the background Model
	// and grant.
	Background bool
	// SystemPrompt opens the turn.
	SystemPrompt string
	// Runtime is Model or Harness. A Harness turn runs on Harness's edge.
	Runtime string
	Harness *agentsv1alpha1.AgentHarnessRuntime
	// Model is the ai.railgrid.ai Model the turn runs on (for Model agents) or
	// the optional ACP model ID (for Harness agents), and Fallbacks are tried
	// in order when a Model agent's primary model does not answer.
	Model     string
	Fallbacks []string
	// Skills are the Agent's pinned Skills: every turn carries them in full.
	Skills []string
	// SkillTags are the tags the Agent always wants a skill shortlist for.
	SkillTags []string
	// ToolConnections are the ToolConnections whose tools are offered, and
	// RequireApproval the tools a person approves first. Autonomy is the
	// Agent's posture.
	ToolConnections []string
	RequireApproval []string
	Autonomy        string
	// Memories are the shared workspace notes recalled into the turn's context.
	Memories []store.Memory
	// PrivateMemories are the per-user private notes recalled only for the
	// creator of a private chat session.
	PrivateMemories []store.Memory
	// MaxToolTurns and Timeout bound the turn; zero is the engine's default.
	MaxToolTurns int
	Timeout      time.Duration
	// Workspace reads the Agent's workspace as the add-on: the Models, their
	// providers and keys, the Skills and the ToolConnections.
	Workspace client.Reader
	// Config reaches the Agent's workspace as the add-on, not as the Agent:
	// the workspace's shared search and browser (studioTools) are the
	// platform's to every agent, reached through the add-on's own claim on
	// infrastructure instances/proxy, with nothing granted to the agent.
	Config *rest.Config
	// Token is a token of the Agent's ServiceAccount, what the turn calls kcp
	// and other add-ons' mcp resources with: it may do what the workspace's
	// users granted the agent, and nothing else.
	Token func(ctx context.Context) (string, time.Time, error)
}

// DefaultVisibility is how a chat session of an Agent starts when created by
// a person: private to its creator unless shared explicitly or promoted later.
func (h *Hooks) DefaultVisibility() assistant.Visibility { return assistant.VisibilityPrivate }

// workspace is the add-on's client in the scope's workspace.
func (h *Hooks) workspace(ctx context.Context, cluster string) (client.Client, error) {
	ws, err := h.Clusters.GetCluster(ctx, multicluster.ClusterName(cluster))
	if err != nil {
		return nil, fmt.Errorf("workspace %s: %w", cluster, err)
	}
	return ws.GetClient(), nil
}

// runChanges wakes a wait on the workspace's Runs from the add-on's
// watch-backed cache of it.
func (h *Hooks) runChanges(ctx context.Context, cluster string) (runs.Changes, error) {
	ws, err := h.Clusters.GetCluster(ctx, multicluster.ClusterName(cluster))
	if err != nil {
		return nil, fmt.Errorf("workspace %s: %w", cluster, err)
	}
	return runs.InformerChanges(ws.GetCache()), nil
}

// agent reads the scope's Agent, refusing another incarnation of the name.
func (h *Hooks) agent(ctx context.Context, c client.Reader, scope assistant.Scope) (*agentsv1alpha1.Agent, error) {
	var agent agentsv1alpha1.Agent
	err := c.Get(ctx, types.NamespacedName{Name: scope.Owner}, &agent)
	if apierrors.IsNotFound(err) || (err == nil && (string(agent.UID) != scope.OwnerUID || agent.DeletionTimestamp != nil)) {
		// Deleted, or being deleted: its finalizer is purging its sessions.
		return nil, fmt.Errorf("%w: agent %q", ErrAgentGone, scope.Owner)
	}
	if err != nil {
		return nil, err
	}
	return &agent, nil
}

// Background reports whether nobody watches a turn of trigger: everything
// but a chat (no trigger) and a channel conversation.
func Background(trigger string) bool {
	return trigger != "" && trigger != "chat" && trigger != agentsv1alpha1.RunTriggerChannel && trigger != agentsv1alpha1.RunTriggerAddonEvent
}

// Ready refuses a chat turn on an Agent that is not Ready: until its
// identity has what it names (PermissionsReady) and the rest of its
// conditions hold, a person's message would only fail. The error wraps
// verbs.ErrNotReady and names the first condition that is not True.
func (h *Hooks) Ready(ctx context.Context, scope assistant.Scope) error {
	c, err := h.workspace(ctx, scope.Cluster)
	if err != nil {
		return err
	}
	agent, err := h.agent(ctx, c, scope)
	if err != nil {
		return err
	}
	return NotReady(agent)
}

// NotReady is nil for an Agent whose Ready condition is True for its
// current spec, else an error wrapping verbs.ErrNotReady that says which
// condition holds it back, and why.
func NotReady(agent *agentsv1alpha1.Agent) error {
	ready := apimeta.FindStatusCondition(agent.Status.Conditions, agentsv1alpha1.ConditionReady)
	if ready != nil && ready.Status == metav1.ConditionTrue && ready.ObservedGeneration == agent.Generation {
		return nil
	}
	for _, c := range agent.Status.Conditions {
		if c.Type != agentsv1alpha1.ConditionReady && c.Status != metav1.ConditionTrue {
			return fmt.Errorf("agent %q is %w: %s: %s", agent.Name, sharedverbs.ErrNotReady, c.Type, c.Message)
		}
	}
	return fmt.Errorf("agent %q is %w: its conditions are not reconciled yet", agent.Name, sharedverbs.ErrNotReady)
}

func privateMemoryOwner(session assistant.Session, trigger string) string {
	if !chat(trigger) || session.Visibility != assistant.VisibilityPrivate {
		return ""
	}
	return strings.TrimSpace(session.CreatedBy)
}

// PrepareTurn builds a turn's plan from the Agent's spec as it is now. A
// Model or ToolConnection the Agent's ServiceAccount may not `use` refuses
// the turn: the add-on grants it what the Agent names (controllers/agent
// Uses), and this asks kcp, live, whether that grant holds; the Agent's
// conditions only report it.
func (h *Hooks) PrepareTurn(ctx context.Context, scope assistant.Scope, session assistant.Session, turn assistant.Turn) (*TurnPlan, error) {
	cl, err := h.Clusters.GetCluster(ctx, multicluster.ClusterName(scope.Cluster))
	if err != nil {
		return nil, fmt.Errorf("workspace %s: %w", scope.Cluster, err)
	}
	c := cl.GetClient()
	agent, err := h.agent(ctx, c, scope)
	if err != nil {
		return nil, err
	}
	spec := &agent.Spec
	background := Background(turn.Trigger)
	grant := spec.Grant(background)
	plan := &TurnPlan{
		Agent:           agent,
		Background:      background,
		SystemPrompt:    spec.SystemPrompt,
		Runtime:         spec.Runtime.Type,
		Harness:         spec.Runtime.Harness,
		Model:           spec.ModelFor(background),
		Autonomy:        spec.Autonomy,
		RequireApproval: grant.RequireApproval,
		MaxToolTurns:    int(spec.Limits.MaxToolTurns),
		Timeout:         time.Duration(spec.Limits.TimeoutSeconds) * time.Second,
		Workspace:       c,
		Config:          cl.GetConfig(),
		Token: func(ctx context.Context) (string, time.Time, error) {
			return h.Identities.Mint(ctx, scope.Cluster, agent)
		},
	}
	if m := spec.Runtime.Model; m != nil {
		for _, f := range m.Fallbacks {
			plan.Fallbacks = append(plan.Fallbacks, f.Name)
		}
	}
	plan.SkillTags = append(plan.SkillTags, spec.SkillTags...)
	for _, s := range spec.Skills {
		plan.Skills = append(plan.Skills, s.Name)
	}
	for _, conn := range grant.Connections {
		plan.ToolConnections = append(plan.ToolConnections, conn.Name)
	}

	if spec.Runtime.Type == agentsv1alpha1.RuntimeHarness {
		if spec.Runtime.Harness != nil && spec.Runtime.Harness.ProviderRef != nil && strings.TrimSpace(spec.Runtime.Harness.ProviderRef.Name) == "" {
			return nil, fmt.Errorf("runtime.harness.providerRef.name is empty")
		}
		plan.Model = spec.HarnessModelFor(background)
		if p := spec.HarnessProvider(); p != "" {
			if err := h.mayUse(ctx, scope.Cluster, agent, aiv1alpha1.SchemeGroupVersion.WithResource("modelproviders").GroupResource(), p); err != nil {
				return nil, err
			}
		}
	} else {
		models := append([]string{plan.Model}, plan.Fallbacks...)
		for _, name := range models {
			if err := h.mayUse(ctx, scope.Cluster, agent, aiv1alpha1.SchemeGroupVersion.WithResource("models").GroupResource(), name); err != nil {
				return nil, err
			}
		}
	}
	for _, name := range plan.ToolConnections {
		if err := h.mayUse(ctx, scope.Cluster, agent, aiv1alpha1.SchemeGroupVersion.WithResource("toolconnections").GroupResource(), name); err != nil {
			return nil, err
		}
	}

	if spec.MemoryEnabled() && h.Store != nil {
		limit := int(spec.Memory.MaxNotes)
		if limit <= 0 {
			limit = defaultMaxNotes
		}
		notes, err := h.Store.ListMemories(ctx, scope.Cluster, scope.OwnerUID, store.MemoryQuery{Limit: limit})
		if err != nil {
			return nil, fmt.Errorf("reading the agent's memory: %w", err)
		}
		plan.Memories = notes
		if owner := privateMemoryOwner(session, turn.Trigger); owner != "" {
			privNotes, err := h.Store.ListMemories(ctx, scope.Cluster, scope.OwnerUID, store.MemoryQuery{OwnerUser: owner, Limit: limit})
			if err != nil {
				return nil, fmt.Errorf("reading the user's private memory: %w", err)
			}
			plan.PrivateMemories = privNotes
		}
	}
	return plan, nil
}

func (h *Hooks) mayUse(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, resource schema.GroupResource, name string) error {
	ok, err := h.Identities.CanUse(ctx, cluster, agent, resource, name)
	if err != nil {
		return fmt.Errorf("asking whether agent %q may use %s %q: %w", agent.Name, resource, name, err)
	}
	if !ok {
		return fmt.Errorf("%w: agent %q has no `use` on %s %q yet; the add-on grants it what the agent names (see its ModelUsable and ToolConnectionsUsable conditions)", ErrUseDenied, agent.Name, resource, name)
	}
	return nil
}

// NotifyWaiting tells the channel a Run answers on (else its agent's primary
// one) that the run waits on a person for request, so it is seen where
// people are. The request itself is answered with the respond verb; the
// agent's inbox lists it. The Run reconciler calls it once per request.
func NotifyWaiting(ctx context.Context, c client.Reader, run *agentsv1alpha1.Run, request assistant.Request) error {
	what := "an approval"
	if request.Kind == assistant.RequestInput {
		what = "an answer"
	}
	text := fmt.Sprintf("Agent %s waits for %s (run %s): %s\nAnswer it in the agent's inbox.", run.Spec.AgentRef, what, run.Name, request.Prompt)
	return post(ctx, c, run, text)
}

// deliver posts a finished run's answer, whole, to the channel its delivery
// names; channels.Send splits what a chat service would not take at once.
func deliver(ctx context.Context, c client.Reader, run *agentsv1alpha1.Run, answer string) error {
	text := answer
	if run.Status.Phase != agentsv1alpha1.RunPhaseSucceeded {
		text = fmt.Sprintf("Run %s %s: %s", run.Name, strings.ToLower(run.Status.Phase), run.Status.Message)
	}
	return post(ctx, c, run, text)
}

// post sends text to the chat a run answers on: the conversation it came
// from, the channel its delivery names, else the agent's primary channel.
// An agent with no channel is told nothing.
func post(ctx context.Context, c client.Reader, run *agentsv1alpha1.Run, text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var agent agentsv1alpha1.Agent
	if err := c.Get(ctx, types.NamespacedName{Name: run.Spec.AgentRef}, &agent); err != nil {
		return err
	}
	role, target := "", ""
	if d := run.Spec.Delivery; d != nil {
		role = d.NotifyChannel
		if d.Kind == agentsv1alpha1.DeliveryChannel {
			// A conversation is answered where it was held.
			target = d.ReplyTarget
			for _, ch := range agent.Spec.Channels {
				if ch.ChannelRef.Name == d.SourceName {
					role = ch.Name
				}
			}
		}
	}
	name, ok := agent.Spec.ResolveChannel(role)
	if !ok {
		return nil
	}
	var ch agentsv1alpha1.Channel
	if err := c.Get(ctx, types.NamespacedName{Name: name}, &ch); err != nil {
		return err
	}
	return channels.SendTo(ctx, c, &ch, target, text)
}
