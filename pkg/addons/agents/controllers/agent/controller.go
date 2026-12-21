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

// Package agent reconciles Agents: whether each one can run, said as
// conditions. It writes nothing but status. The ServiceAccount, and the role
// and binding that grant it what the Agent names (Uses), are kept by
// sdk/workloadidentity's reconciler; this one says whether each Model and
// ToolConnection the Agent names is there, and whether the grant is written
// and in force (PermissionsReady). It is watch-driven: the role and binding
// are watched like the objects the Agent names. The one wait on a clock is
// kcp's authorizer catching up with a role just written, which nothing can
// watch. A turn is refused until the Agent is Ready (engine.Hooks).
//
// What an Agent leaves outside kcp (its sessions, turns, transcripts and
// attachments in the assistant store, its memory notes in the add-on's) is
// keyed by its UID and guarded by AgentFinalizer: added before anything
// else, so before the Agent can be Ready and anything can be written for
// it, and released once Purger has interrupted its turns and deleted it all.
// Its Runs are its dependents and go with it.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcbuilder "sigs.k8s.io/multicluster-runtime/pkg/builder"
	mchandler "sigs.k8s.io/multicluster-runtime/pkg/handler"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/controllers/shared"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/sdk/workloadidentity"
)

// LinuxServerGVK, MacOSServerGVK and WindowsServerGVK are the edges kinds a
// harness runs on. They are read unstructured: the add-on only asks whether
// one is there and what its agent reports.
var (
	LinuxServerGVK   = schema.GroupVersionKind{Group: "edges.railgrid.ai", Version: "v1alpha1", Kind: "LinuxServer"}
	MacOSServerGVK   = schema.GroupVersionKind{Group: "edges.railgrid.ai", Version: "v1alpha1", Kind: "MacOSServer"}
	WindowsServerGVK = schema.GroupVersionKind{Group: "edges.railgrid.ai", Version: "v1alpha1", Kind: "WindowsServer"}
)

// harnessEdges are the edges kinds a harness runs on, by kind, with their
// resources.
var harnessEdges = map[string]struct {
	gvk      schema.GroupVersionKind
	resource string
}{
	LinuxServerGVK.Kind:   {LinuxServerGVK, "linuxservers"},
	MacOSServerGVK.Kind:   {MacOSServerGVK, "macosservers"},
	WindowsServerGVK.Kind: {WindowsServerGVK, "windowsservers"},
}

var (
	modelsResource          = aiv1alpha1.SchemeGroupVersion.WithResource("models").GroupResource()
	toolConnectionsResource = aiv1alpha1.SchemeGroupVersion.WithResource("toolconnections").GroupResource()
)

// permissionsRecheck is how soon kcp is asked again whether a role just
// written is in force: its authorizer learns of it from its own informers.
const permissionsRecheck = 2 * time.Second

// Permissions says what of grants an Agent's identity does not have yet
// (sdk/workloadidentity.Identities).
type Permissions interface {
	Permissions(ctx context.Context, c client.Reader, cluster string, owner client.Object, grants []workloadidentity.Grant) (missing string, written bool, err error)
}

// Purger deletes what an Agent left outside kcp: its turns interrupted, its
// sessions and attachments, its memory notes (engine.Adapter.Purge). An
// error is retried with backoff; one wrapping
// assistantengine.ErrTurnStopping is a turn another replica runs that was
// asked to stop.
type Purger interface {
	Purge(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent) error
}

// Reconciler keeps every Agent's conditions true.
type Reconciler struct {
	Manager     mcmanager.Manager
	Permissions Permissions
	// Purger cleans up after a deleted Agent. Required: without it the
	// finalizer is never released.
	Purger Purger
}

