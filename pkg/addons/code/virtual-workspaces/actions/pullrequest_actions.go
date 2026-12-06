// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

package actions

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/util/retry"

	api "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/commitexec"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

// defaultOperationWait is how long submit-review and upsert-comment wait for
// the PullRequest controller to settle the write they asked for. It stays
// inside the verb's own timeout; past it the caller retries with the same key,
// which waits on the same write rather than starting another.
const defaultOperationWait = 150 * time.Second

// Failures an intent can meet before it reaches the controller.
var (
	errOperationConflict    = errors.New("the key already names another write")
	errOperationHistoryFull = errors.New("the pull request has too many unsettled writes")
	errPullRequestChanged   = errors.New("the pull request changed")
)

func operationError(err error) *Error {
	switch {
	case errors.Is(err, errOperationHistoryFull):
		return &Error{
			Code:      "operation_history_full",
			Message:   "The pull request has too many unsettled reviews or comments. Retry once they settle.",
			Retryable: true,
		}
	case errors.Is(err, errOperationConflict):
		return wireError("review_operation_conflict")
	case errors.Is(err, errPullRequestChanged):
		return wireError("identity_conflict")
	default:
		return wireErrorRetryable("upstream_outcome_unconfirmed", true)
	}
}

func (s *Server) operationWait() time.Duration {
	if s.OperationWait > 0 {
		return s.OperationWait
	}
	return defaultOperationWait
}

func (s *Server) runPullRequest(ctx context.Context, provider dynamic.Interface, req virtualworkspace.Request, visible *unstructured.Unstructured, raw json.RawMessage) (any, *Error) {
	in, err := decodeInput(raw)
	if err != nil {
		return nil, wireError("invalid_action_input")
	}
	var pr api.PullRequest
	if runtime.DefaultUnstructuredConverter.FromUnstructured(visible.Object, &pr) != nil || pr.DeletionTimestamp != nil || pr.Status.Number <= 0 {
		return nil, wireError("action_not_found")
	}
	if in.Number != 0 && in.Number != pr.Status.Number {
		return nil, wireError("identity_conflict")
	}
	if pr.Spec.RepositoryRef == "" {
		return nil, wireError("identity_conflict")
	}
	switch req.Verb {
	case "submit-review":
		return s.submitReview(ctx, provider, &pr, in)
	case "upsert-comment":
		return s.upsertComment(ctx, provider, &pr, in)
	case "ready":
		return s.ready(ctx, provider, &pr, in)
	default:
		return nil, wireError("unsupported_action")
	}
}

