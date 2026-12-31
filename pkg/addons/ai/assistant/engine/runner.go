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
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

var (
	// errInterrupted ends a turn someone interrupted.
	errInterrupted = errors.New("the turn was interrupted")
	// errLeaseLost stops a turn this Engine no longer owns. It writes
	// nothing more: the new owner does.
	errLeaseLost = errors.New("the turn's lease was lost")
)

// checkpoint is what the engine keeps in Turn.Checkpoint: the scope, so a
// recovering Engine can find the session from the turn alone; how far the
// turn has taken steering; the request it waits on; and the runtime's own
// state.
type checkpoint struct {
	Scope          assistant.Scope `json:"scope"`
	Runtime        string          `json:"runtime,omitempty"`
	SteeredThrough int64           `json:"steeredThrough,omitempty"`
	RequestID      string          `json:"requestID,omitempty"`
	State          json.RawMessage `json:"state,omitempty"`
}

func readCheckpoint(raw json.RawMessage) (checkpoint, error) {
	var ck checkpoint
	if err := json.Unmarshal(raw, &ck); err != nil {
		return checkpoint{}, err
	}
	if err := ck.Scope.Validate(); err != nil {
		return checkpoint{}, err
	}
	return ck, nil
}

func turnKey(cluster, turnID string) string { return cluster + "/" + turnID }

func (e *Engine) runnerOf(cluster, turnID string) *runner {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.running[turnKey(cluster, turnID)]
}

// launch takes the turn's lease and drives it detached. It reports whether
// it did: a turn leased elsewhere, or already running here, is not.
func (e *Engine) launch(ctx context.Context, turn assistant.Turn, decision *runtime.Decision) bool {
	_, ok, _ := e.launchWith(ctx, turn, decision, nil)
	return ok
}

// launchWith takes the turn's lease, marks it running, invokes beforeDrive
// (or journals turn.running when beforeDrive is nil), and then drives it
// detached.
func (e *Engine) launchWith(ctx context.Context, turn assistant.Turn, decision *runtime.Decision, beforeDrive func(context.Context, assistant.Turn) error) (assistant.Turn, bool, error) {
	key := turnKey(turn.Cluster, turn.ID)
	e.mu.Lock()
	if _, taken := e.running[key]; taken || e.base.Err() != nil {
		e.mu.Unlock()
		return assistant.Turn{}, false, nil
	}
	e.running[key] = nil // reserved
	e.wg.Add(1)
	e.mu.Unlock()
	var r *runner
	release := func() {
		e.mu.Lock()
		if current, ok := e.running[key]; ok && current == r {
			delete(e.running, key)
		}
		e.mu.Unlock()
		e.wg.Done()
	}

	ctx = context.WithoutCancel(ctx)
	leased, err := e.cfg.Store.AcquireLease(ctx, turn.Cluster, turn.ID, e.cfg.Worker, e.cfg.LeaseTTL)
	if err != nil {
		release()
		return assistant.Turn{}, false, nil
	}
	ck, err := readCheckpoint(leased.Checkpoint)
	var session assistant.Session
	if err == nil {
		session, err = e.cfg.Store.GetSession(ctx, ck.Scope, assistant.Viewer{System: true}, leased.SessionID)
	}
	if err != nil {
		// Without its scope or session nobody can run the turn.
		leased.Status, leased.FinishedAt, leased.RunningSince = assistant.TurnFailed, time.Now(), time.Time{}
		leased.Error = mustJSON(map[string]string{"message": fmt.Sprintf("the turn cannot be resumed: %v", err)})
		if _, uerr := e.cfg.Store.UpdateTurn(ctx, leased); uerr == nil {
			recordTurnMetric(e.runtimeLabel(ck.Runtime), leased.Status, turnDuration(leased))
		}
		release()
		return assistant.Turn{}, false, err
	}
	runner := e.newRunner(session, leased)
	// The turn is running from here: whoever waits on it after this call
	// returns sees it so. RunningSince stays zero until startWork() so
	// tool/model preparation time is not counted as active work.
	if err := runner.update(ctx, func(t *assistant.Turn) {
		now := time.Now()
		t.Status = assistant.TurnRunning
		if t.StartedAt.IsZero() {
			t.StartedAt = now
		}
		t.RunningSince = time.Time{}
	}); err != nil {
		runner.close()
		release()
		return assistant.Turn{}, false, nil
	}
	running := runner.current()
	if beforeDrive != nil {
		if err := beforeDrive(ctx, running); err != nil {
			if uerr := runner.update(ctx, func(t *assistant.Turn) {
				t.Status, t.FinishedAt = assistant.TurnFailed, time.Now()
				t.Error = mustJSON(map[string]string{"message": fmt.Sprintf("journaling turn start: %v", err)})
			}); uerr == nil {
				cur := view(runner.current())
				_ = runner.event(ctx, "", assistant.EventTurnFailed, map[string]any{"turn": cur})
				recordTurnMetric(runner.runtimeName(), cur.Status, turnDuration(cur))
			}
			_, _ = e.cfg.Store.ReleaseLease(ctx, running.Cluster, running.ID, e.cfg.Worker)
			runner.close()
			release()
			return assistant.Turn{}, false, err
		}
	} else {
		_ = runner.event(ctx, "", assistant.EventTurnRunning, map[string]any{"turn": view(running)})
	}
	e.mu.Lock()
	e.running[key] = runner
	r = runner
	e.mu.Unlock()
	go func() {
		defer release()
		runner.drive(decision)
		e.mu.Lock()
		next := runner.handedOff()
		if current, ok := e.running[key]; ok && current == r {
			delete(e.running, key)
		}
		e.mu.Unlock()
		// An answer that arrived while the turn was parking resumes it now
		// that this runner has let go.
		if next != nil {
			e.launch(context.WithoutCancel(ctx), runner.current(), next)
			return
		}
		// A cancel that arrived while the turn was parking interrupts the
		// waiting turn now that e.running[key] has been cleared (linearized
		// with Interrupt's RequestCancel -> runnerOf check).
		if e.base.Err() == nil && runner.current().Status == assistant.TurnWaiting {
			cur := runner.current()
			latest, err := e.cfg.Store.GetTurn(context.WithoutCancel(ctx), cur.Cluster, cur.ID)
			if err == nil && latest.Status == assistant.TurnWaiting && latest.CancelRequested {
				_, _ = e.interrupt(context.WithoutCancel(ctx), runner.session.Scope, runner.session.ID, cur.ID)
			}
		}
	}()
	return running, true, nil
}

// handOff gives the turn's decision to the runner still letting go of it
// here, which resumes the turn when it is done. It reports whether there
// was one.
func (e *Engine) handOff(turn assistant.Turn, decision *runtime.Decision) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.running[turnKey(turn.Cluster, turn.ID)]
	if r == nil {
		return false
	}
	r.mu.Lock()
	r.next = decision
	r.mu.Unlock()
	return true
}

func (r *runner) handedOff() *runtime.Decision {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.next
}

// resume drives a waiting turn on with a decision: here, by the runner
// that parked it if that one has not let go yet, or by whichever Engine
// next gets its lease, which a parking Engine releases within moments.
// Past a short wait it is left to Recover.
func (e *Engine) resume(ctx context.Context, turn assistant.Turn, decision *runtime.Decision) {
	deadline := time.Now().Add(2 * time.Second)
	for {
		if e.launch(ctx, turn, decision) || e.handOff(turn, decision) || time.Now().After(deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(25 * time.Millisecond):
		}
		next, err := e.cfg.Store.GetTurn(ctx, turn.Cluster, turn.ID)
		if err != nil || next.Status != assistant.TurnWaiting {
			return
		}
		turn = next
	}
}

// runner is one turn being driven by this Engine, and the Sink its runtime
// reports to.
type runner struct {
	e *Engine
	// cluster and turnID never change; turn does, under mu.
	cluster, turnID string
	session         assistant.Session
	rtTurn          runtime.Turn
	ctx             context.Context
	cancel          context.CancelCauseFunc
	prepCtx         context.Context
	prepCancel      context.CancelFunc
	// resuming is set when the turn had run before this runner took it.
	resuming bool

	mu          sync.Mutex
	turn        assistant.Turn
	ck          checkpoint
	rt          runtime.Runtime
	message     *stream
	reasoning   *ephemeralStream
	closed      bool
	sinkErr     error
	lastItemSeq atomic.Int64
	// workSince is when the runtime's work not yet in turn.WorkedMS began;
	// zero while the runtime is not running, so neither waiting on a request
	// nor the gap before another Engine recovers the turn counts as work.
	// Each write of the turn saves the work done so far, so an Engine that
	// stops mid-turn does not lose it.
	workSince time.Time
	// next is a decision that arrived while this runner was parking.
	next *runtime.Decision
	// receipts are what the turn's calls recorded (tools.Record), taken
	// when a call settles; prior is the receipt a resumed call's item
	// already holds, for a call the ledger replays without running it.
	receipts *tools.Receipts
	prior    map[string]tools.Receipt
	// toolMu serializes tool item writes (ToolUpdate, flushToolUpdate, ToolEnd)
	// with lock order toolMu -> mu so a trailing flush can never regress a
	// settled tool item back to in_progress.
	toolMu            sync.Mutex
	settledTools      map[string]bool
	toolOutputs       map[string]string
	toolUpdateAt      map[string]time.Time
	toolUpdateSig     map[string]string
	toolUpdatePending map[string]pendingToolUpdate
	toolUpdateTimer   map[string]*time.Timer
	subagentMu        sync.Mutex
	subagents         map[string]*subagentRecord
	steerCh           chan struct{}
	subagentsSeeded   bool
	subagentsStopped  bool
}

