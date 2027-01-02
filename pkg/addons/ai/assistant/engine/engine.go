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

// Package engine runs assistant turns: it admits them, runs each detached
// under a lease in the store, and writes every change of state to the
// session's journal, which is what clients replay. An add-on plugs in with
// Hooks (who may do what, and what a turn runs with) and serves the Engine
// through the verbs package.
//
// Any number of Engines may share one store. A turn runs on the Engine that
// holds its lease; one whose worker died is picked up by Recover on any of
// them, from its last checkpoint. A turn that waits on a person holds no
// lease, so whichever Engine receives the answer resumes it.
package engine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

var (
	// ErrForbidden is a viewer who may see a session but not act in it.
	ErrForbidden = errors.New("not permitted in this session")
	// ErrNoActiveTurn is a steer, interrupt or answer for a session with no
	// turn to take it.
	ErrNoActiveTurn = errors.New("no active turn")
	// ErrTurnWaitingInput is a steer attempted while the active turn is parked
	// waiting on a user question (RequestInput).
	ErrTurnWaitingInput = errors.New("turn is waiting for user input")
	// ErrCancelParked is returned when a parked remote turn (e.g. a coding
	// harness waiting on input) cannot be canceled before superseding it.
	ErrCancelParked = errors.New("could not cancel the open question on the edge runner")
	// ErrInvalid is a request the engine refuses before touching anything.
	ErrInvalid = errors.New("invalid request")
)

const supersededQuestionToolResult = "[The user did not submit the question form and instead sent the next message in chat.]"

// Config configures an Engine.
type Config struct {
	Store    store.Store
	Runtimes map[string]runtime.Runtime
	Hooks    Hooks
	// Worker names this Engine as a lease owner: unique per process.
	// Default: the host name and a random suffix.
	Worker string
	// LeaseTTL is how long a turn's lease lasts unrenewed; default 30s. A
	// dead worker's turns are recovered this long after it died.
	LeaseTTL time.Duration
	// CoalesceInterval and CoalesceBytes bound how streamed text is batched
	// into item.delta events: whichever comes first. CoalesceInterval also
	// bounds how running subagent snapshot updates are coalesced into
	// item.updated events. Default 250ms and 2KiB.
	CoalesceInterval time.Duration
	CoalesceBytes    int
}

// Hooks are what the add-on decides.
type Hooks struct {
	// Policy is the scope's rules; nil is DefaultPolicy(private).
	Policy func(scope assistant.Scope) Policy
	// PrepareTurn says what a turn runs with. It is called when the turn
	// starts and again on every resume, so a turn always runs with what its
	// owner may use now. Required.
	PrepareTurn func(ctx context.Context, t TurnContext) (Plan, error)
	// OnTurnEnd is told about a turn that completed, failed or was
	// interrupted; it runs detached and its failures are its own.
	OnTurnEnd func(ctx context.Context, session assistant.Session, turn assistant.Turn)
	// OnTurnStatus is told when a turn starts or resumes running, and when it
	// parks on a person, with the request it waits on. It runs on the turn's
	// own goroutine, so it should be quick; its failures are its own.
	OnTurnStatus func(ctx context.Context, session assistant.Session, turn assistant.Turn, waitingOn *assistant.Request)
	// OnSessionEdited runs after EditSession persists UpdateSession and journals
	// EventSessionUpdated. When it returns an error, EditSession returns both
	// the updated session and that error so callers know the primary edit has
	// already taken effect while post-edit side effects failed; implementations
	// should be idempotent for retry.
	OnSessionEdited func(ctx context.Context, viewer assistant.Viewer, before, after assistant.Session, update store.SessionUpdate) error
	// OnSessionDeleted runs after DiscardSession or PurgeSession deleted a
	// session from the store: what hung off the session outside the store
	// goes with it. Its failures are its own; the deletion stands.
	OnSessionDeleted func(ctx context.Context, scope assistant.Scope, id string)
}

// Policy is who may do what in a scope's sessions.
type Policy struct {
	// Visibility is a new session's, unless its creator chooses.
	Visibility assistant.Visibility
	// ForbidShared rejects creating or promoting sessions to VisibilityShared.
	ForbidShared bool
	// MayAct reports whether a viewer who can see a session may start
	// turns, steer, interrupt, answer and edit there. nil: its creator and
	// the system only.
	MayAct func(viewer assistant.Viewer, session assistant.Session) bool
}

// DefaultPolicy gives new sessions visibility and lets only their creator
// (and the system) act in them. Agents share sessions; apps keep them
// private.
func DefaultPolicy(visibility assistant.Visibility) Policy {
	return Policy{Visibility: visibility}
}

func (p Policy) mayAct(v assistant.Viewer, s assistant.Session) bool {
	if p.MayAct != nil {
		return p.MayAct(v, s)
	}
	return v.System || (v.User != "" && v.User == s.CreatedBy)
}

// TurnContext is what PrepareTurn is told.
type TurnContext struct {
	Session assistant.Session
	Turn    assistant.Turn
	// Input is the user message that opened the turn; its Data is what the
	// add-on passed with it (TurnRequest.Data), skills to load, say.
	Input assistant.Item
	// Resuming is set on every call after the first.
	Resuming bool
	// HasCheckpoint is set when the turn already has runtime checkpoint state
	// and will resume an existing run rather than start from scratch.
	HasCheckpoint bool
}

// Plan is what a turn runs with.
type Plan struct {
	// Runtime names one of Config.Runtimes; empty is the session's, else
	// "model".
	Runtime string
	// Model and Fallbacks are Model names, resolved with Resolve
	// (tools.Workspace.Model checks the owner may use each).
	Model     string
	Fallbacks []string
	Resolve   func(ctx context.Context, name string) (resolve.Settings, error)
	// System is the system prompt; the tool sources' instructions follow.
	System []string
	// TurnSystem holds volatile per-turn system instructions kept out of the
	// session-invariant System prefix; tool sources' TurnInstructions follow.
	TurnSystem []string
	// Sources yield the turn's tools. One that fails to open is reported
	// as a notice and left out, so a dead server costs its tools only.
	Sources    []tools.Source
	Middleware []tools.Middleware
	// Approver decides about calls; nil is tools.DefaultApprover.
	Approver tools.Approver
	Limits   runtime.Limits
	// Timeout bounds each stretch the turn runs: from its start, or a
	// resume, to its end or its next park. Time spent waiting on a person
	// does not count. Zero is none.
	Timeout time.Duration
	// RuntimeConfig is handed to the runtime as Input.Config: what only that
	// runtime understands, such as the edge, harness and credential of a
	// harness turn. Never stored.
	RuntimeConfig any
	// Hydrate reads the attachments of the conversation's user messages for
	// a model request (runtime.Input.Hydrate): the add-on keeps the bytes,
	// and decides whose a turn may see. Nil sends the messages without them.
	Hydrate func(ctx context.Context, attachments []string) (runtime.Hydrated, error)
}

// Engine runs turns. Safe for concurrent use.
type Engine struct {
	cfg  Config
	base context.Context
	stop context.CancelCauseFunc

	mu      sync.Mutex
	running map[string]*runner
	wg      sync.WaitGroup

	// respondStaleLeaseWait bounds how long Respond and
	// trySupersedeWaitingQuestion wait on a non-supersede/non-respond parking
	// lease before falling through or returning ErrTurnActive (default 2s).
	respondStaleLeaseWait time.Duration
}

// errShutdown cancels the turns of an Engine that is closing. Their leases
// lapse and another Engine recovers them; nothing is written as failed.
var errShutdown = errors.New("engine shutting down")

