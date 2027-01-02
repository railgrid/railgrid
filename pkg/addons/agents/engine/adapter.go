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
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/stream"
	assistanttitle "github.com/railgrid/railgrid/pkg/addons/ai/assistant/title"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/verbs"
	appsbackend "github.com/railgrid/railgrid/pkg/addons/apps/backend"
	"github.com/railgrid/railgrid/pkg/addons/sdk/turnauth"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// Options builds the add-on's Adapter.
type Options struct {
	// Hooks are the add-on's side of every turn. Required.
	Hooks *Hooks
	// Store is the assistant store. Required.
	Store assistantstore.Store
	// Runtimes are the assistant runtimes a turn may run on, by name: the
	// model runtime at least (runtime/model.Name).
	Runtimes map[string]runtime.Runtime
	// KCP is how a turn reaches the mcp resources of the add-ons bound in
	// its workspace: kcp's address and how to trust it. Any credential in
	// it is dropped; every request carries the Agent's token. Nil offers no
	// add-on's tools.
	KCP *rest.Config
	// Worker and LeaseTTL tune the engine (engine.Config); zero is its
	// default.
	Worker   string
	LeaseTTL time.Duration
	// Stream tunes the events verb.
	Stream stream.Options
	// FetchClient replaces web_fetch's guarded client, for tests.
	FetchClient *http.Client
	// HubExternalURL is kcp's public address, as an edge reaches it: where a
	// harness finds its agent's self-configuration tools (the add-on's mcp
	// resource). Empty gives a harness none.
	HubExternalURL string
	// Backends are where the Studio's search and browser are
	// (apps/backend): the zero value is the workspace's own Instances.
	Backends appsbackend.Backends
	// TitleModel builds the chat model queried to name an untitled session
	// after its first turn; nil uses assistant/model.New.
	TitleModel assistanttitle.ModelFunc
	// SigningKey signs per-turn, per-addon HMAC turnTokens for resolve-turn.
	SigningKey []byte
	// TurnSigner signs short-lived Ed25519 turn assertions (X-Railgrid-Turn-Assertion)
	// attached to outbound workspace add-on MCP calls.
	TurnSigner turnauth.Signer
}

// Adapter is the assistant engine with the agents add-on's hooks: what
// serve.go runs, the Run reconciler starts turns with and the virtual
// workspace mounts the chat verbs of.
type Adapter struct {
	engine      *assistantengine.Engine
	store       assistantstore.Store
	hooks       *Hooks
	runtimes    map[string]runtime.Runtime
	addons      *addonEndpoints
	fetchClient *http.Client
	backends    appsbackend.Backends
	verbs       http.Handler
	hubURL      string
	titleModel  assistanttitle.ModelFunc
	signingKey  []byte
	turnSigner  turnauth.Signer

	titleCtx            context.Context
	titleCancel         context.CancelFunc
	titleMu             sync.Mutex
	titleClosed         bool
	titleInFlight       map[string]struct{}
	harnessTitleActive  map[string]bool
	harnessTitlePending map[string]harnessTitleJob
	titleWG             sync.WaitGroup

	projectLockMu        sync.Mutex
	projectLocks         map[string]*sessionProjectLock
	ensureSessionMu      sync.Mutex
	ensureSessionLocks   map[string]*sessionProjectLock
	codePRCacheMu        sync.Mutex
	codePRCache          map[string]codePRCacheEntry
	codePRFlight         singleflight.Group
	sessionFilesResolver func(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent) (folderFilesResolver, error)
	now                  func() time.Time
	visInvalidatorMu     sync.RWMutex
	visInvalidator       func(cluster, sessionID string)
}

// SetVisibilityInvalidator registers a callback invoked whenever a session's
// visibility changes (e.g. private -> shared promotion) so per-replica gateway
// caches can retire stale entries immediately.
func (a *Adapter) SetVisibilityInvalidator(fn func(cluster, sessionID string)) {
	a.visInvalidatorMu.Lock()
	a.visInvalidator = fn
	a.visInvalidatorMu.Unlock()
}

