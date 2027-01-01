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

package code

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
	"github.com/railgrid/railgrid/pkg/addons/sdk/verbcall"
)

const testConsumerCRD = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.consumer.example.dev
spec:
  group: consumer.example.dev
  names: {kind: Widget, listKind: WidgetList, plural: widgets, singular: widget}
  scope: Cluster
  versions:
  - name: v1alpha1
    served: true
    storage: true
    schema:
      openAPIV3Schema: {type: object}
`

func TestUseHelpersValidateWithAddon(t *testing.T) {
	cases := []struct {
		name string
		use  addon.Use
	}{
		{"repositories-read", UseRepositoriesRead()},
		{"clone-tokens", UseCloneTokens()},
		{"pull-requests", UsePullRequests()},
		{"reviews", UseReviews()},
		{"snapshot-publish", UseSnapshotPublish()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.use.Addon != Addon || tc.use.Group != Group {
				t.Fatalf("unexpected coordinates: %+v", tc.use)
			}
			read := map[string]bool{}
			for _, res := range tc.use.Resources {
				if !strings.Contains(res.Resource, "/") && slices.Contains(res.Verbs, "get") {
					read[res.Resource] = true
				}
			}
			for _, res := range tc.use.Resources {
				if kind, _, ok := strings.Cut(res.Resource, "/"); ok && !read[kind] {
					t.Errorf("verb %s missing get on %s", res.Resource, kind)
				}
			}
			a := addon.Addon{
				Name:    "test-consumer",
				Group:   "consumer.example.dev",
				Version: "v1alpha1",
				CRDs:    fstest.MapFS{"consumer.example.dev_widgets.yaml": {Data: []byte(testConsumerCRD)}},
				Uses:    []addon.Use{tc.use},
			}
			if _, err := a.Generate(); err != nil {
				t.Fatalf("addon.Generate() rejected %s: %v", tc.name, err)
			}
		})
	}
}

func TestResourceReadersAndResolveTarget(t *testing.T) {
	scheme := runtime.NewScheme()
	now := "2026-12-31T20:00:00Z"
	repo := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "code.railgrid.ai/v1alpha1",
			"kind":       "Repository",
			"metadata": map[string]any{
				"name": "app-repo",
				"uid":  "repo-uid-1",
			},
			"spec": map[string]any{
				"connectionRef":  "gh-conn",
				"name":           "widget",
				"visibility":     "private",
				"description":    "Widget service",
				"autoInit":       true,
				"deletionPolicy": "Retain",
			},
			"status": map[string]any{
				"observedGeneration": int64(3),
				"repoID":             "42",
				"htmlURL":            "https://github.com/acme/widget",
				"cloneURL":           "https://github.com/acme/widget.git",
				"sshURL":             "git@github.com:acme/widget.git",
				"conditions": []any{
					map[string]any{"type": "Ready", "status": "True", "reason": "Ready", "message": "Synced"},
				},
			},
		},
	}
	conn := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "code.railgrid.ai/v1alpha1",
			"kind":       "Connection",
			"metadata": map[string]any{
				"name": "gh-conn",
				"uid":  "conn-uid-1",
			},
			"spec": map[string]any{
				"provider": "github",
				"type":     "github-app",
				"owner":    "acme",
				"baseURL":  "https://api.github.com",
				"secretRef": map[string]any{
					"name":      "gh-secret",
					"namespace": "default",
				},
			},
			"status": map[string]any{
				"observedGeneration":  int64(2),
				"login":               "acme-bot",
				"scopes":              []any{"repo"},
				"credentialExpiresAt": now,
				"conditions": []any{
					map[string]any{"type": "Validated", "status": "True", "reason": "Ready", "message": "Valid"},
				},
			},
		},
	}
	baseCurrent := true
	pr := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "code.railgrid.ai/v1alpha1",
			"kind":       "PullRequest",
			"metadata": map[string]any{
				"name": "pr-1",
				"uid":  "pr-uid-1",
			},
			"spec": map[string]any{
				"repositoryRef": "app-repo",
				"branch":        "feat/sdk",
				"base":          "main",
				"title":         "Add SDK",
				"body":          "Details",
				"draft":         true,
			},
			"status": map[string]any{
				"observedGeneration": int64(5),
				"phase":              "Open",
				"number":             int64(17),
				"url":                "https://github.com/acme/widget/pull/17",
				"head":               strings.Repeat("a", 40),
				"state":              "open",
				"merged":             false,
				"baseHead":           strings.Repeat("b", 40),
				"baseCurrent":        baseCurrent,
				"mergeableState":     "clean",
				"conditions": []any{
					map[string]any{"type": "HeadApplied", "status": "True"},
					map[string]any{"type": "Ready", "status": "True", "reason": "Ready", "message": "In sync"},
				},
			},
		},
	}

	dyn := dynamicfake.NewSimpleDynamicClient(scheme, repo, conn, pr)
	client, err := NewWithDynamic(&rest.Config{Host: "http://example.invalid"}, dyn)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	gotRepo, err := client.GetRepository(ctx, "app-repo")
	if err != nil {
		t.Fatal(err)
	}
	if !gotRepo.Ready || gotRepo.RepoID != "42" || gotRepo.Reason != "Ready" || gotRepo.AutoInit != true {
		t.Fatalf("unexpected repo: %+v", gotRepo)
	}
	repos, err := client.ListRepositories(ctx, metav1.ListOptions{})
	if err != nil || len(repos) != 1 {
		t.Fatalf("ListRepositories = %d, %v", len(repos), err)
	}

	gotConn, err := client.GetConnection(ctx, "gh-conn")
	if err != nil {
		t.Fatal(err)
	}
	if !gotConn.Validated || !gotConn.Ready || gotConn.Login != "acme-bot" || gotConn.CredentialExpiresAt == nil {
		t.Fatalf("unexpected conn: %+v", gotConn)
	}
	conns, err := client.ListConnections(ctx, metav1.ListOptions{})
	if err != nil || len(conns) != 1 {
		t.Fatalf("ListConnections = %d, %v", len(conns), err)
	}

	gotPR, err := client.GetPullRequest(ctx, "pr-1")
	if err != nil {
		t.Fatal(err)
	}
	if !gotPR.Ready || !gotPR.HeadApplied || gotPR.Number != 17 || gotPR.Draft || gotPR.BaseCurrent == nil || !*gotPR.BaseCurrent {
		t.Fatalf("unexpected pr (expected Draft=false from observed status): %+v", gotPR)
	}
	prs, err := client.ListPullRequests(ctx, metav1.ListOptions{})
	if err != nil || len(prs) != 1 {
		t.Fatalf("ListPullRequests = %d, %v", len(prs), err)
	}

	// Adopted draft PR: spec.draft=false, status.draft=true -> Draft=true.
	adoptedDraft := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "code.railgrid.ai/v1alpha1",
			"kind":       "PullRequest",
			"metadata":   map[string]any{"name": "pr-adopted-draft", "uid": "pr-uid-2"},
			"spec":       map[string]any{"repositoryRef": "app-repo", "draft": false},
			"status":     map[string]any{"phase": "Open", "number": int64(18), "draft": true},
		},
	}
	if _, err := dyn.Resource(PullRequests).Create(ctx, adoptedDraft, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	gotAdopted, err := client.GetPullRequest(ctx, "pr-adopted-draft")
	if err != nil || !gotAdopted.Draft {
		t.Fatalf("expected adopted draft PR Draft=true, got %+v err=%v", gotAdopted, err)
	}

	// Unobserved PR falls back to spec.draft.
	pendingDraft := &unstructured.Unstructured{
		Object: map[string]any{
			"apiVersion": "code.railgrid.ai/v1alpha1",
			"kind":       "PullRequest",
			"metadata":   map[string]any{"name": "pr-pending-draft", "uid": "pr-uid-3"},
			"spec":       map[string]any{"repositoryRef": "app-repo", "draft": true},
			"status":     map[string]any{"phase": "Pending"},
		},
	}
	if _, err := dyn.Resource(PullRequests).Create(ctx, pendingDraft, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	gotPending, err := client.GetPullRequest(ctx, "pr-pending-draft")
	if err != nil || !gotPending.Draft {
		t.Fatalf("expected unobserved PR to fall back to spec.draft=true, got %+v err=%v", gotPending, err)
	}

	// Invalid object names are rejected.
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "a?x=1", "a\nb"} {
		if _, err := client.GetRepository(ctx, bad); err == nil {
			t.Errorf("GetRepository accepted bad name %q", bad)
		}
		if _, err := client.GetConnection(ctx, bad); err == nil {
			t.Errorf("GetConnection accepted bad name %q", bad)
		}
		if _, err := client.GetPullRequest(ctx, bad); err == nil {
			t.Errorf("GetPullRequest accepted bad name %q", bad)
		}
	}

	target, err := client.ResolveTarget(ctx, "app-repo")
	if err != nil {
		t.Fatal(err)
	}
	wantTarget := Target{
		Name:          "app-repo",
		UID:           "repo-uid-1",
		ConnectionUID: "conn-uid-1",
		Slug:          "acme/widget",
		DefaultBranch: "main",
	}
	if target != wantTarget {
		t.Fatalf("ResolveTarget = %+v, want %+v", target, wantTarget)
	}
}

func TestVerbsWireContract(t *testing.T) {
	target := Target{
		Name:          "app-repo",
		UID:           "repo-uid-1",
		ConnectionUID: "conn-uid-1",
		Slug:          "acme/widget",
		DefaultBranch: "main",
	}
	shaA := strings.Repeat("a", 40)
	shaB := strings.Repeat("b", 40)
	shaC := strings.Repeat("c", 40)
	bundleRef := strings.Repeat("d", 64)

	type reqRecord struct {
		method string
		path   string
		auth   string
		input  map[string]any
	}
	var got []reqRecord

	responses := map[string]string{
		"/apis/code.railgrid.ai/v1alpha1/repositories/app-repo/mint-clone-token":    `{"result":{"remoteURL":"https://github.com/acme/widget.git","username":"x-access-token","token":"ghs_secret","expiresAt":"2026-12-31T21:00:00Z","scoped":true}}`,
		"/apis/code.railgrid.ai/v1alpha1/repositories/app-repo/branch-head":         `{"result":{"head":"` + shaA + `"}}`,
		"/apis/code.railgrid.ai/v1alpha1/repositories/app-repo/pull-request":        `{"result":{"number":12,"url":"https://github.com/acme/widget/pull/12","repository":"acme/widget","headRepository":"acme/widget","head":"feat","base":"main","commit":"` + shaA + `","state":"open"}}`,
		"/apis/code.railgrid.ai/v1alpha1/repositories/app-repo/find-pull-request":   `{"result":null}`,
		"/apis/code.railgrid.ai/v1alpha1/repositories/app-repo/create-pull-request": `{"result":{"number":13,"url":"https://github.com/acme/widget/pull/13","repository":"acme/widget","headRepository":"acme/widget","head":"feat","base":"main","commit":"` + shaA + `","state":"open","draft":true}}`,
		"/apis/code.railgrid.ai/v1alpha1/repositories/app-repo/stage-snapshot":      `{"result":{"bundleRef":"` + bundleRef + `"}}`,
		"/apis/code.railgrid.ai/v1alpha1/repositories/app-repo/publish-snapshot":    `{"result":{"commit":"` + shaA + `","tree":"` + shaC + `"}}`,
		"/apis/code.railgrid.ai/v1alpha1/pullrequests/pr-1/submit-review":           `{"result":{"review":{"id":99,"login":"bot","actorType":"Bot","commit":"` + shaA + `","state":"COMMENTED","body":"Looks good","submittedAt":"2026-12-31T21:00:00Z"},"unanchored":[{"path":"a.go","line":10,"side":"RIGHT","body":"note"}]}}`,
		"/apis/code.railgrid.ai/v1alpha1/pullrequests/pr-1/upsert-comment":          `{"result":{"id":77,"url":"https://github.com/acme/widget/pull/12#issuecomment-77","body":"Updated","author":"bot","authorType":"Bot","updatedAt":"2026-12-31T21:00:00Z"}}`,
		"/apis/code.railgrid.ai/v1alpha1/pullrequests/pr-1/ready":                   `{"result":{"pullRequest":{"number":12,"url":"https://github.com/acme/widget/pull/12","repository":"acme/widget","headRepository":"acme/widget","head":"feat","base":"main","commit":"` + shaA + `","state":"open","draft":false},"expectedHead":"` + shaA + `","headMatched":true,"ready":true}}`,
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		var env struct {
			Input map[string]any `json:"input"`
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&env); err != nil {
			t.Errorf("path %s body not strict envelope: %v", r.URL.Path, err)
		}
		got = append(got, reqRecord{
			method: r.Method,
			path:   r.URL.Path,
			auth:   r.Header.Get("Authorization"),
			input:  env.Input,
		})
		resp, ok := responses[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(resp))
	}))
	t.Cleanup(server.Close)

	client, err := New(&rest.Config{Host: server.URL, BearerToken: "addon-tok"})
	if err != nil {
		t.Fatal(err)
	}
	if client.timeout != 200*time.Second {
		t.Fatalf("timeout = %v, want 200s", client.timeout)
	}
	ctx := context.Background()

	tok, err := client.MintCloneToken(ctx, target)
	if err != nil || !tok.Scoped || tok.Token != "ghs_secret" {
		t.Fatalf("MintCloneToken = %+v, %v", tok, err)
	}
	head, err := client.BranchHead(ctx, target, "main")
	if err != nil || head != shaA {
		t.Fatalf("BranchHead = %q, %v", head, err)
	}
	pr, err := client.GetRemotePullRequest(ctx, target, 12)
	if err != nil || pr.Number != 12 {
		t.Fatalf("GetRemotePullRequest = %+v, %v", pr, err)
	}
	found, err := client.FindPullRequest(ctx, target, PullRequestInput{Head: "feat", Base: "main", Commit: shaA, Title: "ignored"})
	if err != nil || found != nil {
		t.Fatalf("FindPullRequest = %+v, %v; want nil, nil", found, err)
	}
	created, err := client.CreatePullRequest(ctx, target, PullRequestInput{Head: "feat", Base: "main", Commit: shaA, Title: "My PR", Body: "Desc", Draft: true})
	if err != nil || created.Number != 13 || !created.Draft {
		t.Fatalf("CreatePullRequest = %+v, %v", created, err)
	}
	ref, err := client.StageSnapshot(ctx, target, Snapshot{BaseCommit: shaB, Commit: shaA, Tree: shaC, Bundle: []byte("bundle"), Message: "msg"})
	if err != nil || ref != bundleRef {
		t.Fatalf("StageSnapshot = %q, %v", ref, err)
	}
	pub, err := client.PublishSnapshot(ctx, target, bundleRef, "feat", shaB)
	if err != nil || pub.Commit != shaA || pub.Tree != shaC {
		t.Fatalf("PublishSnapshot = %+v, %v", pub, err)
	}
	rev, err := client.SubmitReview(ctx, "pr-1", ReviewInput{
		Number:         12,
		ExpectedHead:   shaA,
		IdempotencyKey: "rev-1",
		Body:           "Looks good",
		Comments:       []ReviewNote{{DiffAnchor: DiffAnchor{Path: "a.go", Line: 10, Side: "RIGHT"}, Body: "note"}},
	})
	if err != nil || rev.Review.ID != 99 || len(rev.Unanchored) != 1 {
		t.Fatalf("SubmitReview = %+v, %v", rev, err)
	}
	cmt, err := client.UpsertComment(ctx, "pr-1", CommentInput{Number: 12, CommentKey: "summary", Body: "Updated"})
	if err != nil || cmt.ID != 77 {
		t.Fatalf("UpsertComment = %+v, %v", cmt, err)
	}
	rdy, err := client.MarkPullRequestReady(ctx, "pr-1", ReadyInput{Number: 12, ExpectedHead: shaA})
	if err != nil || !rdy.Ready || !rdy.HeadMatched {
		t.Fatalf("MarkPullRequestReady = %+v, %v", rdy, err)
	}

	if len(got) != 10 {
		t.Fatalf("recorded %d requests, want 10", len(got))
	}
	for _, r := range got {
		if r.method != http.MethodPost {
			t.Errorf("%s method = %s, want POST", r.path, r.method)
		}
		if r.auth != "Bearer addon-tok" {
			t.Errorf("%s missing bearer auth", r.path)
		}
	}
	// find-pull-request must omit title/body/draft.
	if _, ok := got[3].input["title"]; ok {
		t.Errorf("find-pull-request unexpectedly sent title")
	}
	// publish-snapshot must omit snapshot.
	if _, ok := got[6].input["snapshot"]; ok {
		t.Errorf("publish-snapshot unexpectedly sent snapshot")
	}
	// upsert-comment must send commentKey.
	if got[8].input["commentKey"] != "summary" {
		t.Errorf("upsert-comment commentKey = %v, want summary", got[8].input["commentKey"])
	}
}

func TestErrorHandlingAndNoBodyLeak(t *testing.T) {
	const secret = "super-secret-token-value"
	target := Target{Name: "app-repo", UID: "u1", ConnectionUID: "c1", Slug: "acme/widget"}

	t.Run("structured error envelope", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":{"code":"identity_conflict","message":"mismatch","retryable":false}}`))
		}))
		t.Cleanup(srv.Close)

		c, _ := New(&rest.Config{Host: srv.URL})
		_, err := c.BranchHead(context.Background(), target, "main")
		var ve *verbcall.Error
		if !errors.As(err, &ve) || ve.Code != "identity_conflict" || ve.Status != http.StatusConflict || ve.Verb != VerbBranchHead {
			t.Fatalf("got err = %v", err)
		}
	})

	t.Run("non-envelope 403 does not leak body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("denied " + secret))
		}))
		t.Cleanup(srv.Close)

		c, _ := New(&rest.Config{Host: srv.URL})
		_, err := c.MintCloneToken(context.Background(), target)
		if err == nil || strings.Contains(err.Error(), secret) {
			t.Fatalf("err leaked secret or was nil: %v", err)
		}
		var ve *verbcall.Error
		if !errors.As(err, &ve) || ve.Code != "forbidden" || ve.Status != http.StatusForbidden {
			t.Fatalf("expected forbidden verbcall.Error, got %v", err)
		}
	})

	t.Run("json Status 403 maps to forbidden without leaking body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"denied ` + secret + `","reason":"Forbidden","code":403}`))
		}))
		t.Cleanup(srv.Close)

		c, _ := New(&rest.Config{Host: srv.URL})
		_, err := c.MintCloneToken(context.Background(), target)
		if err == nil || strings.Contains(err.Error(), secret) {
			t.Fatalf("err leaked secret or was nil: %v", err)
		}
		var ve *verbcall.Error
		if !errors.As(err, &ve) || ve.Code != "forbidden" || ve.Status != http.StatusForbidden {
			t.Fatalf("expected forbidden verbcall.Error, got %v", err)
		}
	})

	t.Run("non-envelope 500 does not leak body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("boom " + secret))
		}))
		t.Cleanup(srv.Close)

		c, _ := New(&rest.Config{Host: srv.URL})
		_, err := c.BranchHead(context.Background(), target, "main")
		if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), "HTTP 500") {
			t.Fatalf("unexpected err: %v", err)
		}
	})

	t.Run("oversized response rejected", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(bytes.Repeat([]byte("x"), verbcall.MaxResponseBytes+10))
		}))
		t.Cleanup(srv.Close)

		c, _ := New(&rest.Config{Host: srv.URL})
		_, err := c.BranchHead(context.Background(), target, "main")
		if err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("expected exceeds error, got %v", err)
		}
	})

	t.Run("nil config rejected", func(t *testing.T) {
		if _, err := New(nil); err == nil {
			t.Fatal("expected error for nil config")
		}
		if _, err := NewWithDynamic(nil, dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())); err == nil {
			t.Fatal("expected error for nil config in NewWithDynamic")
		}
		if _, err := NewWithDynamic(&rest.Config{Host: "http://example.invalid"}, nil); err == nil {
			t.Fatal("expected error for nil dynamic client in NewWithDynamic")
		}
		var nilClient *Client
		if _, err := nilClient.GetRepository(context.Background(), "r"); err == nil {
			t.Fatal("expected error for nil client dynamic")
		}
		if _, err := nilClient.BranchHead(context.Background(), target, "main"); err == nil {
			t.Fatal("expected error for nil client rest config")
		}
	})
}
