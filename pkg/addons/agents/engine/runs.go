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
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/redact"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/structured"
	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/netguard"
)

// Retries. An unattended run (a schedule's fire, a trigger's delivery, a
// channel message) whose turn failed before anything ran (no model answered,
// no tool was called) is not failed: nobody is waiting for the error, and
// what refused it (a model provider down, an edge not up yet) usually
// clears. The Run goes back to Pending and its next attempt is a new turn of
// the same Run, in the same session, after a backoff. The Run is the queue
// and the reconciler's computed requeue the timer. A turn that did anything
// stays failed: running it again could do it twice.
const (
	// DefaultMaxAttempts bounds the attempts of one run. With the backoff
	// below the last starts about two hours after the first.
	DefaultMaxAttempts = 24
	retryBaseBackoff   = time.Minute
	retryMaxBackoff    = 5 * time.Minute
)

// RetryBackoff is how long the run waits after its attempt n failed.
func RetryBackoff(n int) time.Duration {
	backoff := retryBaseBackoff
	for i := 1; i < n && backoff < retryMaxBackoff; i++ {
		backoff *= 2
	}
	return min(backoff, retryMaxBackoff)
}

// Announcing a run's end: an unattended run's answer is posted to its
// channel, and a caller that neither waits nor polls named a callback URL to
// be told. Both are the Run reconciler's, once the run has ended (Announce):
// one attempt per reconcile, the outcome said on the Run (Delivered,
// CallbackDelivered), a failure tried again with the workqueue's backoff
// until its give-up time since the run ended has passed, never a sleep in
// a worker. The Run is the reliable record. A callback URL is the caller's
// configuration, so a private address is allowed, link-local never.
const (
	deliveryGiveUp  = time.Hour
	callbackGiveUp  = 15 * time.Minute
	callbackTimeout = 10 * time.Second
	// CallbackSignatureHeader carries an HMAC-SHA256 of the body, keyed by
	// the callback's secret.
	CallbackSignatureHeader = "X-Railgrid-Signature"
)

// retryPace bounds the wait between two attempts of an announcement: half
// the time since the run ended, within these.
const (
	minRetryPace = 5 * time.Second
	maxRetryPace = 5 * time.Minute
)

// deadlineExceeded is what a run stopped at its time limit says.
const deadlineExceeded = "the run exceeded its time limit (the agent's spec.limits.timeoutSeconds) and was stopped"