func (a *Adapter) sessionVisibilityLookup(scope assistant.Scope, sessionID string) func(context.Context) (assistant.Visibility, error) {
	if a.store == nil || sessionID == "" {
		return nil
	}
	return func(ctx context.Context) (assistant.Visibility, error) {
		sess, err := a.store.GetSession(ctx, scope, assistant.Viewer{System: true}, sessionID)
		if err != nil {
			return "", err
		}
		return sess.Visibility, nil
	}
}

type sessionProjectLock struct {
	mu   sync.Mutex
	refs int
}

var _ Engine = (*Adapter)(nil)

// New builds the Adapter.
func New(opts Options) (*Adapter, error) {
	if opts.Hooks == nil || opts.Store == nil {
		return nil, errors.New("agents engine: Hooks and Store are required")
	}
	titleCtx, titleCancel := context.WithCancel(context.Background())
	a := &Adapter{
		store:               opts.Store,
		hooks:               opts.Hooks,
		runtimes:            opts.Runtimes,
		fetchClient:         opts.FetchClient,
		backends:            opts.Backends,
		hubURL:              strings.TrimRight(strings.TrimSpace(opts.HubExternalURL), "/"),
		titleModel:          opts.TitleModel,
		signingKey:          append([]byte(nil), opts.SigningKey...),
		turnSigner:          opts.TurnSigner,
		titleCtx:            titleCtx,
		titleCancel:         titleCancel,
		titleInFlight:       map[string]struct{}{},
		harnessTitleActive:  map[string]bool{},
		harnessTitlePending: map[string]harnessTitleJob{},
	}
	if opts.KCP != nil {
		addons, err := newAddonEndpoints(opts.KCP)
		if err != nil {
			titleCancel()
			return nil, fmt.Errorf("agents engine: reaching kcp: %w", err)
		}
		addons.turnSigner = opts.TurnSigner
		a.addons = addons
	}
	e, err := assistantengine.New(assistantengine.Config{
		Store:    opts.Store,
		Runtimes: opts.Runtimes,
		Worker:   opts.Worker,
		LeaseTTL: opts.LeaseTTL,
		Hooks: assistantengine.Hooks{
			// No status hooks: a turn's changes reach its Run through the
			// assistant store's turn feed (store.WatchTurns), which wakes the
			// Run reconciler on the leader, whichever replica runs the turn.
			Policy:           a.policy,
			PrepareTurn:      a.prepare,
			OnTurnEnd:        a.onTurnEnd,
			OnSessionEdited:  a.onSessionEdited,
			OnSessionDeleted: a.onSessionDeleted,
		},
	})
	if err != nil {
		titleCancel()
		return nil, err
	}
	a.engine = e
	a.verbs = verbs.New(verbs.Options{
		Engine: e, AddOn: agentsv1alpha1.Owner,
		Group: agentsv1alpha1.GroupName, Version: agentsv1alpha1.Version, Resource: "agents", Kind: OwnerKind,
		Scope: a.scope, Ready: opts.Hooks.Ready, Stream: opts.Stream,
	})
	return a, nil
}

// Engine is the assistant engine underneath, for tests and for recovery.
func (a *Adapter) Engine() *assistantengine.Engine { return a.engine }

// Verbs is the chat verbs' handler.
func (a *Adapter) Verbs() http.Handler { return a.verbs }

// RunRecovery resumes, every interval until ctx ends, the turns whose
// worker died: on any replica, since every one runs it.
func (a *Adapter) RunRecovery(ctx context.Context, interval time.Duration) {
	a.engine.RunRecovery(ctx, interval)
}

// Close stops this replica's turns for another to recover.
func (a *Adapter) Close() {
	a.titleMu.Lock()
	a.titleClosed = true
	a.titleMu.Unlock()
	a.titleCancel()
	a.engine.Close()
	a.titleWG.Wait()
	a.codePRCacheMu.Lock()
	a.codePRCache = nil
	a.codePRCacheMu.Unlock()
}

// system is the viewer the add-on acts as: a Run's start, a cancel.
func system(actor string) assistant.Viewer { return assistant.Viewer{System: true, User: actor} }