// submitReview records the review as one of the PullRequest's
// spec.reviewRequests and waits for the PullRequest controller to settle it.
// The verb never writes the forge or the status: the controller claims the
// write durably before it makes it, so a crash on either side leaves a
// receipt the controller finishes, not one stranded half-way.
//
// A review that Failed wrote nothing: asking for it again raises the
// request's attempt, and the controller tries again.
func (s *Server) submitReview(ctx context.Context, provider dynamic.Interface, pr *api.PullRequest, in Input) (any, *Error) {
	request := api.PullRequestReviewRequest{Key: in.IdempotencyKey, ExpectedHead: in.ExpectedHead, Body: in.Body}
	for _, note := range in.Comments {
		request.Notes = append(request.Notes, api.PullRequestReviewNote{PullRequestDiffAnchor: api.PullRequestDiffAnchor{Path: note.Path, Line: note.Line, Side: note.Side}, Body: note.Body})
	}
	reviewInput := backend.ReviewInputFor(pr, &request)
	if backend.ValidateReviewInput(reviewInput) != nil {
		return nil, wireError("invalid_action_input")
	}
	fingerprint := backend.ReviewFingerprint(reviewInput)
	var want int64
	err := s.recordIntent(ctx, provider, pr, func(current *api.PullRequest) (bool, error) {
		receipt := receiptFor(current.Status.ReviewOperations, func(op api.PullRequestReviewOperation) bool { return op.Key == request.Key })
		if receipt != nil && (receipt.PayloadFingerprint != fingerprint || receipt.ExpectedHead != request.ExpectedHead) {
			return false, errOperationConflict
		}
		entry := receiptFor(current.Spec.ReviewRequests, func(r api.PullRequestReviewRequest) bool { return r.Key == request.Key })
		if entry != nil && backend.ReviewFingerprint(backend.ReviewInputFor(current, entry)) != fingerprint {
			return false, errOperationConflict
		}
		switch {
		case receipt != nil && receipt.Phase == api.OperationComplete:
			want = receipt.Attempt
			return false, nil
		case receipt != nil && receipt.Phase == api.OperationAccepted:
			want = receipt.Attempt
			if entry != nil {
				return false, nil
			}
		case receipt != nil:
			// Failed, so nothing was written: ask again.
			want = receipt.Attempt + 1
		case entry != nil:
			want = entry.Attempt
			return false, nil
		default:
			want = 0
		}
		request.Attempt = want
		current.Spec.ReviewRequests = slices.DeleteFunc(current.Spec.ReviewRequests, func(r api.PullRequestReviewRequest) bool {
			if r.Key == request.Key {
				return true
			}
			// Settled requests are done with: drop them, their receipts remain.
			op := receiptFor(current.Status.ReviewOperations, func(op api.PullRequestReviewOperation) bool { return op.Key == r.Key })
			return op != nil && op.Phase != api.OperationAccepted && op.Attempt >= r.Attempt
		})
		if len(current.Spec.ReviewRequests) >= maxReviewRequests {
			return false, errOperationHistoryFull
		}
		current.Spec.ReviewRequests = append(current.Spec.ReviewRequests, request)
		return true, nil
	})
	if err != nil {
		return nil, operationError(err)
	}
	settled := func(p *api.PullRequest) *api.PullRequestReviewOperation {
		receipt := receiptFor(p.Status.ReviewOperations, func(op api.PullRequestReviewOperation) bool { return op.Key == request.Key })
		if receipt == nil || receipt.Phase == api.OperationAccepted || receipt.Attempt < want {
			return nil
		}
		return receipt
	}
	done, err := s.awaitOperation(ctx, provider, pr, func(p *api.PullRequest) bool { return settled(p) != nil })
	if err != nil {
		return nil, operationError(err)
	}
	if done == nil {
		return nil, wireErrorRetryable("upstream_outcome_unconfirmed", true)
	}
	receipt := settled(done)
	if receipt.PayloadFingerprint != fingerprint {
		return nil, wireError("review_operation_conflict")
	}
	if receipt.Phase != api.OperationComplete {
		return nil, failedOperation(receipt.Reason)
	}
	result := backend.ReviewResult{Review: backend.Review{ID: receipt.ReviewID, Commit: receipt.ExpectedHead, State: "COMMENTED"}}
	for _, i := range receipt.UnanchoredNotes {
		if int(i) >= 0 && int(i) < len(in.Comments) {
			result.Unanchored = append(result.Unanchored, in.Comments[i])
		}
	}
	return &result, nil
}

