/*
Copyright 2026 The Railgrid Authors.
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0
*/

package pullrequest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	"github.com/railgrid/railgrid/pkg/addons/code/controllers/shared"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/tenant"
)

// The review and comment writes a caller asks for are intent in the spec
// (spec.reviewRequests, spec.managedComments) and receipts in the status
// (status.reviewOperations, status.commentOperations), and this controller is
// the only writer of the receipts.
//
// A write is claimed first: an Accepted receipt is persisted before the forge
// is called. Every outcome then settles it:
//
//   - Complete: the forge has it.
//   - Failed: nothing was written (the pull request is not at the expected
//     head, the forge refused, the credential cannot be used). The verb
//     answers at once, and the same request asked again (a higher attempt)
//     is claimed again.
//   - released: a transient failure before the write. The claim is dropped
//     and the next pass claims it afresh.
//
// A pass that finds an Accepted receipt it did not just write does not know
// whether its predecessor's write landed, so it recovers it from the forge by
// the write's marker instead of writing again. GitHub's listings can lag a
// write, so for operationRecoverGrace after the claim a missing marker only
// defers the operation; past it, a missing marker means the write never
// happened and the operation writes. An Accepted receipt whose request is
// gone settles Abandoned after the grace, so it can be evicted.
//
// The operations run before anything else of the pass, and their errors do
// not stop it (Reconcile).

// operationRecoverGrace is how long after its claim an Accepted operation is
// only recovered, never written.
const operationRecoverGrace = 2 * time.Minute

// maxOperations bounds each receipt list (the API's MaxItems).
const maxOperations = 64

// errNoRoom is a claim the receipt list cannot take: every receipt in it is
// unsettled or still named by the spec.
var errNoRoom = errors.New("no room for another operation receipt: every receipt is unsettled")

// operations settles pr's pending requests. It returns how soon to come back
// for one that is waiting out its recovery grace, and an error to retry with.
// pr is updated to what it persisted.
func (r *Reconciler) operations(ctx context.Context, c client.Client, pr *codev1alpha1.PullRequest, gitBackend backend.GitBackend, host forge, conn *codev1alpha1.Connection, repo *codev1alpha1.Repository) (time.Duration, error) {
	if !pendingOperations(pr) {
		return 0, nil
	}
	o := &operations{r: r, c: c, base: pr, next: pr.DeepCopy()}
	reviewOps, ok := gitBackend.(backend.ReviewOperations)
	if !ok {
		return 0, o.refuse(ctx, codev1alpha1.OperationUnsupported, fmt.Sprintf("git provider %q does not support reviews or managed comments", conn.Spec.Provider))
	}
	cred, err := shared.ResolveCredential(ctx, c, conn)
	if err != nil {
		if transient(err) {
			return 0, fmt.Errorf("resolving the credential for reviews and comments: %w", err)
		}
		return 0, o.refuse(ctx, codev1alpha1.OperationForbidden, "the Connection's credential cannot be used: "+err.Error())
	}
	writer, err := actor(ctx, c, conn, cred)
	if err != nil {
		return 0, fmt.Errorf("resolving the review writer: %w", err)
	}
	observed, err := host.ReadPullRequest(ctx, conn, writer, repo, pr.Status.Number)
	if err != nil {
		return 0, fmt.Errorf("reading the pull request for reviews and comments: %w", err)
	}
	if observed == nil || observed.Number != pr.Status.Number || observed.Head != pr.Spec.Branch || observed.Base != pr.Spec.Base || !strings.EqualFold(observed.HeadRepository, observed.Repository) {
		return 0, o.refuse(ctx, codev1alpha1.OperationIdentityConflict, "the pull request on the forge is not the one this resource describes")
	}
	o.ops, o.conn, o.cred, o.repo, o.observed = reviewOps, conn, writer, repo, observed
	return o.settle(ctx)
}

// failResolve fails the pass on a Repository or Connection that cannot be
// read; the pending requests are told at once when it is not there.
func (r *Reconciler) failResolve(ctx context.Context, c client.Client, pr *codev1alpha1.PullRequest, err error) error {
	if apierrors.IsNotFound(err) {
		return r.failOperations(ctx, c, pr, codev1alpha1.OperationNotFound, err.Error())
	}
	return r.fail(ctx, c, pr, err.Error())
}

