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

package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

// Position is where an attempt can be re-joined: the coordinates of work in
// flight, not a snapshot of it. The harness holds the transcript; re-joining
// is addressing the same attempt at the same cursor.
//
// Every field a receipt reports is taken from the receipt when it is set, and
// the session id in particular is AUTHORITATIVE: a harness may fork its session
// on a resume, and chaining onto what was sent would continue a conversation
// nobody is having.
type Position struct {
	TaskID    string
	AttemptID string
	Epoch     uint64
	SessionID string
	// Cursor is the last event consumed, so a re-join tails from there instead
	// of re-streaming what the caller has already recorded.
	Cursor uint64
	// ClarificationID is what a resume must echo to answer the QUESTION the
	// harness asked; PermissionID is what it must echo to answer a PERMISSION
	// prompt. They are different parks that resume differently, and at most
	// one is set.
	ClarificationID string
	PermissionID    string
}

// Observe folds a receipt into the position: every identity the receipt
// reports is taken from it when set.
//
// NOT the cursor. A receipt's cursor is the RUNNER's head — how far it has
// got — and Position.Cursor is how far the CALLER has consumed. Taking the
// receipt's would skip every event between the two, which is exactly what a
// re-join exists to read. The cursor advances only as events are consumed, and
// jumps only on a reconcile after a cursor gap, where the skipped events are
// already gone.
func (p *Position) Observe(receipt runner.Receipt) {
	if receipt.TaskID != "" {
		p.TaskID = receipt.TaskID
	}
	if receipt.AttemptID != "" {
		p.AttemptID = receipt.AttemptID
	}
	if receipt.AttemptEpoch != 0 {
		p.Epoch = receipt.AttemptEpoch
	}
	if receipt.SessionID != "" {
		p.SessionID = receipt.SessionID
	}
}

// Usage is what an attempt reported spending. Where a harness reports tokens
// and no price the cost stays zero: a number invented from a token count and a
// guessed rate would be wrong in a billing column.
type Usage struct {
	InputTokens  int64
	OutputTokens int64
	CostMicros   int64
}

// Snapshot is a Position plus what the follow had accumulated when it was
// taken. It is what Observer.Checkpoint offers.
type Snapshot struct {
	Position Position
	Usage    Usage
	// State is the opaque, versioned state of the event normalizer. Callers that
	// only need to rejoin the runner may omit it; callers that must preserve a
	// transcript and dedupe state should persist the complete Snapshot.
	State json.RawMessage
}

// Summary is what the stream said, accumulated, so a caller need not.
type Summary struct {
	// Text is every piece of prose the harness produced, in order.
	Text string
	// Final is the harness's own answer record when it produced one, and
	// otherwise the text. It is the presentation answer.
	Final string
	// Usage is what THIS follow saw reported. A caller re-joining an attempt
	// adds what it had already recorded.
	Usage Usage
}

// Parked describes a needs_input receipt. Exactly one field is set, and the two
// are answered differently: a Question with words, a Permission with a verdict
// on the named call. See Answer.
type Parked struct {
	Question   *runner.Clarification
	Permission *runner.PermissionRequest
}

// Outcome is how a follow ended. Receipt is the authority; Position is where
// the attempt stands; Parked is set when the receipt is needs_input.
type Outcome struct {
	Receipt  runner.Receipt
	Position Position
	Summary  Summary
	Parked   *Parked
	// Snapshot is the complete normalizer state at Position. It is useful when
	// the attempt parks before the next quiet-stream checkpoint.
	Snapshot Snapshot
}

// Terminal reports whether the attempt is over.
func (o Outcome) Terminal() bool { return o.Receipt.Phase.IsTerminal() }

// Completed reports a successful end.
func (o Outcome) Completed() bool { return o.Receipt.Phase == runner.PhaseCompleted }

const (
	// cancelPoll is how often the receipt is re-read after a cancel was posted.
	// The runner stops a harness child and waits for it, so the gap between
	// "cancelling" and "cancelled" is real but short.
	cancelPoll = 250 * time.Millisecond

	// quietPoll spaces reconnects when a stream ends with nothing new on it.
	// Ordinarily the runner holds a stream open for 30 seconds before ending
	// it, so a reconnect costs one round trip a minute — but nothing in the
	// protocol PROMISES that, and a runner that answered every stream at once
	// would otherwise be hammered by a tight loop.
	quietPoll = 250 * time.Millisecond
)

