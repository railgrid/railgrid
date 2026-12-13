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

// Package assistant is App Studio's assistant, mounted on the shared one
// (pkg/addons/ai/assistant): the engine runs a Project's turns on the adk
// runtime, the loop App Studio's assistant ran in v1, and this package says
// what a turn of a Project runs with and what its end means for the
// Project.
//
//	assistant.go  the engine, its store and runtime, who may act (only a
//	              session's creator: App Studio sessions are private)
//	plan.go       PrepareTurn: the model, the prompt, the tools, the approver
//	prompt.go     the system prompt, ported from v1
//	files.go      the working-copy tools and the read-only filesystem
//	permission.go read-before-write and the approval mode
//	session.go    the Session object: created and deleted with the engine's
//	              session, its status following the turns
//	verbs.go      the verbs: the shared ones on projects, v1's on sessions
//
// A Session object is the listing and RBAC surface of a conversation; the
// engine's session of the same id holds it.
package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	assistantruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/adk"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/stream"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	sharedverbs "github.com/railgrid/railgrid/pkg/addons/ai/assistant/verbs"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/development"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// OwnerKind is the assistant.Scope kind of a Project's sessions.
const OwnerKind = "Project"

// Identities is what a Project's workload identity gives a turn
// (sdk/workloadidentity.Identities): whether it may use a Model, and a
// token of its ServiceAccount.
type Identities interface {
	tools.Authorizer
	Mint(ctx context.Context, cluster string, owner client.Object) (string, time.Time, error)
}

// Source opens tools of another part of the add-on for one turn of a
// Project: the preview and browser tools, the workflow graph, the action
// feed. It is asked on every PrepareTurn.
type Source func(ctx context.Context, turn Turn) []tools.Source

// Turn is what a Source is told about a turn.
type Turn struct {
	Call    verbs.Call
	Project *appsv1alpha1.Project
	Session assistant.Session
	TurnID  string
	Mode    Mode
}

// Options builds the Assistant.
type Options struct {
	// Store is the assistant store. Required.
	Store assistantstore.Store
	// Workspaces is how the add-on reaches a workspace, as itself. Required.
	Workspaces verbs.Workspaces
	// Identities are the Projects' ServiceAccounts. Required for a turn to
	// use a Model.
	Identities Identities
	// Files is the projects' working copies. Nil offers no file tools.
	Files *workspace.FileStore
	// Runtime runs the turns; nil is the adk runtime with its defaults.
	Runtime assistantruntime.Runtime
	// Readers reads a workspace's ai.railgrid.ai kinds (Models, their
	// providers and Secrets, Skills) as the add-on; nil builds a client on
	// the workspace's config.
	Readers func(ctx context.Context, cluster string) (client.Reader, error)
	// Sandbox is the development sandbox (development.Server): a turn's
	// change to a working copy is synced into it, and the runtime, preview
	// and workflow tools reach it. UseSandbox sets it after New, for a server
	// that builds the sandbox's verbs after the assistant. Nil offers none
	// of those tools.
	Sandbox Sandbox
	// Sources are the other parts' tools.
	Sources []Source
	// KCP is how a turn reaches the mcp resources of the add-ons bound in
	// the Project's workspace: kcp's address and how to trust it. Any
	// credential in it is dropped; every request carries a token of the
	// Project's ServiceAccount. Nil offers no add-on's tools.
	KCP *rest.Config
	// Worker and LeaseTTL tune the engine; zero is its default.
	Worker   string
	LeaseTTL time.Duration
	// Stream tunes the events verbs.
	Stream stream.Options
	// TitleModel builds the chat model a session's title is asked of after
	// its first turn; nil is adk.NewChatModel.
	TitleModel TitleModel
	// Attachments keeps the files people attach to a conversation, and the
	// preview screenshots a turn takes. Nil serves no attachments verb, and
	// a capture is not kept.
	Attachments *attachments.Service
}

