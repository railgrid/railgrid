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

// Package engine is where the agents add-on meets the shared assistant turn
// engine (pkg/addons/ai/assistant): the one seam the turn loop is mounted
// at. The add-on runs no model, keeps no transcript and calls no tool; the
// engine does. What the add-on gives it is Hooks: who an Agent is when a
// turn of it starts, and what an unattended turn's end means for its Run.
// Adapter (adapter.go) is the engine with those hooks, and plan.go what an
// Agent's turn runs with: its model, its prompt and memory, and its tools.
package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

// OwnerKind is the assistant.Scope kind of an Agent's sessions.
const OwnerKind = "Agent"

// Engine is the assistant turn engine, as the agents add-on uses it.
type Engine interface {
	// Start begins a turn: in req.SessionID when it is set (created if it is
	// not there), else in a session of its own. A turn with
	// req.ClientRequestID that exists already is returned instead, so a Run
	// is started at most once however often its reconcile repeats. The turn
	// then runs in the background; its status changes reach the Run
	// reconciler through the assistant store's turn feed.
	Start(ctx context.Context, req StartRequest) (assistant.Turn, error)
	// Interrupt stops a turn of the scope's, as the system: a running one at
	// its next safe point, one waiting on a person at once.
	Interrupt(ctx context.Context, scope assistant.Scope, sessionID, turnID string) (assistant.Turn, error)
	// Verbs is the engine's verbs for the Agent kind (assistant/verbs.Verbs:
	// sessions, turn, respond, ...), mounted on the add-on's virtual
	// workspace next to its own.
	Verbs() http.Handler
	// SigningKey returns the adapter's HMAC signing key for turn tokens and
	// delegated subagent run authorizations.
	SigningKey() []byte
}

// StartRequest is one turn the add-on asks for.
type StartRequest struct {
	// Scope is the Agent's: its workspace, name and UID.
	Scope assistant.Scope
	// SessionID continues a session; empty starts one.
	SessionID string
	// Title names a new session.
	Title string
	// Settings initializes a newly created session's settings JSON.
	Settings json.RawMessage
	// Model persists a default model ID on a new session, or updates a delegated subagent session in place.
	Model string
	// ReasoningEffort persists a reasoning effort override when continuing a delegated subagent session in place.
	ReasoningEffort string
	// Visibility sets a newly created session's visibility (empty defaults to shared).
	Visibility assistant.Visibility
	// Owner overrides CreatedBy for private delegated subagent sessions.
	Owner string
	// SubagentAuthorized is true when the caller already verified the HMAC
	// subagent authorization signature on the Run CR.
	SubagentAuthorized bool
	// SubagentAuthSignature carries the Run CR's HMAC authorization signature
	// for verifying continuation of an existing private subagent session.
	SubagentAuthSignature string
	// RunName and RunUID identify the Run CR executing this turn so
	// SubagentAuthSignature cannot be replayed across Run objects.
	RunName string
	RunUID  string
	// Actor is who the turn runs for: the person who started the run, or the
	// Schedule, Trigger or Channel that did.
	Actor string
	// Trigger is the Run's spec.trigger. Every trigger but "channel" is a
	// turn nobody watches: it runs on the agent's background Model and grant.
	Trigger string
	// ClientRequestID makes the start idempotent (RunRequestID).
	ClientRequestID string
	// Input is the user message the turn answers.
	Input string
}

// runRequestPrefix starts the ClientRequestID of a Run's turn.
const runRequestPrefix = "run/"

// RunRequestID is the ClientRequestID of the turn of the Run named run.
func RunRequestID(run string) string { return runRequestPrefix + run }

// attemptSeparator parts a retry's attempt number from its Run's name in a
// ClientRequestID: no object name has one.
const attemptSeparator = "#"

// RunAttemptRequestID is the ClientRequestID of the turn of attempt n of the
// Run named run: a retry is a new turn of the same Run. Attempt 1 is
// RunRequestID's.
func RunAttemptRequestID(run string, n int) string {
	if n <= 1 {
		return RunRequestID(run)
	}
	return runRequestPrefix + run + attemptSeparator + strconv.Itoa(n)
}

// RunSessionID is the session a Run's first turn runs in: its spec's, else
// one of its own named after it (Adapter.Start).
func RunSessionID(run *agentsv1alpha1.Run) string {
	if run.Spec.SessionID != "" {
		return run.Spec.SessionID
	}
	return ownSession(RunRequestID(run.Name))
}

// ownSession is the session named after a client request id.
func ownSession(clientRequestID string) string { return strings.ReplaceAll(clientRequestID, "/", "-") }

// RunOf is the Run a turn was started for, by its ClientRequestID.
func RunOf(turn assistant.Turn) (string, bool) {
	name, _, ok := runAttemptOf(turn)
	return name, ok
}

// Attempt is which attempt of its Run a turn is: 1 for the first.
func Attempt(turn assistant.Turn) int {
	_, n, _ := runAttemptOf(turn)
	return n
}

func runAttemptOf(turn assistant.Turn) (string, int, bool) {
	rest, ok := strings.CutPrefix(turn.ClientRequestID, runRequestPrefix)
	if !ok || rest == "" {
		return "", 0, false
	}
	name, number, retry := strings.Cut(rest, attemptSeparator)
	if !retry {
		return name, 1, true
	}
	n, err := strconv.Atoi(number)
	if err != nil || n < 2 || name == "" {
		return "", 0, false
	}
	return name, n, true
}