// New is an Engine.
func New(cfg Config) (*Engine, error) {
	if cfg.Store == nil || cfg.Hooks.PrepareTurn == nil || len(cfg.Runtimes) == 0 {
		return nil, errors.New("engine: Store, Hooks.PrepareTurn and a runtime are required")
	}
	if cfg.Worker == "" {
		host, _ := os.Hostname()
		cfg.Worker = host + "-" + rand.Text()[:8]
	}
	if cfg.LeaseTTL <= 0 {
		cfg.LeaseTTL = 30 * time.Second
	}
	if cfg.CoalesceInterval <= 0 {
		cfg.CoalesceInterval = 250 * time.Millisecond
	}
	if cfg.CoalesceBytes <= 0 {
		cfg.CoalesceBytes = 2 << 10
	}
	base, stop := context.WithCancelCause(context.Background())
	return &Engine{cfg: cfg, base: base, stop: stop, running: map[string]*runner{}, respondStaleLeaseWait: 2 * time.Second}, nil
}

// Close stops this Engine's turns without finishing them, for another
// Engine to recover, and waits for them to let go.
func (e *Engine) Close() {
	e.stop(errShutdown)
	e.wg.Wait()
}

func (e *Engine) policy(scope assistant.Scope) Policy {
	if e.cfg.Hooks.Policy != nil {
		return e.cfg.Hooks.Policy(scope)
	}
	return DefaultPolicy(assistant.VisibilityPrivate)
}

// SessionSpec is a new session.
type SessionSpec struct {
	// ID is generated when empty.
	ID    string
	Title string
	// Visibility is the policy's when empty.
	Visibility assistant.Visibility
	Runtime    string
	Model      string
	Settings   json.RawMessage
	// CreatedBy names the creator for a system viewer, which has no user.
	CreatedBy string
}

// CreateSession creates a session for viewer.
func (e *Engine) CreateSession(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, spec SessionSpec) (assistant.Session, error) {
	createdBy := viewer.User
	if viewer.System && spec.CreatedBy != "" {
		createdBy = spec.CreatedBy
	}
	if createdBy == "" {
		return assistant.Session{}, fmt.Errorf("%w: a session needs a creator", ErrInvalid)
	}
	pol := e.policy(scope)
	if spec.Visibility == "" {
		spec.Visibility = pol.Visibility
	}
	if spec.Visibility == assistant.VisibilityShared && pol.ForbidShared {
		return assistant.Session{}, fmt.Errorf("%w: shared sessions are not allowed", ErrInvalid)
	}
	if spec.Runtime != "" && e.cfg.Runtimes[spec.Runtime] == nil {
		return assistant.Session{}, fmt.Errorf("%w: unknown runtime %q", ErrInvalid, spec.Runtime)
	}
	if !viewer.System && len(spec.Settings) > 0 {
		spec.Settings = stripServerOwnedSettings(sanitizeJSONForGuard(spec.Settings))
	}
	session, err := e.cfg.Store.CreateSession(ctx, assistant.Session{
		Scope: scope, ID: spec.ID, CreatedBy: createdBy, Visibility: spec.Visibility,
		Title: spec.Title, Runtime: spec.Runtime, Model: spec.Model, Settings: spec.Settings,
	})
	if err != nil {
		return assistant.Session{}, err
	}
	if err := e.event(ctx, scope.Cluster, session.ID, "", "", assistant.EventSessionCreated, map[string]any{"session": session}); err != nil {
		return assistant.Session{}, err
	}
	return session, nil
}

// Session is a session viewer can see.
func (e *Engine) Session(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, id string) (assistant.Session, error) {
	return e.cfg.Store.GetSession(ctx, scope, viewer, id)
}

// Sessions pages the sessions viewer can see.
func (e *Engine) Sessions(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, opts store.ListSessionsOptions) (store.SessionPage, error) {
	return e.cfg.Store.ListSessions(ctx, scope, viewer, opts)
}

// actable is a session viewer can see and act in.
func (e *Engine) actable(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, id string) (assistant.Session, error) {
	session, err := e.cfg.Store.GetSession(ctx, scope, viewer, id)
	if err != nil {
		return assistant.Session{}, err
	}
	if !e.policy(scope).mayAct(viewer, session) {
		return assistant.Session{}, ErrForbidden
	}
	return session, nil
}

// EditSession updates a session. Visibility can only be promoted one-way
// from private to shared by the session's creator (or system).
//
// Hooks.OnSessionEdited runs after UpdateSession persists and
// EventSessionUpdated is journaled; if journaling or the hook fails,
// EditSession still returns the committed session alongside the error.
func (e *Engine) EditSession(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, id string, update store.SessionUpdate) (assistant.Session, error) {
	before, err := e.actable(ctx, scope, viewer, id)
	if err != nil {
		return assistant.Session{}, err
	}
	if update.Visibility != nil {
		switch *update.Visibility {
		case assistant.VisibilityPrivate, assistant.VisibilityShared:
		default:
			return assistant.Session{}, fmt.Errorf("%w: unknown visibility %q", ErrInvalid, *update.Visibility)
		}
		if *update.Visibility != before.Visibility {
			if !viewer.System && (viewer.User == "" || viewer.User != before.CreatedBy) {
				return assistant.Session{}, ErrForbidden
			}
			if before.Visibility == assistant.VisibilityShared && *update.Visibility == assistant.VisibilityPrivate {
				return assistant.Session{}, fmt.Errorf("%w: a shared session cannot be made private", ErrInvalid)
			}
			if *update.Visibility == assistant.VisibilityShared && e.policy(scope).ForbidShared {
				return assistant.Session{}, fmt.Errorf("%w: shared sessions are not allowed", ErrInvalid)
			}
		}
	}
	if !viewer.System {
		update.Settings = sanitizeJSONForGuard(update.Settings)
		update.SettingsPatch = sanitizeJSONForGuard(update.SettingsPatch)
		var err error
		update.Settings, update.SettingsPatch, err = reconcileEditSettings(before.Settings, update.Settings, update.SettingsPatch, update.Title != nil)
		if err != nil {
			return assistant.Session{}, err
		}
	}
	session, err := e.cfg.Store.UpdateSession(ctx, scope, id, update)
	if err != nil {
		return assistant.Session{}, err
	}
	if err := e.event(ctx, scope.Cluster, id, "", "", assistant.EventSessionUpdated, map[string]any{"session": session}); err != nil {
		return session, err
	}
	if e.cfg.Hooks.OnSessionEdited != nil {
		if err := e.cfg.Hooks.OnSessionEdited(ctx, viewer, before, session, update); err != nil {
			return session, err
		}
	}
	return session, nil
}

var serverOwnedSubagentKeys = []string{
	"kind",
	"owner",
	"subagent",
	"parentSessionId",
	"parentAgentRef",
	"parentItemSeq",
}

func deleteFoldedKeys(obj map[string]any, names ...string) bool {
	changed := false
	for k := range obj {
		for _, name := range names {
			if strings.EqualFold(k, name) {
				delete(obj, k)
				changed = true
				break
			}
		}
	}
	return changed
}

func deleteNonCanonicalFoldedKeys(obj map[string]any, canonical string) bool {
	changed := false
	for k := range obj {
		if k != canonical && strings.EqualFold(k, canonical) {
			delete(obj, k)
			changed = true
		}
	}
	return changed
}

func hasFoldedSubagentKind(obj map[string]any) bool {
	for k, v := range obj {
		if strings.EqualFold(k, "kind") {
			if s, ok := v.(string); ok && strings.TrimSpace(s) == "subagent" {
				return true
			}
		}
	}
	return false
}

