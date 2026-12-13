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

// Package verbs serves an Engine as the verbs of the add-on that owns the
// sessions: custom subresources of its owner kind, an Agent's or a
// Project's, reached through kcp as
// /clusters/<cluster>/apis/<group>/<version>/<resource>/<name>/<verb>.
//
// kcp authorized the caller for <resource>/<verb> before forwarding, and the
// add-on's server again; what is left is the session: the caller is the
// viewer, and the Engine decides what they see and may do there. Every verb
// but events is a POST on the v2 verb wire; events is a GET that streams the
// session's journal.
package verbs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/stream"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// The verbs, each also a "<resource>/<verb>" entry of the add-on's APIExport.
const (
	Sessions       = "sessions"
	CreateSession  = "create-session"
	EditSession    = "edit-session"
	DiscardSession = "discard-session"
	Items          = "items"
	Events         = "events"
	Turn           = "turn"
	Steer          = "steer"
	Interrupt      = "interrupt"
	Continue       = "continue"
	Respond        = "respond"
	TurnStatus     = "turn-status"
)

// Verbs is every verb the handler serves, for the add-on's APIExport.
func Verbs() []string {
	return []string{Sessions, CreateSession, EditSession, DiscardSession, Items, Events, Turn, Steer, Interrupt, Continue, Respond, TurnStatus}
}

// Options mounts the verbs on one owner kind.
type Options struct {
	Engine *engine.Engine
	// AddOn names the add-on in every envelope.
	AddOn string
	// Group, Version, Resource and Kind are the owner kind's.
	Group, Version, Resource, Kind string
	// Scope reads the object the verb is on, as the add-on, and returns
	// its scope. An object that is not there, or is being deleted, is
	// store.ErrNotFound.
	Scope func(ctx context.Context, req virtualworkspace.Request) (assistant.Scope, error)
	// Ready says whether the owner can take a turn now: nil, or an error
	// wrapping ErrNotReady that says why not, which turn and continue answer
	// with 409. Nil Ready takes every turn.
	Ready func(ctx context.Context, scope assistant.Scope) error
	// Stream tunes the events stream.
	Stream stream.Options
}

// New is the handler of the verbs. Mount it in the add-on's Workspaces for
// the owner kind's resource.
func New(opts Options) http.Handler {
	return &handler{opts: opts}
}

type handler struct{ opts Options }

// request is one verb call, resolved.
type request struct {
	scope  assistant.Scope
	viewer assistant.Viewer
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req, ok := virtualworkspace.RequestFrom(r.Context())
	caller, signedIn := virtualworkspace.CallerFrom(r.Context())
	if !ok || !signedIn || req.IsResource() {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	if req.Group != h.opts.Group || req.Version != h.opts.Version || req.Resource != h.opts.Resource ||
		req.Tail != "" || !slices.Contains(Verbs(), req.Verb) {
		http.NotFound(w, r)
		return
	}
	env := newEnvelope(r, h.opts.AddOn, req.Verb, ResourceRef{
		APIVersion: h.opts.Group + "/" + h.opts.Version, Kind: h.opts.Kind, Resource: h.opts.Resource, Name: req.Name,
	})
	scope, err := h.opts.Scope(r.Context(), req)
	if err != nil {
		status, code, message := classify(err)
		env.fail(w, status, code, message)
		return
	}
	if h.opts.Ready != nil && (req.Verb == Turn || req.Verb == Continue) {
		if err := h.opts.Ready(r.Context(), scope); err != nil {
			status, code, message := classify(err)
			env.fail(w, status, code, message)
			return
		}
	}
	call := &request{scope: scope, viewer: assistant.Viewer{User: caller.GetName(), Groups: caller.GetGroups()}}
	if req.Verb == Events {
		h.events(w, r, env, call)
		return
	}
	serve(w, r, env, call, h.verb(req.Verb))
}

func (h *handler) events(w http.ResponseWriter, r *http.Request, env Envelope, call *request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		env.fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "events is read with GET")
		return
	}
	sessionID := r.URL.Query().Get("sessionID")
	if _, err := h.opts.Engine.Session(r.Context(), call.scope, call.viewer, sessionID); err != nil {
		status, code, message := classify(err)
		env.fail(w, status, code, message)
		return
	}
	journal := journal{engine: h.opts.Engine, scope: call.scope, viewer: call.viewer}
	stream.Serve(w, r, journal, call.scope.Cluster, sessionID, stream.AfterSequence(r), h.opts.Stream)
}