// Start begins the turn of a Run, idempotently. A Run that names no session
// gets one of its own, named after it, so a start repeated after a crash
// finds the session and in it the turn.
func (a *Adapter) Start(ctx context.Context, req StartRequest) (assistant.Turn, error) {
	actor := req.Actor
	if actor == "" {
		actor = "system"
	}
	viewer := system(actor)
	id := req.SessionID
	if id == "" && req.ClientRequestID != "" {
		id = ownSession(req.ClientRequestID)
	}
	_, isSubagent := ParseSubagentSettings(req.Settings)
	wantPrivateSubagent := isSubagent && req.Visibility == assistant.VisibilityPrivate
	vis := assistant.VisibilityShared
	createdBy := actor
	if wantPrivateSubagent {
		if !req.SubagentAuthorized {
			return assistant.Turn{}, fmt.Errorf("%w: private subagent run requires a verified delegation grant", assistantengine.ErrInvalid)
		}
		if strings.TrimSpace(req.Owner) == "" {
			return assistant.Turn{}, fmt.Errorf("%w: private subagent run requires an owner", assistantengine.ErrInvalid)
		}
		vis = assistant.VisibilityPrivate
		createdBy = strings.TrimSpace(req.Owner)
	}
	turnOwner := ""
	if wantPrivateSubagent {
		turnOwner = createdBy
	}
	allowExisting := func(sess assistant.Session) (bool, string) {
		existingSub, ok := ParseSubagentSettings(sess.Settings)
		if !ok {
			return sess.Visibility == assistant.VisibilityShared, ""
		}
		owner := strings.TrimSpace(existingSub.Owner)
		if owner == "" {
			owner = sess.CreatedBy
		}
		pAgent := strings.TrimSpace(existingSub.ParentAgentRef)
		if pAgent == "" {
			pAgent = req.Scope.Owner
		}
		turnUser := ""
		if sess.Visibility == assistant.VisibilityPrivate {
			turnUser = owner
		}
		if req.SubagentAuthSignature != "" && VerifySubagentContinuationSignature(a.signingKey, SubagentAuthTuple{
			Cluster:         req.Scope.Cluster,
			AgentUID:        req.Scope.OwnerUID,
			RunName:         req.RunName,
			RunUID:          req.RunUID,
			ParentAgent:     pAgent,
			ParentSessionID: existingSub.ParentSessionID,
			Owner:           owner,
			Visibility:      string(sess.Visibility),
			SessionID:       sess.ID,
		}, req.SubagentAuthSignature) {
			if sess.Visibility == assistant.VisibilityPrivate && owner == "" {
				return false, ""
			}
			return true, turnUser
		}
		if req.SubagentAuthorized {
			if sess.Visibility == assistant.VisibilityShared {
				return true, ""
			}
			if owner != "" && owner == strings.TrimSpace(req.Owner) {
				return true, owner
			}
		}
		return false, ""
	}
	switch sess, err := a.engine.Session(ctx, req.Scope, viewer, id); {
	case id != "" && err == nil:
		allowed, resolvedOwner := allowExisting(sess)
		if !allowed {
			return assistant.Turn{}, fmt.Errorf("%w: runs cannot continue a private session", assistantengine.ErrInvalid)
		}
		if resolvedOwner != "" {
			turnOwner = resolvedOwner
		}
		if err := a.persistSubagentModelEffort(ctx, req.Scope, viewer, sess, req.Model, req.ReasoningEffort); err != nil {
			return assistant.Turn{}, err
		}
	case id == "" || errors.Is(err, assistantstore.ErrNotFound):
		session, err := a.engine.CreateSession(ctx, req.Scope, viewer, assistantengine.SessionSpec{
			ID: id, Title: SessionTitle(req.Title, MaxSessionTitleRunes), Visibility: vis, Model: strings.TrimSpace(req.Model), Settings: req.Settings, CreatedBy: createdBy,
		})
		if errors.Is(err, assistantstore.ErrExists) {
			existing, gerr := a.engine.Session(ctx, req.Scope, viewer, id)
			if gerr != nil {
				return assistant.Turn{}, fmt.Errorf("reading existing session for run: %w", gerr)
			}
			allowed, resolvedOwner := allowExisting(existing)
			if !allowed {
				return assistant.Turn{}, fmt.Errorf("%w: runs cannot continue a private session", assistantengine.ErrInvalid)
			}
			if resolvedOwner != "" {
				turnOwner = resolvedOwner
			}
			if err := a.persistSubagentModelEffort(ctx, req.Scope, viewer, existing, req.Model, req.ReasoningEffort); err != nil {
				return assistant.Turn{}, err
			}
		} else if err != nil {
			return assistant.Turn{}, fmt.Errorf("creating the run's session: %w", err)
		}
		if id == "" {
			id = session.ID
		}
	default:
		return assistant.Turn{}, err
	}
	turnViewer := viewer
	if turnOwner != "" {
		turnViewer = system(turnOwner)
	}
	turn, err := a.engine.StartTurn(ctx, req.Scope, turnViewer, id, assistantengine.TurnRequest{
		Content: req.Input, ClientRequestID: req.ClientRequestID, Trigger: req.Trigger,
	})
	if err != nil {
		return assistant.Turn{}, err
	}
	// StartTurn answers with the turn as admitted; by now it runs.
	if now, err := a.engine.Turn(ctx, req.Scope, viewer, id, turn.ID); err == nil {
		turn = now
	}
	return turn, nil
}

