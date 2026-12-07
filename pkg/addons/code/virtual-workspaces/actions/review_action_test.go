// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	api "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
)

type reviewActionBackend struct {
	backend.GitBackend
	backend.Collaboration
	backend.ReviewOperations

	reviewErr   error
	commentErr  error
	reviewCalls []backend.ReviewInput
	commentCall []backend.ManagedCommentInput
	commentNext *backend.Comment
}

func (*reviewActionBackend) Name() string { return "github" }

func (*reviewActionBackend) ReadPullRequest(context.Context, *api.Connection, backend.Credential, *api.Repository, int) (*backend.PullRequest, error) {
	return &backend.PullRequest{Number: 7, Repository: "example/product", HeadRepository: "example/product", Head: "feature", Base: "main", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", State: "open"}, nil
}

func (b *reviewActionBackend) SubmitReview(_ context.Context, _ *api.Connection, _ backend.Credential, _ *api.Repository, in backend.ReviewInput) (*backend.ReviewResult, error) {
	b.reviewCalls = append(b.reviewCalls, in)
	if b.reviewErr != nil {
		return nil, b.reviewErr
	}
	return &backend.ReviewResult{Review: backend.Review{ID: 12, Commit: in.ExpectedHead}}, nil
}

func (b *reviewActionBackend) UpsertManagedComment(_ context.Context, _ *api.Connection, _ backend.Credential, _ *api.Repository, in backend.ManagedCommentInput) (*backend.Comment, error) {
	b.commentCall = append(b.commentCall, in)
	if b.commentErr != nil {
		return nil, b.commentErr
	}
	if b.commentNext != nil {
		return b.commentNext, nil
	}
	return &backend.Comment{ID: 101}, nil
}

func reviewActionPullRequest() *api.PullRequest {
	return &api.PullRequest{
		TypeMeta:   metav1.TypeMeta{APIVersion: "code.railgrid.ai/v1alpha1", Kind: "PullRequest"},
		ObjectMeta: metav1.ObjectMeta{Name: "pr", UID: "pr-uid"},
		Spec:       api.PullRequestSpec{RepositoryRef: "product", Branch: "feature", Base: "main"},
		Status:     api.PullRequestStatus{Number: 7},
	}
}

func reviewActionFixture(t *testing.T, b *reviewActionBackend, initial ...*unstructured.Unstructured) (*Server, *fakeWorkspaces) {
	t.Helper()
	pullRequest := actionObject(t, reviewActionPullRequest())
	for _, object := range initial {
		if object.GetName() == "pr" && object.GetKind() == "PullRequest" {
			pullRequest = object
		}
	}
	if err := unstructured.SetNestedField(pullRequest.Object, int64(7), "status", "number"); err != nil {
		t.Fatal(err)
	}
	objects := []*unstructured.Unstructured{
		pullRequest,
		actionObject(t, testRepository()),
		actionObject(t, testConnection()),
		testSecret(),
	}
	kinds := make(map[schema.GroupVersionResource]string, len(testListKinds)+1)
	for gvr, kind := range testListKinds {
		kinds[gvr] = kind
	}
	kinds[pullRequests] = "PullRequestList"
	callers := newWorkspacesWithKinds(kinds, objects...)
	registry := backend.NewRegistry()
	if err := registry.Register(b); err != nil {
		t.Fatal(err)
	}
	return New(callers, registry), callers
}

func invokeReviewAction(t *testing.T, server *Server, verb string, input any) Envelope {
	t.Helper()
	body, err := json.Marshal(map[string]any{"input": input})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, actionRequest(http.MethodPost, kubePath(testCluster, pullRequests.Resource, "pr", verb), bytes.NewReader(body), testUser))
	var envelope Envelope
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode response %d %s: %v", response.Code, response.Body.String(), err)
	}
	return envelope
}

func reviewInput() map[string]any {
	return map[string]any{"body": "review text", "expectedHead": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "idempotencyKey": "review-key"}
}

func readPullRequest(t *testing.T, callers *fakeWorkspaces) *api.PullRequest {
	t.Helper()
	object, err := callers.client.Resource(pullRequests).Get(t.Context(), "pr", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var pr api.PullRequest
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, &pr); err != nil {
		t.Fatal(err)
	}
	return &pr
}

