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

package assistant

// The assistant's verbs.
//
// The canonical surface is the shared one (pkg/addons/ai/assistant/verbs),
// on projects, as every add-on with an assistant serves it: sessions,
// create-session, edit-session, discard-session, items, events, turn, steer,
// interrupt, continue, respond and turn-status, each naming its session in
// the input and answering on the shared wire. create-session,
// edit-session and discard-session also keep the Session object in step.
//
// The v1 portal's Session verbs are kept as thin aliases on sessions, under
// v1's names (turn, review, steer, interrupt, continue, approval, input,
// items, events, active-turn, turn-status, edit, discard, approval-mode), so
// it ports with few changes. The session is the object the verb is on; a
// turn v1 took from the path is in the input (a GET's query: ?turn=). They
// answer on the apps add-on's wire, like its other verbs, with what the
// engine answers: a turn, an item, a request, a session.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/klog/v2"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/stream"
	sharedverbs "github.com/railgrid/railgrid/pkg/addons/ai/assistant/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/assistant/workflow"
	appskills "github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/skills"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// SessionVerbs are the aliases on sessions.
var SessionVerbs = []string{
	"turn", "review", "steer", "interrupt", "continue", "approval", "input",
	"items", "events", "active-turn", "turn-status", "edit", "discard", "approval-mode",
}

// maxBody bounds a verb's body: the shared wire's limit.
const maxBody = 256 << 10

// Table is the assistant's verbs.
func (a *Assistant) Table() verbs.Table {
	projects := map[string]verbs.Route{}
	for _, verb := range sharedverbs.Verbs() {
		method := http.MethodPost
		if verb == sharedverbs.Events {
			method = http.MethodGet
		}
		projects[verb] = verbs.Route{method: a.serveShared}
	}
	projects[sharedverbs.CreateSession] = verbs.Post(a.createSession)
	projects[sharedverbs.EditSession] = verbs.Post(a.editSessionShared)
	projects[sharedverbs.DiscardSession] = verbs.Post(a.discardSessionShared)
	projects[AttachmentsVerb] = a.attachmentsRoute()
	projects[AnnotationCaptureVerb] = verbs.Post(a.annotationCapture)
	return verbs.Table{
		verbs.ProjectsResource: projects,
		verbs.SessionsResource: {
			"turn":          verbs.Post(a.turn),
			"review":        verbs.Post(a.review),
			"steer":         verbs.Post(a.steer),
			"interrupt":     verbs.Post(a.interrupt),
			"continue":      verbs.Post(a.continueTurn),
			"approval":      verbs.Post(a.approval),
			"input":         verbs.Post(a.input),
			"items":         verbs.Get(a.items),
			"events":        verbs.Get(a.events),
			"active-turn":   verbs.Get(a.activeTurn),
			"turn-status":   verbs.Get(a.turnStatus),
			"edit":          verbs.Post(a.edit),
			"discard":       verbs.Post(a.discard),
			"approval-mode": {http.MethodGet: a.getApprovalMode, http.MethodPost: a.setApprovalMode},
		},
	}
}

// Verbs is every verb the assistant serves, by resource.
func Verbs() map[string][]string {
	return (&Assistant{}).Table().Verbs()
}

// Unavailable is the assistant's verbs on a server that runs no assistant:
// each answers 503.
func Unavailable() verbs.Table {
	table := (&Assistant{}).Table()
	for _, routes := range table {
		for verb, route := range routes {
			unavailable := verbs.Route{}
			for method := range route {
				unavailable[method] = func(w http.ResponseWriter, r *http.Request, call verbs.Call) {
					verbs.WriteError(w, r, call, verbs.Errorf(http.StatusServiceUnavailable, "ServiceUnavailable", "the assistant is not configured"))
				}
			}
			routes[verb] = unavailable
		}
	}
	return table
}

// serveShared hands a projects verb to the shared handler.
func (a *Assistant) serveShared(w http.ResponseWriter, r *http.Request, _ verbs.Call) {
	a.shared.ServeHTTP(w, r)
}

// recorder keeps a shared verb's answer, to act on its outcome before it is
// passed on.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) Write(b []byte) (int, error) { return r.body.Write(b) }
func (r *recorder) WriteHeader(status int)      { r.status = status }