// persistSubagentModelEffort updates a delegated subagent session's persisted
// model and reasoning effort so resumed turns and drilled-in chats keep using
// the switched ACP configuration.
func (a *Adapter) persistSubagentModelEffort(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, sess assistant.Session, model, effort string) error {
	model = strings.TrimSpace(model)
	effort = strings.TrimSpace(effort)
	if model == "" && effort == "" {
		return nil
	}
	sub, ok := ParseSubagentSettings(sess.Settings)
	if !ok || sub.Subagent == nil {
		return nil
	}
	var upd assistantstore.SessionUpdate
	if model != "" {
		if !agentsv1alpha1.ValidHarnessModelID(model) {
			return fmt.Errorf("%w: invalid harness model id %q", assistantengine.ErrInvalid, model)
		}
		upd.Model = &model
	}
	patch := map[string]any{}
	if model != "" && sub.Subagent.Model != model {
		nextSub := sub.Subagent.DeepCopy()
		nextSub.Model = model
		patch["subagent"] = nextSub
	}
	if effort != "" {
		if !reasoningEffortPattern.MatchString(effort) {
			return fmt.Errorf("%w: invalid reasoning effort %q", assistantengine.ErrInvalid, effort)
		}
		targetModel := model
		if targetModel == "" {
			targetModel = strings.TrimSpace(sess.Model)
		}
		if targetModel != "" {
			byModel := map[string]string{}
			var parsed struct {
				ReasoningEffortByModel map[string]string `json:"reasoningEffortByModel"`
			}
			if len(sess.Settings) > 0 {
				_ = json.Unmarshal(sess.Settings, &parsed)
				for k, v := range parsed.ReasoningEffortByModel {
					byModel[k] = v
				}
			}
			byModel[targetModel] = effort
			patch["reasoningEffortByModel"] = byModel
		}
		patch["reasoningEffort"] = effort
	} else if model != "" {
		// Clear top-level reasoningEffort when switching models without an explicit effort
		// so the previous model's effort does not leak via sessionReasoningEffort fallback.
		patch["reasoningEffort"] = ""
	}
	if len(patch) > 0 {
		rawPatch, err := json.Marshal(patch)
		if err != nil {
			return err
		}
		upd.SettingsPatch = rawPatch
	}
	if upd.Model == nil && len(upd.SettingsPatch) == 0 {
		return nil
	}
	_, err := a.engine.EditSession(ctx, scope, viewer, sess.ID, upd)
	return err
}

// Interrupt stops a turn as the system.
func (a *Adapter) Interrupt(ctx context.Context, scope assistant.Scope, sessionID, turnID string) (assistant.Turn, error) {
	return a.engine.Interrupt(ctx, scope, system("system"), sessionID, turnID)
}