// The verb records the review as intent on the PullRequest and never calls
// the forge or writes the status: the controller does both. A wait that runs
// out is retryable, and the retry waits on the same intent.
func TestSubmitReviewRecordsIntentForTheController(t *testing.T) {
	b := &reviewActionBackend{}
	server, callers := reviewActionFixture(t, b)
	server.OperationWait = 100 * time.Millisecond

	for range 2 {
		result := invokeReviewAction(t, server, "submit-review", reviewInput())
		if result.Error == nil || result.Error.Code != "upstream_outcome_unconfirmed" || !result.Error.Retryable {
			t.Fatalf("unsettled review = %+v, want a retryable upstream_outcome_unconfirmed", result.Error)
		}
	}
	if len(b.reviewCalls) != 0 {
		t.Fatalf("the verb wrote the forge: %+v", b.reviewCalls)
	}
	pr := readPullRequest(t, callers)
	if len(pr.Spec.ReviewRequests) != 1 || pr.Spec.ReviewRequests[0].Key != "review-key" || pr.Spec.ReviewRequests[0].Body != "review text" {
		t.Fatalf("spec.reviewRequests = %+v, want the one review", pr.Spec.ReviewRequests)
	}
	if len(pr.Status.ReviewOperations) != 0 {
		t.Fatalf("the verb wrote a receipt: %+v", pr.Status.ReviewOperations)
	}
	for _, action := range callers.client.Actions() {
		if action.GetSubresource() == "status" {
			t.Fatalf("the verb wrote the status: %v", action)
		}
	}
}

// A key whose review settled answers from the receipt; one that names
// another review is refused.
func TestSubmitReviewAnswersFromTheReceipt(t *testing.T) {
	in := reviewInput()
	request := api.PullRequestReviewRequest{Key: "review-key", ExpectedHead: in["expectedHead"].(string), Body: "review text"}
	fingerprint := backend.ReviewFingerprint(backend.ReviewInputFor(reviewActionPullRequest(), &request))
	for _, tc := range []struct {
		name, fingerprint, phase, reason, code string
	}{
		{"complete", fingerprint, api.OperationComplete, "", ""},
		{"other payload", strings.Repeat("b", 64), api.OperationComplete, "", "review_operation_conflict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := reviewActionPullRequest()
			pr.Status.ReviewOperations = []api.PullRequestReviewOperation{{Key: "review-key", ExpectedHead: request.ExpectedHead, PayloadFingerprint: tc.fingerprint, Phase: tc.phase, Reason: tc.reason, ReviewID: 12}}
			b := &reviewActionBackend{}
			server, _ := reviewActionFixture(t, b, actionObject(t, pr))
			server.OperationWait = 100 * time.Millisecond
			result := invokeReviewAction(t, server, "submit-review", in)
			if tc.code != "" {
				if result.Error == nil || result.Error.Code != tc.code {
					t.Fatalf("error = %+v, want %s", result.Error, tc.code)
				}
				return
			}
			var review backend.ReviewResult
			if result.Error != nil || json.Unmarshal(result.Result, &review) != nil || review.Review.ID != 12 {
				t.Fatalf("result = %s, error %+v; want review 12", result.Result, result.Error)
			}
			if len(b.reviewCalls) != 0 {
				t.Fatal("a settled review reached the forge")
			}
		})
	}
}