func (r *recorder) replay(w http.ResponseWriter) {
	for k, v := range r.header {
		w.Header()[k] = v
	}
	w.WriteHeader(r.status)
	_, _ = w.Write(r.body.Bytes())
}

// sharedCall runs the shared verb on body and keeps its answer.
func (a *Assistant) sharedCall(r *http.Request, body []byte) *recorder {
	rec := &recorder{header: http.Header{}, status: http.StatusOK}
	req := r.Clone(r.Context())
	req.Body = io.NopCloser(bytes.NewReader(body))
	req.ContentLength = int64(len(body))
	a.shared.ServeHTTP(rec, req)
	return rec
}

// readInput is a body's input member, as a map to rewrite.
func readInput(w http.ResponseWriter, r *http.Request) (map[string]any, *verbs.Error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		return nil, verbs.Errorf(http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", "the input exceeds %d bytes", maxBody)
	}
	var body struct {
		Input map[string]any `json:"input"`
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			return nil, verbs.BadRequest(`the body must be {"input": ...}`)
		}
	}
	if body.Input == nil {
		body.Input = map[string]any{}
	}
	return body.Input, nil
}

// createSession is create-session: the Session object is the one write, its
// intent (who, the title, the settings, the Model) in it; the Session
// reconciler creates the engine's session from it (controllers/session), and
// the answer is that session once it is there. A session is private, and
// runs on the adk runtime: a request for anything else is refused.
func (a *Assistant) createSession(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	in, verr := readInput(w, r)
	if verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	if v, _ := in["visibility"].(string); v != "" && v != string(assistant.VisibilityPrivate) {
		verbs.WriteError(w, r, call, verbs.BadRequest("an App Studio session is private to the person who starts it"))
		return
	}
	if v, _ := in["runtime"].(string); v != "" {
		verbs.WriteError(w, r, call, verbs.BadRequest("an App Studio session chooses no runtime"))
		return
	}
	var settings json.RawMessage
	if raw, ok := in["settings"]; ok && raw != nil {
		m, ok := raw.(map[string]any)
		if !ok {
			verbs.WriteError(w, r, call, verbs.BadRequest("settings must be an object"))
			return
		}
		if mode, ok := m["approvalMode"].(string); ok {
			if _, err := parseApprovalMode(mode); err != nil {
				verbs.WriteError(w, r, call, verbs.BadRequest("%v", err))
				return
			}
		}
		settings, _ = json.Marshal(m)
	}
	id, _ := in["id"].(string)
	if id == "" {
		id = newSessionID()
	} else if err := validSessionID(id); err != nil {
		verbs.WriteError(w, r, call, verbs.BadRequest("%v", err))
		return
	}
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if p.DeletionTimestamp != nil {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusConflict, "Conflict", "project is being deleted"))
		return
	}
	title, _ := in["title"].(string)
	model, _ := in["model"].(string)
	if err := createSessionObject(r.Context(), call.Workspace.Client, p, id, call.Caller.GetName(), title, model, settings); err != nil {
		if apierrors.IsAlreadyExists(err) {
			verbs.WriteError(w, r, call, verbs.Errorf(http.StatusConflict, "Conflict", "session %q exists", id))
			return
		}
		verbs.WriteError(w, r, call, err)
		return
	}
	if err := awaitConversation(r.Context(), call.Workspace, id); err != nil {
		// Nobody is told of this session: it is deleted again (its
		// finalizer purges whatever the reconciler made of it meanwhile),
		// so a retry does not leave an empty one behind.
		if derr := deleteSessionObject(context.WithoutCancel(r.Context()), call.Workspace.Client, id); derr != nil {
			klog.FromContext(r.Context()).Error(derr, "Deleting a session that was not ready in time", "session", id)
		}
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusServiceUnavailable, "ServiceUnavailable", "the session could not be started in time; try again"))
		return
	}
	viewer := assistant.Viewer{User: call.Caller.GetName(), Groups: call.Caller.GetGroups()}
	created, err := a.engine.Session(r.Context(), scopeOf(call.Cluster, p), viewer, id)
	if err != nil {
		verbs.WriteError(w, r, call, engineError(err))
		return
	}
	verbs.WriteResult(w, r, call, created)
}

