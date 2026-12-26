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

package virtualworkspace

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kcp-dev/logicalcluster/v3"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/apiserver/pkg/authorization/authorizer"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
)

// recordingReviews keeps the last access review it was asked.
type recordingReviews struct {
	last *authorizationv1.SubjectAccessReview
}

func (r *recordingReviews) TokenReview(context.Context, string, *authenticationv1.TokenReview) error {
	return nil
}

func (r *recordingReviews) SubjectAccessReview(_ context.Context, _ string, review *authorizationv1.SubjectAccessReview) error {
	r.last = review
	return nil
}

// A caller is reviewed as itself: the warrant kcp attaches to a call an
// export's virtual workspace forwards is not handed on, and the rest of who
// the caller is, is.
func TestAllowedReviewsTheCallerWithoutItsWarrant(t *testing.T) {
	reviews := &recordingReviews{}
	who := &user.DefaultInfo{Name: "system:serviceaccount:default:railgrid-addon-server", Groups: []string{"system:authenticated"}, Extra: map[string][]string{
		"authorization.kcp.io/warrant":              {`{"user":"system:serviceaccount:default:rest","groups":["system:kcp:admin"]}`},
		"authentication.kubernetes.io/cluster-name": {"addoncluster"},
	}}
	if _, err := NewReviewer(reviews).Allowed(context.Background(), "team", who, authorizationv1.ResourceAttributes{Verb: "get", Resource: "things"}); err != nil {
		t.Fatal(err)
	}
	extra := reviews.last.Spec.Extra
	if _, ok := extra[WarrantExtra]; ok || len(extra["authentication.kubernetes.io/cluster-name"]) != 1 || reviews.last.Spec.User != who.Name {
		t.Fatalf("the review is of %s with %v", reviews.last.Spec.User, extra)
	}
}

type funcReviews struct {
	sar func(context.Context, string, *authorizationv1.SubjectAccessReview) error
}

func (f funcReviews) TokenReview(context.Context, string, *authenticationv1.TokenReview) error {
	return nil
}

func (f funcReviews) SubjectAccessReview(ctx context.Context, cluster string, review *authorizationv1.SubjectAccessReview) error {
	return f.sar(ctx, cluster, review)
}