type pendingToolUpdate struct {
	data   json.RawMessage
	output string
}

type subagentRecord struct {
	status        assistant.ItemStatus
	digest        [32]byte
	fromResume    bool
	lastPersist   time.Time
	pending       *pendingSubagentUpdate
	timer         *time.Timer
	timerGen      uint64
	reasoningSent map[string]string
}

type pendingSubagentUpdate struct {
	content string
	data    json.RawMessage
	digest  [32]byte
}

// stream is an item whose text is arriving.
type stream struct {
	item    assistant.Item
	text    strings.Builder
	pending strings.Builder
	timer   *time.Timer
}

// ephemeralStream tracks a live-only reasoning stream broadcast without
// writing rows to assistant_items or assistant_events.
type ephemeralStream struct {
	id        string
	afterSeq  int64
	createdAt time.Time
	pending   strings.Builder
	timer     *time.Timer
}

type reasoningMeta struct {
	AfterSeq int64 `json:"afterSeq,omitempty"`
}

type reasoningDeltaPayload struct {
	Delta    string             `json:"delta"`
	Type     assistant.ItemType `json:"type"`
	AfterSeq int64              `json:"afterSeq,omitempty"`
}

const subagentReasoningDeltaType = "subagent_reasoning"

type subagentReasoningDeltaPayload struct {
	Delta       string `json:"delta"`
	Type        string `json:"type"`
	StepID      string `json:"stepID"`
	AfterStepID string `json:"afterStepID,omitempty"`
	Replace     bool   `json:"replace,omitempty"`
}

const (
	maxReasoningChunkBytes     = 2048
	maxReasoningDeltaJSONBytes = 4096
	ephemeralPublishTimeout    = 2 * time.Second
)

var (
	_ runtime.Sink         = (*runner)(nil)
	_ runtime.NoticeSink   = (*runner)(nil)
	_ runtime.SubagentSink = (*runner)(nil)
)

func (e *Engine) newRunner(session assistant.Session, turn assistant.Turn) *runner {
	ctx, cancel := context.WithCancelCause(e.base)
	prepCtx, prepCancel := context.WithCancel(e.base)
	receipts := tools.NewReceipts()
	ctx = tools.WithReceipts(ctx, receipts)
	ck, _ := readCheckpoint(turn.Checkpoint)
	ck.Scope = session.Scope
	r := &runner{
		e: e, cluster: turn.Cluster, turnID: turn.ID, session: session, turn: turn, ck: ck,
		ctx: ctx, cancel: cancel, prepCtx: prepCtx, prepCancel: prepCancel,
		receipts: receipts, prior: map[string]tools.Receipt{}, subagents: map[string]*subagentRecord{},
		steerCh:  make(chan struct{}, 1),
		resuming: !turn.StartedAt.IsZero(),
		rtTurn:   runtime.Turn{Scope: session.Scope, SessionID: session.ID, TurnID: turn.ID, Actor: turn.Actor},
	}
	r.recordItemSeq(session.ItemSeq)
	return r
}

func (r *runner) recordItemSeq(seq int64) {
	if seq <= 0 {
		return
	}
	for {
		cur := r.lastItemSeq.Load()
		if seq <= cur {
			return
		}
		if r.lastItemSeq.CompareAndSwap(cur, seq) {
			return
		}
	}
}

func (r *runner) close() {
	r.mu.Lock()
	r.closed = true
	for id, timer := range r.toolUpdateTimer {
		timer.Stop()
		delete(r.toolUpdateTimer, id)
	}
	clear(r.toolUpdatePending)
	if r.reasoning != nil {
		if r.reasoning.timer != nil {
			r.reasoning.timer.Stop()
			r.reasoning.timer = nil
		}
		r.reasoning = nil
	}
	r.mu.Unlock()
	r.stopSubagentTimers()
	r.prepCancel()
	r.cancel(nil)
}

func (r *runner) runtimeOf() runtime.Runtime {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rt
}

// runtimeLabel normalizes a runtime name against the engine's registered
// runtimes so Prometheus labels stay bounded to known runtimes or "unknown".
func (e *Engine) runtimeLabel(name string) string {
	if name == "" || e == nil || e.cfg.Runtimes[name] == nil {
		return "unknown"
	}
	return name
}

func (r *runner) runtimeName() string {
	r.mu.Lock()
	name := r.ck.Runtime
	r.mu.Unlock()
	if name == "" {
		name = r.session.Runtime
	}
	if name == "" {
		name = modelruntime.Name
	}
	return r.e.runtimeLabel(name)
}

func (r *runner) current() assistant.Turn {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.turn
}

// drive runs the turn to its end, or to a park.
func (r *runner) drive(decision *runtime.Decision) {
	defer r.close()
	go r.keepLease()
	ctx := r.ctx
	fail := func(err error) {
		if r.current().CancelRequested {
			r.finish(ctx, runtime.Outcome{Status: runtime.StatusCanceled}, errInterrupted)
			return
		}
		if latest, gerr := r.e.cfg.Store.GetTurn(context.WithoutCancel(ctx), r.cluster, r.turnID); gerr == nil && latest.CancelRequested {
			r.finish(ctx, runtime.Outcome{Status: runtime.StatusCanceled}, errInterrupted)
			return
		}
		r.finish(ctx, runtime.Outcome{Status: runtime.StatusFailed}, err)
	}
	r.status(ctx, nil)

	r.mu.Lock()
	state := r.ck.State
	r.mu.Unlock()
	prepCtx := ctx
	if len(state) > 0 || r.resuming || r.current().CancelRequested {
		prepCtx = r.prepCtx
	}

	opening, err := r.findInput(prepCtx)
	if err != nil {
		fail(err)
		return
	}
	r.recordItemSeq(opening.Seq)
	plan, err := r.e.cfg.Hooks.PrepareTurn(prepCtx, TurnContext{Session: r.session, Turn: view(r.current()), Input: opening, Resuming: r.resuming, HasCheckpoint: len(state) > 0})
	if err != nil {
		fail(fmt.Errorf("preparing the turn: %w", err))
		return
	}
	if plan.Timeout > 0 {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeoutCause(ctx, plan.Timeout, errTimedOut)
		defer stop()
		if prepCtx == r.prepCtx {
			var prepStop context.CancelFunc
			prepCtx, prepStop = context.WithTimeoutCause(prepCtx, plan.Timeout, errTimedOut)
			defer prepStop()
		} else {
			prepCtx = ctx
		}
	}
	name := plan.Runtime
	if name == "" {
		name = r.session.Runtime
	}
	if name == "" {
		name = modelruntime.Name
	}
	rt := r.e.cfg.Runtimes[name]
	r.mu.Lock()
	r.rt = rt
	r.ck.Runtime = name
	state = r.ck.State
	r.mu.Unlock()
	if rt == nil {
		fail(fmt.Errorf("unknown runtime %q", name))
		return
	}

	in, closeSources, err := r.input(prepCtx, plan)
	defer closeSources()
	if err != nil {
		fail(err)
		return
	}

	r.startWork(ctx)
	var out runtime.Outcome
	if len(state) == 0 {
		// A fresh turn, or one that died before its first checkpoint: the
		// transcript is its conversation, and the ledger keeps any call it
		// already made from running twice.
		transcript, err := r.e.cfg.Store.Transcript(ctx, r.cluster, r.session.ID)
		if err != nil {
			r.stopWork()
			fail(err)
			return
		}
		in.Messages = project(transcript)
		if n := len(transcript); n > 0 {
			r.mu.Lock()
			r.ck.SteeredThrough = max(r.ck.SteeredThrough, transcript[n-1].Seq)
			r.mu.Unlock()
		}
		out, err = rt.Start(ctx, r.rtTurn, in, r)
		r.stopWork()
		out, err = timedOut(ctx, plan.Timeout, out, err)
		r.finish(ctx, out, err)
		return
	}
	out, err = rt.Resume(ctx, r.rtTurn, runtime.Resumption{State: state, Decision: decision, Input: in}, r)
	r.stopWork()
	out, err = timedOut(ctx, plan.Timeout, out, err)
	r.finish(ctx, out, err)
}