// sessionIDOf is the sessionID of a shared verb's input.
func sessionIDOf(in map[string]any) string {
	id, _ := in["sessionID"].(string)
	return id
}

// editSessionShared is edit-session, its outcome projected onto the
// Session.
func (a *Assistant) editSessionShared(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	in, verr := readInput(w, r)
	if verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	if v, _ := in["visibility"].(string); v != "" && v != string(assistant.VisibilityPrivate) {
		verbs.WriteError(w, r, call, verbs.BadRequest("an App Studio session is private to the person who starts it"))
		return
	}
	if settings, ok := in["settings"].(map[string]any); ok {
		if mode, ok := settings["approvalMode"].(string); ok {
			if _, err := parseApprovalMode(mode); err != nil {
				verbs.WriteError(w, r, call, verbs.BadRequest("%v", err))
				return
			}
		}
	}
	body, _ := json.Marshal(map[string]any{"input": in})
	rec := a.sharedCall(r, body)
	if rec.status == http.StatusOK {
		var env struct {
			Result assistant.Session `json:"result"`
		}
		if json.Unmarshal(rec.body.Bytes(), &env) == nil && env.Result.ID != "" {
			a.sessionEdited(r.Context(), env.Result)
		}
	}
	rec.replay(w)
}

// discardSessionShared is discard-session: a session the caller may act in
// and that has no turn in flight has its Session deleted, whose finalizer
// purges the conversation (controllers/session).
func (a *Assistant) discardSessionShared(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	in, verr := readInput(w, r)
	if verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	id := sessionIDOf(in)
	if id == "" {
		verbs.WriteError(w, r, call, verbs.BadRequest("sessionID is required"))
		return
	}
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	viewer := assistant.Viewer{User: call.Caller.GetName(), Groups: call.Caller.GetGroups()}
	if err := a.discardable(r.Context(), scopeOf(call.Cluster, p), viewer, id); err != nil {
		verbs.WriteError(w, r, call, engineError(err))
		return
	}
	if err := deleteSessionObject(r.Context(), call.Workspace.Client, id); err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	verbs.WriteResult(w, r, call, map[string]any{"discarded": true})
}

// discardable is nil for a session viewer may act in that has no turn in
// flight: what the engine's discard checks, before the Session is deleted.
func (a *Assistant) discardable(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, id string) error {
	session, err := a.engine.Session(ctx, scope, viewer, id)
	if err != nil {
		return err
	}
	if !viewer.System && viewer.User != session.CreatedBy {
		return assistantengine.ErrForbidden
	}
	if _, err := a.opts.Store.ActiveTurn(ctx, scope.Cluster, id); err == nil {
		return fmt.Errorf("session %s: %w", id, assistantstore.ErrTurnActive)
	} else if !errors.Is(err, assistantstore.ErrNotFound) {
		return err
	}
	return nil
}

// The aliases on sessions.

// session is a sessions verb's session: its scope, and the caller as the
// viewer the engine decides for.
type session struct {
	call   verbs.Call
	scope  assistant.Scope
	viewer assistant.Viewer
	id     string
}

// sessionCall resolves a sessions verb, or answers it.
func (a *Assistant) sessionCall(w http.ResponseWriter, r *http.Request, call verbs.Call) (session, bool) {
	_, scope, err := a.sessionObject(r.Context(), call)
	if err != nil {
		verbs.WriteError(w, r, call, engineError(err))
		return session{}, false
	}
	return session{call: call, scope: scope, id: call.Name,
		viewer: assistant.Viewer{User: call.Caller.GetName(), Groups: call.Caller.GetGroups()}}, true
}

