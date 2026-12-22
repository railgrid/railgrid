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

// Package chat is what happens to a message somebody writes to an Agent on a
// Channel, whichever way it arrived: a Telegram or Slack post to the public
// listener, or a Discord gateway event. A slash command (/inbox, /approve,
// /answer, /cancel, ...) is answered at once, without a model; anything else
// becomes a Run of the Agent that talks on the Channel, continuing the chat's
// session, its answer going back to the chat when the turn ends.
package chat

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/channels"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers/shared"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

// ErrNoAgent is a message on a Channel no Agent talks on.
var ErrNoAgent = errors.New("no agent talks on the channel")

// Engine is what a command asks of the turn engine (engine.Adapter): answer
// a request, and stop a run's turn.
type Engine interface {
	Respond(ctx context.Context, scope assistant.Scope, sessionID, requestID string, resp assistantengine.Response, by string) (assistant.Request, error)
	Interrupt(ctx context.Context, scope assistant.Scope, sessionID, turnID string) (assistant.Turn, error)
}

// Receiver handles channel messages.
type Receiver struct {
	// Store keeps run inputs and which session each chat continues.
	Store store.Store
	// Turns is the assistant store: the requests /inbox lists. Nil, and
	// Engine nil, leave the inbox commands saying they cannot.
	Turns  assistantstore.Store
	Engine Engine
	// Key signs who asked a run to stop (runs.RequestCancel).
	Key []byte
}

// Receive handles one verified message on ch, in the workspace c addresses.
// A command is answered with reply, which the caller posts back to the chat;
// any other message becomes a Run and reply is empty. ErrNoAgent is a
// channel nobody talks on.
func (r *Receiver) Receive(ctx context.Context, c client.Client, cluster string, ch *agentsv1alpha1.Channel, m channels.Inbound) (reply string, err error) {
	var agents agentsv1alpha1.AgentList
	if err := c.List(ctx, &agents); err != nil {
		return "", err
	}
	agent := shared.ChannelOwner(agents.Items, ch.Name)
	if agent == nil {
		return "", ErrNoAgent
	}
	// A command acts on what it finds now (/approve 1 is the newest pending
	// request), so a redelivered one would act on another target: it acts
	// once per message, marked after it acted.
	command := m.ID != "" && strings.HasPrefix(strings.TrimSpace(m.Text), "/")
	if command {
		done, err := r.Store.CommandHandled(ctx, cluster, string(ch.UID), m.ID)
		if err != nil {
			return "", err
		}
		if done {
			return "", nil
		}
	}
	if reply, handled := r.Command(ctx, c, cluster, ch, agent, m); handled {
		if command {
			if err := r.Store.MarkCommandHandled(ctx, cluster, string(ch.UID), m.ID); err != nil {
				// It acted; a redelivery would act again. Said, not undone.
				klog.FromContext(ctx).Error(err, "marking a chat command handled", "channel", ch.Name, "message", m.ID)
			}
		}
		return reply, nil
	}
	session, _, err := r.Store.ChannelSession(ctx, cluster, ch.Name, m.Chat)
	if err != nil {
		return "", err
	}
	key := ""
	if m.ID != "" {
		key = "channel/" + string(ch.UID) + "/" + m.ID
	}
	_, _, err = runs.Create(ctx, c, r.Store, cluster, runs.Request{
		Agent:          agent,
		Trigger:        agentsv1alpha1.RunTriggerChannel,
		Input:          m.Text,
		SessionID:      session,
		IdempotencyKey: key,
		Delivery: &agentsv1alpha1.RunDelivery{
			Kind: agentsv1alpha1.DeliveryChannel, SourceName: ch.Name, ReplyTarget: m.Chat,
		},
	})
	return "", err
}