// errTimedOut stops a turn that ran past its plan's Timeout.
var errTimedOut = errors.New("the turn ran out of time")

// timedOut is a runtime's outcome as the turn ends when its Timeout stopped
// it: failed, saying so, where the runtime saw only a cancellation.
func timedOut(ctx context.Context, limit time.Duration, out runtime.Outcome, err error) (runtime.Outcome, error) {
	if !errors.Is(context.Cause(ctx), errTimedOut) || out.Status == runtime.StatusCompleted || out.Status == runtime.StatusParked {
		return out, err
	}
	out.Status = runtime.StatusFailed
	return out, fmt.Errorf("the turn ran longer than its limit of %s", limit)
}

// status tells the add-on that the turn runs, or waits on request.
func (r *runner) status(ctx context.Context, request *assistant.Request) {
	if hook := r.e.cfg.Hooks.OnTurnStatus; hook != nil {
		hook(context.WithoutCancel(ctx), r.session, view(r.current()), request)
	}
}

// findInput is the user message that opened the turn.
func (r *runner) findInput(ctx context.Context) (assistant.Item, error) {
	var after int64
	for {
		page, err := r.e.cfg.Store.ListItems(ctx, r.cluster, r.session.ID, store.ListOptions{After: after, Limit: store.MaxLimit})
		if err != nil {
			return assistant.Item{}, err
		}
		for _, it := range page {
			if it.ID == inputItemID(r.turnID) {
				return it, nil
			}
		}
		if len(page) < store.MaxLimit {
			return assistant.Item{}, fmt.Errorf("turn %s has no input message", r.turnID)
		}
		after = page[len(page)-1].Seq
	}
}

// startWork starts counting the runtime's work and persists RunningSince so
// reloads match WorkedMS without including preparation time.
func (r *runner) startWork(ctx context.Context) {
	r.mu.Lock()
	r.workSince = time.Now()
	_ = r.updateLocked(ctx, func(*assistant.Turn) {})
	r.mu.Unlock()
}

// stopWork adds the work not yet saved to the turn, which the turn's next
// write saves, and stops counting.
func (r *runner) stopWork() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.workSince.IsZero() {
		r.turn.WorkedMS += time.Since(r.workSince).Milliseconds()
		r.workSince = time.Time{}
	}
}

// input opens the plan's tool sources and resolves its models. A source
// that fails is noted in the transcript and left out.
func (r *runner) input(ctx context.Context, plan Plan) (runtime.Input, func(), error) {
	return r.inputWithOptions(ctx, plan, false)
}

func (r *runner) inputWithOptions(ctx context.Context, plan Plan, skipTools bool) (runtime.Input, func(), error) {
	var closers []func() error
	closeAll := func() {
		for _, c := range closers {
			_ = c()
		}
	}
	in := runtime.Input{
		System:       append([]string(nil), plan.System...),
		TurnSystem:   append([]string(nil), plan.TurnSystem...),
		Limits:       plan.Limits,
		SessionState: r.session.RuntimeState,
		Config:       plan.RuntimeConfig,
		Hydrate:      plan.Hydrate,
	}
	if r.session.ID != "" {
		sum := sha256.Sum256([]byte(r.cluster + "\x00" + r.session.ID))
		in.CacheKey = fmt.Sprintf("%x", sum[:16])
	}
	info := tools.TurnInfo{Scope: r.session.Scope, SessionID: r.session.ID, TurnID: r.turnID, Actor: r.rtTurn.Actor}
	if !skipTools && !r.current().CancelRequested {
		var all []tools.Tool
		groupInstructions := map[string][]string{}
		type openedSource struct {
			set tools.Set
			err error
		}
		opened := make([]openedSource, len(plan.Sources))
		if len(plan.Sources) == 1 {
			set, err := plan.Sources[0].Open(ctx, info)
			opened[0] = openedSource{set: set, err: err}
		} else if len(plan.Sources) > 1 {
			var wg sync.WaitGroup
			for i, src := range plan.Sources {
				wg.Add(1)
				go func(idx int, s tools.Source) {
					defer wg.Done()
					set, err := s.Open(ctx, info)
					opened[idx] = openedSource{set: set, err: err}
				}(i, src)
			}
			wg.Wait()
		}
		for _, res := range opened {
			if res.err == nil && res.set.Close != nil {
				closers = append(closers, res.set.Close)
			}
		}
		claimed := map[string]bool{}
		for _, res := range opened {
			if res.err != nil {
				if nerr := r.notice(ctx, fmt.Sprintf("Some tools are unavailable for this turn: %v", res.err)); nerr != nil {
					return in, closeAll, nerr
				}
				continue
			}
			var dropped []string
			droppedSeen := map[string]bool{}
			for _, t := range res.set.Tools {
				if claimed[t.Name] {
					if !droppedSeen[t.Name] {
						droppedSeen[t.Name] = true
						dropped = append(dropped, t.Name)
					}
					continue
				}
				all = append(all, t)
			}
			// Mark claimed after scanning this source so intra-source duplicates
			// still reach AssembleUsable and surface a skipped-tools notice.
			for _, t := range res.set.Tools {
				claimed[t.Name] = true
			}
			in.System = append(in.System, res.set.Instructions...)
			in.TurnSystem = append(in.TurnSystem, res.set.TurnInstructions...)
			if len(dropped) > 0 {
				in.System = append(in.System, fmt.Sprintf("These tools are left out because another tool has their name: %s.", strings.Join(dropped, ", ")))
			}
			for grp, lines := range res.set.GroupInstructions {
				groupInstructions[grp] = append(groupInstructions[grp], lines...)
			}
		}
		assembled, skipped := tools.AssembleUsable(all, tools.Assembly{
			Approver: plan.Approver, Middleware: plan.Middleware,
			Ledger: &tools.Ledger{Store: r.e.cfg.Store, Cluster: r.cluster, TurnID: r.turnID},
		})
		if len(skipped) > 0 {
			if nerr := r.notice(ctx, tools.FormatSkippedToolsNotice(skipped)); nerr != nil {
				return in, closeAll, nerr
			}
		}
		partitioned, deferInstructions := tools.PartitionDeferred(assembled, groupInstructions, tools.DefaultDeferredConfig())
		in.Tools = partitioned
		in.System = append(in.System, deferInstructions...)
	}
	if primary := strings.TrimSpace(plan.Model); primary != "" {
		if plan.Resolve == nil {
			return in, closeAll, errors.New("the plan names a model and no Resolve")
		}
		candidates := make([]string, 0, 1+len(plan.Fallbacks))
		seen := make(map[string]struct{}, 1+len(plan.Fallbacks))
		candidates = append(candidates, primary)
		seen[primary] = struct{}{}
		for _, raw := range plan.Fallbacks {
			name := strings.TrimSpace(raw)
			if name == "" {
				continue
			}
			if _, ok := seen[name]; ok {
				continue
			}
			seen[name] = struct{}{}
			candidates = append(candidates, name)
		}
		var (
			primaryErr        error
			firstErr          error
			firstErrName      string
			firstResolvedName string
		)
		for i, name := range candidates {
			settings, err := plan.Resolve(ctx, name)
			if err != nil {
				if ctx.Err() != nil || (!errors.Is(err, resolve.ErrNotReady) && !errors.Is(err, resolve.ErrNotFound)) {
					return in, closeAll, fmt.Errorf("model %q: %w", name, err)
				}
				if i == 0 {
					primaryErr = err
				}
				if firstErr == nil {
					firstErr, firstErrName = err, name
				}
				continue
			}
			if firstResolvedName == "" {
				firstResolvedName = name
			}
			in.Models = append(in.Models, settings)
		}
		if len(in.Models) == 0 {
			return in, closeAll, fmt.Errorf("model %q: %w", firstErrName, firstErr)
		}
		if primaryErr != nil && !r.resuming && !r.current().CancelRequested {
			used := strings.TrimSpace(in.Models[0].Model)
			if used == "" {
				used = firstResolvedName
			}
			reason := strings.TrimPrefix(primaryErr.Error(), fmt.Sprintf("model %q: ", primary))
			if nerr := r.notice(ctx, fmt.Sprintf("Model %q is unavailable (%s); using fallback %q.", primary, reason, used)); nerr != nil {
				return in, closeAll, nerr
			}
		}
	}
	return in, closeAll, nil
}

// keepLease renews the lease while the turn runs, and stops the turn when
// the lease is lost or someone set the cancel flag.
func (r *runner) keepLease() {
	tick := time.NewTicker(r.e.cfg.LeaseTTL / 3)
	defer tick.Stop()
	for {
		select {
		case <-r.ctx.Done():
			return
		case <-tick.C:
		}
		turn, err := r.e.cfg.Store.RenewLease(r.ctx, r.cluster, r.turnID, r.e.cfg.Worker, r.e.cfg.LeaseTTL)
		switch {
		case errors.Is(err, store.ErrLeaseLost) || errors.Is(err, store.ErrNotFound):
			r.loseLease()
			return
		case err == nil && turn.CancelRequested:
			r.interrupt()
			return
		}
	}
}