// Projector brings Runs to what their turns say: the phase and the
// numbers, a retry for an attempt that did nothing, the verdict on a
// structured answer, and at the end the channel post and the callback. Only
// the Run reconciler uses it: it is the one writer of a Run's status.
type Projector struct {
	// Own is the add-on's store: a run's options and input.
	Own store.Store
	// Turns is the assistant store; nil retries nothing.
	Turns assistantstore.Store
	// Client posts callbacks; nil is a guarded client.
	Client *http.Client
	// MaxAttempts is DefaultMaxAttempts when zero.
	MaxAttempts int
	// Repositories settles a repository run's result; nil fails one.
	Repositories Repositories
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

func (p *Projector) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// ProjectRun brings the Run named name to what turn says. It writes status
// only; a run that ended is announced by Announce.
func (p *Projector) ProjectRun(ctx context.Context, c client.Client, name string, turn assistant.Turn) error {
	var opts store.RunOptions
	if !turn.Status.Active() && p.Own != nil {
		var err error
		if opts, _, err = p.Own.GetRunOptions(ctx, turn.Cluster, name); err != nil {
			return fmt.Errorf("reading run %s's options: %w", name, err)
		}
	}
	verdict, verdictErr := p.judge(opts, turn)
	nothingRan := turn.Status == assistant.TurnFailed && p.nothingRan(ctx, turn)

	var run agentsv1alpha1.Run
	// A repository run's completed turn is not its end: its result is
	// published first, which takes calls nobody should hold a conflict
	// retry around.
	var repo settlement
	if turn.Status == assistant.TurnCompleted {
		if err := c.Get(ctx, types.NamespacedName{Name: name}, &run); err != nil {
			return client.IgnoreNotFound(err)
		}
		repo = p.settleRepository(ctx, c, &run, turn)
	}
	var (
		sessionLookedUp  bool
		turnWorkspaceKey string
		turnBranch       string
	)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := c.Get(ctx, types.NamespacedName{Name: name}, &run); err != nil {
			return err
		}
		if agentsv1alpha1.RunFinished(run.Status.Phase) {
			return nil
		}
		if !sessionLookedUp && p.Turns != nil && turn.SessionID != "" {
			sessionLookedUp = true
			if ownerUID := runAgentUID(ctx, c, &run); ownerUID != "" {
				scope := assistant.Scope{
					Cluster:   turn.Cluster,
					OwnerKind: OwnerKind,
					Owner:     run.Spec.AgentRef,
					OwnerUID:  ownerUID,
				}
				if sess, serr := p.Turns.GetSession(ctx, scope, assistant.Viewer{System: true}, turn.SessionID); serr == nil {
					if rec, hasRec := EdgeWorkspaceReceiptFromState(sess.RuntimeState); hasRec {
						turnWorkspaceKey = strings.TrimSpace(rec.WorkspaceKey)
						turnBranch = strings.TrimSpace(rec.Branch)
					}
					if turnWorkspaceKey == "" {
						turnWorkspaceKey = ownWorkspaceKey(sess.RuntimeState)
					}
				}
			}
		}
		attempt, unattended := Attempt(turn), run.Spec.Delivery != nil && run.Spec.Delivery.Kind != ""
		if nothingRan && unattended && attempt < p.maxAttempts() && !CancelRequested(&run) {
			if !scheduleRetry(&run, turn, attempt) {
				return nil
			}
			return c.Status().Update(ctx, &run)
		}
		before := run.Status.DeepCopy()
		var prevWorkspaceKey, prevBranch string
		if before.Turn != nil {
			prevWorkspaceKey = before.Turn.WorkspaceKey
			prevBranch = before.Turn.Branch
		}
		Project(&run, turn)
		if run.Status.Turn != nil {
			if turnWorkspaceKey != "" {
				run.Status.Turn.WorkspaceKey = turnWorkspaceKey
			} else if prevWorkspaceKey != "" {
				run.Status.Turn.WorkspaceKey = prevWorkspaceKey
			}
			if turnBranch != "" {
				run.Status.Turn.Branch = turnBranch
			} else if prevBranch != "" {
				run.Status.Turn.Branch = prevBranch
			}
		}
		settle(&run, turn, verdict, verdictErr, nothingRan && unattended, attempt)
		repo.apply(&run)
		if equalStatus(before, &run.Status) {
			return nil
		}
		return c.Status().Update(ctx, &run)
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("projecting turn %s onto run %s: %w", turn.ID, name, err)
	}
	if repo.err != nil {
		// Asked again: by the Run reconciler, with its backoff.
		return fmt.Errorf("publishing run %s's result: %w", name, repo.err)
	}
	return nil
}

// Announce tells whoever waits on a run that ended: its answer posted to its
// channel (an unattended run with a turn), its callback POSTed. Each is sent
// at most once: the attempt is claimed on the Run (reason Delivering)
// against the version read, so a stale read conflicts instead of sending
// again, then sent, then settled (Delivered, DeliveryRetrying,
// DeliveryFailed). A claim found unsettled is an attempt that may have been
// sent before its process died: it is given up on, never sent again; that
// crash between sending and settling is the one window in which a person
// is told nothing about a message they did get. status.delivered set by an
// earlier version settles the post.
//
// A failed attempt is tried again after a pause that grows with the time
// since the run ended (wait, the caller's RequeueAfter), until its give-up
// time. Once both are settled the run's options and input are forgotten and
// Announced is set: an announced run costs no store call again.
func (p *Projector) Announce(ctx context.Context, c client.Client, cluster string, run *agentsv1alpha1.Run) (wait time.Duration, err error) {
	if !agentsv1alpha1.RunFinished(run.Status.Phase) || apimeta.IsStatusConditionTrue(run.Status.Conditions, agentsv1alpha1.ConditionAnnounced) {
		return 0, nil
	}
	ended := p.now()
	if run.Status.FinishedAt != nil {
		ended = run.Status.FinishedAt.Time
	}
	if run.Spec.Delivery != nil && run.Spec.Delivery.Kind != "" && run.Status.Turn != nil && !run.Status.Delivered {
		w, err := p.attempt(ctx, c, run, agentsv1alpha1.ConditionDelivered, ended, deliveryGiveUp, "posted to its channel", func() error {
			answer := run.Status.Output
			if p.Turns != nil && cluster != "" {
				if turn, err := p.Turns.GetTurn(ctx, cluster, run.Status.Turn.TurnID); err == nil {
					answer = Text(turn.Result)
				}
			}
			return deliver(ctx, c, run, answer)
		})
		if err != nil || w > 0 {
			return w, err
		}
	}
	if p.Own != nil && cluster != "" && !settled(run, agentsv1alpha1.ConditionCallbackDelivered) {
		opts, _, err := p.Own.GetRunOptions(ctx, cluster, run.Name)
		if err != nil {
			return 0, fmt.Errorf("reading run %s's options: %w", run.Name, err)
		}
		if opts.Callback != nil {
			w, err := p.attempt(ctx, c, run, agentsv1alpha1.ConditionCallbackDelivered, ended, callbackGiveUp, "POSTed to the callback", func() error {
				return p.callback(ctx, run, opts.Callback)
			})
			if err != nil || w > 0 {
				return w, err
			}
		}
	}
	if p.Own != nil && cluster != "" {
		if err := p.Own.DeleteRunOptions(ctx, cluster, run.Name); err != nil {
			return 0, fmt.Errorf("forgetting run %s's options: %w", run.Name, err)
		}
		if err := p.Own.DeleteRunInput(ctx, cluster, run.Name); err != nil {
			return 0, fmt.Errorf("forgetting run %s's input: %w", run.Name, err)
		}
	}
	return 0, p.markRun(ctx, c, run.Name, func(r *agentsv1alpha1.Run) bool {
		return apimeta.SetStatusCondition(&r.Status.Conditions, metav1.Condition{
			Type: agentsv1alpha1.ConditionAnnounced, Status: metav1.ConditionTrue, Reason: agentsv1alpha1.ReasonDelivered,
			Message: "its end was told to whoever waits on it", ObservedGeneration: r.Generation,
		})
	})
}