// failOperations settles every pending request Failed with reason, then
// fails the pass with message.
func (r *Reconciler) failOperations(ctx context.Context, c client.Client, pr *codev1alpha1.PullRequest, reason, message string) error {
	if pendingOperations(pr) {
		o := &operations{r: r, c: c, base: pr, next: pr.DeepCopy()}
		if err := o.refuse(ctx, reason, message); err != nil {
			return err
		}
	}
	return r.fail(ctx, c, pr, message)
}

// transient reports whether a credential read failed for a reason a retry
// can fix, rather than because the credential cannot be used.
func transient(err error) bool {
	if errors.Is(err, tenant.ErrCredentialsMissing) || errors.Is(err, tenant.ErrAPIBindingMissing) || errors.Is(err, tenant.ErrOAuthTokenExpired) {
		return false
	}
	return apierrors.IsServiceUnavailable(err) || apierrors.IsTimeout(err) || apierrors.IsServerTimeout(err) ||
		apierrors.IsTooManyRequests(err) || apierrors.IsInternalError(err) || errors.Is(err, context.DeadlineExceeded)
}

// pendingOperations reports whether pr has a request to claim or a claim to
// settle.
func pendingOperations(pr *codev1alpha1.PullRequest) bool {
	for _, op := range pr.Status.ReviewOperations {
		if op.Phase == codev1alpha1.OperationAccepted {
			return true
		}
	}
	for _, op := range pr.Status.CommentOperations {
		if op.Phase == codev1alpha1.OperationAccepted {
			return true
		}
	}
	for i := range pr.Spec.ReviewRequests {
		if reviewClaimable(pr, &pr.Spec.ReviewRequests[i]) {
			return true
		}
	}
	for i := range pr.Spec.ManagedComments {
		if commentClaimable(pr, &pr.Spec.ManagedComments[i]) {
			return true
		}
	}
	return false
}

// reviewClaimable reports whether req needs a new claim: it has no receipt,
// or a Failed one for an earlier attempt.
func reviewClaimable(pr *codev1alpha1.PullRequest, req *codev1alpha1.PullRequestReviewRequest) bool {
	receipt := findReview(pr.Status.ReviewOperations, req.Key)
	if receipt == nil {
		return true
	}
	return receipt.Phase == codev1alpha1.OperationFailed && req.Attempt > receipt.Attempt &&
		receipt.PayloadFingerprint == backend.ReviewFingerprint(backend.ReviewInputFor(pr, req)) && receipt.ExpectedHead == req.ExpectedHead
}

// commentClaimable reports whether req needs a new claim: no receipt, a new
// body for the key, or a Failed receipt for an earlier attempt.
func commentClaimable(pr *codev1alpha1.PullRequest, req *codev1alpha1.PullRequestManagedComment) bool {
	receipt := findComment(pr.Status.CommentOperations, req.Key)
	if receipt == nil {
		return true
	}
	if receipt.Phase == codev1alpha1.OperationAccepted {
		return receipt.PayloadFingerprint != backend.CommentFingerprint(backend.CommentInputFor(pr, req))
	}
	if receipt.PayloadFingerprint != backend.CommentFingerprint(backend.CommentInputFor(pr, req)) {
		return true
	}
	return receipt.Phase == codev1alpha1.OperationFailed && req.Attempt > receipt.Attempt
}

func findReview(ops []codev1alpha1.PullRequestReviewOperation, key string) *codev1alpha1.PullRequestReviewOperation {
	i := slices.IndexFunc(ops, func(op codev1alpha1.PullRequestReviewOperation) bool { return op.Key == key })
	if i < 0 {
		return nil
	}
	return &ops[i]
}

func findComment(ops []codev1alpha1.PullRequestCommentOperation, key string) *codev1alpha1.PullRequestCommentOperation {
	i := slices.IndexFunc(ops, func(op codev1alpha1.PullRequestCommentOperation) bool { return op.Key == key })
	if i < 0 {
		return nil
	}
	return &ops[i]
}

// operations is one pass over a PullRequest's requests. base is the
// persisted object; next is the status being built, persisted as receipts
// change.
type operations struct {
	r        *Reconciler
	c        client.Client
	ops      backend.ReviewOperations
	conn     *codev1alpha1.Connection
	cred     backend.Credential
	repo     *codev1alpha1.Repository
	base     *codev1alpha1.PullRequest
	next     *codev1alpha1.PullRequest
	observed *backend.PullRequest
	wait     time.Duration
}