// Respond answers a request a turn of the scope's waits on, as the system
// on behalf of by (a channel's sender), and resumes the turn: what a slash
// command in a chat does.
func (a *Adapter) Respond(ctx context.Context, scope assistant.Scope, sessionID, requestID string, resp assistantengine.Response, by string) (assistant.Request, error) {
	return a.engine.Respond(ctx, scope, system(by), sessionID, requestID, resp)
}

// policy: human chat sessions start private to their creator (create-session
// can choose shared, or edit-session can promote private -> shared one-way).
// Shared sessions allow everyone kcp let through to a chat verb to act.
func (a *Adapter) policy(assistant.Scope) assistantengine.Policy {
	return assistantengine.Policy{
		Visibility: a.hooks.DefaultVisibility(),
		MayAct: func(v assistant.Viewer, s assistant.Session) bool {
			return v.System || (v.User != "" && (s.Visibility == assistant.VisibilityShared || v.User == s.CreatedBy))
		},
	}
}

// onSessionDeleted takes a deleted session's delegation grants and tracked pull
// requests with it: an add-on granted the session may not wake what is gone,
// nor hold a grant a session of the same ID made later would answer to.
func (a *Adapter) onSessionDeleted(ctx context.Context, scope assistant.Scope, id string) {
	if a.hooks == nil || a.hooks.Store == nil || scope.Owner == "" || id == "" {
		return
	}
	logger := klog.FromContext(ctx)
	if err := a.hooks.Store.DeleteDelegationGrantsBySession(ctx, scope.Cluster, scope.Owner, id); err != nil {
		logger.Error(err, "deleting a deleted session's delegation grants", "cluster", scope.Cluster, "agent", scope.Owner, "session", id)
	}
	if err := a.hooks.Store.DeleteSessionPullRequestsBySession(ctx, scope.Cluster, scope.Owner, id); err != nil {
		logger.Error(err, "deleting a deleted session's pull requests", "cluster", scope.Cluster, "agent", scope.Owner, "session", id)
	}
}

