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

// Self-configuration: an agent changes, within the scopes its owner allowed
// (spec.selfConfiguration), its own prompt, the Triggers and Schedules that
// start it, and its memory settings, through tools with v1's names.
//
// Who writes. The add-on, as itself, after asking kcp whether the agent's
// ServiceAccount holds the scope's verb on agents/self-configuration of its
// own Agent (controllers/agent Uses grants exactly that from the spec). The
// agent's identity is never given update on its Agent nor create on
// Triggers: RBAC cannot say which fields of the Agent a token may write (an
// update would let it widen its own tools, and a harness on an edge holds a
// token of it), nor scope a create by name or by what the new object says
// (an agentRef naming another agent). So a tool asks the add-on, the
// add-on checks the scope against the spec as it is now and against kcp,
// and writes only the fields the scope covers. A Trigger or Schedule the
// agent creates is owned by its Agent (it goes with it) and annotated
// created-by-agent; it may change or delete only those whose agentRef is
// itself.
//
// The record. Every call is in the turn's tool-call ledger, like any tool's.
// The object changed carries SelfConfiguredByAnnotation (the turn), and the
// Agent's SelfConfigured condition says the last change and its turn.
//
// Approval. spec.selfConfiguration.approval adds gates to the agent's
// autonomy, never removes them (selfConfigApprover).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/triggerfilter"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

// The self-configuration tools, with v1's names.
const (
	SelfConfigGetTool    = "self_config_get"
	SelfPromptUpdateTool = "self_prompt_update"
	SelfMemoryUpdateTool = "self_memory_update"
	WebhooksListTool     = "webhooks_list"
	TriggersListTool     = "triggers_list"
	TriggerCreateTool    = "trigger_create"
	TriggerUpdateTool    = "trigger_update"
	TriggerDeleteTool    = "trigger_delete"
	SchedulesListTool    = "schedules_list"
	ScheduleCreateTool   = "schedule_create"
	ScheduleUpdateTool   = "schedule_update"
	ScheduleDeleteTool   = "schedule_delete"
)

// SelfConfigMutatingTools are the tools that change something: the approval
// setting gates exactly these.
var SelfConfigMutatingTools = []string{
	SelfPromptUpdateTool, SelfMemoryUpdateTool,
	TriggerCreateTool, TriggerUpdateTool, TriggerDeleteTool,
	ScheduleCreateTool, ScheduleUpdateTool, ScheduleDeleteTool,
}

// IsSelfConfigMutating reports whether name is one of them.
func IsSelfConfigMutating(name string) bool {
	for _, n := range SelfConfigMutatingTools {
		if n == name {
			return true
		}
	}
	return false
}

// Bounds the tools hold the agent to, mirroring the schema's.
const (
	maxSystemPrompt = 32768
	maxDescription  = 2048
	maxMemoryNotes  = 500
)

// ErrSelfConfigDenied is a change outside what the agent may change now.
var ErrSelfConfigDenied = errors.New("not within your self-configuration")

// SelfConfig is one agent's self-configuration, for one turn: the tools the
// model runtime offers, and the ones the harness reaches over MCP
// (virtual-workspaces/mcpserver).
type SelfConfig struct {
	// C reads and writes the agent's workspace as the add-on.
	C client.Client
	// Review asks kcp whether the agent's identity holds a scope.
	Review AccessReviewer
	// Cluster is the workspace; Agent and UID the agent, as the turn
	// started: a change is refused once the Agent is another incarnation.
	Cluster string
	Agent   string
	UID     types.UID
	// By is the turn the changes are made by, as SelfConfiguredByAnnotation
	// records it.
	By string
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// SelfConfiguredBy is how a turn is named in the record.
func SelfConfiguredBy(sessionID, turnID, run string) string {
	by := sessionID + "/" + turnID
	if run != "" {
		by += " run/" + run
	}
	return by
}

func (s *SelfConfig) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// current is the Agent as it is now, if it is still the one the turn is of.
func (s *SelfConfig) current(ctx context.Context) (*agentsv1alpha1.Agent, error) {
	var agent agentsv1alpha1.Agent
	if err := s.C.Get(ctx, types.NamespacedName{Name: s.Agent}, &agent); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: agent %q", ErrAgentGone, s.Agent)
		}
		return nil, err
	}
	if s.UID != "" && agent.UID != s.UID {
		return nil, fmt.Errorf("%w: agent %q was created again", ErrAgentGone, s.Agent)
	}
	return &agent, nil
}