func (o *operations) now() metav1.Time { return metav1.NewTime(o.r.now()) }

func (o *operations) persist(ctx context.Context) error {
	if err := updateStatusIfChanged(ctx, o.c, o.base, o.next); err != nil {
		return err
	}
	*o.base = *o.next.DeepCopy()
	return nil
}

func (o *operations) deferFor(d time.Duration) {
	d = max(d, time.Second)
	if o.wait == 0 || d < o.wait {
		o.wait = d
	}
}

// settle works through every pending request. A transient forge error on one
// is remembered and the others still run; the receipts are persisted either
// way.
func (o *operations) settle(ctx context.Context) (time.Duration, error) {
	o.abandonOrphans()
	var errs []error
	for i := range o.next.Spec.ReviewRequests {
		if err := o.review(ctx, &o.next.Spec.ReviewRequests[i]); err != nil {
			errs = append(errs, err)
		}
	}
	for i := range o.next.Spec.ManagedComments {
		if err := o.comment(ctx, &o.next.Spec.ManagedComments[i]); err != nil {
			errs = append(errs, err)
		}
	}
	errs = append(errs, o.persist(ctx))
	return o.wait, errors.Join(errs...)
}

// abandonOrphans settles an Accepted receipt whose request is gone from the
// spec, once its recovery grace has passed: nothing can recover a write whose
// payload is no longer known, and an unsettled receipt can never be evicted.
func (o *operations) abandonOrphans() {
	now := o.now()
	for i := range o.next.Status.ReviewOperations {
		op := &o.next.Status.ReviewOperations[i]
		if op.Phase != codev1alpha1.OperationAccepted || slices.ContainsFunc(o.next.Spec.ReviewRequests, func(r codev1alpha1.PullRequestReviewRequest) bool { return r.Key == op.Key }) {
			continue
		}
		if op.UpdatedAt == nil || now.Sub(op.UpdatedAt.Time) >= operationRecoverGrace {
			op.Phase, op.Reason, op.Message, op.UpdatedAt = codev1alpha1.OperationFailed, codev1alpha1.OperationAbandoned, "the request is gone; whether the review was posted is not known", &now
		} else {
			o.deferFor(op.UpdatedAt.Add(operationRecoverGrace).Sub(now.Time))
		}
	}
	for i := range o.next.Status.CommentOperations {
		op := &o.next.Status.CommentOperations[i]
		if op.Phase != codev1alpha1.OperationAccepted || slices.ContainsFunc(o.next.Spec.ManagedComments, func(r codev1alpha1.PullRequestManagedComment) bool { return r.Key == op.Key }) {
			continue
		}
		if op.UpdatedAt == nil || now.Sub(op.UpdatedAt.Time) >= operationRecoverGrace {
			op.Phase, op.Reason, op.Message, op.UpdatedAt = codev1alpha1.OperationFailed, codev1alpha1.OperationAbandoned, "the request is gone; whether the comment was written is not known", &now
		} else {
			o.deferFor(op.UpdatedAt.Add(operationRecoverGrace).Sub(now.Time))
		}
	}
}

// refuse settles every request that needs a claim as Failed with reason,
// without a forge call, and persists: the verb waiting on it answers at once.
// An Accepted receipt is never touched: its write may have happened.
func (o *operations) refuse(ctx context.Context, reason, message string) error {
	o.abandonOrphans()
	for i := range o.next.Spec.ReviewRequests {
		req := &o.next.Spec.ReviewRequests[i]
		if reviewClaimable(o.next, req) {
			if err := o.putReview(req, codev1alpha1.OperationFailed, reason, message); err != nil {
				return err
			}
		}
	}
	for i := range o.next.Spec.ManagedComments {
		req := &o.next.Spec.ManagedComments[i]
		if commentClaimable(o.next, req) && !o.commentAccepted(req.Key) {
			if err := o.putComment(req, codev1alpha1.OperationFailed, reason, message); err != nil {
				return err
			}
		}
	}
	return o.persist(ctx)
}

func (o *operations) commentAccepted(key string) bool {
	op := findComment(o.next.Status.CommentOperations, key)
	return op != nil && op.Phase == codev1alpha1.OperationAccepted
}

