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

// The verbs on a Run, the half of it that is not on the object:
//
//	POST runs/{name}/cancel  stop it
//	GET  runs/{name}/trace   its turn's transcript and journal
//	                         (?after=<event seq>&limit=)
//	GET  runs/{name}/wait    the Run, once it settles or ?timeoutSeconds= is up

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

// cancelResponse is what runs/{name}/cancel answers.
type cancelResponse struct {
	RunID string `json:"runId"`
	Phase string `json:"phase"`
	// CancelRequested is a turn asked to stop; its end reaches the Run.
	CancelRequested bool `json:"cancelRequested,omitempty"`
}

// cancelRun stops a run: its turn is interrupted through the engine, as the
// interrupt verb would (a running turn stops at its next safe point, one
// waiting on a person at once), and its end reaches the Run; a run with no
// turn yet ends Aborted at once. A run that ended is answered as it is.
func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request, c *call) {
	var run agentsv1alpha1.Run
	if !read(r.Context(), w, c, &run) {
		return
	}
	if agentsv1alpha1.RunFinished(run.Status.Phase) {
		writeJSON(w, http.StatusOK, cancelResponse{RunID: run.Name, Phase: run.Status.Phase})
		return
	}
	// A run waiting for its next attempt has no turn running: it is
	// stopped where it is, like one that never started.
	if run.Status.Turn != nil && !engine.RetryScheduled(&run) {
		s.interruptRun(w, r, c, &run)
		return
	}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := c.client.Get(r.Context(), clientKey(run.Name), &run); err != nil {
			return err
		}
		if (run.Status.Turn != nil && !engine.RetryScheduled(&run)) || agentsv1alpha1.RunFinished(run.Status.Phase) {
			return nil
		}
		run.Status.Phase = agentsv1alpha1.RunPhaseAborted
		run.Status.Message = "cancelled by " + c.caller + " before it started"
		if run.Status.Turn != nil {
			run.Status.Message = "cancelled by " + c.caller + " while it waited for its next attempt"
		}
		run.Status.FinishedAt = &metav1.Time{Time: s.now().Truncate(1e9)}
		return c.client.Status().Update(r.Context(), &run)
	})
	if err != nil {
		writeError(w, err)
		return
	}
	if run.Status.Turn != nil && !agentsv1alpha1.RunFinished(run.Status.Phase) && !engine.RetryScheduled(&run) {
		// Its turn started meanwhile: stop that.
		s.interruptRun(w, r, c, &run)
		return
	}
	writeJSON(w, http.StatusOK, cancelResponse{RunID: run.Name, Phase: run.Status.Phase})
}

// interruptRun interrupts the turn of a started run, in the session of the
// Agent incarnation that owns the run.
func (s *Server) interruptRun(w http.ResponseWriter, r *http.Request, c *call, run *agentsv1alpha1.Run) {
	if s.opts.Engine == nil {
		writeStatus(w, http.StatusServiceUnavailable, "Unavailable", "the add-on runs without the assistant turn engine")
		return
	}
	scope := assistant.Scope{Cluster: c.Cluster, OwnerKind: engine.OwnerKind, Owner: run.Spec.AgentRef}
	for _, ref := range run.OwnerReferences {
		if ref.Kind == engine.OwnerKind && ref.Name == run.Spec.AgentRef {
			scope.OwnerUID = string(ref.UID)
		}
	}
	turn, err := s.opts.Engine.Interrupt(r.Context(), scope, run.Status.Turn.SessionID, run.Status.Turn.TurnID)
	if errors.Is(err, assistantstore.ErrNotFound) {
		writeStatus(w, http.StatusNotFound, "NotFound", "the run's turn is not in the assistant store")
		return
	}
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, cancelResponse{RunID: run.Name, Phase: engine.Phase(turn.Status), CancelRequested: true})
}

// traceResponse is what runs/{name}/trace answers.
type traceResponse struct {
	RunID     string           `json:"runId"`
	SessionID string           `json:"sessionID,omitempty"`
	TurnID    string           `json:"turnID,omitempty"`
	Turn      *assistant.Turn  `json:"turn,omitempty"`
	Items     []assistant.Item `json:"items"`
	// Events are the turn's journal after ?after, and Next the cursor to
	// read on from.
	Events []assistant.Event `json:"events"`
	Next   int64             `json:"next"`
}