// may checks scope against the spec as it is now and against kcp: the
// identity must hold the scope's verb on agents/self-configuration.
func (s *SelfConfig) may(ctx context.Context, agent *agentsv1alpha1.Agent, scope string) error {
	if !agent.Spec.SelfConfigures(scope) {
		return fmt.Errorf("%w: changing your %s is not allowed (spec.selfConfiguration)", ErrSelfConfigDenied, strings.ToLower(scope))
	}
	if s.Review == nil {
		return errors.New("the add-on cannot ask kcp about self-configuration")
	}
	ok, err := s.Review.Allowed(ctx, s.Cluster, agent, authorizationv1.ResourceAttributes{
		Verb: strings.ToLower(scope), Group: agentsv1alpha1.GroupName, Resource: "agents", Subresource: "self-configuration", Name: agent.Name,
	})
	if err != nil {
		return fmt.Errorf("asking whether agent %q may change its %s: %w", agent.Name, strings.ToLower(scope), err)
	}
	if !ok {
		return fmt.Errorf("%w: your ServiceAccount does not hold %s on agents/self-configuration %q yet (see the agent's PermissionsReady)", ErrSelfConfigDenied, strings.ToLower(scope), agent.Name)
	}
	return nil
}

// stamp records the turn on an object it changed.
func (s *SelfConfig) stamp(m *metav1.ObjectMeta) {
	if s.By == "" {
		return
	}
	if m.Annotations == nil {
		m.Annotations = map[string]string{}
	}
	m.Annotations[agentsv1alpha1.SelfConfiguredByAnnotation] = s.By
}

// SelfConfiguredRecord is SelfConfiguredAnnotation's value.
type SelfConfiguredRecord struct {
	At      time.Time `json:"at"`
	Message string    `json:"message"`
}

// note is the record of a change, by this turn.
func (s *SelfConfig) note(what string) string {
	message := clip(what, 700)
	if s.By != "" {
		message = clip(what+", by turn "+s.By, 1024)
	}
	raw, _ := json.Marshal(SelfConfiguredRecord{At: s.now().UTC().Truncate(time.Second), Message: message})
	return string(raw)
}

// record writes the last change on the Agent (SelfConfiguredAnnotation),
// for a change of a Trigger or Schedule; a change of the Agent carries it in
// the same write (updateSelf). It is metadata, not status: the Agent
// reconciler is the one writer of the SelfConfigured condition.
func (s *SelfConfig) record(ctx context.Context, what string) {
	_ = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		agent, err := s.current(ctx)
		if err != nil {
			return nil
		}
		patch := client.MergeFrom(agent.DeepCopy())
		if agent.Annotations == nil {
			agent.Annotations = map[string]string{}
		}
		agent.Annotations[agentsv1alpha1.SelfConfiguredAnnotation] = s.note(what)
		return s.C.Patch(ctx, agent, patch)
	})
}

// updateSelf applies mutate to the Agent as it is now, under scope, and
// writes it back. mutate says which fields it changed; none changes nothing.
func (s *SelfConfig) updateSelf(ctx context.Context, scope string, mutate func(*agentsv1alpha1.Agent) ([]string, error)) ([]string, error) {
	var changed []string
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		agent, err := s.current(ctx)
		if err != nil {
			return err
		}
		if err := s.may(ctx, agent, scope); err != nil {
			return err
		}
		if changed, err = mutate(agent); err != nil || len(changed) == 0 {
			return err
		}
		s.stamp(&agent.ObjectMeta)
		if agent.Annotations == nil {
			agent.Annotations = map[string]string{}
		}
		agent.Annotations[agentsv1alpha1.SelfConfiguredAnnotation] = s.note("changed its " + strings.Join(changed, ", "))
		return s.C.Update(ctx, agent)
	})
	return changed, err
}

// Tools are the self-configuration tools for the scopes the agent has: the
// read tool always, the rest per scope.
func (s *SelfConfig) Tools(spec *agentsv1alpha1.AgentSpec) []tools.Tool {
	if !spec.SelfConfigEnabled() {
		return nil
	}
	out := []tools.Tool{s.getTool()}
	if spec.SelfConfigures(agentsv1alpha1.SelfConfigScopePrompt) {
		out = append(out, s.promptTool())
	}
	if spec.SelfConfigures(agentsv1alpha1.SelfConfigScopeMemory) {
		out = append(out, s.memoryTool())
	}
	if spec.SelfConfigures(agentsv1alpha1.SelfConfigScopeTriggers) {
		out = append(out, s.triggerTools()...)
		out = append(out, s.scheduleTools()...)
	}
	return out
}

// Source is Tools as a turn's Source.
func (s *SelfConfig) Source(spec *agentsv1alpha1.AgentSpec) tools.Source {
	return tools.Static(s.Tools(spec)...)
}

func readTool(name, description, schema string, exec func(ctx context.Context, args map[string]any) (string, error)) tools.Tool {
	return tools.Tool{Name: name, Description: description, Schema: json.RawMessage(schema), Effect: assistant.ToolRead, Approval: tools.ApprovalNever, Exec: argsExec(exec)}
}

func writeTool(name, description, schema string, exec func(ctx context.Context, args map[string]any) (string, error)) tools.Tool {
	return tools.Tool{Name: name, Description: description, Schema: json.RawMessage(schema), Effect: assistant.ToolWrite, Approval: tools.ApprovalNever, Exec: argsExec(exec)}
}