// putReview writes req's receipt in phase, making room for a new one.
func (o *operations) putReview(req *codev1alpha1.PullRequestReviewRequest, phase, reason, message string) error {
	now := o.now()
	fingerprint := backend.ReviewFingerprint(backend.ReviewInputFor(o.next, req))
	receipt := findReview(o.next.Status.ReviewOperations, req.Key)
	if receipt == nil {
		ops, ok := makeRoom(o.next.Status.ReviewOperations, func(op codev1alpha1.PullRequestReviewOperation) bool {
			return op.Phase == codev1alpha1.OperationAccepted || slices.ContainsFunc(o.next.Spec.ReviewRequests, func(r codev1alpha1.PullRequestReviewRequest) bool { return r.Key == op.Key })
		}, func(op codev1alpha1.PullRequestReviewOperation) *metav1.Time { return op.UpdatedAt })
		if !ok {
			return errNoRoom
		}
		o.next.Status.ReviewOperations = append(ops, codev1alpha1.PullRequestReviewOperation{Key: req.Key})
		receipt = &o.next.Status.ReviewOperations[len(o.next.Status.ReviewOperations)-1]
	}
	*receipt = codev1alpha1.PullRequestReviewOperation{Key: req.Key, ExpectedHead: req.ExpectedHead, PayloadFingerprint: fingerprint, Phase: phase, Attempt: req.Attempt, Reason: reason, Message: bounded256(message), UpdatedAt: &now}
	return nil
}

// putComment writes req's receipt in phase, making room for a new one. A
// comment it already wrote keeps its id, so a new body edits it.
func (o *operations) putComment(req *codev1alpha1.PullRequestManagedComment, phase, reason, message string) error {
	now := o.now()
	fingerprint := backend.CommentFingerprint(backend.CommentInputFor(o.next, req))
	receipt := findComment(o.next.Status.CommentOperations, req.Key)
	if receipt == nil {
		ops, ok := makeRoom(o.next.Status.CommentOperations, func(op codev1alpha1.PullRequestCommentOperation) bool {
			return op.Phase == codev1alpha1.OperationAccepted || slices.ContainsFunc(o.next.Spec.ManagedComments, func(r codev1alpha1.PullRequestManagedComment) bool { return r.Key == op.Key })
		}, func(op codev1alpha1.PullRequestCommentOperation) *metav1.Time { return op.UpdatedAt })
		if !ok {
			return errNoRoom
		}
		o.next.Status.CommentOperations = append(ops, codev1alpha1.PullRequestCommentOperation{Key: req.Key})
		receipt = &o.next.Status.CommentOperations[len(o.next.Status.CommentOperations)-1]
	}
	*receipt = codev1alpha1.PullRequestCommentOperation{Key: req.Key, PayloadFingerprint: fingerprint, Phase: phase, CommentID: receipt.CommentID, URL: receipt.URL, Attempt: req.Attempt, Reason: reason, Message: bounded256(message), UpdatedAt: &now}
	return nil
}

// makeRoom evicts the oldest receipts that are not kept until one more fits
// under maxOperations. ok is false when it cannot.
func makeRoom[T any](ops []T, kept func(T) bool, at func(T) *metav1.Time) ([]T, bool) {
	for len(ops) >= maxOperations {
		oldest := -1
		for i, op := range ops {
			if kept(op) {
				continue
			}
			if oldest < 0 || before(at(op), at(ops[oldest])) {
				oldest = i
			}
		}
		if oldest < 0 {
			return ops, false
		}
		ops = slices.Delete(ops, oldest, oldest+1)
	}
	return ops, true
}

