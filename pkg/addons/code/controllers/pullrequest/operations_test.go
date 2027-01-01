/*
Copyright 2026 The Railgrid Authors.
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0
*/

package pullrequest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	codev1alpha1 "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	codescheme "github.com/railgrid/railgrid/pkg/addons/code/scheme"
)

// fakeReviews records each review and comment write and whether a claim was
// durable when it was made.
type fakeReviews struct {
	backend.ReviewOperations
	c          client.Client
	reviews    []backend.ReviewInput
	comments   []backend.ManagedCommentInput
	reviewErr  []error
	commentErr []error
	claimed    bool
}

func (f *fakeReviews) claimedNow(ctx context.Context) bool {
	var pr codev1alpha1.PullRequest
	if err := f.c.Get(ctx, client.ObjectKey{Name: "pr"}, &pr); err != nil {
		return false
	}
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
	return false
}

func next(errs *[]error) error {
	if len(*errs) == 0 {
		return nil
	}
	err := (*errs)[0]
	*errs = (*errs)[1:]
	return err
}

func (f *fakeReviews) SubmitReview(ctx context.Context, _ *codev1alpha1.Connection, _ backend.Credential, _ *codev1alpha1.Repository, in backend.ReviewInput) (*backend.ReviewResult, error) {
	f.claimed = f.claimedNow(ctx)
	f.reviews = append(f.reviews, in)
	if err := next(&f.reviewErr); err != nil {
		return nil, err
	}
	var unanchored []backend.ReviewNote
	if len(in.Comments) > 0 {
		unanchored = in.Comments[:1]
	}
	return &backend.ReviewResult{Review: backend.Review{ID: 12, Commit: in.ExpectedHead}, Unanchored: unanchored}, nil
}

func (f *fakeReviews) UpsertManagedComment(ctx context.Context, _ *codev1alpha1.Connection, _ backend.Credential, _ *codev1alpha1.Repository, in backend.ManagedCommentInput) (*backend.Comment, error) {
	f.claimed = f.claimedNow(ctx)
	f.comments = append(f.comments, in)
	if err := next(&f.commentErr); err != nil {
		return nil, err
	}
	return &backend.Comment{ID: 101, URL: "https://example.invalid/c/101"}, nil
}

// opsBackend is a git backend with pull requests, reviews and comments.
type opsBackend struct {
	backend.GitBackend
	*fakeForge
	*fakeReviews
}

func (opsBackend) Name() string { return "github" }

var opsNow = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

type opsFixture struct {
	r       *Reconciler
	c       client.WithWatch
	forge   *fakeForge
	reviews *fakeReviews
	b       opsBackend
	conn    *codev1alpha1.Connection
	repo    *codev1alpha1.Repository
	req     mcreconcile.Request
}

func newOpsFixture(t *testing.T, pr *codev1alpha1.PullRequest, funcs *interceptor.Funcs) *opsFixture {
	t.Helper()
	pr.Name, pr.UID = "pr", "pr-uid"
	pr.Spec.RepositoryRef, pr.Spec.Branch, pr.Spec.Base, pr.Spec.Title = "product", "work/task-1", "main", "ENG-4: test"
	pr.Status.Number = 17
	pr.Status.PublishedTextDigest = textDigest(pr)
	repo := &codev1alpha1.Repository{ObjectMeta: metav1.ObjectMeta{Name: "product", UID: "repo"}, Spec: codev1alpha1.RepositorySpec{ConnectionRef: "conn", Name: "product"}}
	conn := &codev1alpha1.Connection{ObjectMeta: metav1.ObjectMeta{Name: "conn"}, Spec: codev1alpha1.ConnectionSpec{Type: codev1alpha1.CredentialTypePAT, Provider: codev1alpha1.ProviderGitHub, SecretRef: codev1alpha1.LocalSecretReference{Name: "credential", Namespace: "default", Key: "token"}}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "credential", Namespace: "default"}, Data: map[string][]byte{"token": []byte("test-token")}}
	c := fake.NewClientBuilder().WithScheme(codescheme.NewScheme()).WithStatusSubresource(&codev1alpha1.PullRequest{}).WithObjects(pr, repo, conn, secret).Build()
	if funcs != nil {
		c = interceptor.NewClient(c, *funcs)
	}
	forge := &fakeForge{pr: &backend.PullRequest{Number: 17, Repository: "acme/product", HeadRepository: "acme/product", Head: "work/task-1", Base: "main", Commit: headA, State: "open"}}
	reviews := &fakeReviews{c: c}
	b := opsBackend{fakeForge: forge, fakeReviews: reviews}
	registry := backend.NewRegistry()
	if err := registry.Register(b); err != nil {
		t.Fatal(err)
	}
	return &opsFixture{
		r: &Reconciler{Manager: imageManager{c: c}, Backends: registry, Now: func() time.Time { return opsNow }},
		c: c, forge: forge, reviews: reviews, b: b, conn: conn, repo: repo,
		req: mcreconcile.Request{ClusterName: "tenant", Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: "pr"}}},
	}
}