// Assistant is the engine with the apps add-on's hooks, and its verbs.
type Assistant struct {
	opts   Options
	engine *assistantengine.Engine
	shared http.Handler
	addons *tools.AddonEndpoints

	mu      sync.Mutex
	readers map[string]cachedReader
	// sandbox is the development sandbox (UseSandbox).
	sandbox atomic.Pointer[sandboxRef]
}

type sandboxRef struct{ Sandbox }

// PreviewResolver resolves a project's development preview target
// (development.Server).
type PreviewResolver interface {
	PreviewOf(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) (development.AuthorizePreviewResponse, bool, error)
}

// Sandbox is what a turn asks of the development sandbox
// (development.Server).
type Sandbox interface {
	PreviewResolver
	PreviewServes(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, revision uint64) error
	Runtime(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, rc development.RuntimeCall) (development.RuntimeAnswer, error)
	Restart(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, component string) (map[string]json.RawMessage, error)
}

type cachedReader struct {
	config *rest.Config
	reader client.Reader
}

// New builds the Assistant.
func New(opts Options) (*Assistant, error) {
	if opts.Store == nil || opts.Workspaces == nil {
		return nil, errors.New("apps assistant: Store and Workspaces are required")
	}
	if opts.Runtime == nil {
		opts.Runtime = adk.New(adk.Options{})
	}
	a := &Assistant{opts: opts, readers: map[string]cachedReader{}}
	if opts.Sandbox != nil {
		a.UseSandbox(opts.Sandbox)
	}
	if opts.KCP != nil {
		addons, err := tools.NewAddonEndpoints(opts.KCP, appsv1alpha1.APIExportName)
		if err != nil {
			return nil, fmt.Errorf("apps assistant: reaching kcp: %w", err)
		}
		a.addons = addons
	}
	e, err := assistantengine.New(assistantengine.Config{
		Store:    opts.Store,
		Runtimes: map[string]assistantruntime.Runtime{adk.Name: opts.Runtime},
		Worker:   opts.Worker,
		LeaseTTL: opts.LeaseTTL,
		Hooks: assistantengine.Hooks{
			Policy:      policy,
			PrepareTurn: a.prepare,
			// A turn's status reaches its Session through the store's turn
			// notifications (controllers/session); the end titles it.
			OnTurnEnd: a.onTurnEnd,
		},
	})
	if err != nil {
		return nil, err
	}
	a.engine = e
	a.shared = sharedverbs.New(sharedverbs.Options{
		Engine: e, AddOn: appsv1alpha1.Owner,
		Group: appsv1alpha1.GroupName, Version: appsv1alpha1.Version, Resource: verbs.ProjectsResource, Kind: OwnerKind,
		Scope: a.verbScope, Ready: a.ready, Stream: opts.Stream,
	})
	return a, nil
}

// UseSandbox sets the development sandbox.
func (a *Assistant) UseSandbox(s Sandbox) { a.sandbox.Store(&sandboxRef{s}) }

// devSandbox is the development sandbox, or nil.
func (a *Assistant) devSandbox() Sandbox {
	if ref := a.sandbox.Load(); ref != nil {
		return ref.Sandbox
	}
	return nil
}

// Engine is the engine underneath, for tests.
func (a *Assistant) Engine() *assistantengine.Engine { return a.engine }

// RunRecovery resumes, every interval until ctx ends, the turns whose
// worker died: every replica runs it.
func (a *Assistant) RunRecovery(ctx context.Context, interval time.Duration) {
	a.engine.RunRecovery(ctx, interval)
}

// Close stops this replica's turns, for another to recover.
func (a *Assistant) Close() { a.engine.Close() }

// policy: a session is its creator's alone. Nobody else sees it, and nobody
// else may act in it, whatever kcp let them do to the Project.
func policy(assistant.Scope) assistantengine.Policy {
	return assistantengine.Policy{
		Visibility:   assistant.VisibilityPrivate,
		ForbidShared: true,
		MayAct: func(v assistant.Viewer, s assistant.Session) bool {
			return v.System || (v.User != "" && v.User == s.CreatedBy)
		},
	}
}