func (o *operations) review(ctx context.Context, req *codev1alpha1.PullRequestReviewRequest) error {
	in := backend.ReviewInputFor(o.next, req)
	fingerprint := backend.ReviewFingerprint(in)
	receipt := findReview(o.next.Status.ReviewOperations, req.Key)
	claimed := false
	switch {
	case reviewClaimable(o.next, req):
		if backend.ValidateReviewInput(in) != nil {
			return o.putReview(req, codev1alpha1.OperationFailed, codev1alpha1.OperationInvalid, "the review request is not valid")
		}
		if o.observed.Commit != req.ExpectedHead || !strings.EqualFold(o.observed.State, "open") || o.observed.Merged {
			// Nothing is written: the verb answers with an identity
			// conflict, and the same request may be asked again.
			return o.putReview(req, codev1alpha1.OperationFailed, codev1alpha1.OperationIdentityConflict, "the pull request is not open at the expected head "+req.ExpectedHead)
		}
		if err := o.putReview(req, codev1alpha1.OperationAccepted, "", ""); err != nil {
			return err
		}
		// The claim is durable before the forge is written.
		if err := o.persist(ctx); err != nil {
			return err
		}
		claimed = true
	case receipt.Phase != codev1alpha1.OperationAccepted || receipt.PayloadFingerprint != fingerprint || receipt.ExpectedHead != req.ExpectedHead:
		// Settled, or the key holds another review: a key names one review.
		return nil
	}
	receipt = findReview(o.next.Status.ReviewOperations, req.Key)
	// A claim this pass did not make is recovered by its marker first, before
	// anything about the pull request now: the review may have been posted
	// before the head moved.
	in.RecoverOnly = !claimed && receipt.UpdatedAt != nil && o.r.now().Sub(receipt.UpdatedAt.Time) < operationRecoverGrace
	result, err := o.ops.SubmitReview(ctx, o.conn, o.cred, o.repo, in)
	now := o.now()
	settle := func(phase, reason, message string) {
		receipt.Phase, receipt.Reason, receipt.Message, receipt.UpdatedAt = phase, reason, bounded256(message), &now
	}
	var rejected *backend.ReviewWriteRejected
	switch {
	case err == nil && result != nil && result.Review.ID > 0 && result.Review.Commit == req.ExpectedHead:
		settle(codev1alpha1.OperationComplete, "", "")
		receipt.ReviewID = result.Review.ID
		receipt.UnanchoredNotes = unanchoredIndexes(req.Notes, result.Unanchored)
	case err == nil:
		settle(codev1alpha1.OperationFailed, codev1alpha1.OperationIdentityConflict, "the forge answered with a review that is not this one")
	case in.RecoverOnly:
		// The predecessor's write is not observable yet; it may still show.
		// Nothing is settled from a recovery that found nothing.
		o.deferFor(receipt.UpdatedAt.Add(operationRecoverGrace).Sub(now.Time))
	case errors.Is(err, backend.ErrRepositoryIdentityConflict):
		settle(codev1alpha1.OperationFailed, codev1alpha1.OperationIdentityConflict, err.Error())
	case errors.As(err, &rejected) && rejected.Permanent:
		settle(codev1alpha1.OperationFailed, codev1alpha1.OperationRejected, err.Error())
	case errors.As(err, &rejected) && claimed:
		// Nothing was written and a retry may succeed: release the claim so
		// the next pass makes it afresh, without a recovery grace.
		o.release(req.Key, "")
		return fmt.Errorf("submitting review %s: %w", req.Key, err)
	default:
		return fmt.Errorf("submitting review %s: %w", req.Key, err)
	}
	return nil
}