// Start dispatches a fresh attempt and follows it to the end or to a park.
//
// A caller with a durability fence of its own — one that must write the start
// receipt down before anything else happens — calls Runner.Start itself and
// then Follow; this is the convenience for callers without one.
func Start(ctx context.Context, r Runner, req runner.StartRequest, obs Observer) (Outcome, error) {
	receipt, err := r.Start(ctx, req)
	if err != nil {
		return Outcome{}, Describe("starting the attempt", err)
	}
	return Follow(ctx, r, receipt, Position{}, obs)
}

// Resume answers a park and follows the attempt onward. Build req with
// ResumeRequest so the park is answered through the right field.
func Resume(ctx context.Context, r Runner, req runner.ResumeRequest, from Position, obs Observer) (Outcome, error) {
	receipt, err := r.Resume(ctx, req)
	if err != nil {
		return Outcome{Position: from}, Describe("resuming the attempt", err)
	}
	// The park is answered; the ids that named it must not survive onto the
	// next park, which the receipt will name afresh.
	from.ClarificationID, from.PermissionID = "", ""
	return Follow(ctx, r, receipt, from, obs)
}

// Rejoin picks an attempt back up from a position, which is what a caller does
// after its own process died: it does not know whether the attempt finished,
// parked or is still working, and Inspect is what tells it.
//
//   - Already over: the receipt is the answer, and resuming it would be a
//     second dispatch of work that is done.
//   - Parked: the receipt names the question or the prompt, and the caller
//     decides how to answer. Nothing is sent.
//   - Still working: tail it from the cursor. Nothing was lost.
func Rejoin(ctx context.Context, r Runner, pos Position, obs Observer) (Outcome, error) {
	if pos.AttemptID == "" {
		return Outcome{Position: pos}, errors.New("re-joining an attempt needs its id")
	}
	receipt, err := inspectWithRetry(ctx, r, pos.AttemptID, obs)
	if err != nil {
		return Outcome{Position: pos}, Describe("inspecting the attempt", err)
	}
	pos.Observe(receipt)
	if receipt.Phase.IsTerminal() || receipt.Phase == runner.PhaseNeedsInput {
		return outcomeFor(receipt, pos, newStream(obs, pos.Cursor))
	}
	return Follow(ctx, r, receipt, pos, obs)
}

// RejoinSnapshot restores normalized output and dedupe state, inspects the
// attempt, and reads every retained event after the saved cursor. Unlike a
// Position alone, this is sufficient for a caller that must return a complete
// transcript and usage total after its process restarts.
func RejoinSnapshot(ctx context.Context, r Runner, snap Snapshot, obs Observer) (Outcome, error) {
	if snap.Position.AttemptID == "" {
		return Outcome{Position: snap.Position, Snapshot: snap}, errors.New("re-joining an attempt needs its id")
	}
	s, err := restoreStream(obs, snap)
	if err != nil {
		return Outcome{Position: snap.Position, Snapshot: snap}, err
	}
	receipt, err := inspectWithRetry(ctx, r, snap.Position.AttemptID, obs)
	if err != nil {
		return Outcome{Position: snap.Position, Summary: s.summary(), Snapshot: s.snapshot(snap.Position)}, Describe("inspecting the attempt", err)
	}
	if receipt.Phase != runner.PhaseNeedsInput && (snap.Position.ClarificationID != "" || snap.Position.PermissionID != "") {
		s.clarification = nil
		s.clarificationFromReceipt = false
	}
	return followStream(ctx, r, receipt, snap.Position, obs, s, true)
}