// traceRun reads the run's turn from the assistant store: the turn, its
// transcript items and its journal events, the latter paged by sequence.
func (s *Server) traceRun(w http.ResponseWriter, r *http.Request, c *call) {
	var run agentsv1alpha1.Run
	if !read(r.Context(), w, c, &run) {
		return
	}
	out := traceResponse{RunID: run.Name, Items: []assistant.Item{}, Events: []assistant.Event{}}
	if run.Status.Turn == nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	if s.opts.Turns == nil {
		writeStatus(w, http.StatusServiceUnavailable, "Unavailable", "the add-on runs without the assistant store")
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	ref := run.Status.Turn
	out.SessionID, out.TurnID, out.Next = ref.SessionID, ref.TurnID, after
	turn, err := s.opts.Turns.GetTurn(r.Context(), c.Cluster, ref.TurnID)
	if err != nil {
		writeError(w, err)
		return
	}
	out.Turn = &turn
	items, err := s.opts.Turns.ListItems(r.Context(), c.Cluster, ref.SessionID, assistantstore.ListOptions{Limit: assistantstore.MaxLimit})
	if err != nil {
		writeError(w, err)
		return
	}
	out.Items = slices.DeleteFunc(items, func(i assistant.Item) bool { return i.TurnID != ref.TurnID })
	events, err := s.opts.Turns.ListEvents(r.Context(), c.Cluster, ref.SessionID, after, assistantstore.ClampLimit(limit))
	if err != nil {
		writeError(w, err)
		return
	}
	for _, e := range events {
		out.Next = e.Seq
		if e.TurnID == ref.TurnID {
			out.Events = append(out.Events, e)
		}
	}
	if out.Items == nil {
		out.Items = []assistant.Item{}
	}
	writeJSON(w, http.StatusOK, out)
}

const (
	// waitMaxTimeout bounds runs/{name}/wait, which is cheap to ask again.
	waitMaxTimeout = 300 * time.Second
	// waitDefaultTimeout is its timeout when the caller names none.
	waitDefaultTimeout = 60 * time.Second
	// waitPollInterval is how often a wait reads the Run again.
	waitPollInterval = 500 * time.Millisecond
)

// waitRun answers the Run once it settles, or as it is when the timeout
// (?timeoutSeconds=, at most 300) is up. Safe to ask again. A caller with a
// kube client watches the Run instead; this is for one with no reason to
// hold a watch: a script, a job, another add-on.
func (s *Server) waitRun(w http.ResponseWriter, r *http.Request, c *call) {
	var run agentsv1alpha1.Run
	if !read(r.Context(), w, c, &run) {
		return
	}
	timeout := waitDefaultTimeout
	if v, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("timeoutSeconds"))); err == nil && v > 0 {
		timeout = min(time.Duration(v)*time.Second, waitMaxTimeout)
	}
	settled, err := s.waitForRun(r.Context(), c, run.Name, timeout)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, settled)
}

// waitForRun reads the Run until it settles (it ended, or waits on a
// person: nothing more happens until somebody acts) or timeout is up, and
// returns it as it is then.
func (s *Server) waitForRun(ctx context.Context, c *call, name string, timeout time.Duration) (*agentsv1alpha1.Run, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tick := time.NewTicker(waitPollInterval)
	defer tick.Stop()
	run := &agentsv1alpha1.Run{}
	for {
		if err := c.client.Get(ctx, clientKey(name), run); err != nil {
			if ctx.Err() != nil && run.Name != "" {
				return run, nil
			}
			return nil, err
		}
		if runSettled(run) {
			return run, nil
		}
		select {
		case <-ctx.Done():
			return run, nil
		case <-tick.C:
		}
	}
}

// runSettled reports a run that stopped moving on its own.
func runSettled(run *agentsv1alpha1.Run) bool {
	return agentsv1alpha1.RunFinished(run.Status.Phase) || run.Status.Phase == agentsv1alpha1.RunPhasePendingApproval
}