// engineError is an engine's or a store's error as a verb answers it.
func engineError(err error) error {
	var verr *verbs.Error
	switch {
	case errors.As(err, &verr):
		return verr
	case errors.Is(err, assistantstore.ErrNotFound):
		return verbs.Errorf(http.StatusNotFound, "NotFound", "not found")
	case errors.Is(err, sharedverbs.ErrNotReady):
		return verbs.Errorf(http.StatusConflict, "NotReady", "%v", err)
	case errors.Is(err, assistantengine.ErrForbidden):
		return verbs.Errorf(http.StatusForbidden, "Forbidden", "not permitted in this session")
	case errors.Is(err, assistantengine.ErrNoActiveTurn):
		return verbs.Errorf(http.StatusConflict, "NoActiveTurn", "the session has no active turn")
	case errors.Is(err, assistantstore.ErrTurnActive):
		return verbs.Errorf(http.StatusConflict, "TurnActive", "the session already has an active turn")
	case errors.Is(err, assistantstore.ErrAlreadyResolved):
		return verbs.Errorf(http.StatusConflict, "AlreadyResolved", "the request is already resolved")
	case errors.Is(err, assistantstore.ErrExists), errors.Is(err, assistantstore.ErrConflict):
		return verbs.Errorf(http.StatusConflict, "Conflict", "conflict")
	case errors.Is(err, assistantengine.ErrInvalid), errors.Is(err, assistantstore.ErrInvalid):
		return verbs.BadRequest("%v", err)
	case errors.Is(err, context.DeadlineExceeded):
		return verbs.Errorf(http.StatusGatewayTimeout, "Timeout", "the verb did not finish in time")
	}
	return err
}

// post decodes a sessions verb's input and answers with what fn returns.
func post[T any](a *Assistant, w http.ResponseWriter, r *http.Request, call verbs.Call, fn func(ctx context.Context, s session, in T) (any, error)) {
	var in T
	if verr := verbs.DecodeInput(w, r, maxBody, &in); verr != nil {
		verbs.WriteError(w, r, call, verr)
		return
	}
	s, ok := a.sessionCall(w, r, call)
	if !ok {
		return
	}
	out, err := fn(r.Context(), s, in)
	if err != nil {
		verbs.WriteError(w, r, call, engineError(err))
		return
	}
	verbs.WriteResult(w, r, call, out)
}

// turnRequest is turn's input, v1's.
type turnRequest struct {
	Content             string   `json:"content"`
	ClientUserMessageID string   `json:"clientUserMessageID,omitempty"`
	CollaborationMode   string   `json:"collaborationMode,omitempty"`
	Skills              []string `json:"skills,omitempty"`
	// Attachments are the caller's uploads (the attachments verb) the
	// message carries, by id.
	Attachments []string `json:"attachments,omitempty"`
	// Annotations are the preview annotations the message carries
	// (annotations.go).
	Annotations []annotation `json:"annotations,omitempty"`
}

// checkSkills is the skills a message picks, checked against the project's
// catalog as it is now: an unknown or turned-off one is the caller's
// mistake, 400.
func (a *Assistant) checkSkills(ctx context.Context, s session, requested []string) ([]string, error) {
	if len(requested) == 0 {
		return nil, nil
	}
	ws, p, err := a.project(ctx, s.scope)
	if err != nil {
		return nil, err
	}
	snapshot, err := appskills.Catalog(ctx, a.opts.Files, ws.Client, s.scope.Cluster, p)
	if err != nil {
		return nil, err
	}
	return pickedSkills(snapshot, requested)
}

func dataOf(skills []string, annotations ...annotation) json.RawMessage {
	if len(skills) == 0 && len(annotations) == 0 {
		return nil
	}
	data, _ := json.Marshal(turnData{Skills: skills, Annotations: annotations})
	return data
}