// Command answers a slash command and reports whether text was one; a
// message that is not is the agent's to answer. Inbox commands act on the
// agent's pending requests, numbered newest first as /inbox lists them, so
// "/approve 1" approves the most recent. An answer resumes the turn that
// waited on it, as the respond verb does.
func (r *Receiver) Command(ctx context.Context, c client.Client, cluster string, ch *agentsv1alpha1.Channel, agent *agentsv1alpha1.Agent, m channels.Inbound) (string, bool) {
	fields := strings.Fields(strings.TrimSpace(m.Text))
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") {
		return "", false
	}
	scope := assistant.Scope{Cluster: cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	by := "channel/" + ch.Name
	if m.Sender != "" {
		by += ":" + m.Sender
	}
	switch fields[0] {
	case "/help":
		return "Commands:\n" +
			"/inbox — list pending approvals and questions\n" +
			"/answer [N] <text> — answer a question; the run resumes\n" +
			"/approve [N], /deny [N] — decide on an approval; the run resumes\n" +
			"/cancel [N] — cancel one of " + agent.Name + "'s active runs\n" +
			"/status — agent and pending summary\n" +
			"/new — start a fresh chat session", true
	case "/new":
		if err := r.Store.SetChannelSession(ctx, cluster, ch.Name, m.Chat, "chat-"+strings.ToLower(rand.Text())[:16]); err != nil {
			return "Failed: " + err.Error(), true
		}
		return "🆕 Started a fresh session.", true
	case "/status":
		pending, _ := r.pending(ctx, scope)
		model := agent.Spec.ModelFor(false)
		if agent.Spec.HarnessBacked() {
			if m := agent.Spec.HarnessModelFor(false); m != "" {
				model = m
			} else if agent.Spec.Runtime.Harness != nil {
				model = string(agent.Spec.Runtime.Harness.Harness)
			}
		}
		return fmt.Sprintf("🤖 %s — model: %s, pending approvals/questions: %d", agent.Name, orDash(model), len(pending)), true
	case "/cancel":
		return r.cancel(ctx, c, by, agent, fields[1:]), true
	}
	if r.Turns == nil || r.Engine == nil {
		switch fields[0] {
		case "/inbox", "/approve", "/deny", "/answer":
			return "The inbox cannot be reached from this chat right now.", true
		}
		return "", false
	}
	switch fields[0] {
	case "/inbox":
		items, err := r.pending(ctx, scope)
		if err != nil {
			return "Failed: " + err.Error(), true
		}
		if len(items) == 0 {
			return "📭 Nothing needs your attention.", true
		}
		var b strings.Builder
		b.WriteString("📥 Pending:\n")
		for i, it := range items {
			fmt.Fprintf(&b, "%d. [%s/%s] %s\n", i+1, agent.Name, kindOf(it), it.Prompt)
		}
		b.WriteString("Reply /approve N, /deny N, or /answer N <text>.")
		return b.String(), true
	case "/approve", "/deny":
		items, err := r.pending(ctx, scope)
		if err != nil {
			return "Failed: " + err.Error(), true
		}
		arg := ""
		if len(fields) > 1 {
			arg = fields[1]
		}
		item, msg := pick(arg, items)
		if msg != "" {
			return msg, true
		}
		if item.Kind != assistant.RequestApproval {
			return "That item is a question, not an approval — reply /answer.", true
		}
		approved := fields[0] == "/approve"
		verb := "✅ Approved"
		if !approved {
			verb = "🚫 Denied"
		}
		resolved, err := r.Engine.Respond(ctx, scope, item.SessionID, item.ID, assistantengine.Response{Approved: approved, Note: "via channel"}, by)
		if err != nil {
			return "Failed: " + err.Error(), true
		}
		return verb + ": " + clip(item.Prompt, 300) + r.resuming(ctx, resolved), true
	case "/answer":
		// "/answer N text", or "/answer text" when one item is pending: the
		// common reply to the question just posted here. A leading number is
		// an index only when it names a pending item.
		items, err := r.pending(ctx, scope)
		if err != nil {
			return "Failed: " + err.Error(), true
		}
		arg, answer := "", strings.Join(fields[1:], " ")
		if len(fields) > 2 {
			if n, err := strconv.Atoi(fields[1]); err == nil && n >= 1 && n <= len(items) {
				arg, answer = fields[1], strings.Join(fields[2:], " ")
			}
		}
		if answer == "" {
			return "Usage: /answer [N] your answer text", true
		}
		item, msg := pick(arg, items)
		if msg != "" {
			return msg, true
		}
		if item.Kind != assistant.RequestInput {
			return "That item is an approval, not a question — reply /approve or /deny.", true
		}
		resolved, err := r.Engine.Respond(ctx, scope, item.SessionID, item.ID, assistantengine.Response{Answer: answer}, by)
		if err != nil {
			return "Failed: " + err.Error(), true
		}
		return "💬 Answered: " + clip(item.Prompt, 300) + r.resuming(ctx, resolved), true
	}
	return "", false
}