func (r *runner) loseLease() {
	r.prepCancel()
	r.cancel(errLeaseLost)
}

// interrupt stops the turn: the runtime first, so it knows the turn was
// stopped rather than abandoned by an Engine closing, then the context.
func (r *runner) interrupt() {
	if rt := r.runtimeOf(); rt != nil {
		_ = rt.Stop(context.WithoutCancel(r.ctx), r.rtTurn)
	}
	r.cancel(errInterrupted)
}

// update writes the turn. A revision conflict means another Engine took it.
func (r *runner) update(ctx context.Context, mutate func(*assistant.Turn)) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.updateLocked(ctx, mutate)
}

func (r *runner) updateLocked(ctx context.Context, mutate func(*assistant.Turn)) error {
	next := r.turn
	// The work since the last write goes with this one; whole milliseconds
	// only, the rest stays counting.
	var worked time.Duration
	if !r.workSince.IsZero() {
		worked = time.Since(r.workSince).Truncate(time.Millisecond)
		next.WorkedMS += worked.Milliseconds()
	}
	mutate(&next)
	if next.Status == assistant.TurnRunning {
		if !r.workSince.IsZero() {
			next.RunningSince = r.workSince.Add(worked)
		}
	} else {
		next.RunningSince = time.Time{}
	}
	saved, err := r.e.cfg.Store.UpdateTurn(ctx, next)
	if errors.Is(err, store.ErrConflict) {
		r.loseLease()
		return errLeaseLost
	}
	if err != nil {
		return err
	}
	r.turn = saved
	if !r.workSince.IsZero() {
		r.workSince = r.workSince.Add(worked)
	}
	return nil
}

func (r *runner) event(ctx context.Context, itemID string, typ assistant.EventType, data any) error {
	return r.e.event(ctx, r.cluster, r.session.ID, r.turnID, itemID, typ, data)
}

// item appends an item of this turn and journals it: completed items as
// item.completed, others as item.started.
func (r *runner) item(ctx context.Context, it assistant.Item) (assistant.Item, error) {
	it.Cluster, it.SessionID, it.TurnID = r.cluster, r.session.ID, r.turnID
	saved, err := r.e.cfg.Store.AppendItem(ctx, it)
	if err != nil {
		return assistant.Item{}, err
	}
	r.recordItemSeq(saved.Seq)
	typ := assistant.EventItemCompleted
	if saved.Status == assistant.ItemInProgress {
		typ = assistant.EventItemStarted
	}
	return saved, r.event(ctx, saved.ID, typ, map[string]any{"item": saved})
}

func (r *runner) settle(ctx context.Context, it assistant.Item) error {
	it.Cluster, it.SessionID = r.cluster, r.session.ID
	saved, err := r.e.cfg.Store.UpdateItem(ctx, it)
	if err != nil {
		return err
	}
	r.recordItemSeq(saved.Seq)
	return r.event(ctx, saved.ID, assistant.EventItemCompleted, map[string]any{"item": saved})
}

func (r *runner) Notice(ctx context.Context, text string) error {
	return r.notice(ctx, text)
}

func (r *runner) notice(ctx context.Context, text string) error {
	_, err := r.item(ctx, assistant.Item{ID: "n-" + r.turnID + "-" + rand.Text()[:10], Type: assistant.ItemNotice, Status: assistant.ItemCompleted, Content: text})
	return err
}

// Sink.

func (r *runner) Delta(text string) {
	r.streamText(&r.message, assistant.ItemAgentMessage, "m-", text)
}

func (r *runner) publishEphemeral(ctx context.Context, itemID string, typ assistant.EventType, data any) {
	pubCtx, cancel := context.WithTimeout(ctx, ephemeralPublishTimeout)
	defer cancel()
	_ = r.e.publishEphemeral(pubCtx, r.cluster, r.session.ID, r.turnID, itemID, typ, data)
}

func (r *runner) Reasoning(text string) {
	if text == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.sinkErr != nil || r.ctx.Err() != nil {
		return
	}
	s := r.reasoning
	if s == nil {
		now := time.Now().UTC().Truncate(time.Microsecond)
		s = &ephemeralStream{
			id:        "r-" + r.turnID + "-" + rand.Text()[:10],
			afterSeq:  r.lastItemSeq.Load(),
			createdAt: now,
		}
		r.reasoning = s
		r.publishEphemeral(r.ctx, s.id, assistant.EventItemStarted, map[string]any{
			"item": assistant.Item{
				Cluster:   r.cluster,
				SessionID: r.session.ID,
				ID:        s.id,
				TurnID:    r.turnID,
				Type:      assistant.ItemReasoning,
				Role:      string(runtime.RoleAssistant),
				Status:    assistant.ItemInProgress,
				Data:      mustJSON(reasoningMeta{AfterSeq: s.afterSeq}),
				CreatedAt: s.createdAt,
				UpdatedAt: s.createdAt,
			},
		})
	}
	s.pending.WriteString(text)
	if s.pending.Len() >= r.e.cfg.CoalesceBytes {
		r.flushReasoningLocked(r.ctx, s)
		return
	}
	if s.timer == nil {
		s.timer = time.AfterFunc(r.e.cfg.CoalesceInterval, func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			if !r.closed && r.reasoning == s && r.ctx.Err() == nil {
				r.flushReasoningLocked(r.ctx, s)
			}
		})
	}
}

// emitChunkedDelta splits text into UTF-8-safe chunks whose marshaled JSON
// payload stays <= maxReasoningDeltaJSONBytes (keeping the Postgres NOTIFY
// envelope strictly under 7500 bytes).
func emitChunkedDelta(text string, build func(chunk string, first bool) any, emit func(payload any)) {
	rem := text
	first := true
	for len(rem) > 0 {
		limit := min(len(rem), maxReasoningChunkBytes)
		chunk := utf8Prefix(rem, limit)
		payload := build(chunk, first)
		for len(chunk) > 0 {
			raw, err := json.Marshal(payload)
			if err == nil && len(raw) <= maxReasoningDeltaJSONBytes {
				break
			}
			if limit <= 1 {
				break
			}
			nextLimit := max(1, limit/2)
			chunk = utf8Prefix(rem, nextLimit)
			limit = len(chunk)
			payload = build(chunk, first)
		}
		if chunk == "" {
			break
		}
		emit(payload)
		first = false
		rem = rem[len(chunk):]
	}
}

// flushReasoningLocked broadcasts buffered live-only reasoning text in UTF-8-safe
// chunks sized so the Postgres NOTIFY envelope stays strictly under 7500 bytes.
// Delivery is best-effort and never sets r.sinkErr.
func (r *runner) flushReasoningLocked(ctx context.Context, s *ephemeralStream) {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	if s.pending.Len() == 0 {
		return
	}
	rem := s.pending.String()
	s.pending.Reset()
	emitChunkedDelta(rem, func(chunk string, _ bool) any {
		return reasoningDeltaPayload{Delta: chunk, Type: assistant.ItemReasoning, AfterSeq: s.afterSeq}
	}, func(payload any) {
		r.publishEphemeral(ctx, s.id, assistant.EventItemDelta, payload)
	})
}

func utf8Prefix(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	if cut == 0 {
		if utf8.RuneStart(s[0]) {
			_, size := utf8.DecodeRuneInString(s)
			return s[:max(1, size)]
		}
		// Leading invalid continuation bytes: batch them up to maxBytes
		// (stopping at the next rune start) instead of emitting 1-byte chunks.
		end := 1
		for end < maxBytes && !utf8.RuneStart(s[end]) {
			end++
		}
		return s[:end]
	}
	return s[:cut]
}

func (r *runner) closeReasoningLocked(ctx context.Context, status assistant.ItemStatus) {
	s := r.reasoning
	if s == nil {
		return
	}
	r.reasoning = nil
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	r.flushReasoningLocked(ctx, s)
	now := time.Now().UTC().Truncate(time.Microsecond)
	r.publishEphemeral(ctx, s.id, assistant.EventItemCompleted, map[string]any{
		"item": assistant.Item{
			Cluster:   r.cluster,
			SessionID: r.session.ID,
			ID:        s.id,
			TurnID:    r.turnID,
			Type:      assistant.ItemReasoning,
			Role:      string(runtime.RoleAssistant),
			Status:    status,
			Data:      mustJSON(reasoningMeta{AfterSeq: s.afterSeq}),
			CreatedAt: s.createdAt,
			UpdatedAt: now,
		},
	})
}