func (f *opsFixture) pr(t *testing.T) *codev1alpha1.PullRequest {
	t.Helper()
	var pr codev1alpha1.PullRequest
	if err := f.c.Get(context.Background(), client.ObjectKey{Name: "pr"}, &pr); err != nil {
		t.Fatal(err)
	}
	return &pr
}

// pass runs the operations step once, as Reconcile does.
func (f *opsFixture) pass(t *testing.T) (time.Duration, error) {
	t.Helper()
	pr := f.pr(t)
	return f.r.operations(context.Background(), f.c, pr, f.b, f.b, f.conn, f.repo)
}

// edit changes the PullRequest's spec, as the verb does.
func (f *opsFixture) edit(t *testing.T, change func(*codev1alpha1.PullRequest)) {
	t.Helper()
	pr := f.pr(t)
	change(pr)
	if err := f.c.Update(context.Background(), pr); err != nil {
		t.Fatal(err)
	}
}

func review() codev1alpha1.PullRequestReviewRequest {
	return codev1alpha1.PullRequestReviewRequest{Key: "review-key", ExpectedHead: headA, Body: "looks right", Notes: []codev1alpha1.PullRequestReviewNote{{PullRequestDiffAnchor: codev1alpha1.PullRequestDiffAnchor{Path: "a.go", Line: 3}, Body: "here"}}}
}

func withReview(req codev1alpha1.PullRequestReviewRequest) *codev1alpha1.PullRequest {
	return &codev1alpha1.PullRequest{Spec: codev1alpha1.PullRequestSpec{ReviewRequests: []codev1alpha1.PullRequestReviewRequest{req}}}
}

func reviewFingerprint(req codev1alpha1.PullRequestReviewRequest) string {
	return backend.ReviewFingerprint(backend.ReviewInputFor(&codev1alpha1.PullRequest{ObjectMeta: metav1.ObjectMeta{UID: "pr-uid"}, Status: codev1alpha1.PullRequestStatus{Number: 17}}, &req))
}

// A review is claimed in the status before it is written, then settled, and
// a settled review is not written again.
func TestReviewIsClaimedBeforeTheWriteAndSettled(t *testing.T) {
	f := newOpsFixture(t, withReview(review()), nil)
	if _, err := f.pass(t); err != nil {
		t.Fatal(err)
	}
	if len(f.reviews.reviews) != 1 || !f.reviews.claimed || f.reviews.reviews[0].RecoverOnly {
		t.Fatalf("writes %+v, claimed before the write %v; want one claimed write", f.reviews.reviews, f.reviews.claimed)
	}
	receipts := f.pr(t).Status.ReviewOperations
	if len(receipts) != 1 || receipts[0].Phase != codev1alpha1.OperationComplete || receipts[0].ReviewID != 12 || len(receipts[0].UnanchoredNotes) != 1 || receipts[0].UnanchoredNotes[0] != 0 {
		t.Fatalf("receipts = %+v, want one Complete review 12 with note 0 unanchored", receipts)
	}
	if _, err := f.pass(t); err != nil {
		t.Fatal(err)
	}
	if len(f.reviews.reviews) != 1 {
		t.Fatalf("a settled review was written again: %d writes", len(f.reviews.reviews))
	}
}