// attempt sends one announcement (typ) at most once, as Announce says. It
// returns a wait when the announcement is to be tried again, and run is
// left at the version it wrote.
func (p *Projector) attempt(ctx context.Context, c client.Client, run *agentsv1alpha1.Run, typ string, ended time.Time, giveUp time.Duration, done string, send func() error) (time.Duration, error) {
	now := p.now()
	cond := apimeta.FindStatusCondition(run.Status.Conditions, typ)
	switch {
	case cond != nil && (cond.Status == metav1.ConditionTrue || cond.Reason == agentsv1alpha1.ReasonDeliveryFailed):
		return 0, nil
	case cond != nil && cond.Reason == agentsv1alpha1.ReasonDelivering:
		// Claimed and never settled: it may have been sent.
		return 0, p.settle(ctx, c, run, metav1.Condition{Type: typ, Status: metav1.ConditionFalse, Reason: agentsv1alpha1.ReasonDeliveryFailed,
			Message: "an earlier attempt may have been sent before it was recorded: not sent again"}, now, false)
	case cond != nil && cond.Reason == agentsv1alpha1.ReasonDeliveryRetrying:
		if next := cond.LastTransitionTime.Add(pace(now.Sub(ended))); now.Before(next) {
			return next.Sub(now), nil
		}
	}
	// The claim, against the version read: a stale read conflicts here and
	// sends nothing.
	apimeta.RemoveStatusCondition(&run.Status.Conditions, typ)
	apimeta.SetStatusCondition(&run.Status.Conditions, metav1.Condition{Type: typ, Status: metav1.ConditionFalse, Reason: agentsv1alpha1.ReasonDelivering,
		Message: "sending", ObservedGeneration: run.Generation, LastTransitionTime: metav1.NewTime(now)})
	if err := c.Status().Update(ctx, run); err != nil {
		return 0, fmt.Errorf("claiming %s of run %s: %w", typ, run.Name, err)
	}
	err := send()
	result := outcome(typ, err, now.Sub(ended) >= giveUp, done, run.Generation)
	if err != nil {
		klog.FromContext(ctx).Error(err, "announcing a run's end", "run", run.Name, "what", typ, "reason", result.Reason)
	}
	if err := p.settle(ctx, c, run, result, now, typ == agentsv1alpha1.ConditionDelivered && err == nil); err != nil {
		return 0, err
	}
	if result.Reason == agentsv1alpha1.ReasonDeliveryRetrying {
		return pace(now.Sub(ended)), nil
	}
	return 0, nil
}