// streamText appends text to a streaming item, starting the item with its
// first text, and journals it in batches: at CoalesceBytes, or
// CoalesceInterval after the batch began.
func (r *runner) streamText(slot **stream, typ assistant.ItemType, prefix, text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sinkErr != nil {
		return
	}
	s := *slot
	if s == nil && strings.TrimSpace(text) == "" {
		return
	}
	if typ == assistant.ItemAgentMessage {
		r.closeReasoningLocked(r.ctx, assistant.ItemCompleted)
	}
	if s == nil {
		item, err := r.item(r.ctx, assistant.Item{
			ID: prefix + r.turnID + "-" + rand.Text()[:10], Type: typ,
			Role: string(runtime.RoleAssistant), Status: assistant.ItemInProgress,
		})
		if err != nil {
			r.sinkErr = err
			return
		}
		s = &stream{item: item}
		*slot = s
	}
	s.text.WriteString(text)
	s.pending.WriteString(text)
	if s.pending.Len() >= r.e.cfg.CoalesceBytes {
		r.flushLocked(s)
		return
	}
	if s.timer == nil {
		s.timer = time.AfterFunc(r.e.cfg.CoalesceInterval, func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			if *slot == s {
				r.flushLocked(s)
			}
		})
	}
}

func (r *runner) flushLocked(s *stream) {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	if s.pending.Len() == 0 || r.sinkErr != nil {
		return
	}
	if err := r.event(context.WithoutCancel(r.ctx), s.item.ID, assistant.EventItemDelta, map[string]string{"delta": s.pending.String()}); err != nil {
		r.sinkErr = err
	}
	s.pending.Reset()
}

// closeStream settles a streaming item.
func (r *runner) closeStream(ctx context.Context, slot **stream, status assistant.ItemStatus, content string, phase assistant.Phase, data json.RawMessage) error {
	s := *slot
	if s == nil {
		return nil
	}
	*slot = nil
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.pending.Reset()
	it := s.item
	it.Status, it.Content, it.Phase, it.Data = status, content, phase, data
	return r.settle(ctx, it)
}

func isToolNamed(callName, target string) bool {
	return callName == target ||
		strings.HasSuffix(callName, "__"+target) ||
		strings.HasSuffix(callName, ": "+target) ||
		strings.HasSuffix(callName, "/"+target) ||
		callName == "Run "+target ||
		callName == "MCP Tool "+target
}

func redactToolCallArguments(call runtime.ToolCall) string {
	if isToolNamed(call.Name, tools.RenderUIName) {
		return tools.RedactRenderUIArguments(call.Arguments)
	}
	return call.Arguments
}

func redactToolCalls(calls []runtime.ToolCall) []runtime.ToolCall {
	var cloned []runtime.ToolCall
	for i, call := range calls {
		if !isToolNamed(call.Name, tools.RenderUIName) {
			continue
		}
		if cloned == nil {
			cloned = append([]runtime.ToolCall(nil), calls...)
		}
		cloned[i].Arguments = tools.RedactRenderUIArguments(call.Arguments)
	}
	if cloned != nil {
		return cloned
	}
	return calls
}

func (r *runner) AssistantMessage(ctx context.Context, m runtime.AssistantMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sinkErr != nil {
		return r.sinkErr
	}
	r.closeReasoningLocked(ctx, assistant.ItemCompleted)
	data := mustJSON(messageData{ToolCalls: redactToolCalls(m.ToolCalls), Model: m.Model, StopReason: m.StopReason})
	if r.message == nil {
		if m.Content == "" && len(m.ToolCalls) == 0 {
			return nil
		}
		_, err := r.item(ctx, assistant.Item{
			ID: "m-" + r.turnID + "-" + rand.Text()[:10], Type: assistant.ItemAgentMessage, Role: string(runtime.RoleAssistant),
			Status: assistant.ItemCompleted, Phase: m.Phase, Content: m.Content, Data: data,
		})
		return err
	}
	return r.closeStream(ctx, &r.message, assistant.ItemCompleted, m.Content, m.Phase, data)
}

func (r *runner) Compacted(ctx context.Context, summary string, retained []string) error {
	session, err := r.e.cfg.Store.GetSession(ctx, r.session.Scope, assistant.Viewer{System: true}, r.session.ID)
	if err != nil {
		return err
	}
	if session.ItemSeq == 0 {
		return nil
	}
	_, err = r.item(ctx, assistant.Item{
		ID: "c-" + r.turnID + "-" + rand.Text()[:10], Type: assistant.ItemCompaction, Status: assistant.ItemCompleted,
		Content: summary, Data: mustJSON(compactionData{Retained: retained}), Through: session.ItemSeq,
	})
	return err
}

func toolItemID(turnID, callID string) string { return "t-" + turnID + "-" + callID }

func (r *runner) closeMessageAsCommentaryLocked(ctx context.Context) error {
	if r.message == nil {
		return nil
	}
	return r.closeStream(ctx, &r.message, assistant.ItemCompleted, strings.TrimSpace(r.message.text.String()), assistant.PhaseCommentary, nil)
}

func (r *runner) ToolStart(ctx context.Context, call runtime.ToolCall) error {
	r.mu.Lock()
	// ToolStart/Subagent close reasoning cleanly via origin/main helper.
	if r.sinkErr != nil {
		err := r.sinkErr
		r.mu.Unlock()
		return err
	}
	r.closeReasoningLocked(ctx, assistant.ItemCompleted)
	if err := r.closeMessageAsCommentaryLocked(ctx); err != nil {
		r.sinkErr = err
		r.mu.Unlock()
		return err
	}
	r.mu.Unlock()
	var locs []runtime.ToolLocation
	var diffs []runtime.ToolDiff
	if call.Meta != nil {
		locs = call.Meta.Locations
		diffs = call.Meta.Diffs
	}
	saved, err := r.item(ctx, assistant.Item{
		ID: toolItemID(r.turnID, call.ID), Type: assistant.ItemToolCall, Status: assistant.ItemInProgress,
		Data: mustJSON(toolData{
			CallID:    call.ID,
			Name:      call.Name,
			Arguments: redactToolCallArguments(call),
			Title:     call.Title,
			Kind:      call.Kind,
			Locations: locs,
			Diffs:     diffs,
		}),
	})
	if err != nil {
		return err
	}
	// A resumed turn re-appends the item and gets back the one it stored,
	// settled the first time with the call's receipt. The ledger replays
	// such a call without running it, so nothing records the receipt again.
	var stored toolData
	if saved.Status != assistant.ItemInProgress {
		r.mu.Lock()
		if json.Unmarshal(saved.Data, &stored) == nil && !stored.Error {
			r.prior[call.ID] = stored.Receipt
		}
		if r.settledTools == nil {
			r.settledTools = map[string]bool{}
		}
		r.settledTools[call.ID] = true
		if timer := r.toolUpdateTimer[call.ID]; timer != nil {
			timer.Stop()
			delete(r.toolUpdateTimer, call.ID)
		}
		delete(r.toolUpdatePending, call.ID)
		r.mu.Unlock()
	}
	return nil
}

// ToolUpdate updates an in-progress tool call item with refined title,
// arguments, ACP metadata, or live streamed output without ever regressing an
// already-settled tool item, preserving prior streamed output on metadata-only
// updates, and coalescing output-only writes with a trailing flush timer.
func (r *runner) ToolUpdate(ctx context.Context, call runtime.ToolCall, output string) error {
	r.toolMu.Lock()
	defer r.toolMu.Unlock()
	var locs []runtime.ToolLocation
	var diffs []runtime.ToolDiff
	if call.Meta != nil {
		locs = call.Meta.Locations
		diffs = call.Meta.Diffs
	}
	data := mustJSON(toolData{
		CallID:    call.ID,
		Name:      call.Name,
		Arguments: redactToolCallArguments(call),
		Title:     call.Title,
		Kind:      call.Kind,
		Locations: locs,
		Diffs:     diffs,
	})
	metaSig := string(data)

	r.mu.Lock()
	if r.sinkErr != nil {
		err := r.sinkErr
		r.mu.Unlock()
		return err
	}
	if r.closed || r.settledTools[call.ID] {
		r.mu.Unlock()
		return nil
	}
	if r.toolOutputs == nil {
		r.toolOutputs = map[string]string{}
		r.toolUpdateAt = map[string]time.Time{}
		r.toolUpdateSig = map[string]string{}
		r.toolUpdatePending = map[string]pendingToolUpdate{}
		r.toolUpdateTimer = map[string]*time.Timer{}
	}
	prevOutput := r.toolOutputs[call.ID]
	if output == "" && prevOutput != "" {
		output = prevOutput
	}
	prevMetaSig, hasPrev := r.toolUpdateSig[call.ID]
	metaChanged := !hasPrev || metaSig != prevMetaSig
	outputChanged := output != prevOutput
	if hasPrev && !metaChanged && !outputChanged {
		r.mu.Unlock()
		return nil
	}
	interval := r.e.cfg.CoalesceInterval
	if !metaChanged && outputChanged && interval > 0 {
		if last := r.toolUpdateAt[call.ID]; !last.IsZero() {
			if elapsed := time.Since(last); elapsed < interval {
				r.toolOutputs[call.ID] = output
				r.toolUpdatePending[call.ID] = pendingToolUpdate{data: data, output: output}
				if r.toolUpdateTimer[call.ID] == nil {
					callID := call.ID
					r.toolUpdateTimer[callID] = time.AfterFunc(interval-elapsed, func() {
						r.flushToolUpdate(callID)
					})
				}
				r.mu.Unlock()
				return nil
			}
		}
	}
	if timer := r.toolUpdateTimer[call.ID]; timer != nil {
		timer.Stop()
		delete(r.toolUpdateTimer, call.ID)
	}
	delete(r.toolUpdatePending, call.ID)
	r.toolOutputs[call.ID] = output
	r.toolUpdateSig[call.ID] = metaSig
	r.toolUpdateAt[call.ID] = time.Now()
	r.mu.Unlock()

	return r.writeToolUpdate(ctx, call.ID, data, output)
}