// SetupWithManager wires the reconciler: an Agent is reconciled when it
// changes (status included, which is where its ServiceAccount is recorded),
// when anything it names does, and when its role or binding does.
func (r *Reconciler) SetupWithManager(mgr mcmanager.Manager) error {
	r.Manager = mgr
	linuxServer := &unstructured.Unstructured{}
	linuxServer.SetGroupVersionKind(LinuxServerGVK)
	macOSServer := &unstructured.Unstructured{}
	macOSServer.SetGroupVersionKind(MacOSServerGVK)
	windowsServer := &unstructured.Unstructured{}
	windowsServer.SetGroupVersionKind(WindowsServerGVK)
	ownerOf := mchandler.EnqueueRequestsFromMapFunc(workloadidentity.OwnerOf(agentsv1alpha1.SchemeGroupVersion.WithKind("Agent")))
	return mcbuilder.ControllerManagedBy(mgr).
		Named("agents-agent").
		For(&agentsv1alpha1.Agent{}).
		Watches(&rbacv1.ClusterRole{}, ownerOf).
		Watches(&rbacv1.ClusterRoleBinding{}, ownerOf).
		Watches(&aiv1alpha1.Model{}, shared.AgentsNaming(func(s *agentsv1alpha1.AgentSpec) []string { return s.Models() })).
		Watches(&aiv1alpha1.ModelProvider{}, agentsForModelProvider).
		Watches(&aiv1alpha1.ToolConnection{}, shared.AgentsNaming(func(s *agentsv1alpha1.AgentSpec) []string { return s.ToolConnections() })).
		Watches(&aiv1alpha1.Skill{}, shared.AgentsNaming(skills)).
		Watches(&agentsv1alpha1.Channel{}, shared.AgentsNaming(channels)).
		Watches(linuxServer, shared.AgentsNaming(edges)).
		Watches(macOSServer, shared.AgentsNaming(edges)).
		Watches(windowsServer, shared.AgentsNaming(edges)).
		// Another Agent taking or releasing a Channel moves the conflict.
		Watches(&agentsv1alpha1.Agent{}, otherAgentsOnChannels).
		// A delegate coming, going or changing readiness moves
		// DelegatesResolved of the Agents that name it.
		Watches(&agentsv1alpha1.Agent{}, shared.AgentsNaming(func(s *agentsv1alpha1.AgentSpec) []string { return s.DelegateNames() })).
		Complete(r)
}

func skills(s *agentsv1alpha1.AgentSpec) []string {
	var out []string
	for _, ref := range s.Skills {
		out = append(out, ref.Name)
	}
	return out
}

func channels(s *agentsv1alpha1.AgentSpec) []string {
	var out []string
	for _, ch := range s.Channels {
		out = append(out, ch.ChannelRef.Name)
	}
	return out
}

func edges(s *agentsv1alpha1.AgentSpec) []string {
	if h := s.Runtime.Harness; h != nil {
		return []string{h.EdgeRef.Name}
	}
	return nil
}

// agentsForModelProvider enqueues Agents whose referenced Models depend on the
// changed ModelProvider (e.g. when a provider switches between secret and host auth).
func agentsForModelProvider(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
	return mchandler.ForCluster(handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj client.Object) []reconcile.Request {
		return requestsForModelProvider(ctx, cl.GetClient(), obj.GetName())
	}), name)
}

func requestsForModelProvider(ctx context.Context, c client.Reader, providerName string) []reconcile.Request {
	var models aiv1alpha1.ModelList
	if err := c.List(ctx, &models); err != nil {
		return nil
	}
	matchedModels := make(map[string]struct{})
	for i := range models.Items {
		if models.Items[i].Spec.ProviderRef.Name == providerName {
			matchedModels[models.Items[i].Name] = struct{}{}
		}
	}
	if len(matchedModels) == 0 {
		return nil
	}
	var agents agentsv1alpha1.AgentList
	if err := c.List(ctx, &agents); err != nil {
		return nil
	}
	var requests []reconcile.Request
	for i := range agents.Items {
		for _, ref := range agents.Items[i].Spec.Models() {
			if _, ok := matchedModels[ref]; ok {
				requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Name: agents.Items[i].Name}})
				break
			}
		}
	}
	return requests
}

// otherAgentsOnChannels enqueues the other Agents that share a Channel with
// the Agent the event is about.
func otherAgentsOnChannels(name multicluster.ClusterName, cl cluster.Cluster) mchandler.EventHandler {
	return shared.Enqueue(name, cl, func() *agentsv1alpha1.AgentList { return &agentsv1alpha1.AgentList{} },
		func(list *agentsv1alpha1.AgentList, obj client.Object) []string {
			changed, ok := obj.(*agentsv1alpha1.Agent)
			if !ok {
				return nil
			}
			var out []string
			for i := range list.Items {
				other := &list.Items[i]
				if other.Name == changed.Name {
					continue
				}
				for _, ch := range channels(&changed.Spec) {
					if other.Spec.HasChannel(ch) {
						out = append(out, other.Name)
						break
					}
				}
			}
			return out
		})
}