// RestoreSnapshot reconstructs the normalized event state through pos.Cursor
// from the runner's retained journal. It is the migration path for older saved
// states that stored only coordinates and cumulative usage. Replays are silent;
// obs is consulted only for durable cancellation. Interrupted replays resume
// from the consumed cursor with the same bounded outage policy as Follow.
func RestoreSnapshot(ctx context.Context, r Runner, pos Position, obs Observer) (Snapshot, error) {
	if pos.AttemptID == "" {
		return Snapshot{Position: pos}, errors.New("restoring an attempt needs its id")
	}
	if obs == nil {
		obs = Noop{}
	}
	s := newStream(Noop{}, 0)
	s.turnStarted = pos.SessionID != ""
	s.recovering = true
	if pos.Cursor == 0 {
		return s.snapshot(pos), nil
	}
	outage := &readOutage{}
	open := func() (Stream, error) {
		return retryReadDuring(ctx, obs, outage, func() (Stream, error) {
			return r.Events(ctx, pos.AttemptID, s.cursor)
		})
	}
	stream, err := open()
	if err != nil {
		return Snapshot{Position: pos}, Describe("rebuilding saved event state", err)
	}
	defer func() {
		if stream != nil {
			_ = stream.Close()
		}
	}()
	for expected := uint64(1); expected <= pos.Cursor; {
		if err := obs.Aborted(ctx); err != nil {
			return s.snapshot(pos), outage.contextError(err)
		}
		event, err := stream.Next(ctx)
		if err != nil {
			if !retryableRead(err) {
				return s.snapshot(pos), fmt.Errorf("rebuilding saved event state through cursor %d at event %d: %w", pos.Cursor, expected, outage.contextError(err))
			}
			_ = stream.Close()
			stream = nil
			if err := outage.wait(ctx, obs, err); err != nil {
				return s.snapshot(pos), Describe("rebuilding saved event state", err)
			}
			stream, err = open()
			if err != nil {
				return s.snapshot(pos), Describe("rebuilding saved event state", err)
			}
			continue
		}
		if event.Cursor <= s.cursor {
			continue
		}
		if event.Cursor != expected {
			return s.snapshot(pos), fmt.Errorf("rebuilding saved event state through cursor %d: expected event %d, got cursor %d", pos.Cursor, expected, event.Cursor)
		}
		s.observe(event)
		*outage = readOutage{}
		expected++
	}
	return s.snapshot(pos), nil
}

// Follow tails an attempt's events from a position to a terminal phase or a
// park, reporting them through obs, and then reads the receipt — which is the
// authority on how it ended.
//
// Quiet-stream reconnection is expected: the runner closes silent streams so
// callers can check cancellation and re-read the receipt, including when an
// attempt ended during the quiet.
//
// Transport failures instead retry with capped backoff, preserving the consumed
// cursor. Retries honor caller deadlines and durable cancellation and stop after
// five minutes without recovery. Stream progress or a clean drain resets that
// outage budget; merely opening another connection does not.
func Follow(ctx context.Context, r Runner, receipt runner.Receipt, from Position, obs Observer) (Outcome, error) {
	return followStream(ctx, r, receipt, from, obs, newStream(obs, from.Cursor), false)
}

// FollowSnapshot continues from a persisted normalizer snapshot. The summary
// includes prior text and final output; Summary.Usage is only the spend since
// the saved cursor, while the returned Snapshot.Usage is cumulative.
func FollowSnapshot(ctx context.Context, r Runner, receipt runner.Receipt, snap Snapshot, obs Observer) (Outcome, error) {
	s, err := restoreStream(obs, snap)
	if err != nil {
		return Outcome{Position: snap.Position, Snapshot: snap}, err
	}
	return followStream(ctx, r, receipt, snap.Position, obs, s, true)
}

// ResumeSnapshot answers a park and continues with its accumulated normalized
// state. The new receipt remains authoritative for the session and epoch.
func ResumeSnapshot(ctx context.Context, r Runner, req runner.ResumeRequest, snap Snapshot, obs Observer) (Outcome, error) {
	s, err := restoreStream(obs, snap)
	if err != nil {
		return Outcome{Position: snap.Position, Snapshot: snap}, err
	}
	receipt, err := r.Resume(ctx, req)
	if err != nil {
		return Outcome{Position: snap.Position, Summary: s.summary(), Snapshot: s.snapshot(snap.Position)}, Describe("resuming the attempt", err)
	}
	s.tailText.Reset()
	s.clarification = nil
	s.clarificationFromReceipt = false
	from := snap.Position
	from.ClarificationID, from.PermissionID = "", ""
	return followStream(ctx, r, receipt, from, obs, s, true)
}