// upsertComment records the comment as one of the PullRequest's
// spec.managedComments and waits for the PullRequest controller to settle it.
// A new body for a key edits that comment; a key whose previous body is still
// unsettled refuses another until it settles. A comment that Failed wrote
// nothing, and asking for it again tries again.
func (s *Server) upsertComment(ctx context.Context, provider dynamic.Interface, pr *api.PullRequest, in Input) (any, *Error) {
	request := api.PullRequestManagedComment{Key: in.CommentKey, Body: in.Body}
	commentInput := backend.CommentInputFor(pr, &request)
	if backend.ValidateManagedCommentInput(commentInput) != nil {
		return nil, wireError("invalid_action_input")
	}
	fingerprint := backend.CommentFingerprint(commentInput)
	var want int64
	err := s.recordIntent(ctx, provider, pr, func(current *api.PullRequest) (bool, error) {
		receipt := receiptFor(current.Status.CommentOperations, func(op api.PullRequestCommentOperation) bool { return op.Key == request.Key })
		entry := receiptFor(current.Spec.ManagedComments, func(c api.PullRequestManagedComment) bool { return c.Key == request.Key })
		same := receipt != nil && receipt.PayloadFingerprint == fingerprint
		switch {
		case receipt != nil && receipt.Phase == api.OperationAccepted && !same:
			// An earlier body for this key is not settled yet.
			return false, errOperationConflict
		case same && receipt.Phase == api.OperationComplete:
			want = receipt.Attempt
			return false, nil
		case same && receipt.Phase == api.OperationAccepted:
			want = receipt.Attempt
			if entry != nil && entry.Body == request.Body {
				return false, nil
			}
		case same:
			// Failed, so nothing was written: ask again.
			want = receipt.Attempt + 1
		case entry != nil && entry.Body == request.Body:
			want = entry.Attempt
			return false, nil
		default:
			want = 0
		}
		request.Attempt = want
		current.Spec.ManagedComments = slices.DeleteFunc(current.Spec.ManagedComments, func(c api.PullRequestManagedComment) bool {
			if c.Key == request.Key {
				return true
			}
			op := receiptFor(current.Status.CommentOperations, func(op api.PullRequestCommentOperation) bool { return op.Key == c.Key })
			return op != nil && op.Phase != api.OperationAccepted && op.Attempt >= c.Attempt &&
				op.PayloadFingerprint == backend.CommentFingerprint(backend.CommentInputFor(current, &c))
		})
		if len(current.Spec.ManagedComments) >= maxManagedComments {
			return false, errOperationHistoryFull
		}
		current.Spec.ManagedComments = append(current.Spec.ManagedComments, request)
		return true, nil
	})
	if err != nil {
		return nil, operationError(err)
	}
	settled := func(p *api.PullRequest) *api.PullRequestCommentOperation {
		receipt := receiptFor(p.Status.CommentOperations, func(op api.PullRequestCommentOperation) bool {
			return op.Key == request.Key && op.PayloadFingerprint == fingerprint
		})
		if receipt == nil || receipt.Phase == api.OperationAccepted || receipt.Attempt < want {
			return nil
		}
		return receipt
	}
	done, err := s.awaitOperation(ctx, provider, pr, func(p *api.PullRequest) bool { return settled(p) != nil })
	if err != nil {
		return nil, operationError(err)
	}
	if done == nil {
		return nil, wireErrorRetryable("upstream_outcome_unconfirmed", true)
	}
	receipt := settled(done)
	if receipt.Phase != api.OperationComplete {
		return nil, failedOperation(receipt.Reason)
	}
	return &backend.Comment{ID: receipt.CommentID, URL: receipt.URL, Body: request.Body}, nil
}

// The spec bounds (the API's MaxItems).
const (
	maxReviewRequests  = 2
	maxManagedComments = 4
)

func receiptFor[T any](ops []T, match func(T) bool) *T {
	i := slices.IndexFunc(ops, match)
	if i < 0 {
		return nil
	}
	return &ops[i]
}

// failedOperation maps a Failed receipt's reason to the verb's error: the
// answers the verb gave before the controller made the write.
func failedOperation(reason string) *Error {
	switch reason {
	case api.OperationIdentityConflict:
		return wireError("identity_conflict")
	case api.OperationInvalid:
		return wireError("invalid_action_input")
	case api.OperationForbidden:
		return wireError("action_forbidden")
	case api.OperationNotFound:
		return wireError("action_not_found")
	case api.OperationUnsupported:
		return wireError("unsupported_action")
	default:
		return wireErrorRetryable("upstream_outcome_unconfirmed", false)
	}
}

// recordIntent applies edit to the PullRequest's spec, as read now, and
// writes it when edit says so. The PullRequest must still be the one the verb
// was called on, at the same pull request number.
func (s *Server) recordIntent(ctx context.Context, provider dynamic.Interface, pr *api.PullRequest, edit func(*api.PullRequest) (bool, error)) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		object, err := provider.Resource(pullRequests).Get(ctx, pr.Name, metav1.GetOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				return errPullRequestChanged
			}
			return err
		}
		var current api.PullRequest
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &current); err != nil {
			return err
		}
		if current.UID != pr.UID || current.DeletionTimestamp != nil || current.Status.Number != pr.Status.Number || current.Spec.RepositoryRef != pr.Spec.RepositoryRef {
			return errPullRequestChanged
		}
		write, err := edit(&current)
		if err != nil || !write {
			return err
		}
		updated, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&current)
		if err != nil {
			return err
		}
		_, err = provider.Resource(pullRequests).Update(ctx, &unstructured.Unstructured{Object: updated}, metav1.UpdateOptions{})
		return err
	})
}