func (r *runner) flushToolUpdate(callID string) {
	r.toolMu.Lock()
	defer r.toolMu.Unlock()
	r.mu.Lock()
	delete(r.toolUpdateTimer, callID)
	pending, ok := r.toolUpdatePending[callID]
	delete(r.toolUpdatePending, callID)
	if !ok || r.closed || r.settledTools[callID] || r.sinkErr != nil {
		r.mu.Unlock()
		return
	}
	r.toolUpdateAt[callID] = time.Now()
	r.mu.Unlock()

	_ = r.writeToolUpdate(context.WithoutCancel(r.ctx), callID, pending.data, pending.output)
}

func (r *runner) writeToolUpdate(ctx context.Context, callID string, data json.RawMessage, output string) error {
	it := assistant.Item{
		ID:        toolItemID(r.turnID, callID),
		Cluster:   r.cluster,
		SessionID: r.session.ID,
		Status:    assistant.ItemInProgress,
		Content:   output,
		Data:      data,
	}
	saved, err := r.e.cfg.Store.UpdateItem(ctx, it)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	// toolMu + settledTools serialize writes against ToolEnd, so saved is always in_progress.
	return r.event(ctx, saved.ID, assistant.EventItemUpdated, map[string]any{"item": saved})
}

func (r *runner) ToolEnd(ctx context.Context, res runtime.ToolResult) error {
	r.toolMu.Lock()
	defer r.toolMu.Unlock()
	status := assistant.ItemCompleted
	if res.Error {
		status = assistant.ItemFailed
	}
	receipt, ran := r.receipts.Take(res.Call.ID)
	r.mu.Lock()
	if !ran {
		receipt = r.prior[res.Call.ID]
	}
	delete(r.prior, res.Call.ID)
	prevOutput := r.toolOutputs[res.Call.ID]
	delete(r.toolOutputs, res.Call.ID)
	delete(r.toolUpdateAt, res.Call.ID)
	delete(r.toolUpdateSig, res.Call.ID)
	delete(r.toolUpdatePending, res.Call.ID)
	if timer := r.toolUpdateTimer[res.Call.ID]; timer != nil {
		timer.Stop()
		delete(r.toolUpdateTimer, res.Call.ID)
	}
	if r.settledTools == nil {
		r.settledTools = map[string]bool{}
	}
	r.settledTools[res.Call.ID] = true
	r.mu.Unlock()
	if res.Error {
		receipt = tools.Receipt{}
	}
	args := res.Call.Arguments
	if receipt.UI != nil || isToolNamed(res.Call.Name, tools.RenderUIName) {
		args = tools.RedactRenderUIArguments(args)
	}
	content := res.Result
	if content == "" && prevOutput != "" {
		content = prevOutput
	}
	if isToolNamed(res.Call.Name, tools.ReadUIName) {
		content = tools.RedactReadUIResult(content)
	}
	var durationMS int64
	if res.Duration > 0 {
		durationMS = res.Duration.Milliseconds()
	}
	var locs []runtime.ToolLocation
	var diffs []runtime.ToolDiff
	if res.Call.Meta != nil {
		locs = res.Call.Meta.Locations
		diffs = res.Call.Meta.Diffs
	}
	return r.settle(ctx, assistant.Item{
		ID: toolItemID(r.turnID, res.Call.ID), Status: status, Content: content,
		Data: mustJSON(toolData{
			CallID:         res.Call.ID,
			Name:           res.Call.Name,
			Arguments:      args,
			Title:          res.Call.Title,
			Kind:           res.Call.Kind,
			Locations:      locs,
			Diffs:          diffs,
			Error:          res.Error,
			ExitCode:       res.ExitCode,
			OutcomeUnknown: res.OutcomeUnknown,
			DurationMS:     durationMS,
			Receipt:        receipt,
		}),
	})
}

func subagentItemID(turnID, subagentID string) string {
	return "sa-" + turnID + "-" + subagentID
}

func stripSubagentReasoning(sub runtime.Subagent) runtime.Subagent {
	if len(sub.Steps) == 0 {
		return sub
	}
	sub.Steps = slices.DeleteFunc(slices.Clone(sub.Steps), func(s runtime.SubagentStep) bool {
		return s.Kind == "reasoning"
	})
	return sub
}

func (r *runner) publishSubagentReasoningLocked(ctx context.Context, itemID string, rec *subagentRecord, steps []runtime.SubagentStep) {
	r.mu.Lock()
	skip := r.closed || r.sinkErr != nil || r.ctx.Err() != nil
	r.mu.Unlock()
	if skip || len(steps) == 0 {
		return
	}
	prevNonReasoningID := ""
	for _, step := range steps {
		if step.Kind != "reasoning" {
			if step.ID != "" {
				prevNonReasoningID = step.ID
			}
			continue
		}
		if step.ID == "" || step.Text == "" {
			continue
		}
		prev := rec.reasoningSent[step.ID]
		if step.Text == prev {
			continue
		}
		delta := step.Text
		replace := prev != ""
		if prev != "" && strings.HasPrefix(step.Text, prev) {
			delta = step.Text[len(prev):]
			replace = false
		}
		anchor := prevNonReasoningID
		stepID := step.ID
		emitChunkedDelta(delta, func(chunk string, first bool) any {
			return subagentReasoningDeltaPayload{
				Delta:       chunk,
				Type:        subagentReasoningDeltaType,
				StepID:      stepID,
				AfterStepID: anchor,
				Replace:     replace && first,
			}
		}, func(payload any) {
			r.publishEphemeral(ctx, itemID, assistant.EventItemDelta, payload)
		})
		if rec.reasoningSent == nil {
			rec.reasoningSent = make(map[string]string)
		}
		rec.reasoningSent[step.ID] = step.Text
	}
}

