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

package actions

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	kuser "k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"k8s.io/client-go/rest"

	api "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/snapshotstore"
	sdkcode "github.com/railgrid/railgrid/pkg/addons/sdk/code"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

type contractCodeBackend struct {
	backend.GitBackend
	backend.Collaboration
	backend.ReviewOperations
	backend.SnapshotPublisher
}

func (*contractCodeBackend) Name() string { return "github" }

func (*contractCodeBackend) BranchHead(context.Context, *api.Connection, backend.Credential, *api.Repository, string) (string, error) {
	return "1111111111111111111111111111111111111111", nil
}

func (*contractCodeBackend) ReadPullRequest(context.Context, *api.Connection, backend.Credential, *api.Repository, int) (*backend.PullRequest, error) {
	return &backend.PullRequest{
		Number:         7,
		URL:            "https://github.com/example/product/pull/7",
		Repository:     "example/product",
		HeadRepository: "example/product",
		Head:           "feature",
		Base:           "main",
		Commit:         "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		State:          "open",
	}, nil
}

func (*contractCodeBackend) FindPullRequest(_ context.Context, _ *api.Connection, _ backend.Credential, _ *api.Repository, in backend.PullRequestInput) (*backend.PullRequest, error) {
	if in.Head == "missing" {
		return nil, nil
	}
	return &backend.PullRequest{
		Number:         7,
		URL:            "https://github.com/example/product/pull/7",
		Repository:     "example/product",
		HeadRepository: "example/product",
		Head:           in.Head,
		Base:           in.Base,
		Commit:         in.Commit,
		State:          "open",
	}, nil
}

func (*contractCodeBackend) CreatePullRequest(_ context.Context, _ *api.Connection, _ backend.Credential, _ *api.Repository, in backend.PullRequestInput) (*backend.PullRequest, error) {
	return &backend.PullRequest{
		Number:         9,
		URL:            "https://github.com/example/product/pull/9",
		Repository:     "example/product",
		HeadRepository: "example/product",
		Head:           in.Head,
		Base:           in.Base,
		Commit:         in.Commit,
		State:          "open",
		Draft:          in.Draft,
	}, nil
}

func (*contractCodeBackend) PublishSnapshot(context.Context, *api.Connection, backend.Credential, *api.Repository, backend.Snapshot, string, string) error {
	return nil
}

func (*contractCodeBackend) MarkPullRequestReady(_ context.Context, _ *api.Connection, _ backend.Credential, _ *api.Repository, in backend.ReadyInput) (*backend.ReadyResult, error) {
	return &backend.ReadyResult{
		PullRequest: &backend.PullRequest{
			Number:         in.Number,
			URL:            "https://github.com/example/product/pull/7",
			Repository:     "example/product",
			HeadRepository: "example/product",
			Head:           "feature",
			Base:           "main",
			Commit:         in.ExpectedHead,
			State:          "open",
			Draft:          false,
		},
		ExpectedHead: in.ExpectedHead,
		HeadMatched:  true,
		Ready:        true,
	}, nil
}