func argsExec(exec func(ctx context.Context, args map[string]any) (string, error)) func(context.Context, json.RawMessage) (string, error) {
	return func(ctx context.Context, raw json.RawMessage) (string, error) {
		args := map[string]any{}
		if len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &args); err != nil {
				return "", fmt.Errorf("arguments: %w", err)
			}
		}
		return exec(ctx, args)
	}
}

func argString(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return v
}

func argBool(args map[string]any, key string) bool {
	v, _ := args[key].(bool)
	return v
}

func argInt(args map[string]any, key string) (int, bool) {
	switch v := args[key].(type) {
	case float64:
		return int(v), true
	case int:
		return v, true
	}
	return 0, false
}

// has reports an argument the model passed with a value: models fill in
// every property of a schema, and an empty string is not a request to
// clear.
func has(args map[string]any, key string) bool {
	v, ok := args[key]
	if s, isString := v.(string); isString && strings.TrimSpace(s) == "" {
		return false
	}
	return ok && v != nil
}

const emptySchema = `{"type":"object","properties":{}}`

func (s *SelfConfig) getTool() tools.Tool {
	return readTool(SelfConfigGetTool,
		"Read your own configuration as it is stored now (system prompt, description, memory settings) and which parts of it you may change. Read it before changing anything: somebody may have changed it since this turn started.",
		emptySchema,
		func(ctx context.Context, _ map[string]any) (string, error) {
			agent, err := s.current(ctx)
			if err != nil {
				return "", err
			}
			spec := &agent.Spec
			var b strings.Builder
			fmt.Fprintf(&b, "You may change: %s\n", strings.Join(spec.SelfConfigScopesGranted(), ", "))
			fmt.Fprintf(&b, "Changes wait for a person's approval: %s\n", spec.SelfConfigApproval())
			b.WriteString("You may never change your tools, runtime, autonomy, limits, channels, delegates or these self-configuration settings.\n\n")
			fmt.Fprintf(&b, "description: %s\n", spec.Description)
			fmt.Fprintf(&b, "memory: enabled=%v maxNotes=%d\n", spec.MemoryEnabled(), spec.Memory.MaxNotes)
			fmt.Fprintf(&b, "systemPrompt (%d chars):\n%s\n", len(spec.SystemPrompt), spec.SystemPrompt)
			return b.String(), nil
		})
}

func (s *SelfConfig) promptTool() tools.Tool {
	return writeTool(SelfPromptUpdateTool,
		"Change your own standing instructions. Pass systemPrompt to replace the whole prompt, or append to add a paragraph to its end (a lesson learned, a preference to remember). description replaces your one-line summary. Read self_config_get first. Takes effect from your next turn.",
		`{"type":"object","properties":{`+
			`"systemPrompt":{"type":"string","description":"the complete new system prompt (replaces the current one)"},`+
			`"append":{"type":"string","description":"text to add as a new paragraph at the end of the current system prompt"},`+
			`"description":{"type":"string","description":"the new one-line description of what you are for"}}}`,
		func(ctx context.Context, args map[string]any) (string, error) {
			replace := has(args, "systemPrompt")
			appendText := strings.TrimSpace(argString(args, "append"))
			if replace && appendText != "" {
				return "", errors.New("pass systemPrompt or append, not both")
			}
			changed, err := s.updateSelf(ctx, agentsv1alpha1.SelfConfigScopePrompt, func(a *agentsv1alpha1.Agent) ([]string, error) {
				var changed []string
				prompt := a.Spec.SystemPrompt
				switch {
				case replace:
					prompt = argString(args, "systemPrompt")
				case appendText != "":
					prompt = strings.TrimRight(prompt, "\n")
					if prompt != "" {
						prompt += "\n\n"
					}
					prompt += appendText
				}
				if len(prompt) > maxSystemPrompt {
					return nil, fmt.Errorf("the system prompt would be %d characters; the limit is %d: shorten it", len(prompt), maxSystemPrompt)
				}
				if prompt != a.Spec.SystemPrompt {
					a.Spec.SystemPrompt = prompt
					changed = append(changed, "systemPrompt")
				}
				if has(args, "description") {
					desc := strings.TrimSpace(argString(args, "description"))
					if len(desc) > maxDescription {
						return nil, fmt.Errorf("description is %d characters; the limit is %d", len(desc), maxDescription)
					}
					if desc != a.Spec.Description {
						a.Spec.Description = desc
						changed = append(changed, "description")
					}
				}
				return changed, nil
			})
			if err != nil {
				return "", err
			}
			if len(changed) == 0 {
				return "nothing changed: pass systemPrompt, append or description with a new value", nil
			}
			return fmt.Sprintf("updated %s; takes effect from your next turn", strings.Join(changed, ", ")), nil
		})
}