// An Accepted receipt left by a pass that crashed is recovered by its marker
// while the forge may still be catching up, whatever head the pull request is
// at now, and written once the grace has passed.
func TestAcceptedReviewIsRecoveredThenWritten(t *testing.T) {
	for _, tc := range []struct {
		name        string
		age         time.Duration
		recoverOnly bool
	}{
		{"within the grace", time.Minute, true},
		{"after the grace", 3 * time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claimedAt := metav1.NewTime(opsNow.Add(-tc.age))
			pr := withReview(review())
			pr.Status.ReviewOperations = []codev1alpha1.PullRequestReviewOperation{{Key: "review-key", ExpectedHead: headA, PayloadFingerprint: reviewFingerprint(review()), Phase: codev1alpha1.OperationAccepted, UpdatedAt: &claimedAt}}
			f := newOpsFixture(t, pr, nil)
			if tc.recoverOnly {
				f.reviews.reviewErr = []error{errors.New("review outcome is unconfirmed; marker not yet observable")}
			}
			wait, err := f.pass(t)
			if err != nil {
				t.Fatal(err)
			}
			if len(f.reviews.reviews) != 1 || f.reviews.reviews[0].RecoverOnly != tc.recoverOnly {
				t.Fatalf("writes %+v, want one with RecoverOnly=%v", f.reviews.reviews, tc.recoverOnly)
			}
			receipt := f.pr(t).Status.ReviewOperations[0]
			if tc.recoverOnly {
				if receipt.Phase != codev1alpha1.OperationAccepted || wait <= 0 || wait > operationRecoverGrace {
					t.Fatalf("receipt %s, wait %s; want Accepted and a wait until the grace ends", receipt.Phase, wait)
				}
				return
			}
			if receipt.Phase != codev1alpha1.OperationComplete {
				t.Fatalf("receipt %s, want Complete", receipt.Phase)
			}
		})
	}
}

// A review that landed before a crash and a push is recovered by its marker,
// not settled as an identity conflict against the new head.
func TestAcceptedReviewIsRecoveredBeforeTheHeadCheck(t *testing.T) {
	claimedAt := metav1.NewTime(opsNow.Add(-time.Minute))
	pr := withReview(review())
	pr.Status.ReviewOperations = []codev1alpha1.PullRequestReviewOperation{{Key: "review-key", ExpectedHead: headA, PayloadFingerprint: reviewFingerprint(review()), Phase: codev1alpha1.OperationAccepted, UpdatedAt: &claimedAt}}
	f := newOpsFixture(t, pr, nil)
	f.forge.pr.Commit = headB
	if _, err := f.pass(t); err != nil {
		t.Fatal(err)
	}
	if receipt := f.pr(t).Status.ReviewOperations[0]; len(f.reviews.reviews) != 1 || receipt.Phase != codev1alpha1.OperationComplete {
		t.Fatalf("receipt %+v after %d writes; want the posted review recovered", receipt, len(f.reviews.reviews))
	}
}

// A failure before any forge write settles Failed, which the verb answers at
// once; the same request at a higher attempt is claimed again and can succeed.
func TestFailedReviewIsReArmedByAHigherAttempt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(*opsFixture)
		reason string
	}{
		{"head moved", func(f *opsFixture) { f.forge.pr.Commit = headB }, codev1alpha1.OperationIdentityConflict},
		{"rejected", func(f *opsFixture) {
			f.reviews.reviewErr = []error{&backend.ReviewWriteRejected{Err: errors.New("403"), Permanent: true}}
		}, codev1alpha1.OperationRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOpsFixture(t, withReview(review()), nil)
			tc.setup(f)
			if _, err := f.pass(t); err != nil {
				t.Fatal(err)
			}
			if receipt := f.pr(t).Status.ReviewOperations[0]; receipt.Phase != codev1alpha1.OperationFailed || receipt.Reason != tc.reason {
				t.Fatalf("receipt = %+v, want Failed/%s", receipt, tc.reason)
			}
			// The same request again does nothing; a higher attempt does.
			if _, err := f.pass(t); err != nil {
				t.Fatal(err)
			}
			writes := len(f.reviews.reviews)
			f.forge.pr.Commit = headA
			f.edit(t, func(pr *codev1alpha1.PullRequest) { pr.Spec.ReviewRequests[0].Attempt = 1 })
			if _, err := f.pass(t); err != nil {
				t.Fatal(err)
			}
			receipt := f.pr(t).Status.ReviewOperations[0]
			if receipt.Phase != codev1alpha1.OperationComplete || receipt.Attempt != 1 || len(f.reviews.reviews) != writes+1 || f.reviews.reviews[writes].RecoverOnly {
				t.Fatalf("receipt = %+v after %d writes; want the re-armed review written", receipt, len(f.reviews.reviews))
			}
		})
	}
}