// Reconcile settles one Agent's conditions.
func (r *Reconciler) Reconcile(ctx context.Context, req mcreconcile.Request) (ctrl.Result, error) {
	cl, err := r.Manager.GetCluster(ctx, req.ClusterName)
	if err != nil {
		return ctrl.Result{}, err
	}
	c := cl.GetClient()
	var agent agentsv1alpha1.Agent
	if err := c.Get(ctx, req.NamespacedName, &agent); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !agent.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.finalize(ctx, c, req.ClusterName.String(), &agent)
	}
	if controllerutil.AddFinalizer(&agent, agentsv1alpha1.AgentFinalizer) {
		// Before the Agent can be Ready: nothing is written for it before
		// the finalizer that deletes it is on it.
		if err := c.Update(ctx, &agent); err != nil && !apierrors.IsConflict(err) {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}

	status := agent.Status.DeepCopy()
	status.ObservedGeneration = agent.Generation
	gen := agent.Generation

	verdicts := []struct {
		condition string
		verdict   shared.Verdict
	}{
		{agentsv1alpha1.ConditionValidated, validate(&agent.Spec)},
		{agentsv1alpha1.ConditionIdentityReady, identity(&agent)},
	}
	models, err := r.models(ctx, c, &agent)
	if err != nil {
		return ctrl.Result{}, err
	}
	conns, err := r.toolConnections(ctx, c, &agent)
	if err != nil {
		return ctrl.Result{}, err
	}
	permissions, authorizerLags, err := r.permissions(ctx, c, req.ClusterName.String(), &agent)
	if err != nil {
		return ctrl.Result{}, err
	}
	skillsVerdict, err := resolveSkills(ctx, c, &agent.Spec)
	if err != nil {
		return ctrl.Result{}, err
	}
	channelsVerdict, err := resolveChannels(ctx, c, &agent)
	if err != nil {
		return ctrl.Result{}, err
	}
	backend, err := backendReady(ctx, c, &agent.Spec)
	if err != nil {
		return ctrl.Result{}, err
	}
	verdicts = append(verdicts, []struct {
		condition string
		verdict   shared.Verdict
	}{
		{agentsv1alpha1.ConditionModelUsable, models},
		{agentsv1alpha1.ConditionToolConnectionsUsable, conns},
		{agentsv1alpha1.ConditionPermissionsReady, permissions},
		{agentsv1alpha1.ConditionSkillsResolved, skillsVerdict},
		{agentsv1alpha1.ConditionChannelsResolved, channelsVerdict},
		{agentsv1alpha1.ConditionBackendReady, backend},
	}...)

	var notReady []string
	for _, v := range verdicts {
		shared.SetCondition(&status.Conditions, gen, v.condition, agentsv1alpha1.ReasonValid, v.verdict.Reason, v.verdict.Message)
		if v.verdict.Reason != "" {
			notReady = append(notReady, v.condition)
		}
	}
	ready := shared.OK("the agent can run")
	if len(notReady) > 0 {
		ready = shared.Fail(agentsv1alpha1.ReasonNotReady, "not "+strings.Join(notReady, ", "))
	}
	shared.SetCondition(&status.Conditions, gen, agentsv1alpha1.ConditionReady, agentsv1alpha1.ReasonReady, ready.Reason, ready.Message)
	// Not part of Ready: an agent whose delegate is away still runs.
	if err := setDelegatesResolved(ctx, c, &agent, status); err != nil {
		return ctrl.Result{}, err
	}
	setSelfConfigured(&agent, status)

	result := ctrl.Result{}
	if authorizerLags {
		result.RequeueAfter = permissionsRecheck
	}
	if equalStatus(&agent.Status, status) {
		return result, nil
	}
	agent.Status = *status
	if err := c.Status().Update(ctx, &agent); err != nil && !apierrors.IsConflict(err) {
		return ctrl.Result{}, err
	}
	return result, nil
}