func TestSDKCodeWireContract(t *testing.T) {
	kinds := make(map[schema.GroupVersionResource]string, len(testListKinds)+1)
	for gvr, kind := range testListKinds {
		kinds[gvr] = kind
	}
	kinds[pullRequests] = "PullRequestList"

	callers := newWorkspacesWithKinds(
		kinds,
		actionObject(t, reviewActionPullRequest()),
		actionObject(t, testRepository()),
		actionObject(t, testConnection()),
		testSecret(),
	)
	registry := backend.NewRegistry()
	if err := registry.Register(&contractCodeBackend{}); err != nil {
		t.Fatal(err)
	}
	actionServer := New(callers, registry)
	actionServer.OperationWait = 5 * time.Second
	store, err := snapshotstore.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	actionServer.Snapshots = store

	// Simulate the PullRequest controller settling review and comment requests.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reviewReq := api.PullRequestReviewRequest{
		Key:          "rev-contract-1",
		ExpectedHead: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Body:         "looks good",
	}
	reviewFP := backend.ReviewFingerprint(backend.ReviewInputFor(reviewActionPullRequest(), &reviewReq))
	commentReq := api.PullRequestManagedComment{
		Key:  "summary",
		Body: "updated summary",
	}
	commentFP := backend.CommentFingerprint(backend.CommentInputFor(reviewActionPullRequest(), &commentReq))
	go func() {
		var settledReview, settledComment bool
		for ctx.Err() == nil && (!settledReview || !settledComment) {
			object, err := callers.client.Resource(pullRequests).Get(ctx, "pr", metav1.GetOptions{})
			if err == nil {
				dirty := false
				if !settledReview {
					if reqs, _, _ := unstructured.NestedSlice(object.Object, "spec", "reviewRequests"); len(reqs) == 1 {
						_ = unstructured.SetNestedSlice(object.Object, []any{map[string]any{
							"key":                reviewReq.Key,
							"expectedHead":       reviewReq.ExpectedHead,
							"payloadFingerprint": reviewFP,
							"phase":              api.OperationComplete,
							"reviewID":           int64(12),
						}}, "status", "reviewOperations")
						dirty = true
						settledReview = true
					}
				}
				if !settledComment {
					if comments, _, _ := unstructured.NestedSlice(object.Object, "spec", "managedComments"); len(comments) == 1 {
						_ = unstructured.SetNestedSlice(object.Object, []any{map[string]any{
							"key":                commentReq.Key,
							"payloadFingerprint": commentFP,
							"phase":              api.OperationComplete,
							"commentID":          int64(101),
							"url":                "https://example.test/c/101",
						}}, "status", "commentOperations")
						dirty = true
						settledComment = true
					}
				}
				if dirty {
					if _, err := callers.client.Resource(pullRequests).UpdateStatus(ctx, object, metav1.UpdateOptions{}); err != nil {
						settledReview, settledComment = false, false
					}
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := genericapirequest.WithUser(r.Context(), &kuser.DefaultInfo{Name: testUser, Groups: []string{kuser.AllAuthenticated}})
		if req, ok := parseKubePath("/clusters/" + testCluster + r.URL.Path); ok {
			req.KubeVerb = "create"
			ctx = virtualworkspace.WithRequest(ctx, req)
		}
		actionServer.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)

	client, err := sdkcode.NewWithDynamic(&rest.Config{Host: srv.URL}, callers.client)
	if err != nil {
		t.Fatalf("NewWithDynamic failed: %v", err)
	}

	target, err := client.ResolveTarget(ctx, "product")
	if err != nil {
		t.Fatalf("ResolveTarget failed: %v", err)
	}
	tok, err := client.MintCloneToken(ctx, target)
	if err != nil || tok.Token != "provider-secret" || tok.Username != "x-access-token" {
		t.Fatalf("MintCloneToken = %+v, err=%v", tok, err)
	}
	head, err := client.BranchHead(ctx, target, "main")
	if err != nil || head != "1111111111111111111111111111111111111111" {
		t.Fatalf("BranchHead = %q, err=%v", head, err)
	}
	pr, err := client.GetRemotePullRequest(ctx, target, 7)
	if err != nil || pr.Number != 7 || pr.Head != "feature" {
		t.Fatalf("GetRemotePullRequest = %+v, err=%v", pr, err)
	}
	missing, err := client.FindPullRequest(ctx, target, sdkcode.PullRequestInput{
		Head: "missing", Base: "main", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	if err != nil || missing != nil {
		t.Fatalf("FindPullRequest(missing) = %+v, err=%v; want nil, nil", missing, err)
	}
	found, err := client.FindPullRequest(ctx, target, sdkcode.PullRequestInput{
		Head: "feature", Base: "main", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	if err != nil || found == nil || found.Number != 7 {
		t.Fatalf("FindPullRequest(feature) = %+v, err=%v", found, err)
	}
	createdPR, err := client.CreatePullRequest(ctx, target, sdkcode.PullRequestInput{
		Head: "feature", Base: "main", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Title: "Contract PR", Body: "body", Draft: true,
	})
	if err != nil || createdPR.Number != 9 || !createdPR.Draft {
		t.Fatalf("CreatePullRequest = %+v, err=%v", createdPR, err)
	}
	bundleRef, err := client.StageSnapshot(ctx, target, sdkcode.Snapshot{
		BaseCommit: "1111111111111111111111111111111111111111",
		Commit:     "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Tree:       "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		Bundle:     []byte("contract-bundle"),
		Message:    "Implementation snapshot",
	})
	if err != nil || bundleRef == "" {
		t.Fatalf("StageSnapshot = %q, err=%v", bundleRef, err)
	}
	pub, err := client.PublishSnapshot(ctx, target, bundleRef, "feature", "1111111111111111111111111111111111111111")
	if err != nil || pub.Commit != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" || pub.Tree != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" {
		t.Fatalf("PublishSnapshot = %+v, err=%v", pub, err)
	}
	rev, err := client.SubmitReview(ctx, "pr", sdkcode.ReviewInput{
		Number:         7,
		ExpectedHead:   "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		IdempotencyKey: "rev-contract-1",
		Body:           "looks good",
	})
	if err != nil || rev.Review.ID != 12 {
		t.Fatalf("SubmitReview = %+v, err=%v", rev, err)
	}
	cmt, err := client.UpsertComment(ctx, "pr", sdkcode.CommentInput{
		Number:     7,
		CommentKey: "summary",
		Body:       "updated summary",
	})
	if err != nil || cmt.ID != 101 {
		t.Fatalf("UpsertComment = %+v, err=%v", cmt, err)
	}
	ready, err := client.MarkPullRequestReady(ctx, "pr", sdkcode.ReadyInput{
		Number:       7,
		ExpectedHead: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	if err != nil || !ready.Ready || !ready.HeadMatched || ready.PullRequest == nil || ready.PullRequest.Draft {
		t.Fatalf("MarkPullRequestReady = %+v, err=%v", ready, err)
	}
}