func (r *runner) Subagent(ctx context.Context, sub runtime.Subagent) error {
	if strings.TrimSpace(sub.ID) == "" {
		return nil
	}
	rawSteps := sub.Steps
	sub = stripSubagentReasoning(sub)
	r.mu.Lock()
	// ToolStart/Subagent close reasoning cleanly via origin/main helper.
	if r.sinkErr != nil {
		err := r.sinkErr
		r.mu.Unlock()
		return err
	}
	r.closeReasoningLocked(ctx, assistant.ItemCompleted)
	r.mu.Unlock()
	itemID := subagentItemID(r.turnID, sub.ID)
	status := assistant.ItemInProgress
	content := sub.Final
	switch sub.Status {
	case "completed":
		status = assistant.ItemCompleted
	case "failed", "cancelled":
		status = assistant.ItemFailed
		if content == "" {
			content = sub.Error
		}
	}
	data := mustJSON(sub)
	sig := subagentDigest(status, content, sub)

	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()

	if r.resuming && !r.subagentsSeeded {
		if err := r.seedSubagentsLocked(ctx); err != nil {
			return err
		}
		r.subagentsSeeded = true
	}

	rec, known := r.subagents[itemID]
	if !known {
		r.mu.Lock()
		if r.sinkErr != nil {
			err := r.sinkErr
			r.mu.Unlock()
			return err
		}
		if err := r.closeMessageAsCommentaryLocked(ctx); err != nil {
			r.sinkErr = err
			r.mu.Unlock()
			return err
		}
		r.mu.Unlock()
		saved, err := r.item(ctx, assistant.Item{
			ID:      itemID,
			Type:    assistant.ItemSubagent,
			Status:  status,
			Content: content,
			Data:    data,
		})
		if saved.ID != "" {
			var savedSub runtime.Subagent
			if len(saved.Data) > 0 {
				_ = json.Unmarshal(saved.Data, &savedSub)
			}
			rec = &subagentRecord{
				status: saved.Status,
				digest: subagentDigest(saved.Status, saved.Content, savedSub),
			}
			r.subagents[itemID] = rec
		}
		if err != nil {
			return err
		}
		r.publishSubagentReasoningLocked(ctx, itemID, rec, rawSteps)
		return nil
	}

	// Never allow crash-recovery replay of an earlier checkpoint to regress a
	// subagent that was already settled before failover.
	if rec.fromResume && rec.status != assistant.ItemInProgress && status == assistant.ItemInProgress {
		return nil
	}
	// Stream any new/extended subagent reasoning ephemerally even when the
	// durable (reasoning-stripped) snapshot digest is unchanged.
	r.publishSubagentReasoningLocked(ctx, itemID, rec, rawSteps)
	if status == assistant.ItemInProgress && rec.status == assistant.ItemInProgress {
		if (rec.pending != nil && rec.pending.digest == sig) || (rec.pending == nil && rec.digest == sig) {
			return nil
		}
	} else if rec.status == status && rec.digest == sig && rec.pending == nil {
		return nil
	}

	if status == assistant.ItemInProgress {
		if rec.status != assistant.ItemInProgress {
			r.cancelSubagentTimerLocked(rec)
			return r.persistRunningSubagentLocked(ctx, itemID, rec, content, data, sig)
		}
		interval := r.e.cfg.CoalesceInterval
		if r.subagentsStopped || interval <= 0 || rec.lastPersist.IsZero() || time.Since(rec.lastPersist) >= interval {
			r.cancelSubagentTimerLocked(rec)
			return r.persistRunningSubagentLocked(ctx, itemID, rec, content, data, sig)
		}
		rec.pending = &pendingSubagentUpdate{content: content, data: data, digest: sig}
		if rec.timer == nil {
			rec.timerGen++
			gen := rec.timerGen
			delay := max(time.Millisecond, interval-time.Since(rec.lastPersist))
			rec.timer = time.AfterFunc(delay, func() { r.flushSubagent(itemID, gen) })
		}
		return nil
	}
	r.cancelSubagentTimerLocked(rec)
	if err := r.settle(ctx, assistant.Item{
		ID:      itemID,
		Status:  status,
		Content: content,
		Data:    data,
	}); err != nil {
		return err
	}
	rec.status = status
	rec.digest = sig
	rec.fromResume = false
	rec.lastPersist = time.Now()
	return nil
}

func (r *runner) cancelSubagentTimerLocked(rec *subagentRecord) {
	if rec.timer != nil {
		rec.timer.Stop()
		rec.timer = nil
	}
	rec.timerGen++
	rec.pending = nil
}

func (r *runner) persistRunningSubagentLocked(ctx context.Context, itemID string, rec *subagentRecord, content string, data json.RawMessage, sig [32]byte) error {
	saved, err := r.e.cfg.Store.UpdateItem(ctx, assistant.Item{
		Cluster:   r.cluster,
		SessionID: r.session.ID,
		ID:        itemID,
		Status:    assistant.ItemInProgress,
		Content:   content,
		Data:      data,
	})
	if err != nil {
		return err
	}
	rec.status = assistant.ItemInProgress
	rec.digest = sig
	rec.fromResume = false
	rec.lastPersist = time.Now()
	return r.event(ctx, saved.ID, assistant.EventItemUpdated, map[string]any{"item": saved})
}

func (r *runner) flushSubagent(itemID string, gen uint64) {
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	if r.subagentsStopped || r.ctx.Err() != nil {
		return
	}
	rec := r.subagents[itemID]
	if rec == nil || rec.timerGen != gen || rec.pending == nil || rec.status != assistant.ItemInProgress {
		return
	}
	p := rec.pending
	rec.pending = nil
	rec.timer = nil
	if rec.digest == p.digest {
		return
	}
	_ = r.persistRunningSubagentLocked(context.WithoutCancel(r.ctx), itemID, rec, p.content, p.data, p.digest)
}

func (r *runner) flushAllSubagents(ctx context.Context) {
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	r.subagentsStopped = true
	for itemID, rec := range r.subagents {
		p := rec.pending
		if rec.timer != nil {
			rec.timer.Stop()
			rec.timer = nil
		}
		rec.timerGen++
		rec.pending = nil
		if p != nil && rec.status == assistant.ItemInProgress && rec.digest != p.digest {
			_ = r.persistRunningSubagentLocked(ctx, itemID, rec, p.content, p.data, p.digest)
		}
	}
}

func (r *runner) stopSubagentTimers() {
	r.subagentMu.Lock()
	defer r.subagentMu.Unlock()
	r.subagentsStopped = true
	for _, rec := range r.subagents {
		r.cancelSubagentTimerLocked(rec)
	}
}

func (r *runner) seedSubagentsLocked(ctx context.Context) error {
	var after int64
	for {
		page, err := r.e.cfg.Store.ListItems(ctx, r.cluster, r.session.ID, store.ListOptions{After: after, Limit: store.MaxLimit})
		if err != nil {
			return err
		}
		for _, it := range page {
			if it.TurnID != r.turnID || it.Type != assistant.ItemSubagent {
				continue
			}
			var prev runtime.Subagent
			if len(it.Data) > 0 {
				_ = json.Unmarshal(it.Data, &prev)
			}
			r.subagents[it.ID] = &subagentRecord{
				status:     it.Status,
				digest:     subagentDigest(it.Status, it.Content, prev),
				fromResume: true,
			}
		}
		if len(page) < store.MaxLimit {
			return nil
		}
		after = page[len(page)-1].Seq
	}
}

func subagentDigest(status assistant.ItemStatus, content string, sub runtime.Subagent) [32]byte {
	h := sha256.New()
	_, _ = h.Write([]byte(status))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(content))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(mustJSON(sub))
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum
}

func (r *runner) settleOpenSubagents(ctx context.Context, turnStatus assistant.TurnStatus) {
	r.subagentMu.Lock()
	hasOpenLocal := false
	for _, rec := range r.subagents {
		if rec.status == assistant.ItemInProgress {
			hasOpenLocal = true
			break
		}
	}
	resuming := r.resuming
	r.subagentMu.Unlock()
	if !resuming && !hasOpenLocal {
		return
	}

	itemStatus := assistant.ItemCompleted
	subStatus := "completed"
	defaultMsg := ""
	switch turnStatus {
	case assistant.TurnInterrupted:
		itemStatus = assistant.ItemFailed
		subStatus = "cancelled"
	case assistant.TurnFailed:
		itemStatus = assistant.ItemFailed
		subStatus = "failed"
		defaultMsg = "The turn failed before this subagent finished"
	}

	var after int64
	for {
		page, err := r.e.cfg.Store.ListItems(ctx, r.cluster, r.session.ID, store.ListOptions{After: after, Limit: store.MaxLimit})
		if err != nil {
			return
		}
		for _, it := range page {
			if it.TurnID != r.turnID || it.Type != assistant.ItemSubagent || it.Status != assistant.ItemInProgress {
				continue
			}
			var sub runtime.Subagent
			if len(it.Data) > 0 {
				_ = json.Unmarshal(it.Data, &sub)
			}
			sub = stripSubagentReasoning(sub)
			sub.Status = subStatus
			if subStatus == "completed" {
				sub.Inferred = true
			} else if subStatus == "failed" && sub.Error == "" {
				sub.Error = defaultMsg
			}
			for i := range sub.Steps {
				if sub.Steps[i].Kind == "tool" && (sub.Steps[i].Status == "" || sub.Steps[i].Status == "in_progress") {
					sub.Steps[i].Status = subStatus
					if subStatus == "failed" {
						sub.Steps[i].Failed = true
					}
				}
			}
			content := sub.Final
			if subStatus != "completed" {
				content = sub.Error
			}
			if err := r.settle(ctx, assistant.Item{
				ID:      it.ID,
				Status:  itemStatus,
				Content: content,
				Data:    mustJSON(sub),
			}); err == nil {
				r.subagentMu.Lock()
				rec := r.subagents[it.ID]
				if rec == nil {
					rec = &subagentRecord{}
					r.subagents[it.ID] = rec
				}
				r.cancelSubagentTimerLocked(rec)
				rec.status = itemStatus
				rec.digest = subagentDigest(itemStatus, content, sub)
				rec.fromResume = false
				rec.lastPersist = time.Now()
				r.subagentMu.Unlock()
			}
		}
		if len(page) < store.MaxLimit {
			return
		}
		after = page[len(page)-1].Seq
	}
}

func (r *runner) Checkpoint(ctx context.Context, state json.RawMessage) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ck.State = append(json.RawMessage(nil), state...)
	ck := mustJSON(r.ck)
	return r.updateLocked(ctx, func(t *assistant.Turn) { t.Checkpoint = ck })
}