func foldedValue(obj map[string]any, name string) (any, bool) {
	if v, ok := obj[name]; ok {
		return v, true
	}
	for k, v := range obj {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return nil, false
}

func stripServerOwnedSettings(raw json.RawMessage) json.RawMessage {
	var obj map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &obj) != nil || obj == nil {
		return raw
	}
	changed := deleteFoldedKeys(obj, "autoTitle", "owner", "subagent")
	if hasFoldedSubagentKind(obj) {
		if deleteFoldedKeys(obj, "kind", "parentSessionId", "parentAgentRef", "parentItemSeq") {
			changed = true
		}
	}
	if !changed {
		return raw
	}
	next, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return next
}

// preserveServerSubagentFields restores any server-owned subagent metadata
// from beforeObj into obj (or removes forged subagent keys when beforeObj is
// not a server-created subagent session). Returns true if obj was mutated.
func preserveServerSubagentFields(beforeObj, obj map[string]any) bool {
	changed := false
	if hasFoldedSubagentKind(beforeObj) {
		for _, k := range serverOwnedSubagentKeys {
			if deleteNonCanonicalFoldedKeys(obj, k) {
				changed = true
			}
			if bv, ok := beforeObj[k]; ok {
				cur, exists := obj[k]
				if !exists || !jsonValuesEqual(cur, bv) {
					obj[k] = bv
					changed = true
				}
			} else if _, exists := obj[k]; exists {
				delete(obj, k)
				changed = true
			}
		}
		return changed
	}
	if deleteFoldedKeys(obj, "owner", "subagent") {
		changed = true
	}
	if hasFoldedSubagentKind(obj) {
		if deleteFoldedKeys(obj, "kind", "parentSessionId", "parentAgentRef", "parentItemSeq") {
			changed = true
		}
	}
	return changed
}

func jsonValuesEqual(a, b any) bool {
	ab, aerr := json.Marshal(a)
	bb, berr := json.Marshal(b)
	return aerr == nil && berr == nil && string(ab) == string(bb)
}

func reconcileServerOwnedSettingsPatch(beforeRaw, patchRaw json.RawMessage) json.RawMessage {
	if len(patchRaw) == 0 {
		return patchRaw
	}
	var patchObj map[string]any
	if json.Unmarshal(patchRaw, &patchObj) != nil || patchObj == nil {
		return patchRaw
	}
	var beforeObj map[string]any
	if len(beforeRaw) > 0 {
		_ = json.Unmarshal(beforeRaw, &beforeObj)
	}
	changed := deleteNonCanonicalFoldedKeys(patchObj, "autoTitle")
	if _, exists := patchObj["autoTitle"]; exists {
		if bv, ok := foldedValue(beforeObj, "autoTitle"); ok {
			if ba, ok := bv.(string); ok && strings.TrimSpace(ba) != "" {
				if cur, cok := patchObj["autoTitle"].(string); !cok || cur != strings.TrimSpace(ba) {
					patchObj["autoTitle"] = strings.TrimSpace(ba)
					changed = true
				}
			} else {
				delete(patchObj, "autoTitle")
				changed = true
			}
		} else {
			delete(patchObj, "autoTitle")
			changed = true
		}
	}
	if deleteFoldedKeys(patchObj, "owner", "subagent") {
		changed = true
	}
	if hasFoldedSubagentKind(patchObj) || hasFoldedSubagentKind(beforeObj) {
		if deleteFoldedKeys(patchObj, "kind", "parentSessionId", "parentAgentRef", "parentItemSeq") {
			changed = true
		}
	}
	if !changed {
		return patchRaw
	}
	if len(patchObj) == 0 {
		return nil
	}
	next, err := json.Marshal(patchObj)
	if err != nil {
		return patchRaw
	}
	return next
}

var escapedNULJSON = []byte(`\u0000`)

// sanitizeJSONForGuard mirrors storeutil.SanitizeJSON so server-owned key/value
// checks see the exact JSON strings that the store will persist (preventing
// \u0000 / NUL smuggling past stripServerOwnedSettings and reconcileEditSettings).
// It iterates to a fixed point so split sequences like \u\x000000 cannot
// synthesize \u0000 on a single pass.
func sanitizeJSONForGuard(raw json.RawMessage) json.RawMessage {
	cur := raw
	for range 4 {
		next := sanitizeJSONForGuardOnce(cur)
		if bytes.Equal(next, cur) {
			return next
		}
		cur = next
	}
	return cur
}

func sanitizeJSONForGuardOnce(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	if !bytes.ContainsRune(raw, 0) && !bytes.Contains(raw, escapedNULJSON) && utf8.Valid(raw) {
		return raw
	}
	var out bytes.Buffer
	out.Grow(len(raw))
	inString := false
	for i := 0; i < len(raw); {
		b := raw[i]
		if b == 0 {
			i++
			continue
		}
		if b >= utf8.RuneSelf {
			r, size := utf8.DecodeRune(raw[i:])
			if r == utf8.RuneError && size == 1 {
				out.WriteString("\uFFFD")
				i++
				continue
			}
			out.Write(raw[i : i+size])
			i += size
			continue
		}
		if inString {
			if b == '\\' {
				if i+6 <= len(raw) && bytes.Equal(raw[i+1:i+6], escapedNULJSON[1:]) {
					i += 6
					continue
				}
				if i+1 < len(raw) {
					next := raw[i+1]
					if next == 0 {
						i += 2
						continue
					}
					if next >= utf8.RuneSelf {
						out.WriteByte(b)
						i++
						continue
					}
					out.WriteByte(b)
					out.WriteByte(next)
					i += 2
					continue
				}
				out.WriteByte(b)
				i++
				continue
			}
			if b == '"' {
				inString = false
			}
			out.WriteByte(b)
			i++
			continue
		}
		if b == '"' {
			inString = true
		}
		out.WriteByte(b)
		i++
	}
	return out.Bytes()
}

func reconcileEditSettings(beforeRaw, updateRaw, patchRaw json.RawMessage, titleEdited bool) (json.RawMessage, json.RawMessage, error) {
	var beforeObj map[string]any
	if len(beforeRaw) > 0 {
		_ = json.Unmarshal(beforeRaw, &beforeObj)
	}
	beforeHasAuto := false
	if beforeObj != nil {
		_, beforeHasAuto = beforeObj["autoTitle"]
	}
	beforeKind, _ := beforeObj["kind"].(string)
	beforeHasProtected := strings.TrimSpace(beforeKind) == "subagent" || (beforeHasAuto && !titleEdited)

	// SettingsPatch path: never synthesize update.Settings alongside SettingsPatch.
	if len(patchRaw) > 0 && updateRaw == nil {
		var rawPatchObj map[string]any
		if err := json.Unmarshal(patchRaw, &rawPatchObj); err != nil || rawPatchObj == nil {
			if titleEdited && beforeHasAuto {
				return nil, nil, fmt.Errorf("%w: settingsPatch must be a JSON object", ErrInvalid)
			}
			return nil, patchRaw, nil
		}
		reconciledPatch := reconcileServerOwnedSettingsPatch(beforeRaw, patchRaw)
		if titleEdited && beforeHasAuto {
			merged := make(map[string]any, len(beforeObj))
			for k, v := range beforeObj {
				if k != "autoTitle" {
					merged[k] = v
				}
			}
			var patchObj map[string]any
			if len(reconciledPatch) > 0 {
				if err := json.Unmarshal(reconciledPatch, &patchObj); err != nil || patchObj == nil {
					return nil, nil, fmt.Errorf("%w: settingsPatch must be a JSON object", ErrInvalid)
				}
				for k, v := range patchObj {
					merged[k] = v
				}
			}
			preserveServerSubagentFields(beforeObj, merged)
			deleteFoldedKeys(merged, "autoTitle")
			out, err := json.Marshal(merged)
			if err != nil {
				return updateRaw, patchRaw, err
			}
			return out, nil, nil
		}
		return nil, reconciledPatch, nil
	}

	if updateRaw != nil {
		trimmed := bytes.TrimSpace(updateRaw)
		if bytes.Equal(trimmed, []byte("null")) || len(trimmed) == 0 {
			if beforeHasProtected {
				updateRaw = json.RawMessage(`{}`)
			}
		} else if len(trimmed) > 0 && trimmed[0] != '{' && (beforeHasProtected || (beforeHasAuto && titleEdited)) {
			return nil, nil, fmt.Errorf("%w: settings must be a JSON object", ErrInvalid)
		}
	}
	return reconcileServerOwnedSettings(beforeRaw, updateRaw, titleEdited), reconcileServerOwnedSettingsPatch(beforeRaw, patchRaw), nil
}