// awaitOperation follows the PullRequest until done accepts it. It returns
// nil without an error when the wait ran out.
func (s *Server) awaitOperation(ctx context.Context, provider dynamic.Interface, pr *api.PullRequest, done func(*api.PullRequest) bool) (*api.PullRequest, error) {
	object, ok, err := commitexec.WaitForPhase(ctx, provider, pullRequests, "PullRequest", pr.Name, s.operationWait(), func(obj *unstructured.Unstructured) bool {
		var current api.PullRequest
		if runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &current) != nil {
			return false
		}
		return current.UID != pr.UID || done(&current)
	})
	if err != nil {
		return nil, err
	}
	if !ok || object == nil {
		return nil, nil
	}
	var last api.PullRequest
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &last); err != nil {
		return nil, err
	}
	if last.UID != pr.UID {
		return nil, errPullRequestChanged
	}
	return &last, nil
}

// ready marks a draft pull request ready for review. Unlike a review or a
// comment it needs no receipt: it is a state the forge holds, and repeating
// it is a no-op.
func (s *Server) ready(ctx context.Context, provider dynamic.Interface, pr *api.PullRequest, in Input) (any, *Error) {
	repoObject, err := provider.Resource(repositories).Get(ctx, pr.Spec.RepositoryRef, metav1.GetOptions{})
	if err != nil {
		return nil, wireError("action_not_found")
	}
	var repo api.Repository
	if runtime.DefaultUnstructuredConverter.FromUnstructured(repoObject.Object, &repo) != nil || repo.DeletionTimestamp != nil {
		return nil, wireError("action_not_found")
	}
	connObject, err := provider.Resource(connections).Get(ctx, repo.Spec.ConnectionRef, metav1.GetOptions{})
	if err != nil {
		return nil, wireError("action_not_found")
	}
	var connection api.Connection
	if runtime.DefaultUnstructuredConverter.FromUnstructured(connObject.Object, &connection) != nil || connection.DeletionTimestamp != nil {
		return nil, wireError("action_not_found")
	}
	repositoryOwner := repo.Spec.Owner
	if repositoryOwner == "" {
		repositoryOwner = connection.Spec.Owner
	}
	binding, err := s.pinRepositoryBinding(ctx, provider, repoObject, string(repoObject.GetUID()), string(connObject.GetUID()), repositoryOwner+"/"+repo.Spec.Name)
	if err != nil {
		return nil, wireError("action_forbidden")
	}
	credential, err := s.Credentials.Resolve(ctx, binding.conn, binding.data)
	if err != nil {
		return nil, wireError("action_forbidden")
	}
	conn, resolvedRepo := binding.conn, binding.repo
	implementation, ok := s.Backends.Get(string(conn.Spec.Provider))
	if !ok {
		return nil, wireError("unsupported_provider")
	}
	ops, ok := implementation.(backend.ReviewOperations)
	if !ok {
		return nil, wireError("unsupported_action")
	}
	collab, ok := implementation.(backend.Collaboration)
	if !ok {
		return nil, wireError("unsupported_action")
	}
	observed, err := collab.ReadPullRequest(ctx, conn, credential, resolvedRepo, pr.Status.Number)
	if err != nil {
		return nil, wireError("upstream_outcome_unconfirmed")
	}
	if observed.Number != pr.Status.Number || observed.Head != pr.Spec.Branch || observed.Base != pr.Spec.Base || observed.HeadRepository != observed.Repository {
		return nil, wireError("identity_conflict")
	}
	if observed.Commit != in.ExpectedHead {
		return nil, wireError("identity_conflict")
	}
	ready, callErr := ops.MarkPullRequestReady(ctx, conn, credential, resolvedRepo, backend.ReadyInput{Number: pr.Status.Number, ExpectedHead: in.ExpectedHead})
	if callErr != nil {
		if errors.Is(callErr, backend.ErrRepositoryIdentityConflict) {
			return nil, wireError("identity_conflict")
		}
		return nil, wireErrorRetryable("upstream_outcome_unconfirmed", true)
	}
	return ready, nil
}