// scopeOf is a Project's scope: its workspace, name and incarnation.
func scopeOf(cluster string, p *appsv1alpha1.Project) assistant.Scope {
	return assistant.Scope{Cluster: cluster, OwnerKind: OwnerKind, Owner: p.Name, OwnerUID: string(p.UID)}
}

// project reads the Project of a scope, as the add-on: the incarnation the
// scope names and no other. One on its way out is gone.
func (a *Assistant) project(ctx context.Context, scope assistant.Scope) (verbs.Workspace, *appsv1alpha1.Project, error) {
	ws, err := a.opts.Workspaces.For(ctx, scope.Cluster)
	if err != nil {
		return verbs.Workspace{}, nil, err
	}
	p := &appsv1alpha1.Project{}
	err = ws.Client.Get(ctx, client.ObjectKey{Name: scope.Owner}, p)
	switch {
	case apierrors.IsNotFound(err):
		return ws, nil, fmt.Errorf("project %q: %w", scope.Owner, assistantstore.ErrNotFound)
	case err != nil:
		return ws, nil, err
	case scope.OwnerUID != "" && string(p.UID) != scope.OwnerUID, p.DeletionTimestamp != nil:
		return ws, nil, fmt.Errorf("project %q: %w", scope.Owner, assistantstore.ErrNotFound)
	}
	return ws, p, nil
}

// ready refuses a turn on a Project that is not Ready: until it has a
// Model and its identity may use it (controllers.Readiness), a person's
// message would only fail. The error wraps sharedverbs.ErrNotReady and names
// the first condition that is not True.
func (a *Assistant) ready(ctx context.Context, scope assistant.Scope) error {
	_, p, err := a.project(ctx, scope)
	if err != nil {
		return err
	}
	return NotReady(p)
}

// NotReady is nil for a Project whose Ready condition is True, else an error
// wrapping sharedverbs.ErrNotReady that says which condition holds it back.
func NotReady(p *appsv1alpha1.Project) error {
	if apimeta.IsStatusConditionTrue(p.Status.Conditions, appsv1alpha1.ProjectConditionReady) {
		return nil
	}
	// Ready is the conjunction of these; the project's other conditions
	// (its source, its sandbox) do not hold a turn back.
	for _, t := range []string{appsv1alpha1.ProjectConditionIdentityReady, appsv1alpha1.ProjectConditionModelAssigned, appsv1alpha1.ProjectConditionPermissionsReady} {
		if c := apimeta.FindStatusCondition(p.Status.Conditions, t); c != nil && c.Status != metav1.ConditionTrue {
			return fmt.Errorf("project %q is %w: %s: %s", p.Name, sharedverbs.ErrNotReady, c.Type, c.Message)
		}
	}
	return fmt.Errorf("project %q is %w: its conditions are not reconciled yet", p.Name, sharedverbs.ErrNotReady)
}

// verbScope is the Project a shared verb is on.
func (a *Assistant) verbScope(ctx context.Context, req virtualworkspace.Request) (assistant.Scope, error) {
	_, p, err := a.project(ctx, assistant.Scope{Cluster: req.Cluster, OwnerKind: OwnerKind, Owner: req.Name})
	if err != nil {
		return assistant.Scope{}, err
	}
	return scopeOf(req.Cluster, p), nil
}

// readerScheme has the kinds a turn reads of the ai add-on, and core/v1 for
// their Secrets.
var readerScheme = func() *runtime.Scheme {
	s := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(s))
	utilruntime.Must(aiv1alpha1.AddToScheme(s))
	return s
}()

// reader reads a workspace's ai.railgrid.ai kinds as the add-on.
func (a *Assistant) reader(ctx context.Context, cluster string) (client.Reader, error) {
	if a.opts.Readers != nil {
		return a.opts.Readers(ctx, cluster)
	}
	ws, err := a.opts.Workspaces.For(ctx, cluster)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if cached, ok := a.readers[cluster]; ok && cached.config == ws.Config {
		return cached.reader, nil
	}
	c, err := client.New(ws.Config, client.Options{Scheme: readerScheme})
	if err != nil {
		return nil, err
	}
	a.readers[cluster] = cachedReader{config: ws.Config, reader: c}
	return c, nil
}