// setSelfConfigured says the last change the agent made to itself, which
// its self-configuration tools record on it (SelfConfiguredAnnotation), on
// the SelfConfigured condition: its time is the change's.
func setSelfConfigured(agent *agentsv1alpha1.Agent, status *agentsv1alpha1.AgentStatus) {
	raw, ok := agent.Annotations[agentsv1alpha1.SelfConfiguredAnnotation]
	if !ok {
		return
	}
	var record engine.SelfConfiguredRecord
	if err := json.Unmarshal([]byte(raw), &record); err != nil || record.Message == "" {
		return
	}
	if c := apimeta.FindStatusCondition(status.Conditions, agentsv1alpha1.ConditionSelfConfigured); c != nil && c.Message == record.Message && c.LastTransitionTime.Equal(&metav1.Time{Time: record.At}) {
		return
	}
	apimeta.RemoveStatusCondition(&status.Conditions, agentsv1alpha1.ConditionSelfConfigured)
	// Every change is a transition worth its time, not only the first.
	apimeta.SetStatusCondition(&status.Conditions, metav1.Condition{
		Type: agentsv1alpha1.ConditionSelfConfigured, Status: metav1.ConditionTrue, Reason: agentsv1alpha1.ReasonSelfConfigured,
		Message: record.Message, ObservedGeneration: agent.Generation, LastTransitionTime: metav1.NewTime(record.At),
	})
}

// finalize purges what a deleted Agent left in the stores, then lets it go.
func (r *Reconciler) finalize(ctx context.Context, c client.Client, cluster string, agent *agentsv1alpha1.Agent) error {
	if !controllerutil.ContainsFinalizer(agent, agentsv1alpha1.AgentFinalizer) {
		return nil
	}
	if r.Purger == nil {
		return fmt.Errorf("agent %s: the add-on runs without its stores and cannot purge what the agent left", agent.Name)
	}
	if err := r.Purger.Purge(ctx, cluster, agent); err != nil {
		return fmt.Errorf("purging what agent %s left: %w", agent.Name, err) // backoff
	}
	controllerutil.RemoveFinalizer(agent, agentsv1alpha1.AgentFinalizer)
	return client.IgnoreNotFound(c.Update(ctx, agent))
}

// permissions is whether the Agent's identity has what the Agent names, and
// whether all that is missing is kcp's authorizer catching up with a role
// that is written: that is asked again shortly.
func (r *Reconciler) permissions(ctx context.Context, c client.Reader, cluster string, agent *agentsv1alpha1.Agent) (shared.Verdict, bool, error) {
	if _, sa := agent.ServiceAccount(); sa == "" {
		return shared.Fail(agentsv1alpha1.ReasonIdentityPending, "waiting for the agent's ServiceAccount"), false, nil
	}
	grants, err := Uses(ctx, c, agent)
	if err != nil {
		return shared.Verdict{}, false, err
	}
	missing, written, err := r.Permissions.Permissions(ctx, c, cluster, agent, grants)
	if err != nil {
		return shared.Verdict{}, false, err
	}
	if missing != "" {
		return shared.Fail(agentsv1alpha1.ReasonPermissionsPending, missing), written, nil
	}
	return shared.OK("the agent's ServiceAccount may use everything the agent names"), false, nil
}

// validate is the first problem with the spec on its own terms.
func validate(spec *agentsv1alpha1.AgentSpec) shared.Verdict {
	switch spec.Runtime.Type {
	case agentsv1alpha1.RuntimeModel:
		if spec.Runtime.Model == nil || strings.TrimSpace(spec.Runtime.Model.ModelRef.Name) == "" {
			return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "spec.runtime.model.modelRef names no Model")
		}
	case agentsv1alpha1.RuntimeHarness:
		if spec.Runtime.Harness == nil {
			return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "spec.runtime.harness is required for a Harness runtime")
		}
		// A harness brings its own tools: a grant here would read as granted
		// and do nothing.
		if len(spec.Tools.Interactive.Connections)+len(spec.Tools.Background.Connections) > 0 {
			return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "spec.tools grants tool connections, which a Harness runtime does not use: it brings its own tools")
		}
	default:
		return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, fmt.Sprintf("spec.runtime.type %q is not Model or Harness", spec.Runtime.Type))
	}
	primaries := 0
	for _, ch := range spec.Channels {
		if ch.Primary {
			primaries++
		}
	}
	if primaries > 1 {
		return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, fmt.Sprintf("%d channels are marked primary; mark one", primaries))
	}
	return shared.OK("the spec is usable")
}

// identity is whether the ServiceAccount is recorded.
func identity(agent *agentsv1alpha1.Agent) shared.Verdict {
	if _, name := agent.ServiceAccount(); name != "" {
		return shared.OK(fmt.Sprintf("the agent runs as ServiceAccount %s/%s", agentsv1alpha1.SecretNamespace, name))
	}
	return shared.Fail(agentsv1alpha1.ReasonIdentityPending, "the agent's ServiceAccount is not created yet")
}