// journal reads a session's events as the viewer, so a stream ends when
// the session is gone or no longer theirs to see.
type journal struct {
	engine *engine.Engine
	scope  assistant.Scope
	viewer assistant.Viewer
}

func (j journal) ListEvents(ctx context.Context, _, sessionID string, after int64, limit int) ([]assistant.Event, error) {
	return j.engine.Events(ctx, j.scope, j.viewer, sessionID, after, limit)
}

func (j journal) Watch(ctx context.Context, _, sessionID string) (<-chan struct{}, func(), error) {
	return j.engine.Watch(ctx, j.scope, j.viewer, sessionID)
}

// Inputs and results of the verbs.

type sessionsInput struct {
	Archived bool   `json:"archived,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	Continue string `json:"continue,omitempty"`
}

type sessionsResult struct {
	Items    []assistant.Session `json:"items"`
	Continue string              `json:"continue,omitempty"`
}

type createSessionInput struct {
	ID         string               `json:"id,omitempty"`
	Title      string               `json:"title,omitempty"`
	Visibility assistant.Visibility `json:"visibility,omitempty"`
	Runtime    string               `json:"runtime,omitempty"`
	Model      string               `json:"model,omitempty"`
	Settings   json.RawMessage      `json:"settings,omitempty"`
}

type sessionInput struct {
	SessionID string `json:"sessionID"`
}

type editSessionInput struct {
	SessionID  string                `json:"sessionID"`
	Title      *string               `json:"title,omitempty"`
	Visibility *assistant.Visibility `json:"visibility,omitempty"`
	Model      *string               `json:"model,omitempty"`
	Settings   json.RawMessage       `json:"settings,omitempty"`
	Archived   *bool                 `json:"archived,omitempty"`
}

// itemsInput configures the "items" snapshot verb: omitting both After and
// Before returns the newest Limit items in ascending sequence order; setting
// Before or After pages older or newer items in ascending order.
type itemsInput struct {
	SessionID string `json:"sessionID"`
	After     int64  `json:"after,omitempty"`
	Before    int64  `json:"before,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

type turnInput struct {
	SessionID       string          `json:"sessionID"`
	Content         string          `json:"content"`
	ClientRequestID string          `json:"clientRequestID,omitempty"`
	Data            json.RawMessage `json:"data,omitempty"`
	Mode            string          `json:"mode,omitempty"`
	// Attachments are uploads of the caller's the message carries, by id.
	Attachments []string `json:"attachments,omitempty"`
}

type steerInput struct {
	SessionID       string `json:"sessionID"`
	TurnID          string `json:"turnID,omitempty"`
	Content         string `json:"content"`
	ClientRequestID string `json:"clientRequestID,omitempty"`
}

type turnRefInput struct {
	SessionID string `json:"sessionID"`
	TurnID    string `json:"turnID,omitempty"`
}

type continueInput struct {
	SessionID       string          `json:"sessionID"`
	TurnID          string          `json:"turnID"`
	Content         string          `json:"content,omitempty"`
	ClientRequestID string          `json:"clientRequestID,omitempty"`
	Data            json.RawMessage `json:"data,omitempty"`
}

type respondInput struct {
	SessionID string `json:"sessionID"`
	RequestID string `json:"requestID"`
	engine.Response
}

type turnStatusResult struct {
	Turn     assistant.Turn      `json:"turn"`
	Requests []assistant.Request `json:"requests"`
}

// verb is the function of a verb name.
func (h *handler) verb(name string) verbFunc {
	e := h.opts.Engine
	switch name {
	case Sessions:
		return func(ctx context.Context, c *request, raw json.RawMessage) (any, error) {
			var in sessionsInput
			if string(raw) != "null" {
				if err := decode(raw, &in); err != nil {
					return nil, err
				}
			}
			page, err := e.Sessions(ctx, c.scope, c.viewer, store.ListSessionsOptions{Archived: in.Archived, Limit: in.Limit, Continue: in.Continue})
			if err != nil {
				return nil, err
			}
			return sessionsResult{Items: nonNil(page.Sessions), Continue: page.Continue}, nil
		}
	case CreateSession:
		return func(ctx context.Context, c *request, raw json.RawMessage) (any, error) {
			var in createSessionInput
			if string(raw) != "null" {
				if err := decode(raw, &in); err != nil {
					return nil, err
				}
			}
			return e.CreateSession(ctx, c.scope, c.viewer, engine.SessionSpec{
				ID: in.ID, Title: in.Title, Visibility: in.Visibility, Runtime: in.Runtime, Model: in.Model, Settings: in.Settings,
			})
		}
	case EditSession:
		return func(ctx context.Context, c *request, raw json.RawMessage) (any, error) {
			var in editSessionInput
			if err := decode(raw, &in); err != nil {
				return nil, err
			}
			return e.EditSession(ctx, c.scope, c.viewer, in.SessionID, store.SessionUpdate{
				Title: in.Title, Visibility: in.Visibility, Model: in.Model, Settings: in.Settings, Archived: in.Archived,
			})
		}
	case DiscardSession:
		return func(ctx context.Context, c *request, raw json.RawMessage) (any, error) {
			var in sessionInput
			if err := decode(raw, &in); err != nil {
				return nil, err
			}
			return struct{}{}, e.DiscardSession(ctx, c.scope, c.viewer, in.SessionID)
		}
	case Items:
		return func(ctx context.Context, c *request, raw json.RawMessage) (any, error) {
			var in itemsInput
			if err := decode(raw, &in); err != nil {
				return nil, err
			}
			snap, err := e.Snapshot(ctx, c.scope, c.viewer, in.SessionID, store.ListOptions{After: in.After, Before: in.Before, Limit: in.Limit})
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"session":  snap.Session,
				"items":    nonNil(snap.Items),
				"turns":    nonNil(snap.Turns),
				"requests": nonNil(snap.Requests),
				"events":   nonNil(snap.Events),
				"eventSeq": snap.EventSeq,
			}, nil
		}
	case Turn:
		return func(ctx context.Context, c *request, raw json.RawMessage) (any, error) {
			var in turnInput
			if err := decode(raw, &in); err != nil {
				return nil, err
			}
			turn, err := e.StartTurn(ctx, c.scope, c.viewer, in.SessionID, engine.TurnRequest{
				Content: in.Content, Data: in.Data, ClientRequestID: in.ClientRequestID, Mode: in.Mode, Attachments: in.Attachments,
			})
			if err != nil {
				return nil, err
			}
			return map[string]any{"turn": viewTurn(turn)}, nil
		}
	case Steer:
		return func(ctx context.Context, c *request, raw json.RawMessage) (any, error) {
			var in steerInput
			if err := decode(raw, &in); err != nil {
				return nil, err
			}
			item, err := e.Steer(ctx, c.scope, c.viewer, in.SessionID, engine.SteerRequest{TurnID: in.TurnID, Content: in.Content, ClientRequestID: in.ClientRequestID})
			if err != nil {
				return nil, err
			}
			return map[string]any{"item": item}, nil
		}
	case Interrupt:
		return func(ctx context.Context, c *request, raw json.RawMessage) (any, error) {
			var in turnRefInput
			if err := decode(raw, &in); err != nil {
				return nil, err
			}
			turn, err := e.Interrupt(ctx, c.scope, c.viewer, in.SessionID, in.TurnID)
			if err != nil {
				return nil, err
			}
			return map[string]any{"turn": viewTurn(turn)}, nil
		}
	case Continue:
		return func(ctx context.Context, c *request, raw json.RawMessage) (any, error) {
			var in continueInput
			if err := decode(raw, &in); err != nil {
				return nil, err
			}
			turn, err := e.Continue(ctx, c.scope, c.viewer, in.SessionID, engine.ContinueRequest{
				TurnID: in.TurnID, Content: in.Content, Data: in.Data, ClientRequestID: in.ClientRequestID,
			})
			if err != nil {
				return nil, err
			}
			return map[string]any{"turn": viewTurn(turn)}, nil
		}
	case Respond:
		return func(ctx context.Context, c *request, raw json.RawMessage) (any, error) {
			var in respondInput
			if err := decode(raw, &in); err != nil {
				return nil, err
			}
			request, err := e.Respond(ctx, c.scope, c.viewer, in.SessionID, in.RequestID, in.Response)
			if err != nil {
				return nil, err
			}
			return map[string]any{"request": request}, nil
		}
	case TurnStatus:
		return func(ctx context.Context, c *request, raw json.RawMessage) (any, error) {
			var in turnRefInput
			if err := decode(raw, &in); err != nil {
				return nil, err
			}
			turn, err := e.Turn(ctx, c.scope, c.viewer, in.SessionID, in.TurnID)
			if err != nil {
				return nil, err
			}
			requests, err := e.Requests(ctx, c.scope, c.viewer, in.SessionID, assistant.RequestPending)
			if err != nil {
				return nil, err
			}
			out := turnStatusResult{Turn: turn, Requests: []assistant.Request{}}
			for _, r := range requests {
				if r.TurnID == turn.ID {
					out.Requests = append(out.Requests, r)
				}
			}
			return out, nil
		}
	}
	return nil
}

