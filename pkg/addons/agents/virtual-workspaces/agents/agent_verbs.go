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

package agents

// The verbs on an Agent:
//
//	POST agents/{name}/run    start an unattended run: {"task": ...}
//	GET  agents/{name}/inbox  what its turns wait on a person for

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/structured"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// runRequest is the body of agents/{name}/run.
type runRequest struct {
	// Task is the prompt the run answers. Required.
	Task string `json:"task"`
	// SessionID continues a session; empty starts one.
	SessionID string `json:"sessionId,omitempty"`
	// Session configures a newly created session (title, folder or project).
	Session *agentsv1alpha1.RunSessionSettings `json:"session,omitempty"`
	// IdempotencyKey makes a retry return the run the first call started.
	IdempotencyKey string `json:"idempotencyKey,omitempty"`
	// ExpectedAgentUID fences a recreation of the agent between reading it
	// and starting the run.
	ExpectedAgentUID string `json:"expectedAgentUID,omitempty"`
	// Model and ReasoningEffort override a harness agent's for this run.
	Model           *string `json:"model,omitempty"`
	ReasoningEffort *string `json:"reasoningEffort,omitempty"`
	// Repository makes the run a repository attempt of a harness agent.
	Repository *agentsv1alpha1.RunRepository `json:"repository,omitempty"`
	// Wait, in seconds (at most 120), holds the answer until the run
	// settles; 0 answers as soon as it is accepted.
	Wait int `json:"wait,omitempty"`
	// Callback is a URL the run's outcome is POSTed to when it ends.
	Callback *runCallback `json:"callback,omitempty"`
	// ResultSchema asks for the final answer as one JSON document matching
	// this JSON Schema. The agent is told so; a run whose answer does not
	// match fails, and the StructuredResult condition says why.
	ResultSchema json.RawMessage `json:"resultSchema,omitempty"`
}

// runCallback is where a run's end is reported: a POST of the outcome,
// signed with Secret (HMAC-SHA256 of the body, in X-Railgrid-Signature).
type runCallback struct {
	URL    string `json:"url"`
	Secret string `json:"secret,omitempty"`
}

// runWaitMax bounds an inline wait: past it a caller polls, or waits with
// runs/{name}/wait.
const runWaitMax = 120 * time.Second

// runResponse is what agents/{name}/run answers.
type runResponse struct {
	RunID     string `json:"runId"`
	SessionID string `json:"sessionId,omitempty"`
	Phase     string `json:"phase"`
	// Reused reports an idempotency key that matched a run already there.
	Reused bool `json:"reused,omitempty"`
	// Run is the Run, once a wait saw it settle.
	Run *agentsv1alpha1.Run `json:"run,omitempty"`
}