// A transient failure before the write releases the claim: the next pass
// claims afresh, with no recovery grace to wait out. An uncertain failure
// keeps it.
func TestTransientReviewFailures(t *testing.T) {
	t.Run("nothing written", func(t *testing.T) {
		f := newOpsFixture(t, withReview(review()), nil)
		f.reviews.reviewErr = []error{&backend.ReviewWriteRejected{Err: errors.New("502 listing reviews")}}
		if _, err := f.pass(t); err == nil {
			t.Fatal("a transient failure was swallowed")
		}
		if ops := f.pr(t).Status.ReviewOperations; len(ops) != 0 {
			t.Fatalf("receipts = %+v, want the claim released", ops)
		}
		if _, err := f.pass(t); err != nil {
			t.Fatal(err)
		}
		if len(f.reviews.reviews) != 2 || f.reviews.reviews[1].RecoverOnly || f.pr(t).Status.ReviewOperations[0].Phase != codev1alpha1.OperationComplete {
			t.Fatalf("writes %+v, want a fresh write that completed", f.reviews.reviews)
		}
	})
	t.Run("uncertain", func(t *testing.T) {
		f := newOpsFixture(t, withReview(review()), nil)
		f.reviews.reviewErr = []error{errors.New("502 after the write")}
		if _, err := f.pass(t); err == nil {
			t.Fatal("a transient failure was swallowed")
		}
		if receipt := f.pr(t).Status.ReviewOperations[0]; receipt.Phase != codev1alpha1.OperationAccepted {
			t.Fatalf("receipt = %+v, want it kept Accepted for recovery", receipt)
		}
	})
}

// A managed comment whose pinned comment was deleted is written again, but
// only once the recovery grace of an earlier claim has passed: a replacement
// a crashed pass wrote may not be listed yet.
func TestMissingManagedCommentIsWrittenAgainAfterTheGrace(t *testing.T) {
	request := codev1alpha1.PullRequestManagedComment{Key: "status", Body: "new body"}
	fingerprint := backend.CommentFingerprint(backend.CommentInputFor(&codev1alpha1.PullRequest{ObjectMeta: metav1.ObjectMeta{UID: "pr-uid"}, Status: codev1alpha1.PullRequestStatus{Number: 17}}, &request))
	for _, tc := range []struct {
		name   string
		age    time.Duration
		writes int
	}{
		{"within the grace", time.Minute, 1},
		{"after the grace", time.Hour, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := metav1.NewTime(opsNow.Add(-tc.age))
			pr := &codev1alpha1.PullRequest{
				Spec:   codev1alpha1.PullRequestSpec{ManagedComments: []codev1alpha1.PullRequestManagedComment{request}},
				Status: codev1alpha1.PullRequestStatus{CommentOperations: []codev1alpha1.PullRequestCommentOperation{{Key: "status", PayloadFingerprint: fingerprint, Phase: codev1alpha1.OperationAccepted, CommentID: 99, UpdatedAt: &at}}},
			}
			f := newOpsFixture(t, pr, nil)
			f.reviews.commentErr = []error{backend.ErrManagedCommentMissing}
			if _, err := f.pass(t); err != nil {
				t.Fatal(err)
			}
			if len(f.reviews.comments) != tc.writes || f.reviews.comments[0].CommentID != 99 {
				t.Fatalf("writes %+v, want %d", f.reviews.comments, tc.writes)
			}
			receipt := f.pr(t).Status.CommentOperations[0]
			if tc.writes == 1 {
				if receipt.Phase != codev1alpha1.OperationAccepted {
					t.Fatalf("receipt = %+v, want it waiting", receipt)
				}
				return
			}
			if f.reviews.comments[1].CommentID != 0 || f.reviews.comments[1].RecoverOnly || receipt.Phase != codev1alpha1.OperationComplete || receipt.CommentID != 101 {
				t.Fatalf("writes %+v, receipt %+v; want a fresh comment 101", f.reviews.comments, receipt)
			}
		})
	}
}