// settle writes an announcement's outcome, at time at, onto run (and
// status.delivered for a post that went), retrying a conflict on the Run as
// it is then.
func (p *Projector) settle(ctx context.Context, c client.Client, run *agentsv1alpha1.Run, cond metav1.Condition, at time.Time, delivered bool) error {
	cond.ObservedGeneration = run.Generation
	cond.LastTransitionTime = metav1.NewTime(at)
	apply := func(r *agentsv1alpha1.Run) {
		apimeta.RemoveStatusCondition(&r.Status.Conditions, cond.Type)
		apimeta.SetStatusCondition(&r.Status.Conditions, cond)
		if delivered {
			r.Status.Delivered = true
		}
	}
	apply(run)
	err := c.Status().Update(ctx, run)
	if !apierrors.IsConflict(err) {
		return client.IgnoreNotFound(err)
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		if err := c.Get(ctx, types.NamespacedName{Name: run.Name}, run); err != nil {
			return client.IgnoreNotFound(err)
		}
		apply(run)
		return c.Status().Update(ctx, run)
	})
}

// pace is the wait before an announcement is tried again, since the run
// ended.
func pace(since time.Duration) time.Duration {
	return min(max(since/2, minRetryPace), maxRetryPace)
}

// settled reports an announcement that is done or given up on.
func settled(run *agentsv1alpha1.Run, typ string) bool {
	c := apimeta.FindStatusCondition(run.Status.Conditions, typ)
	return c != nil && (c.Status == metav1.ConditionTrue || c.Reason == agentsv1alpha1.ReasonDeliveryFailed)
}

// outcome is the condition an announcement attempt leaves.
func outcome(typ string, err error, givenUp bool, done string, generation int64) metav1.Condition {
	c := metav1.Condition{Type: typ, Status: metav1.ConditionTrue, Reason: agentsv1alpha1.ReasonDelivered, Message: done, ObservedGeneration: generation}
	switch {
	case err == nil:
	case givenUp:
		c.Status, c.Reason, c.Message = metav1.ConditionFalse, agentsv1alpha1.ReasonDeliveryFailed, clip("gave up: "+err.Error(), 1024)
	default:
		c.Status, c.Reason, c.Message = metav1.ConditionFalse, agentsv1alpha1.ReasonDeliveryRetrying, clip(err.Error(), 1024)
	}
	return c
}

// CancelRequested reports a Run somebody asked to stop
// (RunCancelAnnotation).
func CancelRequested(run *agentsv1alpha1.Run) bool {
	_, ok := run.Annotations[agentsv1alpha1.RunCancelAnnotation]
	return ok
}

func (p *Projector) maxAttempts() int {
	if p.MaxAttempts > 0 {
		return p.MaxAttempts
	}
	return DefaultMaxAttempts
}

// judge holds a completed turn's answer to the run's resultSchema.
func (p *Projector) judge(opts store.RunOptions, turn assistant.Turn) (*structured.Verdict, error) {
	if len(opts.ResultSchema) == 0 || turn.Status != assistant.TurnCompleted {
		return nil, nil
	}
	answer := Text(turn.Result)
	var result struct {
		Text *string `json:"text"`
	}
	if json.Unmarshal(turn.Result, &result) == nil && result.Text != nil {
		answer = *result.Text // an empty answer is no answer, not the JSON around it
	}
	v, err := structured.Judge(opts.ResultSchema, answer)
	return &v, err
}

// nothingRan reports a failed turn that did nothing before it failed: no
// model answered (no tokens, no message) and no tool was called. Without
// the assistant store nothing is known, so nothing is retried.
func (p *Projector) nothingRan(ctx context.Context, turn assistant.Turn) bool {
	if p.Turns == nil || turn.Usage.InputTokens != 0 || turn.Usage.OutputTokens != 0 || turn.Usage.CacheReadTokens != 0 || turn.Usage.CacheWriteTokens != 0 {
		return false
	}
	// The turn's items are at the end of its session, one turn at a time:
	// read back from there until they are behind.
	before, found := int64(math.MaxInt64), false
	for range 20 {
		page, err := p.Turns.ListItems(ctx, turn.Cluster, turn.SessionID, assistantstore.ListOptions{Before: before, Limit: assistantstore.MaxLimit})
		if err != nil {
			return false
		}
		for i := len(page) - 1; i >= 0; i-- {
			it := page[i]
			if it.TurnID != turn.ID {
				if found {
					return true
				}
				continue
			}
			switch it.Type {
			case assistant.ItemUserMessage, assistant.ItemNotice:
				found = true
			default:
				return false
			}
		}
		if len(page) < assistantstore.MaxLimit {
			return found
		}
		before = page[0].Seq
	}
	// Too far back to tell: say it may have done something.
	return false
}

func equalStatus(a, b *agentsv1alpha1.RunStatus) bool { return equality.Semantic.DeepEqual(a, b) }