func (s *Server) runAgent(w http.ResponseWriter, r *http.Request, c *call) {
	var in runRequest
	if !decode(w, r, &in) {
		return
	}
	if strings.TrimSpace(in.Task) == "" {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "task is required")
		return
	}
	in.SessionID = strings.TrimSpace(in.SessionID)
	session := runs.NormalizeSession(in.Session)
	if session != nil {
		if in.SessionID != "" {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "session settings only apply when starting a new session: leave sessionId empty")
			return
		}
		if err := runs.ValidateSession(session, nil, in.Repository != nil); err != nil {
			writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
			return
		}
	}
	var opts store.RunOptions
	if cb := in.Callback; cb != nil {
		u, err := url.Parse(strings.TrimSpace(cb.URL))
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "callback.url must be an absolute http(s) URL")
			return
		}
		opts.Callback = &store.RunCallback{URL: u.String(), Secret: cb.Secret}
	}
	if len(in.ResultSchema) > 0 {
		if in.Repository != nil {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "a repository run cannot take a resultSchema")
			return
		}
		if err := structured.ValidateSchema(in.ResultSchema); err != nil {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "resultSchema "+err.Error())
			return
		}
		opts.ResultSchema = structured.Canonical(in.ResultSchema)
	}
	if in.Wait < 0 {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "wait is a number of seconds")
		return
	}
	var agent agentsv1alpha1.Agent
	if !read(r.Context(), w, c, &agent) {
		return
	}
	if in.ExpectedAgentUID != "" && in.ExpectedAgentUID != string(agent.UID) {
		writeStatus(w, http.StatusConflict, "Conflict", "the agent was recreated since it was read")
		return
	}
	if err := runs.ValidateSession(session, &agent, in.Repository != nil); err != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", err.Error())
		return
	}
	var harness *agentsv1alpha1.RunHarnessSettings
	if in.Model != nil || in.ReasoningEffort != nil || in.Repository != nil {
		h := agent.Spec.Runtime.Harness
		if h == nil {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "model, reasoningEffort and repository are for a Harness agent")
			return
		}
		harness = &agentsv1alpha1.RunHarnessSettings{}
		if in.Model != nil {
			m := strings.TrimSpace(*in.Model)
			if m != "" && !agentsv1alpha1.ValidHarnessModelID(m) {
				writeStatus(w, http.StatusBadRequest, "BadRequest", "model is not a valid harness model ID")
				return
			}
			harness.Model = m
		}
		if in.ReasoningEffort != nil {
			effort := strings.TrimSpace(*in.ReasoningEffort)
			if effort != "" && !runs.ValidSessionReasoningEffort(effort) {
				writeStatus(w, http.StatusBadRequest, "BadRequest", "reasoningEffort must be a lowercase identifier (at most 32 chars)")
				return
			}
			harness.ReasoningEffort = effort
		}
		if in.Repository != nil && in.SessionID != "" {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "a repository run gets a session of its own: leave sessionId empty")
			return
		}
	}
	if in.Repository != nil {
		repo, ok := s.admitRepository(w, r, c, &agent, in.Repository)
		if !ok {
			return
		}
		in.Repository = repo
	}
	var signTuple *engine.SubagentAuthTuple
	signingKey := []byte(nil)
	if s.opts.Engine != nil {
		signingKey = s.opts.Engine.SigningKey()
	}
	if session != nil && session.Kind == "subagent" {
		if s.opts.Store == nil {
			writeStatus(w, http.StatusForbidden, "Forbidden", "delegation grant store unavailable")
			return
		}
		parentAgent := session.ParentAgentRef
		if parentAgent == "" {
			parentAgent = agent.Name
		}
		okGrant, gerr := s.opts.Store.HasDelegationGrant(r.Context(), c.Cluster, c.caller, parentAgent, session.ParentSessionID, session.Owner)
		if gerr != nil {
			writeError(w, gerr)
			return
		}
		if !okGrant {
			writeStatus(w, http.StatusForbidden, "Forbidden", "missing delegation grant to create subagent session")
			return
		}
		if len(signingKey) == 0 {
			writeStatus(w, http.StatusInternalServerError, "InternalError", "subagent signing key unavailable")
			return
		}
		var groupID, contextMode string
		if session.Subagent != nil {
			groupID = session.Subagent.GroupID
			contextMode = session.Subagent.ContextMode
		}
		signTuple = &engine.SubagentAuthTuple{
			Cluster:         c.Cluster,
			AgentUID:        string(agent.UID),
			ParentAgent:     parentAgent,
			ParentSessionID: session.ParentSessionID,
			Owner:           session.Owner,
			Visibility:      session.Visibility,
			GroupID:         groupID,
			ContextMode:     contextMode,
			EdgeWorkspace:   session.EdgeWorkspace,
		}
	}
	var subagentGroupID string
	if session != nil && session.Subagent != nil {
		subagentGroupID = session.Subagent.GroupID
	}
	if in.SessionID != "" && s.opts.Turns != nil {
		scope := assistant.Scope{Cluster: c.Cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
		sess, err := s.opts.Turns.GetSession(r.Context(), scope, assistant.Viewer{System: true}, in.SessionID)
		if err != nil && !errors.Is(err, assistantstore.ErrNotFound) {
			writeError(w, err)
			return
		}
		if err == nil {
			sub, isSub := engine.ParseSubagentSettings(sess.Settings)
			if isSub && sub.Subagent != nil && sub.Subagent.GroupID != "" {
				subagentGroupID = sub.Subagent.GroupID
			}
			if sess.Visibility != assistant.VisibilityShared && !isSub {
				writeStatus(w, http.StatusBadRequest, "BadRequest", "a run cannot continue a private session")
				return
			}
			if isSub {
				parentAgent := sub.ParentAgentRef
				if parentAgent == "" {
					parentAgent = agent.Name
				}
				owner := sub.Owner
				if owner == "" {
					owner = sess.CreatedBy
				}
				if sess.Visibility != assistant.VisibilityShared || strings.HasPrefix(c.caller, "system:serviceaccount:") {
					if s.opts.Store == nil {
						writeStatus(w, http.StatusForbidden, "Forbidden", "delegation grant store unavailable")
						return
					}
					okGrant, gerr := s.opts.Store.HasDelegationGrant(r.Context(), c.Cluster, c.caller, parentAgent, sub.ParentSessionID, owner)
					if gerr != nil {
						writeError(w, gerr)
						return
					}
					if !okGrant {
						writeStatus(w, http.StatusForbidden, "Forbidden", "missing delegation grant to continue subagent session")
						return
					}
				}
				if len(signingKey) == 0 {
					writeStatus(w, http.StatusInternalServerError, "InternalError", "subagent signing key unavailable")
					return
				}
				signTuple = &engine.SubagentAuthTuple{
					Cluster:         c.Cluster,
					AgentUID:        string(agent.UID),
					ParentAgent:     parentAgent,
					ParentSessionID: sub.ParentSessionID,
					Owner:           owner,
					Visibility:      string(sess.Visibility),
					SessionID:       in.SessionID,
				}
			}
		}
	}
	var signAnnotations func(*agentsv1alpha1.Run) map[string]string
	if signTuple != nil {
		tuple := *signTuple
		signAnnotations = func(createdRun *agentsv1alpha1.Run) map[string]string {
			t := tuple
			t.RunName = createdRun.Name
			t.RunUID = string(createdRun.UID)
			sig := engine.ComputeSubagentAuthSignature(signingKey, t)
			if sig == "" {
				return nil
			}
			return map[string]string{engine.RunSubagentAuthAnnotation: sig}
		}
	}
	run, created, err := runs.Create(r.Context(), c.client, s.opts.Store, c.Cluster, runs.Request{
		Agent:           &agent,
		Trigger:         agentsv1alpha1.RunTriggerAPI,
		Input:           structured.Task(in.Task, opts.ResultSchema),
		Options:         opts,
		SessionID:       in.SessionID,
		Session:         session,
		SubagentGroupID: subagentGroupID,
		SignAnnotations: signAnnotations,
		IdempotencyKey:  in.IdempotencyKey,
		HarnessSettings: harness,
		Repository:      in.Repository,
		Delivery:        &agentsv1alpha1.RunDelivery{SourceName: c.caller},
	})
	if errors.Is(err, runs.ErrAgentMismatch) {
		writeStatus(w, http.StatusConflict, "Conflict", err.Error())
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	phase := run.Status.Phase
	if phase == "" {
		phase = agentsv1alpha1.RunPhasePending
	}
	code := http.StatusAccepted
	if !created {
		code = http.StatusOK
	}
	out := runResponse{RunID: run.Name, SessionID: engine.RunSessionID(run), Phase: phase, Reused: !created}
	if in.Wait > 0 {
		// The run is going either way; a caller that asked to wait gets it
		// settled, or the id to poll when time is up.
		waited, err := s.waitForRun(r.Context(), c, run.Name, min(time.Duration(in.Wait)*time.Second, runWaitMax))
		if err == nil && runSettled(waited) {
			out.Phase, out.Run, code = waited.Status.Phase, waited, http.StatusOK
		} else if err == nil && waited.Status.Phase != "" {
			out.Phase = waited.Status.Phase
		}
	}
	writeJSON(w, code, out)
}

// inboxItem is one approval or question an agent's turn waits on.
type inboxItem struct {
	ID         string          `json:"id"`
	AgentName  string          `json:"agentName"`
	RunID      string          `json:"runID,omitempty"`
	SessionID  string          `json:"sessionID"`
	Visibility string          `json:"visibility,omitempty"`
	TurnID     string          `json:"turnID"`
	Kind       string          `json:"kind"`
	State      string          `json:"state"`
	Prompt     string          `json:"prompt"`
	Payload    json.RawMessage `json:"payload,omitempty"`
	Response   json.RawMessage `json:"response,omitempty"`
	CreatedAt  time.Time       `json:"createdAt"`
	UpdatedAt  time.Time       `json:"updatedAt"`
}

// inbox lists the agent's requests across its sessions, from the assistant
// store: pending ones unless ?state= says otherwise ("all" is every one).
// Answering one is the engine's respond verb.
func (s *Server) inbox(w http.ResponseWriter, r *http.Request, c *call) {
	if s.opts.Turns == nil {
		writeStatus(w, http.StatusServiceUnavailable, "Unavailable", "the add-on runs without the assistant store")
		return
	}
	var agent agentsv1alpha1.Agent
	if !read(r.Context(), w, c, &agent) {
		return
	}
	filter := assistantstore.RequestFilter{State: assistant.RequestPending}
	switch state := strings.TrimSpace(r.URL.Query().Get("state")); state {
	case "", string(assistant.RequestPending):
	case "all":
		filter.State = ""
	case string(assistant.RequestResolved), string(assistant.RequestCanceled):
		filter.State = assistant.RequestState(state)
	default:
		writeStatus(w, http.StatusBadRequest, "BadRequest", "state is pending, resolved, canceled or all")
		return
	}
	scope := assistant.Scope{Cluster: c.Cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	viewer := assistant.Viewer{User: c.caller}
	if who, ok := virtualworkspace.CallerFrom(r.Context()); ok {
		viewer = assistant.Viewer{User: who.GetName(), Groups: who.GetGroups()}
	}
	requests, err := s.opts.Turns.ListRequests(r.Context(), scope, filter)
	if err != nil {
		writeError(w, err)
		return
	}
	sessionVis := map[string]assistant.Visibility{}
	sessionVisible := map[string]bool{}
	runOf := map[string]string{}
	items := make([]inboxItem, 0, len(requests))
	for _, req := range requests {
		visOk, checked := sessionVisible[req.SessionID]
		if !checked {
			sess, err := s.opts.Turns.GetSession(r.Context(), scope, viewer, req.SessionID)
			switch {
			case err == nil:
				visOk = true
				sessionVis[req.SessionID] = sess.Visibility
			case errors.Is(err, assistantstore.ErrNotFound):
				visOk = false
				if s.opts.Store != nil && c.caller != "" {
					sysSess, serr := s.opts.Turns.GetSession(r.Context(), scope, assistant.Viewer{System: true}, req.SessionID)
					if serr != nil && !errors.Is(serr, assistantstore.ErrNotFound) {
						writeError(w, serr)
						return
					}
					if serr == nil {
						if sub, isSub := engine.ParseSubagentSettings(sysSess.Settings); isSub {
							effectiveParent := strings.TrimSpace(sub.ParentAgentRef)
							if effectiveParent == "" {
								effectiveParent = agent.Name
							}
							owner := strings.TrimSpace(sub.Owner)
							if owner == "" {
								owner = sysSess.CreatedBy
							}
							okGrant, gerr := s.opts.Store.HasDelegationGrant(r.Context(), c.Cluster, c.caller, effectiveParent, sub.ParentSessionID, owner)
							if gerr != nil {
								writeError(w, gerr)
								return
							}
							if okGrant {
								visOk = true
								sessionVis[req.SessionID] = sysSess.Visibility
							}
						}
					}
				}
			default:
				writeError(w, err)
				return
			}
			sessionVisible[req.SessionID] = visOk
		}
		if !visOk {
			continue
		}
		run, seen := runOf[req.TurnID]
		if !seen {
			if turn, err := s.opts.Turns.GetTurn(r.Context(), c.Cluster, req.TurnID); err == nil {
				run, _ = engine.RunOf(turn)
			}
			runOf[req.TurnID] = run
		}
		kind := "approval"
		if req.Kind == assistant.RequestInput {
			kind = "question"
		}
		updated := req.CreatedAt
		if !req.ResolvedAt.IsZero() {
			updated = req.ResolvedAt
		}
		items = append(items, inboxItem{
			ID: req.ID, AgentName: agent.Name, RunID: run, SessionID: req.SessionID,
			Visibility: string(sessionVis[req.SessionID]), TurnID: req.TurnID,
			Kind: kind, State: string(req.State), Prompt: req.Prompt, Payload: req.Payload, Response: req.Response,
			CreatedAt: req.CreatedAt, UpdatedAt: updated,
		})
	}
	writeList(w, items, nil)
}