// maxItemsEnforced rejects a status write carrying more receipts than the
// API allows, as the API server does.
func maxItemsEnforced() *interceptor.Funcs {
	check := func(obj client.Object) error {
		pr, ok := obj.(*codev1alpha1.PullRequest)
		if ok && (len(pr.Status.ReviewOperations) > maxOperations || len(pr.Status.CommentOperations) > maxOperations) {
			return apierrors.NewInvalid(schema.GroupKind{Group: "code.railgrid.ai", Kind: "PullRequest"}, pr.Name, field.ErrorList{field.TooMany(field.NewPath("status", "reviewOperations"), len(pr.Status.ReviewOperations), maxOperations)})
		}
		return nil
	}
	return &interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if err := check(obj); err != nil {
				return err
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
		SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
			if err := check(obj); err != nil {
				return err
			}
			return c.SubResource(sub).Update(ctx, obj, opts...)
		},
	}
}

// With the receipt list full of settled receipts, a new claim evicts the
// oldest; an Accepted receipt whose request is gone settles Abandoned after
// the grace and is evicted the same way.
func TestNewClaimFitsUnderTheReceiptCap(t *testing.T) {
	pr := withReview(review())
	old := metav1.NewTime(opsNow.Add(-time.Hour))
	for i := range maxOperations {
		phase := codev1alpha1.OperationComplete
		if i < 8 {
			// Accepted receipts of an earlier writer, with no request.
			phase = codev1alpha1.OperationAccepted
		}
		pr.Status.ReviewOperations = append(pr.Status.ReviewOperations, codev1alpha1.PullRequestReviewOperation{Key: fmt.Sprintf("old-%02d", i), ExpectedHead: headA, PayloadFingerprint: reviewFingerprint(review()), Phase: phase, UpdatedAt: &old})
	}
	f := newOpsFixture(t, pr, maxItemsEnforced())
	if _, err := f.pass(t); err != nil {
		t.Fatal(err)
	}
	ops := f.pr(t).Status.ReviewOperations
	if len(ops) != maxOperations || findReview(ops, "review-key") == nil || findReview(ops, "review-key").Phase != codev1alpha1.OperationComplete {
		t.Fatalf("%d receipts, review-key %+v; want the new review settled under the cap", len(ops), findReview(ops, "review-key"))
	}
	for _, op := range ops {
		if op.Phase == codev1alpha1.OperationAccepted {
			t.Fatalf("orphan %s still Accepted; want it Abandoned", op.Key)
		}
	}

	// A list of nothing but orphans makes room once they are abandoned.
	pr = withReview(review())
	for i := range maxOperations {
		pr.Status.ReviewOperations = append(pr.Status.ReviewOperations, codev1alpha1.PullRequestReviewOperation{Key: fmt.Sprintf("orphan-%02d", i), ExpectedHead: headA, PayloadFingerprint: reviewFingerprint(review()), Phase: codev1alpha1.OperationAccepted, UpdatedAt: &old})
	}
	f = newOpsFixture(t, pr, maxItemsEnforced())
	if _, err := f.pass(t); err != nil {
		t.Fatal(err)
	}
	if got := findReview(f.pr(t).Status.ReviewOperations, "review-key"); got == nil || got.Phase != codev1alpha1.OperationComplete {
		t.Fatalf("review-key = %+v, want it settled", got)
	}
}

// A Repository-bound failure before the forge is reached settles pending
// requests at once with a specific reason, so the verb answers at once.
func TestReconcileRefusesPendingRequestsWhenTheConnectionIsGone(t *testing.T) {
	f := newOpsFixture(t, withReview(review()), nil)
	if err := f.c.Delete(context.Background(), f.conn); err != nil {
		t.Fatal(err)
	}
	if _, err := f.r.Reconcile(context.Background(), f.req); err != nil {
		t.Fatal(err)
	}
	if receipt := f.pr(t).Status.ReviewOperations; len(receipt) != 1 || receipt[0].Phase != codev1alpha1.OperationFailed || receipt[0].Reason != codev1alpha1.OperationNotFound {
		t.Fatalf("receipts = %+v, want Failed/NotFound", receipt)
	}
}