// A review that Failed wrote nothing: asking for it again raises the
// request's attempt, and the verb answers with the controller's outcome for
// that attempt, here the reason it failed again.
func TestSubmitReviewReArmsAFailedReview(t *testing.T) {
	in := reviewInput()
	request := api.PullRequestReviewRequest{Key: "review-key", ExpectedHead: in["expectedHead"].(string), Body: "review text"}
	fingerprint := backend.ReviewFingerprint(backend.ReviewInputFor(reviewActionPullRequest(), &request))
	pr := reviewActionPullRequest()
	pr.Spec.ReviewRequests = []api.PullRequestReviewRequest{request}
	pr.Status.ReviewOperations = []api.PullRequestReviewOperation{{Key: "review-key", ExpectedHead: request.ExpectedHead, PayloadFingerprint: fingerprint, Phase: api.OperationFailed, Reason: api.OperationIdentityConflict}}
	server, callers := reviewActionFixture(t, &reviewActionBackend{}, actionObject(t, pr))
	server.OperationWait = 5 * time.Second

	// The controller, as far as this test needs one: it fails attempt 1 too.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			object, err := callers.client.Resource(pullRequests).Get(ctx, "pr", metav1.GetOptions{})
			if err == nil {
				requests, _, _ := unstructured.NestedSlice(object.Object, "spec", "reviewRequests")
				var attempt int64
				if len(requests) == 1 {
					attempt, _, _ = unstructured.NestedInt64(requests[0].(map[string]any), "attempt")
				}
				if attempt == 1 {
					_ = unstructured.SetNestedSlice(object.Object, []any{map[string]any{
						"key": "review-key", "expectedHead": request.ExpectedHead, "payloadFingerprint": fingerprint, "phase": api.OperationFailed, "reason": api.OperationForbidden, "attempt": int64(1),
					}}, "status", "reviewOperations")
					if _, err := callers.client.Resource(pullRequests).UpdateStatus(ctx, object, metav1.UpdateOptions{}); err == nil {
						return
					}
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	result := invokeReviewAction(t, server, "submit-review", in)
	if result.Error == nil || result.Error.Code != "action_forbidden" {
		t.Fatalf("error = %+v, want action_forbidden for attempt 1", result.Error)
	}
	if got := readPullRequest(t, callers).Spec.ReviewRequests; len(got) != 1 || got[0].Attempt != 1 {
		t.Fatalf("spec.reviewRequests = %+v, want the request at attempt 1", got)
	}
}

// The verb answers once the controller settles the comment it asked for.
func TestUpsertCommentReturnsWhenTheControllerSettles(t *testing.T) {
	b := &reviewActionBackend{}
	server, callers := reviewActionFixture(t, b)
	server.OperationWait = 5 * time.Second
	request := api.PullRequestManagedComment{Key: "comment-key", Body: "comment body"}
	fingerprint := backend.CommentFingerprint(backend.CommentInputFor(reviewActionPullRequest(), &request))

	// The controller, as far as this test needs one.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			object, err := callers.client.Resource(pullRequests).Get(ctx, "pr", metav1.GetOptions{})
			if err == nil {
				if comments, _, _ := unstructured.NestedSlice(object.Object, "spec", "managedComments"); len(comments) == 1 {
					_ = unstructured.SetNestedSlice(object.Object, []any{map[string]any{
						"key": "comment-key", "payloadFingerprint": fingerprint, "phase": api.OperationComplete, "commentID": int64(101), "url": "https://example.test/c/101",
					}}, "status", "commentOperations")
					if _, err := callers.client.Resource(pullRequests).UpdateStatus(ctx, object, metav1.UpdateOptions{}); err == nil {
						return
					}
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	result := invokeReviewAction(t, server, "upsert-comment", map[string]any{"commentKey": "comment-key", "body": "comment body"})
	var comment backend.Comment
	if result.Error != nil || json.Unmarshal(result.Result, &comment) != nil || comment.ID != 101 || comment.URL != "https://example.test/c/101" {
		t.Fatalf("result = %s, error %+v; want comment 101", result.Result, result.Error)
	}
	if len(b.commentCall) != 0 {
		t.Fatal("the verb wrote the forge")
	}
}

// An earlier body for a key that has not settled refuses another.
func TestUpsertCommentRefusesWhileAnotherBodyIsUnsettled(t *testing.T) {
	pr := reviewActionPullRequest()
	pr.Status.CommentOperations = []api.PullRequestCommentOperation{{Key: "comment-key", PayloadFingerprint: strings.Repeat("c", 64), Phase: api.OperationAccepted}}
	server, _ := reviewActionFixture(t, &reviewActionBackend{}, actionObject(t, pr))
	server.OperationWait = 100 * time.Millisecond
	result := invokeReviewAction(t, server, "upsert-comment", map[string]any{"commentKey": "comment-key", "body": "a new body"})
	if result.Error == nil || result.Error.Code != "review_operation_conflict" {
		t.Fatalf("error = %+v, want review_operation_conflict", result.Error)
	}
}