// failure is an error whose code and message the caller may see.
type failure struct {
	status        int
	code, message string
}

func (f *failure) Error() string { return f.message }

func invalid(message string) error {
	return &failure{status: http.StatusBadRequest, code: "invalid_input", message: message}
}

// ErrNotReady is an owner that cannot take a turn yet (Options.Ready): its
// identity's permissions not in force, no Model assigned. The error wrapping
// it says why, and the caller is told.
var ErrNotReady = errors.New("not ready")

// classify maps an error to what the caller is told. Store and engine
// errors say only what they are; anything else is internal, and its text
// stays on this side.
func classify(err error) (status int, code, message string) {
	var f *failure
	switch {
	case errors.As(err, &f):
		return f.status, f.code, f.message
	case errors.Is(err, store.ErrNotFound):
		return http.StatusNotFound, "not_found", "not found"
	case errors.Is(err, ErrNotReady):
		return http.StatusConflict, "not_ready", err.Error()
	case errors.Is(err, engine.ErrForbidden):
		return http.StatusForbidden, "forbidden", "not permitted in this session"
	case errors.Is(err, engine.ErrNoActiveTurn):
		return http.StatusConflict, "no_active_turn", "the session has no active turn"
	case errors.Is(err, store.ErrTurnActive):
		return http.StatusConflict, "turn_active", "the session already has an active turn"
	case errors.Is(err, store.ErrAlreadyResolved):
		return http.StatusConflict, "already_resolved", "the request is already resolved"
	case errors.Is(err, store.ErrExists), errors.Is(err, store.ErrConflict):
		return http.StatusConflict, "conflict", "conflict"
	case errors.Is(err, engine.ErrInvalid), errors.Is(err, store.ErrInvalid):
		return http.StatusBadRequest, "invalid_input", err.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "timeout", "the verb did not finish in time"
	}
	return http.StatusInternalServerError, "internal", "internal error"
}

// viewTurn is a turn as a caller sees it.
func viewTurn(turn assistant.Turn) assistant.Turn {
	turn.Checkpoint = nil
	return turn
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