func (s *SelfConfig) memoryTool() tools.Tool {
	return writeTool(SelfMemoryUpdateTool,
		fmt.Sprintf("Change your long-term memory settings: turn memory on or off, or how many notes go into a turn (1-%d). Takes effect from your next turn.", maxMemoryNotes),
		`{"type":"object","properties":{`+
			`"enabled":{"type":"boolean","description":"true keeps long-term memory, false stops using it"},`+
			fmt.Sprintf(`"maxNotes":{"type":"integer","description":"how many notes to recall into a turn, 1-%d"}}}`, maxMemoryNotes),
		func(ctx context.Context, args map[string]any) (string, error) {
			changed, err := s.updateSelf(ctx, agentsv1alpha1.SelfConfigScopeMemory, func(a *agentsv1alpha1.Agent) ([]string, error) {
				var changed []string
				if has(args, "enabled") {
					v := argBool(args, "enabled")
					if a.Spec.Memory.Enabled == nil || *a.Spec.Memory.Enabled != v {
						a.Spec.Memory.Enabled = ptr.To(v)
						changed = append(changed, fmt.Sprintf("memory.enabled=%v", v))
					}
				}
				if has(args, "maxNotes") {
					n, ok := argInt(args, "maxNotes")
					if !ok || n < 1 || n > maxMemoryNotes {
						return nil, fmt.Errorf("maxNotes must be between 1 and %d", maxMemoryNotes)
					}
					if int(a.Spec.Memory.MaxNotes) != n {
						a.Spec.Memory.MaxNotes = int32(n)
						changed = append(changed, fmt.Sprintf("memory.maxNotes=%d", n))
					}
				}
				return changed, nil
			})
			if err != nil {
				return "", err
			}
			if len(changed) == 0 {
				return "nothing changed: pass enabled or maxNotes with a new value", nil
			}
			return fmt.Sprintf("updated %s; takes effect from your next turn", strings.Join(changed, ", ")), nil
		})
}

// checkName refuses a name no object may have.
func checkName(name string) error {
	if name == "" {
		return errors.New("name is required")
	}
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		return fmt.Errorf("name %q: %s", name, strings.Join(errs, "; "))
	}
	return nil
}

// checkChannel refuses a channel role the agent does not have.
func checkChannel(agent *agentsv1alpha1.Agent, role string) error {
	if role == "" {
		return nil
	}
	var names []string
	for _, ch := range agent.Spec.Channels {
		if ch.Name == role {
			return nil
		}
		names = append(names, ch.Name)
	}
	if len(names) == 0 {
		return errors.New("you have no channels; leave channelRef empty")
	}
	return fmt.Errorf("you have no channel %q (yours: %s)", role, strings.Join(names, ", "))
}

// owned is the owner reference a Trigger or Schedule the agent creates
// carries: it goes with the Agent.
func ownedBy(agent *agentsv1alpha1.Agent) []metav1.OwnerReference {
	return []metav1.OwnerReference{{
		APIVersion: agentsv1alpha1.SchemeGroupVersion.String(), Kind: OwnerKind,
		Name: agent.Name, UID: agent.UID, BlockOwnerDeletion: ptr.To(false),
	}}
}

func argFilter(args map[string]any) (map[string]string, bool, error) {
	raw, ok := args["filter"]
	if !ok {
		return nil, false, nil
	}
	if raw == nil {
		return nil, true, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, true, errors.New(`filter must be an object of string values, e.g. {"eventType": "pull_request", "action": "opened"}`)
	}
	filter := map[string]string{}
	for k, v := range m {
		str, ok := v.(string)
		if !ok {
			return nil, true, fmt.Errorf("filter key %q must be a string", k)
		}
		filter[k] = str
	}
	if unknown := triggerfilter.UnknownKeys(filter); len(unknown) > 0 {
		return nil, true, fmt.Errorf("unknown filter key %s (known: %s)", strings.Join(unknown, ", "), strings.Join(triggerfilter.KnownKeys, ", "))
	}
	if len(filter) == 0 {
		filter = nil
	}
	return filter, true, nil
}

func formatFilter(f map[string]string) string {
	if len(f) == 0 {
		return "{}"
	}
	keys := make([]string, 0, len(f))
	for k := range f {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+f[k])
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

const filterDesc = `which deliveries fire the trigger; every key must pass. Keys: eventType (event header or body type/action), action (body action, e.g. opened), repository (owner/repo), match (substring of the raw payload), header.<name>. eventType, action and repository take a comma-separated any-of list. Example: {"eventType": "pull_request", "action": "opened,reopened"}`

// ownTrigger is a Trigger of this agent's, under the Triggers scope.
func (s *SelfConfig) ownTrigger(ctx context.Context, agent *agentsv1alpha1.Agent, name string) (*agentsv1alpha1.Trigger, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("name is required")
	}
	var t agentsv1alpha1.Trigger
	if err := s.C.Get(ctx, types.NamespacedName{Name: name}, &t); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("no trigger named %q: triggers_list shows yours", name)
		}
		return nil, err
	}
	if t.Spec.AgentRef != agent.Name {
		return nil, fmt.Errorf("%w: trigger %q is agent %q's, not yours", ErrSelfConfigDenied, name, t.Spec.AgentRef)
	}
	return &t, nil
}