func TestAllowedCoalescesConcurrentIdenticalRequests(t *testing.T) {
	var calls atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	reviews := funcReviews{sar: func(_ context.Context, _ string, review *authorizationv1.SubjectAccessReview) error {
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		review.Status.Allowed = true
		return nil
	}}

	r := NewReviewer(reviews)
	who := &user.DefaultInfo{Name: "alice"}
	attrs := authorizationv1.ResourceAttributes{Group: "worksuite.railgrid.ai", Resource: "documents", Name: "doc-1", Subresource: "read", Verb: "create"}

	const waiters = 8
	var wg sync.WaitGroup
	wg.Add(waiters)
	errs := make(chan error, waiters)
	allowedCh := make(chan bool, waiters)
	for range waiters {
		go func() {
			defer wg.Done()
			ok, err := r.Allowed(context.Background(), "team", who, attrs)
			errs <- err
			allowedCh <- ok
		}()
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SAR call to start")
	}
	// Give sibling goroutines time to join the in-flight entry before releasing.
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	close(allowedCh)

	if got := calls.Load(); got != 1 {
		t.Fatalf("expected 1 coalesced SAR call, got %d", got)
	}
	for err := range errs {
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	for ok := range allowedCh {
		if !ok {
			t.Fatal("expected all coalesced waiters to receive allowed=true")
		}
	}
}

func TestAllowedCallerCancelDoesNotCancelSharedWaiters(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	reviews := funcReviews{sar: func(ctx context.Context, _ string, review *authorizationv1.SubjectAccessReview) error {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
			review.Status.Allowed = true
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}

	r := NewReviewer(reviews)
	who := &user.DefaultInfo{Name: "alice"}
	attrs := authorizationv1.ResourceAttributes{Resource: "documents", Name: "doc-1", Verb: "get"}

	ctx1, cancel1 := context.WithCancel(context.Background())
	err1Ch := make(chan error, 1)
	go func() {
		_, err := r.Allowed(ctx1, "team", who, attrs)
		err1Ch <- err
	}()

	<-started
	res2Ch := make(chan struct {
		ok  bool
		err error
	}, 1)
	go func() {
		ok, err := r.Allowed(context.Background(), "team", who, attrs)
		res2Ch <- struct {
			ok  bool
			err error
		}{ok: ok, err: err}
	}()
	time.Sleep(15 * time.Millisecond)
	cancel1()

	if err := <-err1Ch; err != context.Canceled {
		t.Fatalf("expected cancelled caller error context.Canceled, got %v", err)
	}
	close(release)
	res2 := <-res2Ch
	if res2.err != nil || !res2.ok {
		t.Fatalf("expected sibling waiter to succeed, got allowed=%v err=%v", res2.ok, res2.err)
	}
}

func TestAllowedRemembersGrantsOnlyReasksDenials(t *testing.T) {
	var calls atomic.Int32
	allow := false
	reviews := funcReviews{sar: func(_ context.Context, _ string, review *authorizationv1.SubjectAccessReview) error {
		calls.Add(1)
		review.Status.Allowed = allow
		return nil
	}}

	r := NewReviewer(reviews).RemembersGrantsOnly()
	who := &user.DefaultInfo{Name: "bob"}
	attrs := authorizationv1.ResourceAttributes{Resource: "documents", Name: "doc-2", Verb: "get"}

	ok, err := r.Allowed(context.Background(), "team", who, attrs)
	if err != nil || ok {
		t.Fatalf("first call = (%v, %v); want (false, nil)", ok, err)
	}
	allow = true
	ok, err = r.Allowed(context.Background(), "team", who, attrs)
	if err != nil || !ok {
		t.Fatalf("second call = (%v, %v); want (true, nil)", ok, err)
	}
	ok, err = r.Allowed(context.Background(), "team", who, attrs)
	if err != nil || !ok {
		t.Fatalf("third call = (%v, %v); want (true, nil)", ok, err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected 2 SAR calls (denial re-asked, grant cached), got %d", got)
	}
}

func TestWorkspacesAuthorizeConcurrentVerbChecks(t *testing.T) {
	var calls atomic.Int32
	bothArrived := make(chan struct{})
	reviews := funcReviews{sar: func(_ context.Context, _ string, review *authorizationv1.SubjectAccessReview) error {
		if calls.Add(1) == 2 {
			close(bothArrived)
		}
		select {
		case <-bothArrived:
		case <-time.After(2 * time.Second):
			t.Error("expected both Authorize SAR checks to execute concurrently")
		}
		attrs := review.Spec.ResourceAttributes
		// Allow subresource verb, deny parent get.
		review.Status.Allowed = attrs.Subresource == "read"
		return nil
	}}
	w := &workspaces{group: "worksuite.railgrid.ai", reviewer: NewReviewer(reviews)}
	ctx := genericapirequest.WithCluster(context.Background(), genericapirequest.Cluster{Name: logicalcluster.Name("team")})
	attrs := authorizer.AttributesRecord{
		User:            &user.DefaultInfo{Name: "alice"},
		Verb:            "create",
		APIGroup:        "worksuite.railgrid.ai",
		APIVersion:      "v1alpha1",
		Resource:        "documents",
		Name:            "doc-1",
		Subresource:     "read",
		ResourceRequest: true,
	}
	dec, reason, err := w.Authorize(ctx, attrs)
	if err != nil || dec != authorizer.DecisionDeny {
		t.Fatalf("Authorize = (%v, %q, %v); want Deny", dec, reason, err)
	}
	if reason != "alice cannot get documents doc-1" {
		t.Fatalf("unexpected deny reason: %q", reason)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected 2 SAR calls, got %d", got)
	}

	// Now allow both.
	reviewsAll := funcReviews{sar: func(_ context.Context, _ string, review *authorizationv1.SubjectAccessReview) error {
		review.Status.Allowed = true
		return nil
	}}
	wAllow := &workspaces{group: "worksuite.railgrid.ai", reviewer: NewReviewer(reviewsAll)}
	dec, _, err = wAllow.Authorize(ctx, attrs)
	if err != nil || dec != authorizer.DecisionAllow {
		t.Fatalf("Authorize allow = (%v, %v); want Allow", dec, err)
	}
}