// reconcileServerOwnedSettings protects server-owned "autoTitle" and subagent
// metadata from non-system EditSession callers:
//   - Any non-system title edit strips "autoTitle" so manual renames lock out
//     subsequent auto-title refinements (even if renamed to the same text).
//   - Settings-only edits preserve an existing non-empty "autoTitle" and reject
//     forged "autoTitle" values, leaving non-object/invalid JSON untouched so
//     storeutil.SessionUpdate reports ErrInvalid.
//   - Subagent ownership/context fields ("owner", "subagent", "kind": "subagent")
//     can never be forged, overwritten, or deleted by non-system callers.
func reconcileServerOwnedSettings(beforeRaw, updateRaw json.RawMessage, titleEdited bool) json.RawMessage {
	beforeAuto := ""
	beforeHasAuto := false
	var beforeObj map[string]any
	if len(beforeRaw) > 0 && json.Unmarshal(beforeRaw, &beforeObj) == nil && beforeObj != nil {
		if v, exists := beforeObj["autoTitle"]; exists {
			beforeHasAuto = true
			if s, ok := v.(string); ok {
				beforeAuto = strings.TrimSpace(s)
			}
		}
	}

	if titleEdited {
		if len(updateRaw) == 0 {
			if !beforeHasAuto {
				return updateRaw
			}
			out := make(map[string]any, len(beforeObj))
			for k, v := range beforeObj {
				if k != "autoTitle" {
					out[k] = v
				}
			}
			next, err := json.Marshal(out)
			if err != nil {
				return updateRaw
			}
			return next
		}
		var obj map[string]any
		if json.Unmarshal(updateRaw, &obj) != nil || obj == nil {
			return updateRaw
		}
		deleteFoldedKeys(obj, "autoTitle")
		preserveServerSubagentFields(beforeObj, obj)
		next, err := json.Marshal(obj)
		if err != nil {
			return updateRaw
		}
		return next
	}

	if len(updateRaw) == 0 {
		return updateRaw
	}
	var obj map[string]any
	if json.Unmarshal(updateRaw, &obj) != nil || obj == nil {
		return updateRaw
	}
	changed := preserveServerSubagentFields(beforeObj, obj)
	if deleteNonCanonicalFoldedKeys(obj, "autoTitle") {
		changed = true
	}
	if beforeAuto != "" {
		if cur, ok := obj["autoTitle"].(string); !ok || cur != beforeAuto {
			obj["autoTitle"] = beforeAuto
			changed = true
		}
	} else if _, exists := obj["autoTitle"]; exists {
		delete(obj, "autoTitle")
		changed = true
	}
	if !changed {
		return updateRaw
	}
	next, err := json.Marshal(obj)
	if err != nil {
		return updateRaw
	}
	return next
}