// onSessionEdited cascades a one-way private -> shared promotion to any
// private Side Questions or delegated subagent sessions attached to the
// promoted parent session (including cross-agent subagent workers).
// It also allows the creator (or system) to retry a shared edit-session call to
// promote any straggling private child sessions.
func (a *Adapter) onSessionEdited(ctx context.Context, viewer assistant.Viewer, before, after assistant.Session, update assistantstore.SessionUpdate) error {
	if before.Visibility != after.Visibility {
		a.visInvalidatorMu.RLock()
		inv := a.visInvalidator
		a.visInvalidatorMu.RUnlock()
		if inv != nil {
			inv(after.Scope.Cluster, after.ID)
		}
	}
	if IsHiddenChildSession(after.Settings) {
		return nil
	}
	isPromotion := before.Visibility == assistant.VisibilityPrivate && after.Visibility == assistant.VisibilityShared
	isRetry := before.Visibility == assistant.VisibilityShared &&
		after.Visibility == assistant.VisibilityShared &&
		update.Visibility != nil &&
		*update.Visibility == assistant.VisibilityShared &&
		(viewer.System || (viewer.User != "" && viewer.User == after.CreatedBy))
	if !isPromotion && !isRetry {
		return nil
	}
	type promoTarget struct {
		scope assistant.Scope
		id    string
	}
	var toPromote []promoTarget
	collectFrom := func(targetScope assistant.Scope, kind string) error {
		for _, archived := range []bool{false, true} {
			continueToken := ""
			for {
				page, err := a.engine.Sessions(ctx, targetScope, viewer, assistantstore.ListSessionsOptions{
					Archived:      archived,
					Visibility:    assistant.VisibilityPrivate,
					IncludeHidden: true,
					SettingsMatch: map[string]string{
						"kind":            kind,
						"parentSessionId": after.ID,
					},
					Limit:    assistantstore.MaxLimit,
					Continue: continueToken,
				})
				if err != nil {
					return err
				}
				for _, sess := range page.Sessions {
					if sess.ID == after.ID || sess.Visibility != assistant.VisibilityPrivate {
						continue
					}
					if kind == "side-question" {
						sq, ok := parseSideQuestionSettings(sess.Settings)
						if !ok || strings.TrimSpace(sq.ParentSessionID) != after.ID {
							continue
						}
					} else {
						sub, ok := ParseSubagentSettings(sess.Settings)
						if !ok || strings.TrimSpace(sub.ParentSessionID) != after.ID {
							continue
						}
						effectiveParent := strings.TrimSpace(sub.ParentAgentRef)
						if effectiveParent == "" {
							effectiveParent = targetScope.Owner
						}
						if effectiveParent != after.Scope.Owner {
							continue
						}
					}
					toPromote = append(toPromote, promoTarget{scope: targetScope, id: sess.ID})
				}
				if page.Continue == "" {
					break
				}
				continueToken = page.Continue
			}
		}
		return nil
	}
	if err := collectFrom(after.Scope, "side-question"); err != nil {
		return err
	}
	scopes, err := a.clusterAgentScopes(ctx, after.Scope.Cluster, nil)
	if err != nil {
		// Fall back to the parent's own agent scope when cluster listing is unavailable.
		scopes = []assistant.Scope{after.Scope}
	}
	for _, sc := range scopes {
		if err := collectFrom(sc, sessionKindSubagent); err != nil {
			return err
		}
	}
	shared := assistant.VisibilityShared
	var errs []error
	for _, t := range toPromote {
		if _, err := a.engine.EditSession(ctx, t.scope, viewer, t.id, assistantstore.SessionUpdate{
			Visibility: &shared,
		}); err != nil && !errors.Is(err, assistantstore.ErrNotFound) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// scope is the Agent a chat verb is on, read as the add-on: its workspace,
// name and incarnation.
func (a *Adapter) scope(ctx context.Context, req virtualworkspace.Request) (assistant.Scope, error) {
	c, err := a.hooks.workspace(ctx, req.Cluster)
	if err != nil {
		return assistant.Scope{}, err
	}
	var agent agentsv1alpha1.Agent
	err = c.Get(ctx, types.NamespacedName{Name: req.Name}, &agent)
	if apierrors.IsNotFound(err) || (err == nil && agent.DeletionTimestamp != nil) {
		return assistant.Scope{}, fmt.Errorf("agent %q: %w", req.Name, assistantstore.ErrNotFound)
	}
	if err != nil {
		return assistant.Scope{}, err
	}
	return assistant.Scope{Cluster: req.Cluster, OwnerKind: OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}, nil
}

// Purge deletes what a deleted Agent left outside kcp: its turns are
// interrupted and its sessions deleted (assistantengine.Engine.PurgeOwner,
// which fails with ErrTurnStopping while a turn another replica runs has not
// stopped yet), then its attachments and its memory notes. Every step is
// idempotent, so the Agent's finalizer calls it again until it succeeds.
func (a *Adapter) Purge(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent) error {
	scope := assistant.Scope{Cluster: cluster, OwnerKind: OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	if err := a.engine.PurgeOwner(ctx, scope); err != nil {
		return err
	}
	if a.hooks.Attachments != nil {
		if err := a.hooks.Attachments.PurgeScope(ctx, scope); err != nil {
			return err
		}
	}
	if a.hooks.Store != nil {
		if err := a.hooks.Store.DeleteMemories(ctx, cluster, string(agent.UID)); err != nil {
			return fmt.Errorf("deleting the agent's memory: %w", err)
		}
		if err := a.hooks.Store.DeleteDelegationGrantsByAgent(ctx, cluster, agent.Name); err != nil {
			return fmt.Errorf("deleting the agent's delegation grants: %w", err)
		}
		if err := a.hooks.Store.DeleteSessionPullRequestsByAgent(ctx, cluster, agent.Name); err != nil {
			return fmt.Errorf("deleting the agent's pull requests: %w", err)
		}
	}
	return nil
}

// MaxSessionTitleRunes bounds an explicit session title, matching the CRD
// MaxLength and run API rune validation.
const MaxSessionTitleRunes = 200

// SessionTitle returns the trimmed first line of s clipped to at most maxRunes
// Unicode code points without splitting a rune.
func SessionTitle(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return strings.TrimSpace(s[:i])
		}
		count++
	}
	return s
}