type modelState struct {
	name     string
	notFound bool
	ready    bool
	why      string
}

// models checks every Model the Agent names: it ensures the primary model (or
// a configured fallback for Model runtimes) is ready, while verifying all named
// models on a Harness runtime share one coding-harness provider type.
func (r *Reconciler) models(ctx context.Context, c client.Client, agent *agentsv1alpha1.Agent) (shared.Verdict, error) {
	names := agent.Spec.Models()
	if len(names) == 0 {
		return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "the agent names no Model"), nil
	}
	primary := strings.TrimSpace(agent.Spec.ModelFor(false))
	if primary == "" {
		return shared.Fail(agentsv1alpha1.ReasonInvalidSpec, "the agent names no Model"), nil
	}

	states := make([]modelState, 0, len(names))
	byName := make(map[string]modelState, len(names))
	var primaryProviderType aiv1alpha1.ModelProviderType
	for _, name := range names {
		var model aiv1alpha1.Model
		err := c.Get(ctx, types.NamespacedName{Name: name}, &model)
		if apierrors.IsNotFound(err) {
			st := modelState{name: name, notFound: true}
			states = append(states, st)
			byName[name] = st
			continue
		}
		if err != nil {
			return shared.Verdict{}, err
		}
		ready := apimeta.FindStatusCondition(model.Status.Conditions, aiv1alpha1.ConditionReady)
		st := modelState{
			name:  name,
			ready: ready != nil && ready.Status == metav1.ConditionTrue,
		}
		if !st.ready {
			st.why = "it has not been checked yet"
			if ready != nil {
				st.why = ready.Message
			}
		}
		states = append(states, st)
		byName[name] = st

		if agent.Spec.HarnessBacked() {
			var provider aiv1alpha1.ModelProvider
			if err := c.Get(ctx, types.NamespacedName{Name: model.Spec.ProviderRef.Name}, &provider); err != nil {
				if !apierrors.IsNotFound(err) {
					return shared.Verdict{}, err
				}
			} else {
				if !provider.Spec.Type.Harness() {
					return shared.Fail(agentsv1alpha1.ReasonNotAHarnessCredential,
						fmt.Sprintf("Model %q is served by a %s provider; a Harness runtime needs a claude-code, codex, or antigravity one", name, provider.Spec.Type)), nil
				}
				if primaryProviderType == "" {
					primaryProviderType = provider.Spec.Type
				} else if provider.Spec.Type != primaryProviderType {
					return shared.Fail(agentsv1alpha1.ReasonInvalidSpec,
						fmt.Sprintf("Model %q uses %s, which does not match the agent's %s harness", name, provider.Spec.Type, primaryProviderType)), nil
				}
			}
		}
	}

	primaryState := byName[primary]
	if primaryState.notFound {
		return shared.Fail(agentsv1alpha1.ReasonNotFound, fmt.Sprintf("Model %q is not there", primary)), nil
	}

	secondaryIssues := func() []string {
		var issues []string
		for _, s := range states {
			if s.name == primary {
				continue
			}
			if s.notFound {
				issues = append(issues, fmt.Sprintf("Model %q is not there", s.name))
			} else if !s.ready {
				issues = append(issues, fmt.Sprintf("Model %q is not ready: %s", s.name, s.why))
			}
		}
		return issues
	}

	if agent.Spec.HarnessBacked() {
		if !primaryState.ready {
			return shared.Fail(agentsv1alpha1.ReasonModelNotReady, fmt.Sprintf("Model %q is not ready: %s", primary, primaryState.why)), nil
		}
		if issues := secondaryIssues(); len(issues) > 0 {
			return shared.OK(fmt.Sprintf("Model %q is ready (%s)", primary, strings.Join(issues, "; "))), nil
		}
		return shared.OK("every Model the agent names is ready"), nil
	}

	if primaryState.ready {
		if issues := secondaryIssues(); len(issues) > 0 {
			return shared.OK(fmt.Sprintf("Model %q is ready (%s)", primary, strings.Join(issues, "; "))), nil
		}
		return shared.OK("every Model the agent names is ready"), nil
	}

	if m := agent.Spec.Runtime.Model; m != nil {
		for _, f := range m.Fallbacks {
			fb := strings.TrimSpace(f.Name)
			if st, ok := byName[fb]; ok && !st.notFound && st.ready {
				return shared.OK(fmt.Sprintf("fallback Model %q is ready while Model %q is not ready: %s", fb, primary, primaryState.why)), nil
			}
		}
	}
	return shared.Fail(agentsv1alpha1.ReasonModelNotReady, fmt.Sprintf("Model %q is not ready: %s", primary, primaryState.why)), nil
}