func (s *SelfConfig) triggerTools() []tools.Tool {
	scope := agentsv1alpha1.SelfConfigScopeTriggers
	return []tools.Tool{
		readTool(WebhooksListTool,
			"List the webhooks of this workspace a trigger can route from. You can route from a webhook but not create one: ask a person if the one you need is not there.",
			emptySchema,
			func(ctx context.Context, _ map[string]any) (string, error) {
				var list agentsv1alpha1.WebhookList
				if err := s.C.List(ctx, &list); err != nil {
					return "", err
				}
				if len(list.Items) == 0 {
					return "no webhooks in this workspace: ask a person to create one", nil
				}
				var b strings.Builder
				for _, w := range list.Items {
					fmt.Fprintf(&b, "- %s (source %s)", w.Name, w.Spec.Source)
					if w.Spec.DisplayName != "" {
						fmt.Fprintf(&b, ": %s", w.Spec.DisplayName)
					}
					b.WriteString("\n")
				}
				return b.String(), nil
			}),
		readTool(TriggersListTool,
			"List your triggers: the webhook each routes from, its filter, task, channel and whether it is paused.",
			emptySchema,
			func(ctx context.Context, _ map[string]any) (string, error) {
				var list agentsv1alpha1.TriggerList
				if err := s.C.List(ctx, &list); err != nil {
					return "", err
				}
				var b strings.Builder
				for _, t := range list.Items {
					if t.Spec.AgentRef != s.Agent {
						continue
					}
					fmt.Fprintf(&b, "- %s webhook=%s filter=%s channel=%s suspend=%v\n  task: %s\n",
						t.Name, t.Spec.WebhookRef, formatFilter(t.Spec.Filter), t.Spec.ChannelRef, t.Spec.Suspend, clip(t.Spec.Task, 500))
				}
				if b.Len() == 0 {
					return "you have no triggers", nil
				}
				return b.String(), nil
			}),
		writeTool(TriggerCreateTool,
			"Create a NEW trigger for yourself: run a task whenever a webhook receives a delivery that passes the filter. webhooks_list names the webhooks. To change one that exists, use trigger_update.",
			`{"type":"object","properties":{`+
				`"name":{"type":"string","description":"lowercase identifier, e.g. pr-review"},`+
				`"webhookRef":{"type":"string","description":"the webhook to route from, as webhooks_list shows it"},`+
				`"task":{"type":"string","description":"the prompt to run when it fires; the delivery's payload is given to the run"},`+
				`"filter":{"type":"object","additionalProperties":{"type":"string"},"description":`+jsonString(filterDesc)+`},`+
				`"channelRef":{"type":"string","description":"one of your channel names to post output to; empty is your primary channel"},`+
				`"suspend":{"type":"boolean","description":"true creates it paused"}},"required":["name","webhookRef","task"]}`,
			func(ctx context.Context, args map[string]any) (string, error) {
				agent, err := s.current(ctx)
				if err != nil {
					return "", err
				}
				if err := s.may(ctx, agent, scope); err != nil {
					return "", err
				}
				name, webhook, task := strings.TrimSpace(argString(args, "name")), strings.TrimSpace(argString(args, "webhookRef")), argString(args, "task")
				if err := checkName(name); err != nil {
					return "", err
				}
				if webhook == "" || strings.TrimSpace(task) == "" {
					return "", errors.New("name, webhookRef and task are required")
				}
				filter, _, err := argFilter(args)
				if err != nil {
					return "", err
				}
				channel := strings.TrimSpace(argString(args, "channelRef"))
				if err := checkChannel(agent, channel); err != nil {
					return "", err
				}
				t := &agentsv1alpha1.Trigger{
					ObjectMeta: metav1.ObjectMeta{
						Name: name, OwnerReferences: ownedBy(agent),
						Annotations: map[string]string{agentsv1alpha1.CreatedByAgentAnnotation: agent.Name},
					},
					Spec: agentsv1alpha1.TriggerSpec{AgentRef: agent.Name, WebhookRef: webhook, Filter: filter, Task: task, ChannelRef: channel, Suspend: argBool(args, "suspend")},
				}
				s.stamp(&t.ObjectMeta)
				if err := s.C.Create(ctx, t); err != nil {
					if apierrors.IsAlreadyExists(err) {
						return "", fmt.Errorf("a trigger named %q exists: use trigger_update to change it", name)
					}
					return "", err
				}
				s.record(ctx, fmt.Sprintf("created Trigger %s", name))
				return fmt.Sprintf("trigger %q created on webhook %q", name, webhook), nil
			}),
		writeTool(TriggerUpdateTool,
			"Change one of your triggers in place: its task, filter, webhook, channel, or pause and resume it. Only what you pass changes; filter replaces the whole filter ({} fires on every delivery). triggers_list first.",
			`{"type":"object","properties":{`+
				`"name":{"type":"string","description":"the trigger's name, as triggers_list shows it"},`+
				`"task":{"type":"string","description":"new prompt to run when it fires"},`+
				`"filter":{"type":"object","additionalProperties":{"type":"string"},"description":`+jsonString("the complete new filter: "+filterDesc)+`},`+
				`"webhookRef":{"type":"string","description":"a different webhook to route from"},`+
				`"channelRef":{"type":"string","description":"one of your channel names to post output to"},`+
				`"suspend":{"type":"boolean","description":"true pauses the trigger, false resumes it"}},"required":["name"]}`,
			func(ctx context.Context, args map[string]any) (string, error) {
				filter, hasFilter, err := argFilter(args)
				if err != nil {
					return "", err
				}
				var changed []string
				err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
					agent, err := s.current(ctx)
					if err != nil {
						return err
					}
					if err := s.may(ctx, agent, scope); err != nil {
						return err
					}
					t, err := s.ownTrigger(ctx, agent, argString(args, "name"))
					if err != nil {
						return err
					}
					changed = changed[:0]
					if has(args, "task") {
						if strings.TrimSpace(argString(args, "task")) == "" {
							return errors.New("task cannot be empty: pause the trigger with suspend=true instead")
						}
						t.Spec.Task = argString(args, "task")
						changed = append(changed, "task")
					}
					if hasFilter {
						t.Spec.Filter = filter
						changed = append(changed, "filter="+formatFilter(filter))
					}
					if has(args, "webhookRef") {
						ref := strings.TrimSpace(argString(args, "webhookRef"))
						if ref == "" {
							return errors.New("webhookRef cannot be empty: a trigger routes from a webhook")
						}
						t.Spec.WebhookRef = ref
						changed = append(changed, "webhookRef="+ref)
					}
					if has(args, "channelRef") {
						ref := strings.TrimSpace(argString(args, "channelRef"))
						if err := checkChannel(agent, ref); err != nil {
							return err
						}
						t.Spec.ChannelRef = ref
						changed = append(changed, "channelRef="+ref)
					}
					if has(args, "suspend") {
						t.Spec.Suspend = argBool(args, "suspend")
						changed = append(changed, fmt.Sprintf("suspend=%v", t.Spec.Suspend))
					}
					if len(changed) == 0 {
						return nil
					}
					s.stamp(&t.ObjectMeta)
					return s.C.Update(ctx, t)
				})
				if err != nil {
					return "", err
				}
				if len(changed) == 0 {
					return "", errors.New("nothing to update: pass at least one of task, filter, webhookRef, channelRef, suspend")
				}
				name := strings.TrimSpace(argString(args, "name"))
				s.record(ctx, fmt.Sprintf("changed Trigger %s (%s)", name, strings.Join(changed, ", ")))
				return fmt.Sprintf("trigger %q updated (%s)", name, strings.Join(changed, ", ")), nil
			}),
		writeTool(TriggerDeleteTool,
			"Delete one of your triggers. To stop it only for a while, trigger_update with suspend=true.",
			`{"type":"object","properties":{"name":{"type":"string","description":"the trigger's name, as triggers_list shows it"}},"required":["name"]}`,
			func(ctx context.Context, args map[string]any) (string, error) {
				agent, err := s.current(ctx)
				if err != nil {
					return "", err
				}
				if err := s.may(ctx, agent, scope); err != nil {
					return "", err
				}
				t, err := s.ownTrigger(ctx, agent, argString(args, "name"))
				if err != nil {
					return "", err
				}
				if err := s.C.Delete(ctx, t, client.Preconditions{UID: &t.UID}); err != nil && !apierrors.IsNotFound(err) {
					return "", err
				}
				s.record(ctx, fmt.Sprintf("deleted Trigger %s", t.Name))
				return fmt.Sprintf("trigger %q deleted", t.Name), nil
			}),
	}
}