func followStream(ctx context.Context, r Runner, receipt runner.Receipt, from Position, obs Observer, s *stream, strictHistory bool) (Outcome, error) {
	if obs == nil {
		obs = Noop{}
	}
	s.obs = obs
	pos := from
	pos.Observe(receipt)
	attemptID := pos.AttemptID
	if attemptID == "" {
		return Outcome{Position: pos, Snapshot: s.snapshot(pos)}, errors.New("following an attempt needs its id")
	}
	s.observeReceipt(receipt)
	// caughtUp guards the ONE catch-up pass a terminal receipt is allowed: the
	// receipt's cursor can be ahead of ours when the phase changed during a
	// quiet stream, and the events in between are worth one more read. Without
	// the flag a runner whose cursor stays ahead — because the events it
	// counted have already been dropped — would be re-read forever.
	caughtUp := false
	outage := &readOutage{}
	for {
		if err := obs.Aborted(ctx); err != nil {
			return s.outcome(receipt, pos), outage.contextError(err)
		}
		stream, err := retryReadDuring(ctx, obs, outage, func() (Stream, error) {
			return r.Events(ctx, attemptID, s.cursor)
		})
		if err != nil && !IsSnapshotRequired(err) {
			return s.outcome(receipt, pos),
				Describe("following the attempt", err)
		}
		before := s.cursor
		var terminal, quiet bool
		if err == nil {
			terminal, quiet, err = drain(ctx, stream, s, strictHistory)
			_ = stream.Close()
		}
		// Cursor expiry can arrive in the HTTP response when opening a stream,
		// as well as while reading one. Both require the same reconciliation.
		if s.cursor > before || err == nil {
			*outage = readOutage{}
		}
		if s.cursor > before {
			caughtUp = false
		}
		switch {
		case err != nil:
			// A cursor the runner no longer holds means our view is incomplete,
			// and Inspect is the only thing that can restore it. Reconciling and
			// carrying on is the whole point of SnapshotRequired; failing over a
			// dropped event would throw away a turn that is still working.
			if IsSnapshotRequired(err) {
				reconciled, ierr := inspectWithRetry(ctx, r, attemptID, obs)
				if ierr != nil {
					return s.outcome(receipt, pos),
						Describe("reconciling after a cursor gap", ierr)
				}
				receipt = reconciled
				pos.Observe(reconciled)
				if strictHistory && reconciled.Cursor > s.cursor {
					return s.outcome(receipt, pos), incompleteHistoryError(s, reconciled.Cursor)
				}
				s.cursor = reconciled.Cursor
				s.observeReceipt(reconciled)
				if reconciled.Phase.IsTerminal() || reconciled.Phase == runner.PhaseNeedsInput {
					return outcomeFor(reconciled, pos, s)
				}
				continue
			}
			if retryableRead(err) {
				if s.cursor > before || outage.delay == 0 {
					obs.Checkpoint(s.snapshot(pos))
				}
				if retryErr := outage.wait(ctx, obs, err); retryErr != nil {
					return s.outcome(receipt, pos), retryErr
				}
				continue
			}
			return s.outcome(receipt, pos), outage.contextError(err)
		case terminal:
			final, ierr := inspectWithRetry(ctx, r, attemptID, obs)
			if ierr != nil {
				return s.outcome(receipt, pos),
					Describe("reading the finished attempt", ierr)
			}
			receipt = final
			pos.Observe(final)
			s.observeReceipt(final)
			// A terminal EVENT and a terminal RECEIPT are two facts, and the
			// event can arrive first: the runner publishes to subscribers while
			// it is still settling the attempt. Believing the event over the
			// receipt failed a turn with "neither finished nor waiting" on work
			// that had in fact completed. The receipt is the authority, so go
			// round again and ask it once more rather than concluding from the
			// event.
			if !final.Phase.IsTerminal() && final.Phase != runner.PhaseNeedsInput {
				select {
				case <-ctx.Done():
					return s.outcome(receipt, pos), ctx.Err()
				case <-time.After(quietPoll):
				}
				continue
			}
			if strictHistory && final.Cursor > s.cursor {
				if caughtUp {
					return s.outcome(receipt, pos), incompleteHistoryError(s, final.Cursor)
				}
				caughtUp = true
				continue
			}
			return outcomeFor(final, pos, s)
		case quiet:
			// The runner closed a quiet stream. Offer a checkpoint here — this
			// is a point where nothing is half-consumed — and ask the receipt
			// whether the attempt ended while we were not listening.
			obs.Checkpoint(s.snapshot(pos))
			current, ierr := inspectWithRetry(ctx, r, attemptID, obs)
			if ierr != nil {
				return s.outcome(receipt, pos),
					Describe("checking on the attempt", ierr)
			}
			receipt = current
			pos.Observe(current)
			s.observeReceipt(current)
			if current.Phase.IsTerminal() || current.Phase == runner.PhaseNeedsInput {
				if current.Cursor > s.cursor && !caughtUp {
					// Events were produced between our last read and the phase
					// change; pick them up before concluding. Once only — see
					// caughtUp.
					caughtUp = true
					continue
				}
				if strictHistory && current.Cursor > s.cursor {
					return s.outcome(receipt, pos), incompleteHistoryError(s, current.Cursor)
				}
				return outcomeFor(current, pos, s)
			}
			if s.cursor == before {
				// Nothing new and still running: wait before asking again.
				select {
				case <-ctx.Done():
					return s.outcome(receipt, pos), ctx.Err()
				case <-time.After(quietPoll):
				}
			}
		}
	}
}