func (a *Assistant) turn(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	post(a, w, r, call, func(ctx context.Context, s session, in turnRequest) (any, error) {
		if !validMode(in.CollaborationMode) {
			return nil, verbs.BadRequest("collaborationMode must be default, plan, or review")
		}
		if err := a.ready(ctx, s.scope); err != nil {
			return nil, err
		}
		picked, err := a.checkSkills(ctx, s, in.Skills)
		if err != nil {
			return nil, err
		}
		annotations, err := normalizeAnnotations(in.Annotations, in.Attachments)
		if err != nil {
			return nil, err
		}
		turn, err := a.engine.StartTurn(ctx, s.scope, s.viewer, s.id, assistantengine.TurnRequest{
			Content: in.Content, Data: dataOf(picked, annotations...), ClientRequestID: in.ClientUserMessageID,
			Mode: string(modeOf(in.CollaborationMode)), Attachments: in.Attachments,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"turn": turn}, nil
	})
}

// reviewRequest is review's input, v1's.
type reviewRequest struct {
	Target              workflow.ReviewTarget `json:"target"`
	ClientUserMessageID string                `json:"clientUserMessageID,omitempty"`
	Skills              []string              `json:"skills,omitempty"`
}

func (a *Assistant) review(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	post(a, w, r, call, func(ctx context.Context, s session, in reviewRequest) (any, error) {
		content, err := workflow.ReviewContent(in.Target)
		if err != nil {
			return nil, verbs.BadRequest("%v", err)
		}
		if err := a.ready(ctx, s.scope); err != nil {
			return nil, err
		}
		picked, err := a.checkSkills(ctx, s, in.Skills)
		if err != nil {
			return nil, err
		}
		turn, err := a.engine.StartTurn(ctx, s.scope, s.viewer, s.id, assistantengine.TurnRequest{
			Content: content, Data: dataOf(picked), ClientRequestID: in.ClientUserMessageID, Mode: string(ModeReview),
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"turn": turn}, nil
	})
}

type steerRequest struct {
	TurnID              string `json:"turnID,omitempty"`
	Content             string `json:"content"`
	ClientUserMessageID string `json:"clientUserMessageID,omitempty"`
}

func (a *Assistant) steer(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	post(a, w, r, call, func(ctx context.Context, s session, in steerRequest) (any, error) {
		item, err := a.engine.Steer(ctx, s.scope, s.viewer, s.id, assistantengine.SteerRequest{TurnID: in.TurnID, Content: in.Content, ClientRequestID: in.ClientUserMessageID})
		if err != nil {
			return nil, err
		}
		return map[string]any{"item": item}, nil
	})
}

type interruptRequest struct {
	TurnID          string `json:"turnID,omitempty"`
	ClientRequestID string `json:"clientRequestID,omitempty"`
}

func (a *Assistant) interrupt(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	post(a, w, r, call, func(ctx context.Context, s session, in interruptRequest) (any, error) {
		turn, err := a.engine.Interrupt(ctx, s.scope, s.viewer, s.id, in.TurnID)
		if err != nil {
			return nil, err
		}
		return map[string]any{"turn": turn}, nil
	})
}

type continueRequest struct {
	TurnID              string   `json:"turnID"`
	Content             string   `json:"content,omitempty"`
	ClientUserMessageID string   `json:"clientUserMessageID,omitempty"`
	Skills              []string `json:"skills,omitempty"`
}

func (a *Assistant) continueTurn(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	post(a, w, r, call, func(ctx context.Context, s session, in continueRequest) (any, error) {
		if strings.TrimSpace(in.TurnID) == "" {
			return nil, verbs.BadRequest("turnID is required")
		}
		if err := a.ready(ctx, s.scope); err != nil {
			return nil, err
		}
		picked, err := a.checkSkills(ctx, s, in.Skills)
		if err != nil {
			return nil, err
		}
		turn, err := a.engine.Continue(ctx, s.scope, s.viewer, s.id, assistantengine.ContinueRequest{
			TurnID: in.TurnID, Content: in.Content, Data: dataOf(picked), ClientRequestID: in.ClientUserMessageID,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"turn": turn}, nil
	})
}

type approvalRequest struct {
	TurnID    string `json:"turnID,omitempty"`
	RequestID string `json:"requestID,omitempty"`
	Approved  bool   `json:"approved"`
	Note      string `json:"note,omitempty"`
}

type inputRequest struct {
	TurnID    string `json:"turnID,omitempty"`
	RequestID string `json:"requestID,omitempty"`
	Answer    string `json:"answer"`
}

func (a *Assistant) approval(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	post(a, w, r, call, func(ctx context.Context, s session, in approvalRequest) (any, error) {
		return a.respond(ctx, s, assistant.RequestApproval, in.TurnID, in.RequestID, assistantengine.Response{Approved: in.Approved, Note: in.Note})
	})
}

func (a *Assistant) input(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	post(a, w, r, call, func(ctx context.Context, s session, in inputRequest) (any, error) {
		return a.respond(ctx, s, assistant.RequestInput, in.TurnID, in.RequestID, assistantengine.Response{Answer: in.Answer})
	})
}

// respond answers a pending request of kind: the one named, or the turn's
// only one.
func (a *Assistant) respond(ctx context.Context, s session, kind assistant.RequestKind, turnID, requestID string, resp assistantengine.Response) (any, error) {
	if requestID == "" {
		pending, err := a.engine.Requests(ctx, s.scope, s.viewer, s.id, assistant.RequestPending)
		if err != nil {
			return nil, err
		}
		for _, req := range pending {
			if req.Kind != kind || (turnID != "" && req.TurnID != turnID) {
				continue
			}
			if requestID != "" {
				return nil, verbs.BadRequest("the turn waits on more than one %s; name it with requestID", kind)
			}
			requestID = req.ID
		}
		if requestID == "" {
			return nil, verbs.Errorf(http.StatusNotFound, "NotFound", "no pending %s", kind)
		}
	}
	request, err := a.engine.Respond(ctx, s.scope, s.viewer, s.id, requestID, resp)
	if err != nil {
		return nil, err
	}
	if request.Kind != kind {
		return nil, verbs.BadRequest("request %s is not an %s", requestID, kind)
	}
	return map[string]any{"request": request}, nil
}

// get resolves a GET sessions verb and answers with what fn returns.
func (a *Assistant) get(w http.ResponseWriter, r *http.Request, call verbs.Call, fn func(ctx context.Context, s session) (any, error)) {
	s, ok := a.sessionCall(w, r, call)
	if !ok {
		return
	}
	out, err := fn(r.Context(), s)
	if err != nil {
		verbs.WriteError(w, r, call, engineError(err))
		return
	}
	verbs.WriteResult(w, r, call, out)
}

func queryInt(r *http.Request, name string) (int64, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v < 0 {
		return 0, verbs.BadRequest("%s must be a non-negative integer", name)
	}
	return v, nil
}

// items is the transcript snapshot, ?after=, ?before=, ?limit=: omitting both
// after and before returns the newest limit items in ascending sequence order,
// while setting before or after pages older or newer items, with the action
// feed's payloads on its tool items, plus turns, pending requests, active-turn
// extension events, and the consistent journal eventSeq.
func (a *Assistant) items(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	a.get(w, r, call, func(ctx context.Context, s session) (any, error) {
		var opts assistantstore.ListOptions
		var err error
		if opts.After, err = queryInt(r, "after"); err != nil {
			return nil, err
		}
		if opts.Before, err = queryInt(r, "before"); err != nil {
			return nil, err
		}
		limit, err := queryInt(r, "limit")
		if err != nil {
			return nil, err
		}
		opts.Limit = int(limit)
		snap, err := a.engine.Snapshot(ctx, s.scope, s.viewer, s.id, opts)
		if err != nil {
			return nil, err
		}
		outItems := make([]assistant.Item, 0, len(snap.Items))
		for _, it := range snap.Items {
			outItems = append(outItems, feed.Item(it))
		}
		outEvents := make([]assistant.Event, 0, len(snap.Events))
		for _, ev := range snap.Events {
			outEvents = append(outEvents, feed.Event(ev))
		}
		turns := snap.Turns
		if turns == nil {
			turns = []assistant.Turn{}
		}
		requests := snap.Requests
		if requests == nil {
			requests = []assistant.Request{}
		}
		return map[string]any{
			"session":  snap.Session,
			"items":    outItems,
			"turns":    turns,
			"requests": requests,
			"events":   outEvents,
			"eventSeq": snap.EventSeq,
		}, nil
	})
}

// events streams the session's journal, from ?afterSequence= or
// Last-Event-ID.
func (a *Assistant) events(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	s, ok := a.sessionCall(w, r, call)
	if !ok {
		return
	}
	if _, err := a.engine.Session(r.Context(), s.scope, s.viewer, s.id); err != nil {
		verbs.WriteError(w, r, call, engineError(err))
		return
	}
	stream.Serve(w, r, journal{engine: a.engine, scope: s.scope, viewer: s.viewer}, s.scope.Cluster, s.id, stream.AfterSequence(r), a.opts.Stream)
}

// journal reads a session's events as the viewer, so a stream ends when the
// session is gone or no longer theirs, with the action feed's payloads on
// its tool items.
type journal struct {
	engine *assistantengine.Engine
	scope  assistant.Scope
	viewer assistant.Viewer
}

func (j journal) ListEvents(ctx context.Context, _, sessionID string, after int64, limit int) ([]assistant.Event, error) {
	events, err := j.engine.Events(ctx, j.scope, j.viewer, sessionID, after, limit)
	for i := range events {
		events[i] = feed.Event(events[i])
	}
	return events, err
}

func (j journal) Watch(ctx context.Context, _, sessionID string) (<-chan struct{}, func(), error) {
	return j.engine.Watch(ctx, j.scope, j.viewer, sessionID)
}

// turnView is a turn and the requests it waits on.
type turnView struct {
	Turn     *assistant.Turn     `json:"turn"`
	Requests []assistant.Request `json:"requests"`
}

func (a *Assistant) turnView(ctx context.Context, s session, turnID string) (turnView, error) {
	out := turnView{Requests: []assistant.Request{}}
	turn, err := a.engine.Turn(ctx, s.scope, s.viewer, s.id, turnID)
	if turnID == "" && errors.Is(err, assistantstore.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Turn = &turn
	pending, err := a.engine.Requests(ctx, s.scope, s.viewer, s.id, assistant.RequestPending)
	if err != nil {
		return out, err
	}
	for _, req := range pending {
		if req.TurnID == turn.ID {
			out.Requests = append(out.Requests, req)
		}
	}
	return out, nil
}

// activeTurn is the turn in flight, or none (turn null).
func (a *Assistant) activeTurn(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	a.get(w, r, call, func(ctx context.Context, s session) (any, error) {
		return a.turnView(ctx, s, "")
	})
}

// turnStatus is the turn ?turn= names.
func (a *Assistant) turnStatus(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	a.get(w, r, call, func(ctx context.Context, s session) (any, error) {
		id := strings.TrimSpace(r.URL.Query().Get("turn"))
		if id == "" {
			return nil, verbs.BadRequest("the turn query parameter is required")
		}
		return a.turnView(ctx, s, id)
	})
}

type editRequest struct {
	Title    *string `json:"title,omitempty"`
	Archived *bool   `json:"archived,omitempty"`
}

func (a *Assistant) edit(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	post(a, w, r, call, func(ctx context.Context, s session, in editRequest) (any, error) {
		updated, err := a.engine.EditSession(ctx, s.scope, s.viewer, s.id, assistantstore.SessionUpdate{Title: in.Title, Archived: in.Archived})
		if err != nil {
			return nil, err
		}
		a.sessionEdited(ctx, updated)
		return map[string]any{"session": updated}, nil
	})
}

func (a *Assistant) discard(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	post(a, w, r, call, func(ctx context.Context, s session, _ struct{}) (any, error) {
		if err := a.discardable(ctx, s.scope, s.viewer, s.id); err != nil {
			return nil, err
		}
		// The Session's finalizer purges the conversation.
		if err := deleteSessionObject(ctx, s.call.Workspace.Client, s.id); err != nil {
			return nil, err
		}
		return map[string]any{"discarded": true}, nil
	})
}

type approvalModeView struct {
	Mode ApprovalMode `json:"mode"`
}

func (a *Assistant) getApprovalMode(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	a.get(w, r, call, func(ctx context.Context, s session) (any, error) {
		got, err := a.engine.Session(ctx, s.scope, s.viewer, s.id)
		if err != nil {
			return nil, err
		}
		return approvalModeView{Mode: approvalModeOf(got.Settings)}, nil
	})
}

func (a *Assistant) setApprovalMode(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	post(a, w, r, call, func(ctx context.Context, s session, in approvalModeView) (any, error) {
		mode, err := parseApprovalMode(string(in.Mode))
		if err != nil {
			return nil, verbs.BadRequest("%v", err)
		}
		got, err := a.engine.Session(ctx, s.scope, s.viewer, s.id)
		if err != nil {
			return nil, err
		}
		settings, err := withApprovalMode(got.Settings, mode)
		if err != nil {
			return nil, err
		}
		updated, err := a.engine.EditSession(ctx, s.scope, s.viewer, s.id, assistantstore.SessionUpdate{Settings: settings})
		if err != nil {
			return nil, err
		}
		return approvalModeView{Mode: approvalModeOf(updated.Settings)}, nil
	})
}