// ownSchedule is a Schedule of this agent's.
func (s *SelfConfig) ownSchedule(ctx context.Context, agent *agentsv1alpha1.Agent, name string) (*agentsv1alpha1.Schedule, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("name is required")
	}
	var sched agentsv1alpha1.Schedule
	if err := s.C.Get(ctx, types.NamespacedName{Name: name}, &sched); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("no schedule named %q: schedules_list shows yours", name)
		}
		return nil, err
	}
	if sched.Spec.AgentRef != agent.Name {
		return nil, fmt.Errorf("%w: schedule %q is agent %q's, not yours", ErrSelfConfigDenied, name, sched.Spec.AgentRef)
	}
	return &sched, nil
}

func argTime(args map[string]any, key string) (*metav1.Time, error) {
	raw := strings.TrimSpace(argString(args, key))
	if raw == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, fmt.Errorf("%s must be an RFC3339 time, e.g. 2026-07-14T09:00:00Z", key)
	}
	return &metav1.Time{Time: t.UTC()}, nil
}

func (s *SelfConfig) scheduleTools() []tools.Tool {
	scope := agentsv1alpha1.SelfConfigScopeTriggers
	return []tools.Tool{
		readTool(SchedulesListTool,
			"List your schedules with their cron expressions and status.",
			emptySchema,
			func(ctx context.Context, _ map[string]any) (string, error) {
				var list agentsv1alpha1.ScheduleList
				if err := s.C.List(ctx, &list); err != nil {
					return "", err
				}
				var b strings.Builder
				for _, sc := range list.Items {
					if sc.Spec.AgentRef != s.Agent {
						continue
					}
					when := sc.Spec.Schedule
					if sc.Spec.RunAt != nil {
						when = sc.Spec.RunAt.UTC().Format(time.RFC3339)
					}
					next := ""
					if sc.Status.NextRun != nil {
						next = sc.Status.NextRun.UTC().Format(time.RFC3339)
					}
					fmt.Fprintf(&b, "- %s (%s) %s %s suspend=%v next=%s\n  task: %s\n", sc.Name, sc.Spec.Type, when, sc.Spec.TimeZone, sc.Spec.Suspend, next, clip(sc.Spec.Task, 500))
				}
				if b.Len() == 0 {
					return "you have no schedules", nil
				}
				return b.String(), nil
			}),
		writeTool(ScheduleCreateTool,
			"Create a NEW schedule for yourself: a recurring cron task or a one-shot wakeup. Cron is 5-field (minute hour day month weekday). To retime, rewrite or pause one that exists, use schedule_update: this fails on a name that is taken.",
			`{"type":"object","properties":{`+
				`"name":{"type":"string","description":"lowercase identifier, e.g. daily-digest"},`+
				`"type":{"type":"string","enum":["cron","wakeup"],"description":"schedule type"},`+
				`"schedule":{"type":"string","description":"cron expression (cron type), e.g. 0 8 * * *"},`+
				`"timeZone":{"type":"string","description":"IANA time zone for the cron, e.g. Europe/Vilnius"},`+
				`"runAt":{"type":"string","description":"RFC3339 time (wakeup type), e.g. 2026-07-14T09:00:00Z"},`+
				`"task":{"type":"string","description":"the prompt to run when it fires"},`+
				`"channelRef":{"type":"string","description":"one of your channel names to post output to; empty is your primary channel"}},"required":["name","type","task"]}`,
			func(ctx context.Context, args map[string]any) (string, error) {
				agent, err := s.current(ctx)
				if err != nil {
					return "", err
				}
				if err := s.may(ctx, agent, scope); err != nil {
					return "", err
				}
				name, typ, task := strings.TrimSpace(argString(args, "name")), argString(args, "type"), argString(args, "task")
				if err := checkName(name); err != nil {
					return "", err
				}
				if strings.TrimSpace(task) == "" {
					return "", errors.New("task is required")
				}
				runAt, err := argTime(args, "runAt")
				if err != nil {
					return "", err
				}
				spec := agentsv1alpha1.ScheduleSpec{AgentRef: agent.Name, Type: typ, Task: task, TimeZone: strings.TrimSpace(argString(args, "timeZone"))}
				switch typ {
				case agentsv1alpha1.ScheduleTypeCron:
					spec.Schedule = strings.TrimSpace(argString(args, "schedule"))
					if spec.Schedule == "" {
						return "", errors.New("a cron schedule needs schedule, e.g. 0 8 * * *")
					}
				case agentsv1alpha1.ScheduleTypeWakeup:
					if runAt == nil {
						return "", errors.New("a wakeup needs runAt")
					}
					spec.RunAt = runAt
				default:
					return "", errors.New("type is cron or wakeup")
				}
				channel := strings.TrimSpace(argString(args, "channelRef"))
				if err := checkChannel(agent, channel); err != nil {
					return "", err
				}
				spec.ChannelRef = channel
				sched := &agentsv1alpha1.Schedule{
					ObjectMeta: metav1.ObjectMeta{
						Name: name, OwnerReferences: ownedBy(agent),
						Annotations: map[string]string{agentsv1alpha1.CreatedByAgentAnnotation: agent.Name},
					},
					Spec: spec,
				}
				s.stamp(&sched.ObjectMeta)
				if err := s.C.Create(ctx, sched); err != nil {
					if apierrors.IsAlreadyExists(err) {
						return "", fmt.Errorf("a schedule named %q exists: use schedule_update to change it", name)
					}
					return "", err
				}
				s.record(ctx, fmt.Sprintf("created Schedule %s", name))
				return fmt.Sprintf("schedule %q created", name), nil
			}),
		writeTool(ScheduleUpdateTool,
			"Change one of your schedules in place: retime the cron, move a wakeup, rewrite the task, or pause and resume it. Only what you pass changes. schedules_list first.",
			`{"type":"object","properties":{`+
				`"name":{"type":"string","description":"the schedule's name, as schedules_list shows it"},`+
				`"schedule":{"type":"string","description":"new 5-field cron expression"},`+
				`"timeZone":{"type":"string","description":"new IANA time zone the cron is evaluated in"},`+
				`"runAt":{"type":"string","description":"new RFC3339 fire time (wakeup schedules)"},`+
				`"task":{"type":"string","description":"new prompt to run when it fires"},`+
				`"suspend":{"type":"boolean","description":"true pauses the schedule, false resumes it"}},"required":["name"]}`,
			func(ctx context.Context, args map[string]any) (string, error) {
				runAt, err := argTime(args, "runAt")
				if err != nil {
					return "", err
				}
				var changed []string
				err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
					agent, err := s.current(ctx)
					if err != nil {
						return err
					}
					if err := s.may(ctx, agent, scope); err != nil {
						return err
					}
					sched, err := s.ownSchedule(ctx, agent, argString(args, "name"))
					if err != nil {
						return err
					}
					changed = changed[:0]
					if has(args, "schedule") {
						sched.Spec.Schedule = strings.TrimSpace(argString(args, "schedule"))
						changed = append(changed, "schedule="+sched.Spec.Schedule)
					}
					if has(args, "timeZone") {
						sched.Spec.TimeZone = strings.TrimSpace(argString(args, "timeZone"))
						changed = append(changed, "timeZone="+sched.Spec.TimeZone)
					}
					if runAt != nil {
						sched.Spec.RunAt = runAt
						changed = append(changed, "runAt="+runAt.UTC().Format(time.RFC3339))
					}
					if has(args, "task") {
						if strings.TrimSpace(argString(args, "task")) == "" {
							return errors.New("task cannot be empty: pause the schedule with suspend=true instead")
						}
						sched.Spec.Task = argString(args, "task")
						changed = append(changed, "task")
					}
					if has(args, "suspend") {
						sched.Spec.Suspend = argBool(args, "suspend")
						changed = append(changed, fmt.Sprintf("suspend=%v", sched.Spec.Suspend))
					}
					if len(changed) == 0 {
						return nil
					}
					s.stamp(&sched.ObjectMeta)
					return s.C.Update(ctx, sched)
				})
				if err != nil {
					return "", err
				}
				if len(changed) == 0 {
					return "", errors.New("nothing to update: pass at least one of schedule, timeZone, runAt, task, suspend")
				}
				name := strings.TrimSpace(argString(args, "name"))
				s.record(ctx, fmt.Sprintf("changed Schedule %s (%s)", name, strings.Join(changed, ", ")))
				return fmt.Sprintf("schedule %q updated (%s)", name, strings.Join(changed, ", ")), nil
			}),
		writeTool(ScheduleDeleteTool,
			"Delete one of your schedules. To stop it only for a while, schedule_update with suspend=true.",
			`{"type":"object","properties":{"name":{"type":"string","description":"the schedule's name, as schedules_list shows it"}},"required":["name"]}`,
			func(ctx context.Context, args map[string]any) (string, error) {
				agent, err := s.current(ctx)
				if err != nil {
					return "", err
				}
				if err := s.may(ctx, agent, scope); err != nil {
					return "", err
				}
				sched, err := s.ownSchedule(ctx, agent, argString(args, "name"))
				if err != nil {
					return "", err
				}
				if err := s.C.Delete(ctx, sched, client.Preconditions{UID: &sched.UID}); err != nil && !apierrors.IsNotFound(err) {
					return "", err
				}
				s.record(ctx, fmt.Sprintf("deleted Schedule %s", sched.Name))
				return fmt.Sprintf("schedule %q deleted", sched.Name), nil
			}),
	}
}

func jsonString(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

// SelfConfigGated reports whether a change waits for a person: always, or
// for a turn nobody watches (Unattended), or never.
func SelfConfigGated(spec *agentsv1alpha1.AgentSpec, background bool) bool {
	switch spec.SelfConfigApproval() {
	case agentsv1alpha1.SelfConfigApprovalAlways:
		return true
	case agentsv1alpha1.SelfConfigApprovalNever:
		return false
	default:
		return background
	}
}

// selfConfigApprover adds spec.selfConfiguration.approval's gate to base:
// a gated change asks a person, whatever base says; anything else is
// base's to decide, so autonomy suggest still gates every change.
func selfConfigApprover(gated bool) func(tools.Approver) tools.Approver {
	return func(base tools.Approver) tools.Approver {
		return tools.ApproverFunc(func(ctx context.Context, call tools.Call, tool tools.Tool) (tools.Verdict, string) {
			if gated && IsSelfConfigMutating(tool.Name) {
				return tools.Ask, "The agent asks to change its own configuration."
			}
			if base == nil {
				return tools.Allow, ""
			}
			return base.Approve(ctx, call, tool)
		})
	}
}