// drain consumes one stream. quiet reports the ordinary end-of-stream the
// runner sends after a silent interval, as opposed to a terminal event.
func drain(ctx context.Context, st Stream, s *stream, strictHistory bool) (terminal, quiet bool, err error) {
	for {
		event, err := st.Next(ctx)
		switch {
		case errors.Is(err, io.EOF):
			return false, true, nil
		case err != nil:
			return false, false, err
		}
		if strictHistory && event.Cursor <= s.cursor {
			// Some runner adapters can replay their retained prefix. The cursor
			// is the dedupe boundary; never count or report an event twice.
			continue
		}
		if strictHistory && event.Cursor != s.cursor+1 {
			return false, false, incompleteHistoryEventError(s, event.Cursor)
		}
		if s.observe(event) {
			return true, false, nil
		}
		if event.Type == runner.EventCheckpoint {
			s.obs.Checkpoint(s.snapshot(Position{}))
		}
	}
}

// Cancel stops an attempt executing on the runner, and then OBSERVES that it
// stopped.
//
// The observation is the point. An attempt on somebody else's machine is
// `cancelling` until its harness child has actually been reaped and its
// terminal receipt says `cancelled`; returning before that would report a
// cancellation nobody has seen, and the next thing that read the attempt would
// find it still running. The caller bounds this through ctx; when the bound
// runs out the error says the attempt is still cancelling, which is the truth.
//
// A nil receipt with a nil error means there was nothing to cancel: the runner
// never heard of the attempt, or it had already ended.
func Cancel(ctx context.Context, r Runner, req runner.CancelRequest) (*runner.Receipt, error) {
	receipt, err := r.Cancel(ctx, req)
	if err != nil {
		if IsNothingToCancel(err) {
			return nil, nil
		}
		return nil, Describe("cancelling the attempt", err)
	}
	for !receipt.Phase.IsTerminal() {
		select {
		case <-ctx.Done():
			return &receipt, fmt.Errorf("attempt %s is %s, not cancelled: %w", req.AttemptID, receipt.Phase, ctx.Err())
		case <-time.After(cancelPoll):
		}
		observed, err := inspectWithRetry(ctx, r, req.AttemptID, nil)
		if err != nil {
			return &receipt, Describe(fmt.Sprintf("attempt %s is %s, not cancelled; observing it", req.AttemptID, receipt.Phase), err)
		}
		receipt = observed
	}
	return &receipt, nil
}