func (o *operations) comment(ctx context.Context, req *codev1alpha1.PullRequestManagedComment) error {
	in := backend.CommentInputFor(o.next, req)
	fingerprint := backend.CommentFingerprint(in)
	receipt := findComment(o.next.Status.CommentOperations, req.Key)
	claimed := false
	switch {
	case commentClaimable(o.next, req):
		if backend.ValidateManagedCommentInput(in) != nil {
			return o.putComment(req, codev1alpha1.OperationFailed, codev1alpha1.OperationInvalid, "the comment is not valid")
		}
		// A new body for a key with an unsettled write keeps the old claim's
		// time: the comment is found by its key's marker, so the edit cannot
		// become a second comment, but a missing pinned comment is only
		// rewritten once the grace has passed.
		var claimedAt *metav1.Time
		if receipt != nil && receipt.Phase == codev1alpha1.OperationAccepted {
			claimedAt = receipt.UpdatedAt
		}
		if err := o.putComment(req, codev1alpha1.OperationAccepted, "", ""); err != nil {
			return err
		}
		if claimedAt != nil {
			findComment(o.next.Status.CommentOperations, req.Key).UpdatedAt = claimedAt
		}
		if err := o.persist(ctx); err != nil {
			return err
		}
		claimed = claimedAt == nil
	case receipt.Phase != codev1alpha1.OperationAccepted || receipt.PayloadFingerprint != fingerprint:
		return nil
	}
	receipt = findComment(o.next.Status.CommentOperations, req.Key)
	recoverOnly := !claimed && receipt.UpdatedAt != nil && o.r.now().Sub(receipt.UpdatedAt.Time) < operationRecoverGrace
	in.CommentID, in.RecoverOnly = receipt.CommentID, recoverOnly
	comment, err := o.ops.UpsertManagedComment(ctx, o.conn, o.cred, o.repo, in)
	if errors.Is(err, backend.ErrManagedCommentMissing) {
		if recoverOnly {
			// The pinned comment is gone and no marker shows yet, but a
			// replacement a crashed pass wrote may not be listed yet either:
			// wait out the grace before writing one.
			o.deferFor(receipt.UpdatedAt.Add(operationRecoverGrace).Sub(o.r.now()))
			return nil
		}
		receipt.CommentID = 0
		in.CommentID, in.RecoverOnly = 0, false
		comment, err = o.ops.UpsertManagedComment(ctx, o.conn, o.cred, o.repo, in)
	}
	now := o.now()
	settle := func(phase, reason, message string) {
		receipt.Phase, receipt.Reason, receipt.Message, receipt.UpdatedAt = phase, reason, bounded256(message), &now
	}
	var rejected *backend.ReviewWriteRejected
	switch {
	case err == nil && comment != nil && comment.ID > 0:
		settle(codev1alpha1.OperationComplete, "", "")
		receipt.CommentID, receipt.URL = comment.ID, comment.URL
	case err == nil:
		settle(codev1alpha1.OperationFailed, codev1alpha1.OperationIdentityConflict, "the forge answered with no comment")
	case recoverOnly:
		o.deferFor(receipt.UpdatedAt.Add(operationRecoverGrace).Sub(now.Time))
	case errors.Is(err, backend.ErrRepositoryIdentityConflict):
		settle(codev1alpha1.OperationFailed, codev1alpha1.OperationIdentityConflict, err.Error())
	case errors.As(err, &rejected) && rejected.Permanent:
		settle(codev1alpha1.OperationFailed, codev1alpha1.OperationRejected, err.Error())
	case errors.As(err, &rejected) && claimed:
		o.release("", req.Key)
		return fmt.Errorf("upserting comment %s: %w", req.Key, err)
	default:
		return fmt.Errorf("upserting comment %s: %w", req.Key, err)
	}
	return nil
}

// release drops a claim this pass made and wrote nothing under, so the next
// pass claims afresh rather than waiting out a recovery grace. A comment
// written under an earlier body loses its recorded id with the receipt; the
// next claim finds that comment again by its key's marker and edits it.
func (o *operations) release(reviewKey, commentKey string) {
	if reviewKey != "" {
		o.next.Status.ReviewOperations = slices.DeleteFunc(o.next.Status.ReviewOperations, func(op codev1alpha1.PullRequestReviewOperation) bool { return op.Key == reviewKey })
	}
	if commentKey != "" {
		o.next.Status.CommentOperations = slices.DeleteFunc(o.next.Status.CommentOperations, func(op codev1alpha1.PullRequestCommentOperation) bool { return op.Key == commentKey })
	}
}

// unanchoredIndexes maps the notes the forge left out back to their indexes
// in the request.
func unanchoredIndexes(notes []codev1alpha1.PullRequestReviewNote, unanchored []backend.ReviewNote) []int32 {
	var out []int32
	used := map[int]bool{}
	for _, u := range unanchored {
		for i, n := range notes {
			if !used[i] && n.Path == u.Path && n.Line == u.Line && sideOf(n.Side) == sideOf(u.Side) && n.Body == u.Body {
				out = append(out, int32(i))
				used[i] = true
				break
			}
		}
	}
	return out
}

func sideOf(side string) string {
	if side == "" {
		return "RIGHT"
	}
	return side
}

func before(a, b *metav1.Time) bool {
	if a == nil {
		return true
	}
	if b == nil {
		return false
	}
	return a.Before(b)
}

func bounded256(value string) string {
	if len(value) <= 256 {
		return value
	}
	return value[:256]
}

// actor resolves the write identity a GitHub App connection's review and
// comment writes are checked against.
func actor(ctx context.Context, c client.Client, conn *codev1alpha1.Connection, cred backend.Credential) (backend.Credential, error) {
	if conn.Spec.Type != codev1alpha1.CredentialTypeGitHubApp {
		return cred, nil
	}
	data, _, err := shared.CredentialStore(c, conn).Load(ctx)
	if err != nil {
		return cred, err
	}
	login, kind, err := shared.Credentials.ResolveActor(ctx, conn, data)
	if err != nil {
		return cred, err
	}
	cred.ActorLogin, cred.ActorType = login, kind
	return cred, nil
}