// scheduleRetry puts a Run whose attempt n did nothing back to Pending, its
// turn still the failed one: the reconciler starts attempt n+1 once
// RetryBackoff(n) has passed since that turn ended.
func scheduleRetry(run *agentsv1alpha1.Run, turn assistant.Turn, n int) bool {
	before := run.Status.DeepCopy()
	at := turn.FinishedAt
	if at.IsZero() {
		at = time.Now()
	}
	next := at.Add(RetryBackoff(n)).UTC().Truncate(time.Second)
	run.Status.Phase = agentsv1alpha1.RunPhasePending
	run.Status.Turn = &agentsv1alpha1.RunTurnRef{SessionID: turn.SessionID, TurnID: turn.ID}
	run.Status.Message = clip(fmt.Sprintf("attempt %d failed before anything ran (%s); attempt %d starts at %s",
		n, firstNonEmpty(Text(turn.Error), "the turn failed"), n+1, next.Format(time.RFC3339)), 2048)
	apimeta.SetStatusCondition(&run.Status.Conditions, metav1.Condition{
		Type: agentsv1alpha1.ConditionTurnStarted, Status: metav1.ConditionFalse, Reason: agentsv1alpha1.ReasonRetryScheduled,
		Message: fmt.Sprintf("attempt %d at %s", n+1, next.Format(time.RFC3339)), ObservedGeneration: run.Generation,
	})
	apimeta.SetStatusCondition(&run.Status.Conditions, working(run, false))
	return !equalStatus(before, &run.Status)
}

// RetryAt is when the next attempt of a Run waiting for one may start, and
// which attempt it is, from the attempt that failed.
func RetryAt(failed assistant.Turn) (time.Time, int) {
	n := Attempt(failed)
	return failed.FinishedAt.Add(RetryBackoff(n)), n + 1
}

// RetryScheduled reports a Run waiting for its next attempt.
func RetryScheduled(run *agentsv1alpha1.Run) bool {
	c := apimeta.FindStatusCondition(run.Status.Conditions, agentsv1alpha1.ConditionTurnStarted)
	return run.Status.Phase == agentsv1alpha1.RunPhasePending && run.Status.Turn != nil && c != nil && c.Reason == agentsv1alpha1.ReasonRetryScheduled
}

// settle is what Project leaves out about a run's end: a turn stopped at
// the deadline fails, a structured answer is judged, and a run that failed
// on its last attempt says so.
func settle(run *agentsv1alpha1.Run, turn assistant.Turn, verdict *structured.Verdict, verdictErr error, retriesSpent bool, attempt int) bool {
	before := run.Status.DeepCopy()
	if c := apimeta.FindStatusCondition(run.Status.Conditions, agentsv1alpha1.ConditionCancelRequested); c != nil && turn.Status == assistant.TurnInterrupted {
		// Said by the reconciler, which checked who asked.
		run.Status.Message = clip(c.Message, 2048)
	}
	if turn.Status == assistant.TurnInterrupted && apimeta.IsStatusConditionTrue(run.Status.Conditions, agentsv1alpha1.ConditionDeadlineExceeded) {
		run.Status.Phase = agentsv1alpha1.RunPhaseFailed
		run.Status.Message = deadlineExceeded
	}
	if verdict != nil {
		cond := metav1.Condition{Type: agentsv1alpha1.ConditionStructuredResult, Status: metav1.ConditionTrue, Reason: agentsv1alpha1.ReasonResultValid,
			Message: fmt.Sprintf("sha256:%s, %d bytes", verdict.Digest, verdict.Size), ObservedGeneration: run.Generation}
		if verdict.State != structured.Valid {
			cond.Status, cond.Reason = metav1.ConditionFalse, agentsv1alpha1.ReasonResultInvalid
			if verdict.State == structured.Missing {
				cond.Reason = agentsv1alpha1.ReasonResultMissing
			}
			cond.Message = verdictErr.Error()
			run.Status.Phase = agentsv1alpha1.RunPhaseFailed
			run.Status.Message = "the answer does not meet the run's resultSchema: " + verdictErr.Error()
		}
		apimeta.SetStatusCondition(&run.Status.Conditions, cond)
	}
	if retriesSpent && turn.Status == assistant.TurnFailed {
		run.Status.Message = clip(fmt.Sprintf("failed on all %d attempts: %s", attempt, run.Status.Message), 2048)
		apimeta.SetStatusCondition(&run.Status.Conditions, metav1.Condition{
			Type: agentsv1alpha1.ConditionTurnStarted, Status: metav1.ConditionFalse, Reason: agentsv1alpha1.ReasonRetriesExhausted,
			Message: fmt.Sprintf("attempt %d of %d failed", attempt, attempt), ObservedGeneration: run.Generation,
		})
	}
	return !equalStatus(before, &run.Status)
}