// outcomeFor maps a terminal or parked receipt, plus what the stream said, onto
// an Outcome.
func outcomeFor(receipt runner.Receipt, pos Position, s *stream) (Outcome, error) {
	pos = s.position(pos)
	out := s.outcome(receipt, pos)
	switch receipt.Phase {
	case runner.PhaseNeedsInput:
		// Two parks arrive on this phase and they are not interchangeable. A
		// PERMISSION request is a named tool call waiting on a verdict. A
		// QUESTION has no call at all and is answered with words. Reporting
		// either as the other gives a person a control that cannot mean
		// anything.
		if permission := receipt.Permission; permission != nil {
			out.Position.PermissionID = permission.ID
			out.Position.ClarificationID = ""
			out.Parked = &Parked{Permission: permission}
			out.Summary = s.summary()
			out.Snapshot = s.snapshot(out.Position)
			return out, nil
		}
		question := s.clarification
		if receipt.Clarification != nil {
			question = receipt.Clarification
		}
		if question == nil || strings.TrimSpace(question.Text) == "" {
			text := strings.TrimSpace(receipt.Blocker)
			if text == "" {
				text = "the harness is waiting for input"
			}
			id := ""
			if question != nil {
				id = question.ID
			}
			question = &runner.Clarification{ID: id, Text: text}
		}
		out.Position.ClarificationID = question.ID
		out.Position.PermissionID = ""
		out.Parked = &Parked{Question: question}
		out.Summary = s.summary()
		out.Snapshot = s.snapshot(out.Position)
		return out, nil
	case runner.PhaseCancelled, runner.PhaseFailed:
		s.endOpenTools()
		s.endOpenSubagents(receipt.Phase)
		out.Summary = s.summary()
		out.Snapshot = s.snapshot(out.Position)
		return out, Ended(receipt)
	case runner.PhaseCompleted:
		s.endOpenTools()
		s.endOpenSubagents(receipt.Phase)
		out.Summary = s.summary()
		s.reportAssistant(out.Summary.Final)
		out.Snapshot = s.snapshot(pos)
		return out, nil
	default:
		// Not terminal and not parked: the caller only reaches this with a
		// receipt it believed was one of the two, so say so rather than
		// reporting a phase as an answer.
		out.Summary = s.summary()
		out.Snapshot = s.snapshot(out.Position)
		return out, fmt.Errorf("attempt %s is %s, which is neither finished nor waiting", receipt.AttemptID, receipt.Phase)
	}
}

// summary renders what the stream accumulated. The clarification block is
// protocol, not prose: the question is carried as Parked.Question, and leaving
// the raw markers in the text showed a person the machinery instead of the
// question.
func (s *stream) summary() Summary {
	text := harness.StripClarification(s.text.String())
	final := harness.StripClarification(s.final)
	if strings.TrimSpace(final) == "" {
		final = strings.TrimSpace(harness.StripClarification(s.tailText.String()))
	}
	if strings.TrimSpace(final) == "" {
		final = strings.TrimSpace(text)
	}
	if strings.TrimSpace(text) == "" {
		text = final
	}
	return Summary{Text: text, Final: final, Usage: usageDelta(s.usage, s.usageAtStart)}
}

func (s *stream) reportAssistant(content string) {
	if s.turnDuration <= 0 {
		return
	}
	duration := s.turnDuration - s.toolDuration
	if duration < 0 {
		duration = 0
	}
	if observer, ok := s.obs.(AssistantObserver); ok {
		observer.Assistant(AssistantResult{Content: content, Complete: true, Duration: duration})
	}
}

func incompleteHistoryError(s *stream, runnerCursor uint64) error {
	cursorKind := "observed"
	verb := "follow"
	if s.recovering {
		cursorKind = "saved"
		verb = "recover"
	}
	return fmt.Errorf("cannot %s attempt: event history is incomplete after %s cursor %d (runner cursor %d)",
		verb, cursorKind, s.cursor, runnerCursor)
}

func incompleteHistoryEventError(s *stream, nextCursor uint64) error {
	cursorKind := "observed"
	verb := "follow"
	if s.recovering {
		cursorKind = "saved"
		verb = "recover"
	}
	return fmt.Errorf("cannot %s attempt: event history is incomplete after %s cursor %d (next event cursor %d)",
		verb, cursorKind, s.cursor, nextCursor)
}

func (s *stream) outcome(receipt runner.Receipt, pos Position) Outcome {
	pos = s.position(pos)
	return Outcome{Receipt: receipt, Position: pos, Summary: s.summary(), Snapshot: s.snapshot(pos)}
}

// position folds the stream's cursor into a position.
func (s *stream) position(pos Position) Position {
	if s.cursor > pos.Cursor {
		pos.Cursor = s.cursor
	}
	return pos
}

func maxEpoch(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}