// toolConnections checks every ToolConnection the Agent names.
func (r *Reconciler) toolConnections(ctx context.Context, c client.Client, agent *agentsv1alpha1.Agent) (shared.Verdict, error) {
	names := agent.Spec.ToolConnections()
	for _, name := range names {
		var conn aiv1alpha1.ToolConnection
		err := c.Get(ctx, types.NamespacedName{Name: name}, &conn)
		if apierrors.IsNotFound(err) {
			return shared.Fail(agentsv1alpha1.ReasonNotFound, fmt.Sprintf("ToolConnection %q is not there", name)), nil
		}
		if err != nil {
			return shared.Verdict{}, err
		}
	}
	if len(names) == 0 {
		return shared.OK("the agent names no tool connection"), nil
	}
	return shared.OK("every ToolConnection the agent names is there"), nil
}

func resolveSkills(ctx context.Context, c client.Client, spec *agentsv1alpha1.AgentSpec) (shared.Verdict, error) {
	for _, name := range skills(spec) {
		var skill aiv1alpha1.Skill
		err := c.Get(ctx, types.NamespacedName{Name: name}, &skill)
		if apierrors.IsNotFound(err) {
			return shared.Fail(agentsv1alpha1.ReasonNotFound, fmt.Sprintf("Skill %q is not there", name)), nil
		}
		if err != nil {
			return shared.Verdict{}, err
		}
	}
	return shared.OK("every Skill the agent names is there"), nil
}

// resolveChannels checks every Channel is there and is this Agent's to talk
// on: an inbound message reaches exactly one Agent.
func resolveChannels(ctx context.Context, c client.Client, agent *agentsv1alpha1.Agent) (shared.Verdict, error) {
	names := channels(&agent.Spec)
	if len(names) == 0 {
		return shared.OK("the agent has no channel"), nil
	}
	var all agentsv1alpha1.AgentList
	if err := c.List(ctx, &all); err != nil {
		return shared.Verdict{}, err
	}
	for _, name := range names {
		var ch agentsv1alpha1.Channel
		err := c.Get(ctx, types.NamespacedName{Name: name}, &ch)
		if apierrors.IsNotFound(err) {
			return shared.Fail(agentsv1alpha1.ReasonNotFound, fmt.Sprintf("Channel %q is not there", name)), nil
		}
		if err != nil {
			return shared.Verdict{}, err
		}
		if owner := shared.ChannelOwner(all.Items, name); owner != nil && owner.Name != agent.Name {
			return shared.Fail(agentsv1alpha1.ReasonChannelConflict, fmt.Sprintf("agent %q already talks on Channel %q", owner.Name, name)), nil
		}
	}
	return shared.OK("every Channel the agent names is its own"), nil
}