// working is the Working condition of a run whose turn runs, or does not.
func working(run *agentsv1alpha1.Run, running bool) metav1.Condition {
	c := metav1.Condition{Type: agentsv1alpha1.ConditionWorking, Status: metav1.ConditionFalse, Reason: firstNonEmpty(run.Status.Phase, agentsv1alpha1.RunPhasePending), ObservedGeneration: run.Generation}
	if running {
		c.Status = metav1.ConditionTrue
	}
	return c
}

// Deadline is when a running Run's current stretch must end: its agent's
// timeoutSeconds after it began. ok is false for a run with no limit, or
// one not running.
func Deadline(run *agentsv1alpha1.Run, timeout time.Duration) (time.Time, bool) {
	c := apimeta.FindStatusCondition(run.Status.Conditions, agentsv1alpha1.ConditionWorking)
	if timeout <= 0 || run.Status.Phase != agentsv1alpha1.RunPhaseRunning || c == nil || c.Status != metav1.ConditionTrue {
		return time.Time{}, false
	}
	return c.LastTransitionTime.Add(timeout), true
}

// markRun applies mutate to the Run's status, when it says it changed it.
func (p *Projector) markRun(ctx context.Context, c client.Client, name string, mutate func(*agentsv1alpha1.Run) bool) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var run agentsv1alpha1.Run
		if err := c.Get(ctx, types.NamespacedName{Name: name}, &run); err != nil {
			return client.IgnoreNotFound(err)
		}
		if !mutate(&run) {
			return nil
		}
		return c.Status().Update(ctx, &run)
	})
}

// callbackPayload is what a callback is POSTed.
type callbackPayload struct {
	RunID   string `json:"runId"`
	Agent   string `json:"agent"`
	Phase   string `json:"phase"`
	Output  string `json:"output,omitempty"`
	Message string `json:"message,omitempty"`
	Usage   struct {
		InputTokens  int64 `json:"inputTokens"`
		OutputTokens int64 `json:"outputTokens"`
		USDMicros    int64 `json:"usdMicros"`
	} `json:"usage"`
	FinishedAt string `json:"finishedAt,omitempty"`
}

func (p *Projector) callback(ctx context.Context, run *agentsv1alpha1.Run, cb *store.RunCallback) error {
	payload := callbackPayload{RunID: run.Name, Agent: run.Spec.AgentRef, Phase: run.Status.Phase, Output: run.Status.Output, Message: run.Status.Message}
	if u := run.Status.Usage; u != nil {
		payload.Usage.InputTokens, payload.Usage.OutputTokens, payload.Usage.USDMicros = u.InputTokens, u.OutputTokens, u.USDMicros
	}
	if run.Status.FinishedAt != nil {
		payload.FinishedAt = run.Status.FinishedAt.UTC().Format(time.RFC3339)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	client := p.Client
	if client == nil {
		client = &http.Client{Transport: &http.Transport{DialContext: netguard.Dialer(callbackTimeout, true).DialContext}}
	}
	return postCallback(ctx, client, cb, body)
}

func postCallback(ctx context.Context, client *http.Client, cb *store.RunCallback, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, callbackTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cb.URL, bytes.NewReader(body))
	if err != nil {
		return redact.Transport(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "railgrid-agents")
	if secret := strings.TrimSpace(cb.Secret); secret != "" {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		req.Header.Set(CallbackSignatureHeader, "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := client.Do(req)
	if err != nil {
		return redact.Transport(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("the callback answered HTTP %d", resp.StatusCode)
	}
	return nil
}

func runAgentUID(ctx context.Context, c client.Client, run *agentsv1alpha1.Run) string {
	if run == nil || run.Spec.AgentRef == "" {
		return ""
	}
	for _, ref := range run.OwnerReferences {
		if ref.Kind == "Agent" && ref.Name == run.Spec.AgentRef && ref.UID != "" {
			return string(ref.UID)
		}
	}
	if c == nil {
		return ""
	}
	var agent agentsv1alpha1.Agent
	if err := c.Get(ctx, types.NamespacedName{Name: run.Spec.AgentRef}, &agent); err == nil && agent.UID != "" {
		return string(agent.UID)
	}
	return ""
}