// DiscardSession deletes a session that has no active turn.
func (e *Engine) DiscardSession(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, id string) error {
	if _, err := e.actable(ctx, scope, viewer, id); err != nil {
		return err
	}
	if _, err := e.cfg.Store.ActiveTurn(ctx, scope.Cluster, id); err == nil {
		return fmt.Errorf("session %s: %w", id, store.ErrTurnActive)
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err := e.cfg.Store.DeleteSession(ctx, scope, id); err != nil {
		return err
	}
	e.sessionDeleted(ctx, scope, id)
	return nil
}

func (e *Engine) sessionDeleted(ctx context.Context, scope assistant.Scope, id string) {
	if e.cfg.Hooks.OnSessionDeleted != nil {
		e.cfg.Hooks.OnSessionDeleted(ctx, scope, id)
	}
}

// ErrTurnStopping is a purge that found a turn still running somewhere: it
// was asked to stop, and the purge is to be tried again once it has.
var ErrTurnStopping = errors.New("a turn of the session is stopping")

// PurgeSession deletes a session whatever its state, as the system: what the
// finalizer of the object the session belongs to calls. An active turn is
// interrupted first; one that stops at once is finished and the session
// deleted, one another engine runs is asked to stop and the call fails with
// ErrTurnStopping, so the caller retries (with backoff) once it has. The
// session's attachments lose it and are collected by the attachments'
// sweep (attachments.Service.SweepOnce). A session that is gone is not an
// error, so a finalizer that runs again is idempotent.
func (e *Engine) PurgeSession(ctx context.Context, scope assistant.Scope, id string) error {
	if _, err := e.cfg.Store.GetSession(ctx, scope, assistant.Viewer{System: true}, id); errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	active, err := e.cfg.Store.ActiveTurn(ctx, scope.Cluster, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return err
	default:
		turn, err := e.interrupt(ctx, scope, id, active.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("stopping turn %s of session %s: %w", active.ID, id, err)
		}
		if err == nil && turn.Status.Active() {
			return fmt.Errorf("turn %s of session %s: %w", active.ID, id, ErrTurnStopping)
		}
	}
	if err := e.cfg.Store.DeleteSession(ctx, scope, id); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	e.sessionDeleted(ctx, scope, id)
	return nil
}

// PurgeOwner is PurgeSession for every session of the scope, archived or
// not: what an owner object's finalizer calls before it lets the object
// go. Every session it can delete is deleted, then ErrTurnStopping (or the
// first other error) says to call it again.
func (e *Engine) PurgeOwner(ctx context.Context, scope assistant.Scope) error {
	var errs []error
	for _, archived := range []bool{false, true} {
		cont := ""
		for {
			page, err := e.cfg.Store.ListSessions(ctx, scope, assistant.Viewer{System: true}, store.ListSessionsOptions{Archived: archived, IncludeHidden: true, Limit: store.MaxLimit, Continue: cont})
			if err != nil {
				return fmt.Errorf("listing the sessions of %s %s: %w", scope.OwnerKind, scope.Owner, err)
			}
			for _, s := range page.Sessions {
				if err := e.PurgeSession(ctx, scope, s.ID); err != nil {
					errs = append(errs, err)
				}
			}
			if page.Continue == "" {
				break
			}
			cont = page.Continue
		}
	}
	return errors.Join(errs...)
}

// Items pages the transcript of a session viewer can see.
func (e *Engine) Items(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, id string, opts store.ListOptions) ([]assistant.Item, error) {
	if _, err := e.cfg.Store.GetSession(ctx, scope, viewer, id); err != nil {
		return nil, err
	}
	return e.cfg.Store.ListItems(ctx, scope.Cluster, id, opts)
}

// Snapshot atomically reads a session's transcript page, turn metadata, pending
// requests, active-turn extension events, and consistent journal EventSeq.
func (e *Engine) Snapshot(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, id string, opts store.ListOptions) (assistant.SessionSnapshot, error) {
	snap, err := e.cfg.Store.SessionSnapshot(ctx, scope, viewer, id, opts)
	if err != nil {
		return assistant.SessionSnapshot{}, err
	}
	for i := range snap.Turns {
		snap.Turns[i] = view(snap.Turns[i])
	}
	return snap, nil
}

// Events returns up to limit journal events after the sequence.
func (e *Engine) Events(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, id string, after int64, limit int) ([]assistant.Event, error) {
	if _, err := e.cfg.Store.GetSession(ctx, scope, viewer, id); err != nil {
		return nil, err
	}
	return e.cfg.Store.ListEvents(ctx, scope.Cluster, id, after, limit)
}

// Watch wakes when a session viewer can see may have new events; see
// store.Store.Watch.
func (e *Engine) Watch(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, id string) (<-chan struct{}, func(), error) {
	if _, err := e.cfg.Store.GetSession(ctx, scope, viewer, id); err != nil {
		return nil, nil, err
	}
	return e.cfg.Store.Watch(ctx, scope.Cluster, id)
}

// WatchEphemeral subscribes to live-only events for a session viewer can see;
// see store.Store.WatchEphemeral.
func (e *Engine) WatchEphemeral(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, id string) (<-chan assistant.Event, func(), error) {
	if _, err := e.cfg.Store.GetSession(ctx, scope, viewer, id); err != nil {
		return nil, nil, err
	}
	return e.cfg.Store.WatchEphemeral(ctx, scope.Cluster, id)
}

// TurnRequest starts a turn.
type TurnRequest struct {
	Content string
	// Data rides on the user message item, for PrepareTurn.
	Data json.RawMessage
	// ClientRequestID makes the start idempotent.
	ClientRequestID string
	// Trigger is what started the turn: empty for a person.
	Trigger string
	Mode    string
	// Attachments are uploads (store.PutAttachment) the message carries, by
	// id: drafts of the scope that the turn's actor uploaded. Starting the
	// turn binds them to the session, and their ids ride on the message's
	// Data as "attachments", so Data must then be a JSON object or empty.
	Attachments []string
}

// StartTurn admits a turn and runs it detached. A request with a client
// request id that already started a turn returns that turn.
func (e *Engine) StartTurn(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, sessionID string, req TurnRequest) (assistant.Turn, error) {
	turn, _, err := e.startTurn(ctx, scope, viewer, sessionID, req, false)
	return turn, err
}

// StartTurnWithItem admits a turn like StartTurn and also returns its
// persisted opening user_message item when available.
func (e *Engine) StartTurnWithItem(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, sessionID string, req TurnRequest) (assistant.Turn, *assistant.Item, error) {
	return e.startTurn(ctx, scope, viewer, sessionID, req, true)
}

func (e *Engine) openingInputItem(ctx context.Context, scope assistant.Scope, sessionID, turnID string) *assistant.Item {
	item, err := e.cfg.Store.GetItem(ctx, scope.Cluster, sessionID, inputItemID(turnID))
	if err != nil {
		return nil
	}
	return &item
}

func (e *Engine) startTurn(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, sessionID string, req TurnRequest, wantItem bool) (assistant.Turn, *assistant.Item, error) {
	if strings.TrimSpace(req.Content) == "" {
		return assistant.Turn{}, nil, fmt.Errorf("%w: a turn needs content", ErrInvalid)
	}
	session, err := e.actable(ctx, scope, viewer, sessionID)
	if err != nil {
		return assistant.Turn{}, nil, err
	}
	actor := viewer.User
	var actorGroups []string
	if actor != "" && !viewer.System {
		actorGroups = slices.Clone(viewer.Groups)
	}
	if actor == "" {
		if viewer.System {
			actor = "system"
		} else {
			actor = session.CreatedBy
		}
	}
	if len(req.Attachments) > 0 {
		if req.Data, err = withAttachments(req.Data, req.Attachments); err != nil {
			return assistant.Turn{}, nil, err
		}
		if err := e.checkAttachments(ctx, scope, actor, sessionID, req.Attachments); err != nil {
			return assistant.Turn{}, nil, err
		}
	}
	ck, err := json.Marshal(checkpoint{Scope: scope})
	if err != nil {
		return assistant.Turn{}, nil, err
	}
	createTurn := func() (assistant.Turn, bool, error) {
		return e.cfg.Store.CreateTurn(ctx, assistant.Turn{
			Cluster: scope.Cluster, SessionID: sessionID, Actor: actor, ActorGroups: actorGroups, Trigger: req.Trigger,
			ClientRequestID: req.ClientRequestID, Mode: req.Mode,
			Status: assistant.TurnQueued, Checkpoint: ck,
		})
	}
	turn, created, err := createTurn()
	if errors.Is(err, store.ErrTurnActive) && req.Trigger == "" {
		superseded, serr := e.trySupersedeWaitingQuestion(ctx, session, actor)
		if serr != nil {
			return assistant.Turn{}, nil, serr
		}
		if superseded {
			turn, created, err = createTurn()
		}
	}
	if err != nil || !created {
		if err != nil {
			return assistant.Turn{}, nil, err
		}
		if !wantItem {
			return view(turn), nil, nil
		}
		return view(turn), e.openingInputItem(ctx, scope, sessionID, turn.ID), nil
	}
	for _, id := range req.Attachments {
		if _, err := e.cfg.Store.BindAttachment(ctx, scope, id, sessionID, turn.ID); err != nil {
			return assistant.Turn{}, nil, fmt.Errorf("attachment %s: %w", id, err)
		}
	}
	item, err := e.cfg.Store.AppendItem(ctx, assistant.Item{
		Cluster: scope.Cluster, SessionID: sessionID, ID: inputItemID(turn.ID), TurnID: turn.ID,
		Type: assistant.ItemUserMessage, Role: string(runtime.RoleUser), Status: assistant.ItemCompleted,
		Content: req.Content, Data: req.Data,
	})
	if err != nil {
		return assistant.Turn{}, nil, err
	}
	emitStart := func(eventCtx context.Context, t assistant.Turn) error {
		if err := e.event(eventCtx, scope.Cluster, sessionID, t.ID, "", assistant.EventTurnStarted, map[string]any{"turn": view(t)}); err != nil {
			return err
		}
		return e.event(eventCtx, scope.Cluster, sessionID, t.ID, item.ID, assistant.EventItemCompleted, map[string]any{"item": item})
	}
	launched, ok, err := e.launchWith(ctx, turn, nil, emitStart)
	if err != nil {
		return assistant.Turn{}, nil, err
	}
	if ok {
		return view(launched), &item, nil
	}
	if err := emitStart(ctx, turn); err != nil {
		return assistant.Turn{}, nil, err
	}
	return view(turn), &item, nil
}

// pendingWaitingRequest returns the pending Request referenced by a waiting
// turn's checkpoint, or nil when none matches.
func (e *Engine) pendingWaitingRequest(ctx context.Context, scope assistant.Scope, turn assistant.Turn) *assistant.Request {
	if turn.Status != assistant.TurnWaiting {
		return nil
	}
	ck, err := readCheckpoint(turn.Checkpoint)
	if err != nil || ck.RequestID == "" {
		return nil
	}
	req, err := e.cfg.Store.GetRequest(ctx, scope, ck.RequestID)
	if err != nil || req.State != assistant.RequestPending || req.TurnID != turn.ID {
		return nil
	}
	return &req
}

// trySupersedeWaitingQuestion cancels a parked interactive RequestInput turn
// and finishes it cleanly so a new interactive StartTurn can take over the
// session slot. Returns (false, nil) when the active turn is not eligible or
// lost a race to Respond/Interrupt; returns an error only when remote
// cancellation or storage fails (fail-closed, leaving TurnWaiting intact).
func (e *Engine) trySupersedeWaitingQuestion(ctx context.Context, session assistant.Session, actor string) (bool, error) {
	scope := session.Scope
	leaseOwner := e.cfg.Worker + ":supersede:" + rand.Text()[:8]
	waitDur := e.respondStaleLeaseWait
	if waitDur <= 0 {
		waitDur = 2 * time.Second
	}
	parkDeadline := time.Now().Add(waitDur)
	var leased assistant.Turn
	for {
		active, err := e.cfg.Store.ActiveTurn(ctx, scope.Cluster, session.ID)
		if errors.Is(err, store.ErrNotFound) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if active.Status != assistant.TurnWaiting || active.Trigger != "" || active.CancelRequested {
			return false, nil
		}
		req := e.pendingWaitingRequest(ctx, scope, active)
		if req == nil || req.Kind != assistant.RequestInput {
			return false, nil
		}
		if e.runnerOf(scope.Cluster, active.ID) == nil {
			l, lerr := e.cfg.Store.AcquireLease(ctx, scope.Cluster, active.ID, leaseOwner, e.cfg.LeaseTTL)
			if lerr == nil {
				leased = l
				break
			}
			if errors.Is(lerr, store.ErrTurnNotActive) {
				continue
			}
			if !errors.Is(lerr, store.ErrLeaseHeld) {
				return false, lerr
			}
			if cur, gerr := e.cfg.Store.GetTurn(ctx, scope.Cluster, active.ID); gerr == nil {
				if strings.Contains(cur.LeaseOwner, ":respond:") || strings.Contains(cur.LeaseOwner, ":supersede:") {
					return false, nil
				}
			}
		}
		if time.Now().After(parkDeadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	releaseLease := func() {
		_, _ = e.cfg.Store.ReleaseLease(context.WithoutCancel(ctx), leased.Cluster, leased.ID, leaseOwner)
	}
	if leased.Status != assistant.TurnWaiting || leased.Trigger != "" || leased.CancelRequested {
		releaseLease()
		return false, nil
	}
	req := e.pendingWaitingRequest(ctx, scope, leased)
	if req == nil || req.Kind != assistant.RequestInput {
		releaseLease()
		return false, nil
	}
	ck, err := readCheckpoint(leased.Checkpoint)
	if err != nil {
		releaseLease()
		return false, err
	}

	r := e.newRunner(session, leased)
	defer r.close()

	if e.needsRemoteCancel(session, leased) {
		name := ck.Runtime
		if name == "" {
			name = session.Runtime
		}
		pc, ok := e.cfg.Runtimes[name].(runtime.ParkedCanceler)
		if !ok {
			releaseLease()
			return false, nil
		}
		opening, err := r.findInput(ctx)
		if err != nil {
			releaseLease()
			return false, err
		}
		plan, err := e.cfg.Hooks.PrepareTurn(ctx, TurnContext{
			Session: session, Turn: view(leased), Input: opening, Resuming: true, HasCheckpoint: len(ck.State) > 0,
		})
		if err != nil {
			releaseLease()
			return false, fmt.Errorf("preparing parked cancel: %w", err)
		}
		in, closeSources, err := r.inputWithOptions(ctx, plan, true)
		defer closeSources()
		if err != nil {
			releaseLease()
			return false, err
		}
		if err := pc.CancelParked(ctx, r.rtTurn, ck.State, in); err != nil {
			releaseLease()
			return false, fmt.Errorf("%w: %w", ErrCancelParked, err)
		}
	}

	commitCtx := context.WithoutCancel(ctx)
	supersededData := mustJSON(map[string]any{"superseded": true})
	resolved, err := e.cfg.Store.ResolveRequest(commitCtx, scope, req.ID, store.Resolution{
		State: assistant.RequestCanceled, Response: supersededData, ResolvedBy: actor,
	})
	if errors.Is(err, store.ErrAlreadyResolved) {
		releaseLease()
		return false, nil
	}
	if err != nil {
		releaseLease()
		return false, err
	}
	_ = e.settleRequest(commitCtx, resolved)

	if resolved.CallID != "" {
		if toolItem, gerr := e.cfg.Store.GetItem(commitCtx, scope.Cluster, session.ID, toolItemID(leased.ID, resolved.CallID)); gerr == nil && toolItem.Status == assistant.ItemInProgress {
			if updated, uerr := e.cfg.Store.UpdateItem(commitCtx, assistant.Item{
				Cluster: scope.Cluster, SessionID: session.ID, ID: toolItem.ID,
				TurnID: toolItem.TurnID, Type: toolItem.Type, Role: toolItem.Role, Phase: toolItem.Phase,
				Status: assistant.ItemCompleted, Content: supersededQuestionToolResult, Data: toolItem.Data,
			}); uerr == nil {
				_ = e.event(commitCtx, scope.Cluster, session.ID, leased.ID, updated.ID, assistant.EventItemCompleted, map[string]any{"item": updated})
			}
		}
	}

	r.settleOpenSubagents(commitCtx, assistant.TurnCompleted)
	if err := r.update(commitCtx, func(t *assistant.Turn) {
		t.Status = assistant.TurnCompleted
		t.FinishedAt = time.Now()
		t.RunningSince = time.Time{}
		t.Result = supersededData
	}); err != nil {
		releaseLease()
		return false, err
	}
	turn := view(r.current())
	_ = e.event(commitCtx, scope.Cluster, session.ID, turn.ID, "", assistant.EventUsage, map[string]any{"usage": turn.Usage})
	_ = e.event(commitCtx, scope.Cluster, session.ID, turn.ID, "", assistant.EventTurnCompleted, map[string]any{"turn": turn})
	recordTurnMetric(r.runtimeName(), turn.Status, turnDuration(turn))
	if hook := e.cfg.Hooks.OnTurnEnd; hook != nil {
		hook(commitCtx, session, turn)
	}
	return true, nil
}

// SteerRequest is a user message sent into a running turn.
type SteerRequest struct {
	// TurnID, when set, must be the active turn.
	TurnID          string
	Content         string
	ClientRequestID string
	// AllowWaitingInput lets programmatic callers (such as a parent agent
	// steering a delegated subagent) queue a steer item while the turn is
	// parked on a RequestInput instead of rejecting with ErrTurnWaitingInput.
	AllowWaitingInput bool
}

// Steer queues a message for the active turn, which takes it before its
// next model request.
func (e *Engine) Steer(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, sessionID string, req SteerRequest) (assistant.Item, error) {
	if strings.TrimSpace(req.Content) == "" {
		return assistant.Item{}, fmt.Errorf("%w: a steer needs content", ErrInvalid)
	}
	if _, err := e.actable(ctx, scope, viewer, sessionID); err != nil {
		return assistant.Item{}, err
	}
	active, err := e.cfg.Store.ActiveTurn(ctx, scope.Cluster, sessionID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && req.TurnID != "" && req.TurnID != active.ID) {
		return assistant.Item{}, ErrNoActiveTurn
	}
	if err != nil {
		return assistant.Item{}, err
	}
	if !req.AllowWaitingInput && active.Status == assistant.TurnWaiting {
		if req := e.pendingWaitingRequest(ctx, scope, active); req != nil && req.Kind == assistant.RequestInput {
			return assistant.Item{}, ErrTurnWaitingInput
		}
	}
	id := "s-" + active.ID + "-" + rand.Text()[:10]
	if req.ClientRequestID != "" {
		id = "s-" + active.ID + "-" + req.ClientRequestID
	}
	actor := viewer.User
	if actor == "" && viewer.System {
		actor = "system"
	}
	data, _ := json.Marshal(steerData{Steer: true, Actor: actor})
	item, err := e.cfg.Store.AppendItem(ctx, assistant.Item{
		Cluster: scope.Cluster, SessionID: sessionID, ID: id, TurnID: active.ID,
		Type: assistant.ItemUserMessage, Role: string(runtime.RoleUser), Status: assistant.ItemCompleted,
		Content: req.Content, Data: data,
	})
	if err != nil {
		return assistant.Item{}, err
	}
	if err := e.event(ctx, scope.Cluster, sessionID, active.ID, item.ID, assistant.EventTurnSteered, map[string]any{"item": item}); err != nil {
		return assistant.Item{}, err
	}
	if r := e.runnerOf(scope.Cluster, active.ID); r != nil {
		r.notifySteer()
	}
	return item, nil
}

// Interrupt stops a turn: it sets the durable cancel flag, which whichever
// Engine runs the turn obeys at its next safe point, and stops it at once
// when it runs here. A turn waiting on a person, or one nobody runs, is
// finished on the spot.
func (e *Engine) Interrupt(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, sessionID, turnID string) (assistant.Turn, error) {
	if _, err := e.actable(ctx, scope, viewer, sessionID); err != nil {
		return assistant.Turn{}, err
	}
	return e.interrupt(ctx, scope, sessionID, turnID)
}

// interrupt is Interrupt once the viewer may act in the session.
func (e *Engine) interrupt(ctx context.Context, scope assistant.Scope, sessionID, turnID string) (assistant.Turn, error) {
	if turnID == "" {
		active, err := e.cfg.Store.ActiveTurn(ctx, scope.Cluster, sessionID)
		if errors.Is(err, store.ErrNotFound) {
			return assistant.Turn{}, ErrNoActiveTurn
		}
		if err != nil {
			return assistant.Turn{}, err
		}
		turnID = active.ID
	}
	turn, err := e.cfg.Store.GetTurn(ctx, scope.Cluster, turnID)
	if err != nil {
		return assistant.Turn{}, err
	}
	if turn.SessionID != sessionID {
		return assistant.Turn{}, fmt.Errorf("turn %s: %w", turnID, store.ErrNotFound)
	}
	if !turn.Status.Active() {
		return turn, nil
	}
	if turn, err = e.cfg.Store.RequestCancel(ctx, scope.Cluster, turnID); err != nil {
		return assistant.Turn{}, err
	}
	if r := e.runnerOf(scope.Cluster, turnID); r != nil {
		r.interrupt()
		return turn, nil
	}
	session, err := e.cfg.Store.GetSession(ctx, scope, assistant.Viewer{System: true}, sessionID)
	if err != nil {
		return assistant.Turn{}, err
	}
	if e.needsRemoteCancel(session, turn) {
		running, launched, err := e.launchWith(ctx, turn, nil, func(ctx context.Context, running assistant.Turn) error {
			e.cancelTurnRequests(ctx, session, running.ID)
			return e.event(ctx, running.Cluster, running.SessionID, running.ID, "", assistant.EventTurnRunning, map[string]any{"turn": view(running)})
		})
		if err != nil {
			return assistant.Turn{}, err
		}
		if launched {
			return view(running), nil
		}
		if r := e.runnerOf(scope.Cluster, turnID); r != nil {
			r.interrupt()
		}
		return e.cfg.Store.GetTurn(ctx, scope.Cluster, turnID)
	}
	// Nobody here runs it, and this runtime keeps nothing running remotely.
	// Take it if nobody else does, and finish it.
	leased, err := e.cfg.Store.AcquireLease(ctx, scope.Cluster, turnID, e.cfg.Worker, e.cfg.LeaseTTL)
	if errors.Is(err, store.ErrLeaseHeld) || errors.Is(err, store.ErrTurnNotActive) {
		return e.cfg.Store.GetTurn(ctx, scope.Cluster, turnID)
	}
	if err != nil {
		return assistant.Turn{}, err
	}
	r := e.newRunner(session, leased)
	defer r.close()
	r.cancelRequests(ctx)
	r.finish(ctx, runtime.Outcome{Status: runtime.StatusCanceled}, errInterrupted)
	return r.turn, nil
}

func (e *Engine) needsRemoteCancel(session assistant.Session, turn assistant.Turn) bool {
	if turn.Status == assistant.TurnQueued && turn.StartedAt.IsZero() {
		return false
	}
	ck, err := readCheckpoint(turn.Checkpoint)
	if err != nil {
		return false
	}
	name := ck.Runtime
	if name == "" {
		name = session.Runtime
	}
	if name != "" {
		rc, ok := e.cfg.Runtimes[name].(runtime.RemoteCanceler)
		return ok && rc.NeedsRemoteCancel()
	}
	if len(ck.State) == 0 && len(session.RuntimeState) == 0 && turn.StartedAt.IsZero() {
		return false
	}
	for _, rt := range e.cfg.Runtimes {
		if rc, ok := rt.(runtime.RemoteCanceler); ok && rc.NeedsRemoteCancel() {
			return true
		}
	}
	return false
}

// Response answers a request.
type Response struct {
	// Approved is the verdict on an approval.
	Approved bool `json:"approved,omitempty"`
	// OptionID optionally selects one advertised permission option (e.g. ExitPlanMode choices).
	OptionID string `json:"optionID,omitempty"`
	// Answer is the reply to a question.
	Answer string `json:"answer,omitempty"`
	// Note is the person's reason, shown to the model with a denial.
	Note string `json:"note,omitempty"`
}

// Respond resolves a pending request once and resumes its turn.
func (e *Engine) Respond(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, sessionID, requestID string, resp Response) (assistant.Request, error) {
	if _, err := e.actable(ctx, scope, viewer, sessionID); err != nil {
		return assistant.Request{}, err
	}
	request, err := e.cfg.Store.GetRequest(ctx, scope, requestID)
	if err != nil {
		return assistant.Request{}, err
	}
	if request.SessionID != sessionID {
		return assistant.Request{}, fmt.Errorf("request %s: %w", requestID, store.ErrNotFound)
	}
	if request.Kind == assistant.RequestInput && strings.TrimSpace(resp.Answer) == "" {
		return assistant.Request{}, fmt.Errorf("%w: a question needs an answer", ErrInvalid)
	}
	data, err := json.Marshal(resp)
	if err != nil {
		return assistant.Request{}, err
	}
	resolvedBy := viewer.User
	if resolvedBy == "" {
		resolvedBy = "system"
	}
	var heldLease, leaseTimedOut bool
	leaseOwner := e.cfg.Worker + ":respond:" + rand.Text()[:8]
	releaseLease := func() {
		if heldLease {
			heldLease = false
			_, _ = e.cfg.Store.ReleaseLease(context.WithoutCancel(ctx), scope.Cluster, request.TurnID, leaseOwner)
		}
	}
	defer releaseLease()
	if request.Kind == assistant.RequestInput {
		if turn, terr := e.cfg.Store.GetTurn(ctx, scope.Cluster, request.TurnID); terr == nil && turn.Status == assistant.TurnWaiting {
			waitDur := e.respondStaleLeaseWait
			if waitDur <= 0 {
				waitDur = 2 * time.Second
			}
			staleDeadline := time.Now().Add(waitDur)
			for {
				_, lerr := e.cfg.Store.AcquireLease(ctx, scope.Cluster, turn.ID, leaseOwner, e.cfg.LeaseTTL)
				if lerr == nil {
					heldLease = true
					break
				}
				if errors.Is(lerr, store.ErrTurnNotActive) {
					break
				}
				if !errors.Is(lerr, store.ErrLeaseHeld) {
					return assistant.Request{}, lerr
				}
				if curReq, rerr := e.cfg.Store.GetRequest(ctx, scope, requestID); rerr == nil && curReq.State != assistant.RequestPending {
					return assistant.Request{}, store.ErrAlreadyResolved
				}
				if curTurn, gerr := e.cfg.Store.GetTurn(ctx, scope.Cluster, request.TurnID); gerr == nil {
					if !curTurn.Status.Active() || curTurn.Status != assistant.TurnWaiting {
						break
					}
					if !strings.Contains(curTurn.LeaseOwner, ":supersede:") && time.Now().After(staleDeadline) {
						leaseTimedOut = true
						break
					}
				}
				select {
				case <-ctx.Done():
					return assistant.Request{}, ctx.Err()
				case <-time.After(25 * time.Millisecond):
				}
			}
		}
	}
	request, err = e.cfg.Store.ResolveRequest(ctx, scope, requestID, store.Resolution{State: assistant.RequestResolved, Response: data, ResolvedBy: resolvedBy})
	if err != nil {
		return assistant.Request{}, err
	}
	if err := e.settleRequest(ctx, request); err != nil {
		return request, err
	}
	turn, err := e.cfg.Store.GetTurn(ctx, scope.Cluster, request.TurnID)
	if err != nil {
		return request, err
	}
	releaseLease()
	if !leaseTimedOut && turn.Status == assistant.TurnWaiting {
		e.resume(ctx, turn, decisionOf(request))
	}
	return request, nil
}

// settleRequest journals a request that left pending, and settles its item.
func (e *Engine) settleRequest(ctx context.Context, request assistant.Request) error {
	typ := assistant.EventApprovalResolved
	if request.Kind == assistant.RequestInput {
		typ = assistant.EventInputResolved
	}
	item, err := e.cfg.Store.UpdateItem(ctx, assistant.Item{
		Cluster: request.Scope.Cluster, SessionID: request.SessionID, ID: requestItemID(request.ID),
		Status: assistant.ItemCompleted, Content: request.Prompt, Data: mustJSON(request),
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err == nil {
		if err := e.event(ctx, request.Scope.Cluster, request.SessionID, request.TurnID, item.ID, assistant.EventItemCompleted, map[string]any{"item": item}); err != nil {
			return err
		}
	}
	return e.event(ctx, request.Scope.Cluster, request.SessionID, request.TurnID, "", typ, map[string]any{"request": request})
}

func decisionOf(request assistant.Request) *runtime.Decision {
	var resp Response
	_ = json.Unmarshal(request.Response, &resp)
	return &runtime.Decision{Kind: request.Kind, CallID: request.CallID, Approved: resp.Approved, OptionID: resp.OptionID, Answer: resp.Answer, Note: resp.Note}
}

// Requests lists a session's requests, pending ones with state pending.
func (e *Engine) Requests(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, sessionID string, state assistant.RequestState) ([]assistant.Request, error) {
	if _, err := e.cfg.Store.GetSession(ctx, scope, viewer, sessionID); err != nil {
		return nil, err
	}
	return e.cfg.Store.ListRequests(ctx, scope, store.RequestFilter{SessionID: sessionID, State: state})
}

// Turn is a turn of a session viewer can see; empty turnID is the active
// one.
func (e *Engine) Turn(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, sessionID, turnID string) (assistant.Turn, error) {
	if _, err := e.cfg.Store.GetSession(ctx, scope, viewer, sessionID); err != nil {
		return assistant.Turn{}, err
	}
	var turn assistant.Turn
	var err error
	if turnID == "" {
		turn, err = e.cfg.Store.ActiveTurn(ctx, scope.Cluster, sessionID)
	} else {
		turn, err = e.cfg.Store.GetTurn(ctx, scope.Cluster, turnID)
	}
	if err != nil {
		return assistant.Turn{}, err
	}
	if turn.SessionID != sessionID {
		return assistant.Turn{}, fmt.Errorf("turn %s: %w", turnID, store.ErrNotFound)
	}
	return view(turn), nil
}

// Wait blocks until the turn has finished, or waits on a person who has not
// answered yet.
func (e *Engine) Wait(ctx context.Context, cluster, turnID string) (assistant.Turn, error) {
	turn, err := e.cfg.Store.GetTurn(ctx, cluster, turnID)
	if err != nil {
		return assistant.Turn{}, err
	}
	wake, release, err := e.cfg.Store.Watch(ctx, cluster, turn.SessionID)
	if err != nil {
		return assistant.Turn{}, err
	}
	defer release()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		if turn, err = e.cfg.Store.GetTurn(ctx, cluster, turnID); err != nil {
			return assistant.Turn{}, err
		}
		if !turn.Status.Active() || (turn.Status == assistant.TurnWaiting && !turn.CancelRequested && e.unanswered(ctx, turn)) {
			return view(turn), nil
		}
		select {
		case <-ctx.Done():
			return assistant.Turn{}, ctx.Err()
		case <-wake:
		case <-tick.C:
		}
	}
}

// unanswered reports a waiting turn whose request is still pending.
func (e *Engine) unanswered(ctx context.Context, turn assistant.Turn) bool {
	ck, err := readCheckpoint(turn.Checkpoint)
	if err != nil || ck.RequestID == "" {
		return true
	}
	request, err := e.cfg.Store.GetRequest(ctx, ck.Scope, ck.RequestID)
	return err != nil || request.State == assistant.RequestPending
}

// Recover claims turns whose lease lapsed, up to limit, and resumes them
// from their last checkpoint: turns whose worker died, and waiting turns
// whose answer arrived where they could not be resumed at once. It returns
// how many it resumed.
func (e *Engine) Recover(ctx context.Context, limit int) (int, error) {
	turns, err := e.cfg.Store.ListExpiredLeases(ctx, limit)
	if err != nil {
		return 0, err
	}
	resumed := 0
	for _, turn := range turns {
		if e.runnerOf(turn.Cluster, turn.ID) != nil {
			continue
		}
		var decision *runtime.Decision
		if turn.Status == assistant.TurnWaiting && !turn.CancelRequested {
			ck, err := readCheckpoint(turn.Checkpoint)
			if err != nil || ck.RequestID == "" {
				continue
			}
			request, err := e.cfg.Store.GetRequest(ctx, ck.Scope, ck.RequestID)
			if err != nil || request.State == assistant.RequestPending {
				continue
			}
			if request.State == assistant.RequestResolved {
				decision = decisionOf(request)
			}
		}
		if e.launch(ctx, turn, decision) {
			resumed++
		}
	}
	return resumed, nil
}

// RunRecovery calls Recover every interval until ctx ends.
func (e *Engine) RunRecovery(ctx context.Context, interval time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		_, _ = e.Recover(ctx, store.MaxLimit)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// event appends one journal event.
func (e *Engine) event(ctx context.Context, cluster, sessionID, turnID, itemID string, typ assistant.EventType, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = e.cfg.Store.AppendEvent(ctx, assistant.Event{Cluster: cluster, SessionID: sessionID, TurnID: turnID, ItemID: itemID, Type: typ, Data: raw})
	return err
}

// publishEphemeral broadcasts one live-only event (Seq 0) without writing to
// durable storage.
func (e *Engine) publishEphemeral(ctx context.Context, cluster, sessionID, turnID, itemID string, typ assistant.EventType, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return e.cfg.Store.PublishEphemeral(ctx, assistant.Event{Cluster: cluster, SessionID: sessionID, TurnID: turnID, ItemID: itemID, Type: typ, Data: raw})
}

// view is a turn as the journal and the verbs show it: without the
// runtime's state.
func view(turn assistant.Turn) assistant.Turn {
	turn.Checkpoint = nil
	return turn
}

func mustJSON(v any) json.RawMessage {
	data, _ := json.Marshal(v)
	return data
}

func inputItemID(turnID string) string      { return "u-" + turnID }
func requestItemID(requestID string) string { return "q-" + requestID }