// backendReady is whether a harness Agent's edge is there and reports the
// harness its Model logs in to (claude for claude-code, codex for codex,
// antigravity for antigravity) ready in status.harnesses. When the Model uses
// host-managed auth, the edge must also report hostAuth == "ready". A Model
// that is no harness credential is ModelUsable's to report.
func backendReady(ctx context.Context, c client.Client, spec *agentsv1alpha1.AgentSpec) (shared.Verdict, error) {
	h := spec.Runtime.Harness
	if h == nil {
		return shared.OK("the agent runs on its Model"), nil
	}
	kind, ok := harnessEdges[h.EdgeRef.Kind]
	if !ok {
		return shared.Fail(agentsv1alpha1.ReasonNotFound, fmt.Sprintf("a harness runs on a LinuxServer, a MacOSServer, or a WindowsServer, not a %s", h.EdgeRef.Kind)), nil
	}
	edge := &unstructured.Unstructured{}
	edge.SetGroupVersionKind(kind.gvk)
	err := c.Get(ctx, types.NamespacedName{Name: h.EdgeRef.Name}, edge)
	if apierrors.IsNotFound(err) {
		return shared.Fail(agentsv1alpha1.ReasonNotFound, fmt.Sprintf("%s %q is not there", h.EdgeRef.Kind, h.EdgeRef.Name)), nil
	}
	if err != nil {
		return shared.Verdict{}, err
	}
	want, hostAuth, err := harnessOfModels(ctx, c, spec.Models())
	if err != nil || want == "" {
		return shared.OK(fmt.Sprintf("the agent runs on %s %q", h.EdgeRef.Kind, h.EdgeRef.Name)), err
	}
	harnesses, _, _ := unstructured.NestedSlice(edge.Object, "status", "harnesses")
	for _, raw := range harnesses {
		reported, _ := raw.(map[string]any)
		if name, _ := reported["name"].(string); name != want {
			continue
		}
		if ready, _ := reported["ready"].(bool); ready {
			if !hostAuth {
				return shared.OK(fmt.Sprintf("the agent runs on %s %q, whose %s harness is ready", h.EdgeRef.Kind, h.EdgeRef.Name, want)), nil
			}
			hostState, _ := reported["hostAuth"].(string)
			switch hostState {
			case "ready":
				return shared.OK(fmt.Sprintf("the agent runs on %s %q, whose %s harness is ready (host-authenticated)", h.EdgeRef.Kind, h.EdgeRef.Name, want)), nil
			case "login_required":
				return shared.Fail(agentsv1alpha1.ReasonHarnessHostAuthRequired,
					fmt.Sprintf("%s %q has host-authenticated %s enabled but is not signed in: run `railgrid-agent harness login %s` on the machine", h.EdgeRef.Kind, h.EdgeRef.Name, want, want)), nil
			default:
				return shared.Fail(agentsv1alpha1.ReasonHarnessHostAuthDisabled,
					fmt.Sprintf("%s %q does not allow host-authenticated %s: enable it in spec.harness.hostAuthHarnesses on the edge", h.EdgeRef.Kind, h.EdgeRef.Name, want)), nil
			}
		}
	}
	return shared.Fail(agentsv1alpha1.ReasonHarnessNotReady,
		fmt.Sprintf("%s %q does not report the %s harness ready (status.harnesses): enable it on the machine and check its runner", h.EdgeRef.Kind, h.EdgeRef.Name, want)), nil
}

// harnessOfModels resolves the harness name across the agent's models, and
// whether any of those models uses host-managed auth.
func harnessOfModels(ctx context.Context, c client.Reader, models []string) (string, bool, error) {
	var want string
	hostAuth := false
	for _, model := range models {
		h, ha, err := harnessOf(ctx, c, model)
		if err != nil {
			return "", false, err
		}
		if want == "" {
			want = h
		}
		hostAuth = hostAuth || ha
	}
	return want, hostAuth, nil
}

// harnessOf is the harness a Model's credential is for: "claude", "codex",
// "antigravity", or "" for a Model that is not there or is no harness
// credential, along with whether the provider uses host-managed auth.
func harnessOf(ctx context.Context, c client.Reader, model string) (string, bool, error) {
	var m aiv1alpha1.Model
	if err := c.Get(ctx, types.NamespacedName{Name: model}, &m); err != nil {
		return "", false, client.IgnoreNotFound(err)
	}
	var provider aiv1alpha1.ModelProvider
	if err := c.Get(ctx, types.NamespacedName{Name: m.Spec.ProviderRef.Name}, &provider); err != nil {
		return "", false, client.IgnoreNotFound(err)
	}
	switch provider.Spec.Type {
	case aiv1alpha1.ModelProviderClaudeCode:
		return "claude", provider.Spec.HostAuth(), nil
	case aiv1alpha1.ModelProviderCodex:
		return "codex", provider.Spec.HostAuth(), nil
	case aiv1alpha1.ModelProviderAntigravity:
		return "antigravity", provider.Spec.HostAuth(), nil
	}
	return "", false, nil
}

// equalStatus reports whether writing b over a changes nothing.
func equalStatus(a, b *agentsv1alpha1.AgentStatus) bool {
	if a.ObservedGeneration != b.ObservedGeneration || len(a.Conditions) != len(b.Conditions) {
		return false
	}
	for _, x := range b.Conditions {
		y := apimeta.FindStatusCondition(a.Conditions, x.Type)
		if y == nil || x.Status != y.Status || x.Reason != y.Reason || x.Message != y.Message || x.ObservedGeneration != y.ObservedGeneration {
			return false
		}
	}
	return true
}