// pending is the agent's pending requests in shared sessions, newest first.
// Requests from private per-user sessions are excluded so channel commands
// never expose or resolve a user's private thread.
func (r *Receiver) pending(ctx context.Context, scope assistant.Scope) ([]assistant.Request, error) {
	if r.Turns == nil {
		return nil, nil
	}
	items, err := r.Turns.ListRequests(ctx, scope, assistantstore.RequestFilter{State: assistant.RequestPending})
	if err != nil {
		return nil, err
	}
	shared := map[string]bool{}
	visible := make([]assistant.Request, 0, len(items))
	for _, it := range items {
		isShared, checked := shared[it.SessionID]
		if !checked {
			sess, err := r.Turns.GetSession(ctx, scope, assistant.Viewer{System: true}, it.SessionID)
			if err != nil && !errors.Is(err, assistantstore.ErrNotFound) {
				return nil, err
			}
			isShared = err == nil && sess.Visibility == assistant.VisibilityShared
			shared[it.SessionID] = isShared
		}
		if isShared {
			visible = append(visible, it)
		}
	}
	slices.Reverse(visible)
	return visible, nil
}

// resuming says, of a request answered for a run's turn, that the run goes
// on: its answer arrives on the run's channel when it ends.
func (r *Receiver) resuming(ctx context.Context, request assistant.Request) string {
	turn, err := r.Turns.GetTurn(ctx, request.Scope.Cluster, request.TurnID)
	if err != nil {
		return ""
	}
	if _, ok := engine.RunOf(turn); !ok {
		return ""
	}
	return " Resuming the run…"
}

// cancel asks one of the agent's active runs to stop: newest first, the
// number /cancel N picks. Like runs/{name}/cancel it writes only the intent
// (RunCancelAnnotation); the Run reconciler stops the turn and ends the run.
func (r *Receiver) cancel(ctx context.Context, c client.Client, by string, agent *agentsv1alpha1.Agent, args []string) string {
	var list agentsv1alpha1.RunList
	if err := c.List(ctx, &list, client.MatchingLabels{agentsv1alpha1.RunAgentLabel: runs.Label(agent.Name)}); err != nil {
		return "Failed: " + err.Error()
	}
	var active []agentsv1alpha1.Run
	for _, run := range list.Items {
		if run.Spec.AgentRef == agent.Name && !agentsv1alpha1.RunFinished(run.Status.Phase) {
			active = append(active, run)
		}
	}
	slices.SortStableFunc(active, func(a, b agentsv1alpha1.Run) int {
		return b.CreationTimestamp.Compare(a.CreationTimestamp.Time)
	})
	if len(active) == 0 {
		return "Nothing of " + agent.Name + "'s is running."
	}
	var run agentsv1alpha1.Run
	switch {
	case len(args) > 0:
		n, err := strconv.Atoi(args[0])
		if err != nil || n < 1 || n > len(active) {
			return "Pick a run number from /cancel."
		}
		run = active[n-1]
	case len(active) == 1:
		run = active[0]
	default:
		var b strings.Builder
		fmt.Fprintf(&b, "%d active runs:\n", len(active))
		for i, a := range active {
			phase := a.Status.Phase
			if phase == "" {
				phase = agentsv1alpha1.RunPhasePending
			}
			fmt.Fprintf(&b, "%d. [%s, %s] %s\n", i+1, phase, a.Spec.Trigger, clip(a.Spec.InputPreview, 120))
		}
		b.WriteString("Reply /cancel N.")
		return b.String()
	}
	if err := runs.RequestCancel(ctx, c, &run, "from the chat by "+by, r.Key); err != nil {
		return "⚠️ " + err.Error()
	}
	if run.Status.Turn == nil {
		return "🛑 Cancelling the run before it starts."
	}
	return "🛑 Cancelling the run — it stops at its next step."
}

func pick(arg string, items []assistant.Request) (assistant.Request, string) {
	if len(items) == 0 {
		return assistant.Request{}, "Nothing is pending."
	}
	if arg == "" {
		if len(items) == 1 {
			return items[0], ""
		}
		return assistant.Request{}, fmt.Sprintf("%d items pending — reply /inbox to list, then e.g. /approve 1.", len(items))
	}
	n, err := strconv.Atoi(arg)
	if err != nil || n < 1 || n > len(items) {
		return assistant.Request{}, "Pick an item number from /inbox."
	}
	return items[n-1], ""
}

func kindOf(r assistant.Request) string {
	if r.Kind == assistant.RequestInput {
		return "question"
	}
	return "approval"
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}