func (r *runner) SessionState(ctx context.Context, state json.RawMessage) error {
	_, err := r.e.cfg.Store.UpdateSession(ctx, r.session.Scope, r.session.ID, store.SessionUpdate{RuntimeState: state})
	return err
}

func (r *runner) DrainSteering(ctx context.Context) ([]runtime.Message, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	through := r.ck.SteeredThrough
	var out []runtime.Message
	for {
		page, err := r.e.cfg.Store.ListItems(ctx, r.cluster, r.session.ID, store.ListOptions{After: through, Limit: store.MaxLimit})
		if err != nil {
			return nil, err
		}
		for _, it := range page {
			through = it.Seq
			r.recordItemSeq(through)
			var d steerData
			if it.TurnID == r.turnID && it.Type == assistant.ItemUserMessage && json.Unmarshal(it.Data, &d) == nil && d.Steer {
				out = append(out, runtime.Message{ID: it.ID, Role: runtime.RoleUser, Content: it.Content})
			}
		}
		if len(page) < store.MaxLimit {
			r.ck.SteeredThrough = through
			return out, nil
		}
	}
}

func (r *runner) Aborted(ctx context.Context) error {
	if err := context.Cause(r.ctx); err != nil {
		if errors.Is(err, errInterrupted) {
			r.interrupt()
		}
		return err
	}
	turn, err := r.e.cfg.Store.GetTurn(ctx, r.cluster, r.turnID)
	if err != nil {
		return err
	}
	if turn.CancelRequested {
		// Through Stop as well: a runtime that left the turn running
		// elsewhere has to go and stop it.
		r.interrupt()
		return errInterrupted
	}
	return nil
}

func (r *runner) notifySteer() {
	select {
	case r.steerCh <- struct{}{}:
	default:
	}
}

func (r *runner) SteeringReady() <-chan struct{} {
	return r.steerCh
}

var (
	_ runtime.EventSink        = (*runner)(nil)
	_ runtime.SteeringNotifier = (*runner)(nil)
)

// Event journals an add-on's event of the turn; only x.<addon>.<name> types
// are an add-on's to write.
func (r *runner) Event(ctx context.Context, typ assistant.EventType, data json.RawMessage) error {
	if !typ.Valid() || !strings.HasPrefix(string(typ), "x.") {
		return fmt.Errorf("%w: %q is not an add-on event type", ErrInvalid, typ)
	}
	return r.event(ctx, "", typ, data)
}

// finish records how the turn came out. A turn whose lease was lost, or
// whose Engine is closing, is left as it is for its next owner.
func (r *runner) finish(ctx context.Context, out runtime.Outcome, runErr error) {
	cause := context.Cause(r.ctx)
	if errors.Is(cause, errShutdown) || errors.Is(cause, errLeaseLost) || errors.Is(runErr, errLeaseLost) {
		r.stopSubagentTimers()
		return
	}
	r.stopWork()
	ctx = context.WithoutCancel(ctx)
	r.mu.Lock()
	if runErr == nil && r.sinkErr != nil {
		runErr = r.sinkErr
	}
	if out.Status == runtime.StatusParked && out.Parked != nil && runErr == nil {
		r.closeReasoningLocked(ctx, assistant.ItemCompleted)
		if r.message != nil {
			_ = r.closeStream(ctx, &r.message, assistant.ItemCompleted, r.message.text.String(), assistant.PhaseCommentary, nil)
		}
	} else {
		if r.message != nil {
			_ = r.closeStream(ctx, &r.message, assistant.ItemFailed, r.message.text.String(), "", nil)
		}
		reasoningStatus := assistant.ItemFailed
		if out.Status == runtime.StatusCompleted && runErr == nil {
			reasoningStatus = assistant.ItemCompleted
		}
		r.closeReasoningLocked(ctx, reasoningStatus)
	}
	r.mu.Unlock()
	r.flushAllSubagents(ctx)

	if out.Status == runtime.StatusParked && out.Parked != nil && runErr == nil {
		err := r.park(ctx, out)
		if err == nil || errors.Is(err, errLeaseLost) {
			return
		}
		runErr = err
	}

	status, typ := assistant.TurnFailed, assistant.EventTurnFailed
	switch {
	case out.Status == runtime.StatusCompleted && runErr == nil:
		status, typ = assistant.TurnCompleted, assistant.EventTurnCompleted
	case out.Status == runtime.StatusCanceled || errors.Is(cause, errInterrupted) || errors.Is(runErr, errInterrupted):
		status, typ = assistant.TurnInterrupted, assistant.EventTurnInterrupted
	}
	r.cancelRequests(ctx)
	r.settleOpenSubagents(ctx, status)
	err := r.update(ctx, func(t *assistant.Turn) {
		t.Status, t.FinishedAt = status, time.Now()
		if out.Usage != (assistant.Usage{}) {
			t.Usage = out.Usage
		}
		switch status {
		case assistant.TurnCompleted:
			t.Result = out.Result
			if len(t.Result) == 0 {
				t.Result = mustJSON(map[string]string{"text": out.Final})
			}
		case assistant.TurnFailed:
			message := "the turn failed"
			if runErr != nil {
				message = runErr.Error()
			}
			t.Error = mustJSON(map[string]string{"message": message})
		}
	})
	if err != nil {
		return
	}
	turn := view(r.current())
	_ = r.event(ctx, "", assistant.EventUsage, map[string]any{"usage": turn.Usage})
	_ = r.event(ctx, "", typ, map[string]any{"turn": turn})
	recordTurnMetric(r.runtimeName(), turn.Status, turnDuration(turn))
	if hook := r.e.cfg.Hooks.OnTurnEnd; hook != nil {
		hook(ctx, r.session, turn)
	}
}

// park files the request the turn waits on and lets go of the turn. Its id
// is the call's, so a turn that parks on the same call again, after a
// recovery that lost the answer, finds the request it already has; Recover
// resumes a waiting turn whose request is answered.
func (r *runner) park(ctx context.Context, out runtime.Outcome) error {
	p := out.Parked
	id := "q-" + r.turnID + "-" + p.CallID
	request, err := r.e.cfg.Store.CreateRequest(ctx, assistant.Request{
		Scope: r.session.Scope, ID: id, SessionID: r.session.ID, TurnID: r.turnID,
		Kind: p.Kind, CallID: p.CallID, Prompt: p.Prompt, Payload: p.Payload,
	})
	switch {
	case errors.Is(err, store.ErrExists):
		if request, err = r.e.cfg.Store.GetRequest(ctx, r.session.Scope, id); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		itemType, eventType := assistant.ItemApproval, assistant.EventApprovalRequested
		if p.Kind == assistant.RequestInput {
			itemType, eventType = assistant.ItemInput, assistant.EventInputRequested
		}
		if _, err := r.item(ctx, assistant.Item{ID: requestItemID(request.ID), Type: itemType, Status: assistant.ItemInProgress, Content: p.Prompt, Data: mustJSON(request)}); err != nil {
			return err
		}
		if err := r.event(ctx, "", eventType, map[string]any{"request": request}); err != nil {
			return err
		}
	}
	r.mu.Lock()
	r.ck.State, r.ck.RequestID = p.State, request.ID
	ck := mustJSON(r.ck)
	err = r.updateLocked(ctx, func(t *assistant.Turn) {
		t.Status, t.Checkpoint = assistant.TurnWaiting, ck
		if out.Usage != (assistant.Usage{}) {
			t.Usage = out.Usage
		}
	})
	r.mu.Unlock()
	if err != nil {
		return err
	}
	if err := r.event(ctx, "", assistant.EventTurnWaiting, map[string]any{"turn": view(r.current()), "request": request}); err != nil {
		return err
	}
	if _, err := r.e.cfg.Store.ReleaseLease(ctx, r.cluster, r.turnID, r.e.cfg.Worker); err != nil && !errors.Is(err, store.ErrLeaseLost) {
		return err
	}
	cur := view(r.current())
	recordTurnMetric(r.runtimeName(), cur.Status, turnDuration(cur))
	r.status(ctx, &request)
	return nil
}

// cancelRequests cancels what the turn still waits on: it ended without
// the answer.
func (r *runner) cancelRequests(ctx context.Context) {
	r.e.cancelTurnRequests(ctx, r.session, r.turnID)
}

func (e *Engine) cancelTurnRequests(ctx context.Context, session assistant.Session, turnID string) {
	pending, err := e.cfg.Store.ListRequests(ctx, session.Scope, store.RequestFilter{SessionID: session.ID, State: assistant.RequestPending})
	if err != nil {
		return
	}
	for _, request := range pending {
		if request.TurnID != turnID {
			continue
		}
		canceled, err := e.cfg.Store.ResolveRequest(ctx, session.Scope, request.ID, store.Resolution{State: assistant.RequestCanceled, ResolvedBy: "system"})
		if err == nil {
			_ = e.settleRequest(ctx, canceled)
		}
	}
}