// A failing review does not stop the rest of the pass: the pull request is
// still observed, and the error still comes back for a retry.
func TestReviewFailureDoesNotStopObservation(t *testing.T) {
	f := newOpsFixture(t, withReview(review()), nil)
	f.reviews.reviewErr = []error{errors.New("502 after the write")}
	if _, err := f.r.Reconcile(context.Background(), f.req); err == nil {
		t.Fatal("the review failure was not returned")
	}
	if pr := f.pr(t); pr.Status.LastObserved == nil || pr.Status.Phase != codev1alpha1.PullRequestPhaseOpen {
		t.Fatalf("status = %+v, want the pull request observed", pr.Status)
	}
}

// The dependency watches map only pull requests that may be waiting.
func TestPullRequestDependencyFilter(t *testing.T) {
	ready := []metav1.Condition{{Type: codev1alpha1.ConditionReady, Status: metav1.ConditionTrue}}
	list := &codev1alpha1.PullRequestList{Items: []codev1alpha1.PullRequest{
		{ObjectMeta: metav1.ObjectMeta{Name: "merged"}, Spec: codev1alpha1.PullRequestSpec{RepositoryRef: "r"}, Status: codev1alpha1.PullRequestStatus{Phase: codev1alpha1.PullRequestPhaseMerged}},
		{ObjectMeta: metav1.ObjectMeta{Name: "fine"}, Spec: codev1alpha1.PullRequestSpec{RepositoryRef: "r"}, Status: codev1alpha1.PullRequestStatus{Phase: codev1alpha1.PullRequestPhaseOpen, Conditions: ready}},
		{ObjectMeta: metav1.ObjectMeta{Name: "failed"}, Spec: codev1alpha1.PullRequestSpec{RepositoryRef: "r"}, Status: codev1alpha1.PullRequestStatus{Phase: codev1alpha1.PullRequestPhaseFailed}},
		{ObjectMeta: metav1.ObjectMeta{Name: "pending"}, Spec: codev1alpha1.PullRequestSpec{RepositoryRef: "r", ReviewRequests: []codev1alpha1.PullRequestReviewRequest{review()}}, Status: codev1alpha1.PullRequestStatus{Phase: codev1alpha1.PullRequestPhaseOpen, Conditions: ready}},
	}}
	got := pullRequestRefs(list)
	want := map[string]string{"failed": "r", "pending": "r"}
	if b, _ := json.Marshal(got); string(b) != `{"failed":"r","pending":"r"}` {
		t.Fatalf("mapped %v, want %v", got, want)
	}
}

// A review asked of a fork's pull request is written only when the
// PullRequest names the fork, and the backend is told which one.
func TestReviewOfAForkNeedsItsHeadRepositoryNamed(t *testing.T) {
	for _, named := range []bool{true, false} {
		pr := withReview(review())
		if named {
			pr.Spec.HeadRepository = "alice/product"
			pr.Spec.Number = 17
		}
		f := newOpsFixture(t, pr, nil)
		f.forge.pr.HeadRepository = "alice/product"
		if _, err := f.pass(t); err != nil {
			t.Fatal(err)
		}
		receipts := f.pr(t).Status.ReviewOperations
		if !named {
			if len(f.reviews.reviews) != 0 || len(receipts) != 1 || receipts[0].Phase != codev1alpha1.OperationFailed || receipts[0].Reason != codev1alpha1.OperationIdentityConflict {
				t.Fatalf("a fork was reviewed without being named: writes=%d receipts=%+v", len(f.reviews.reviews), receipts)
			}
			continue
		}
		if len(f.reviews.reviews) != 1 || f.reviews.reviews[0].HeadRepository != "alice/product" || len(receipts) != 1 || receipts[0].Phase != codev1alpha1.OperationComplete {
			t.Fatalf("the named fork was not reviewed: writes=%+v receipts=%+v", f.reviews.reviews, receipts)
		}
	}
}
