// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy at http://www.apache.org/licenses/LICENSE-2.0

package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gh "github.com/google/go-github/v66/github"

	api "github.com/railgrid/railgrid/pkg/addons/code/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/code/backend"
)

func TestCollaborationPinsRepositoryAndHeadBeforeCreatingPR(t *testing.T) {
	for _, kind := range []string{"success", "replaced repository", "changed head", "lost response"} {
		t.Run(kind, func(t *testing.T) {
			posts := 0
			commit := strings.Repeat("a", 40)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				var output any
				switch r.URL.Path {
				case "/api/v3/repos/team/demo":
					id := 42
					if kind == "replaced repository" {
						id = 43
					}
					output = map[string]any{"id": id, "full_name": "team/demo"}
				case "/api/v3/repos/team/demo/git/ref/heads/feature":
					head := commit
					if kind == "changed head" {
						head = strings.Repeat("b", 40)
					}
					output = map[string]any{"ref": "refs/heads/feature", "object": map[string]any{"sha": head}}
				case "/api/v3/repos/team/demo/pulls":
					if r.Method != "POST" {
						t.Errorf("unexpected PR method %s", r.Method)
					}
					posts++
					var input map[string]any
					if json.NewDecoder(r.Body).Decode(&input) != nil || input["head"] != "feature" || input["base"] != "main" || input["title"] != "Public summary" || input["draft"] != true {
						t.Error("PR request lost pinned public inputs")
					}
					if kind == "lost response" {
						w.WriteHeader(502)
						return
					}
					output = collaborationPR(commit)
				default:
					t.Errorf("unexpected API route %s", r.URL.Path)
					w.WriteHeader(500)
					return
				}
				_ = json.NewEncoder(w).Encode(output)
			}))
			defer server.Close()
			conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
			repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
			result, err := New().CreatePullRequest(context.Background(), conn, backend.Credential{Token: "test-token"}, repo, backend.PullRequestInput{Head: "feature", Base: "main", Commit: commit, Title: "Public summary", Body: "Ready for review", Draft: true})
			switch kind {
			case "success":
				if err != nil || result == nil || result.Commit != commit || posts != 1 {
					t.Fatalf("PR=%#v posts=%d error=%v", result, posts, err)
				}
			case "lost response":
				if err == nil || posts != 1 {
					t.Fatalf("unconfirmed response retried or hidden: posts=%d error=%v", posts, err)
				}
			default:
				if !errors.Is(err, backend.ErrRepositoryIdentityConflict) || posts != 0 {
					t.Fatalf("identity conflict reached mutation: posts=%d error=%v", posts, err)
				}
			}
		})
	}
}

func TestSubmitReviewRecoveryRejectsMarkerFromAnotherActor(t *testing.T) {
	commit := strings.Repeat("a", 40)
	input := backend.ReviewInput{Number: 7, ExpectedHead: commit, IdempotencyKey: "consumer-key-1", Body: "Review summary", RecoverOnly: true, Scope: "pr-uid-a"}
	marker := "<!-- railgrid-review-key:" + scopeDigest(input.Scope) + ":" + input.IdempotencyKey + ":" + backend.ReviewFingerprint(input) + " -->"
	creates := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/repos/team/demo":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "full_name": "team/demo"})
		case "/api/v3/repos/team/demo/pulls/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "html_url": "https://github.com/team/demo/pull/7", "state": "open", "merged": false, "draft": true, "head": map[string]any{"ref": "feature", "sha": commit, "repo": map[string]any{"full_name": "team/demo"}}, "base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "team/demo"}}})
		case "/api/v3/repos/team/demo/pulls/7/reviews":
			if r.Method == http.MethodPost {
				creates++
				w.WriteHeader(http.StatusCreated)
				return
			}
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"id": 99, "commit_id": commit, "state": "COMMENTED", "body": marker, "user": map[string]any{"login": "someone-else", "type": "Bot"}}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
	repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
	_, err := New().SubmitReview(context.Background(), conn, backend.Credential{Token: "test-token", ActorLogin: "railgrid-helper[bot]", ActorType: "Bot"}, repo, input)
	if err == nil || creates != 0 {
		t.Fatalf("recovery trusted another actor or created a duplicate: creates=%d err=%v", creates, err)
	}
}

func TestBaseCurrentUsesCurrentBaseTipAndImmutableComparison(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		behind       int
		want         bool
	}{
		{"candidate contains current base", "ahead", 0, true},
		{"candidate behind current base", "behind", 2, false},
		{"candidate diverged", "diverged", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseTip, candidate := strings.Repeat("b", 40), strings.Repeat("a", 40)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v3/repos/team/demo":
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "full_name": "team/demo"})
				case "/api/v3/repos/team/demo/branches/main":
					_ = json.NewEncoder(w).Encode(map[string]any{"name": "main", "commit": map[string]any{"sha": baseTip}})
				case "/api/v3/repos/team/demo/compare/" + baseTip + "..." + candidate:
					_ = json.NewEncoder(w).Encode(map[string]any{"status": tc.status, "behind_by": tc.behind, "base_commit": map[string]any{"sha": baseTip}})
				default:
					t.Errorf("unexpected route %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
			repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
			pr := &backend.PullRequest{Base: "main", Commit: candidate}
			baseHead, current, observationErr, err := New().ObservePullRequestBase(context.Background(), conn, backend.Credential{Token: "test"}, repo, pr)
			if err != nil || observationErr != "" || current == nil || *current != tc.want || baseHead != baseTip {
				t.Fatalf("observation: base=%q current=%v error=%q callErr=%v", baseHead, current, observationErr, err)
			}
		})
	}
}

func TestBaseCurrentIncompleteComparisonIsUnavailableNotFalse(t *testing.T) {
	baseTip, candidate := strings.Repeat("b", 40), strings.Repeat("a", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/repos/team/demo":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "full_name": "team/demo"})
		case "/api/v3/repos/team/demo/branches/main":
			_ = json.NewEncoder(w).Encode(map[string]any{"name": "main", "commit": map[string]any{"sha": baseTip}})
		case "/api/v3/repos/team/demo/compare/" + baseTip + "..." + candidate:
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ahead", "base_commit": map[string]any{"sha": baseTip}})
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
	repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
	pr := &backend.PullRequest{Base: "main", Commit: candidate}
	base, current, observationErr, err := New().ObservePullRequestBase(context.Background(), conn, backend.Credential{Token: "test"}, repo, pr)
	if err != nil || base != baseTip || current != nil || observationErr == "" {
		t.Fatalf("incomplete comparison was asserted: base=%q current=%v observationErr=%q callErr=%v", base, current, observationErr, err)
	}
}

func collaborationPR(commit string) map[string]any {
	return map[string]any{"number": 1, "html_url": "https://github.com/team/demo/pull/1", "state": "closed", "merged": true, "merge_commit_sha": strings.Repeat("c", 40), "merged_at": "2026-09-13T12:00:00Z", "merged_by": map[string]any{"login": "human", "type": "User"}, "head": map[string]any{"ref": "feature", "sha": commit, "repo": map[string]any{"full_name": "team/demo"}}, "base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "team/demo"}}}
}
func TestFeedbackChecksExactCommitAndRechecksPRHead(t *testing.T) {
	for _, kind := range []string{"valid", "wrong check head", "PR changed"} {
		t.Run(kind, func(t *testing.T) {
			commit := strings.Repeat("a", 40)
			reads := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("feedback performed mutation")
				}
				var output any
				switch r.URL.Path {
				case "/api/v3/repos/team/demo":
					output = map[string]any{"id": 42, "full_name": "team/demo"}
				case "/api/v3/repos/team/demo/pulls/1":
					reads++
					head := commit
					if kind == "PR changed" && reads > 1 {
						head = strings.Repeat("b", 40)
					}
					output = collaborationPR(head)
					if kind == "PR closed" && reads > 1 {
						output.(map[string]any)["state"] = "closed"
					}
				case "/api/v3/repos/team/demo/commits/" + commit + "/check-runs":
					head := commit
					if kind == "wrong check head" {
						head = strings.Repeat("b", 40)
					}
					output = map[string]any{"total_count": 1, "check_runs": []any{map[string]any{"id": 11, "name": "test", "head_sha": head, "status": "completed", "conclusion": "success", "app": map[string]any{"id": 22}, "output": map[string]any{"summary": "passed", "annotations_count": 1}}}}
				case "/api/v3/repos/team/demo/commits/" + commit + "/status":
					output = map[string]any{"sha": commit, "total_count": 0, "statuses": []any{}}
				case "/api/v3/repos/team/demo/check-runs/11/annotations":
					output = []any{map[string]any{"path": "main.go", "start_line": 1, "end_line": 1, "annotation_level": "failure", "message": "annotation context"}}
					if kind == "missing annotation" {
						output = []any{}
					}
				case "/api/v3/repos/team/demo/pulls/1/reviews/33/comments":
					comment := map[string]any{"id": 44, "pull_request_review_id": 33, "commit_id": commit, "path": "main.go", "line": 2, "body": "inline context"}
					if kind == "wrong review comment" {
						comment["pull_request_review_id"] = 34
					}
					if kind == "oversized diagnostic" {
						comment["body"] = strings.Repeat("x", 16385)
					}
					output = []any{comment}
				case "/api/v3/repos/team/demo/pulls/1/reviews":
					output = []any{map[string]any{"id": 33, "user": map[string]any{"login": "reviewer", "type": "User"}, "commit_id": commit, "state": "APPROVED", "body": "Reviewed", "submitted_at": "2026-09-13T11:00:00Z"}}
				default:
					t.Errorf("unexpected feedback route %s", r.URL.Path)
					w.WriteHeader(500)
					return
				}
				_ = json.NewEncoder(w).Encode(output)
			}))
			defer server.Close()
			conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
			repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
			result, err := New().PullRequestFeedback(context.Background(), conn, backend.Credential{Token: "test-token"}, repo, 1, commit)
			if kind == "valid" {
				if err != nil || len(result.Checks) != 1 || result.Checks[0].AppID != 22 || len(result.Reviews) != 1 || result.Reviews[0].Commit != commit || reads != 2 || !strings.Contains(result.Checks[0].Output, "annotation context") || !strings.Contains(result.Reviews[0].Body, "inline context") {
					t.Fatalf("feedback=%#v reads=%d error=%v", result, reads, err)
				}
			} else if err == nil {
				t.Fatal("incomplete or changed feedback accepted")
			}
		})
	}
}

// A person's request for changes carries the reviewer's current repository
// permission, read once per login; other reviews and bots read nothing.
func TestFeedbackRecordsChangesRequestedReviewerPermission(t *testing.T) {
	commit := strings.Repeat("a", 40)
	lookups := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var output any
		switch r.URL.Path {
		case "/api/v3/repos/team/demo":
			output = map[string]any{"id": 42, "full_name": "team/demo"}
		case "/api/v3/repos/team/demo/pulls/1":
			output = collaborationPR(commit)
		case "/api/v3/repos/team/demo/commits/" + commit + "/check-runs":
			output = map[string]any{"total_count": 0, "check_runs": []any{}}
		case "/api/v3/repos/team/demo/commits/" + commit + "/status":
			output = map[string]any{"sha": commit, "total_count": 0, "statuses": []any{}}
		case "/api/v3/repos/team/demo/pulls/1/reviews":
			review := func(id int, login, kind, state string) map[string]any {
				return map[string]any{"id": id, "user": map[string]any{"login": login, "type": kind}, "commit_id": commit, "state": state, "body": "please change", "submitted_at": "2026-09-13T11:00:00Z"}
			}
			output = []any{review(1, "maintainer", "User", "CHANGES_REQUESTED"), review(2, "maintainer", "User", "CHANGES_REQUESTED"), review(3, "drive-by", "User", "CHANGES_REQUESTED"), review(4, "outsider", "User", "CHANGES_REQUESTED"), review(5, "ci-bot", "Bot", "CHANGES_REQUESTED"), review(6, "commenter", "User", "COMMENTED")}
		case "/api/v3/repos/team/demo/collaborators/maintainer/permission":
			lookups["maintainer"]++
			output = map[string]any{"permission": "write"}
		case "/api/v3/repos/team/demo/collaborators/drive-by/permission":
			lookups["drive-by"]++
			output = map[string]any{"permission": "read"}
		case "/api/v3/repos/team/demo/collaborators/outsider/permission":
			lookups["outsider"]++
			w.WriteHeader(404)
			return
		default:
			if strings.HasSuffix(r.URL.Path, "/comments") {
				output = []any{}
				break
			}
			t.Errorf("unexpected feedback route %s", r.URL.Path)
			w.WriteHeader(500)
			return
		}
		_ = json.NewEncoder(w).Encode(output)
	}))
	defer server.Close()
	conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
	repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
	result, err := New().PullRequestFeedback(context.Background(), conn, backend.Credential{Token: "test-token"}, repo, 1, commit)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]string{}
	for _, review := range result.Reviews {
		got[review.ID] = review.AuthorPermission
	}
	want := map[int64]string{1: "write", 2: "write", 3: "read", 4: "none", 5: "", 6: ""}
	for id, permission := range want {
		if got[id] != permission {
			t.Errorf("review %d permission = %q, want %q", id, got[id], permission)
		}
	}
	if lookups["maintainer"] != 1 || lookups["drive-by"] != 1 || lookups["outsider"] != 1 || len(lookups) != 3 {
		t.Fatalf("permission lookups = %v", lookups)
	}
}

func TestFeedbackMergesCommitStatusesAndRecordsInlineCommentCount(t *testing.T) {
	commit := strings.Repeat("a", 40)
	runCase := func(t *testing.T, statusSHA string) (*backend.Feedback, error) {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var output any
			switch r.URL.Path {
			case "/api/v3/repos/team/demo":
				output = map[string]any{"id": 42, "full_name": "team/demo"}
			case "/api/v3/repos/team/demo/pulls/1":
				output = collaborationPR(commit)
			case "/api/v3/repos/team/demo/commits/" + commit + "/check-runs":
				output = map[string]any{"total_count": 1, "check_runs": []any{
					map[string]any{"id": 100, "name": "faros review", "head_sha": commit, "status": "completed", "conclusion": "success", "app": map[string]any{"id": 22}, "output": map[string]any{"summary": "ok", "annotations_count": 0}},
				}}
			case "/api/v3/repos/team/demo/commits/" + commit + "/status":
				output = map[string]any{
					"sha":         statusSHA,
					"total_count": 4,
					"statuses": []any{
						map[string]any{"id": 100, "context": "pull-railgrid-v2-build", "state": "pending", "description": "Job triggered.", "target_url": "https://prow.example/build"},
						map[string]any{"id": 101, "context": "pull-railgrid-v2-lint", "state": "success", "description": "Job succeeded.", "target_url": "https://prow.example/lint"},
						map[string]any{"id": 102, "context": "pull-railgrid-v2-test", "state": "failure", "description": "Job failed.", "target_url": "https://prow.example/test"},
						map[string]any{"id": 103, "context": "pull-railgrid-v2-e2e", "state": "error", "description": "Job errored.", "target_url": "https://prow.example/e2e"},
					},
				}
			case "/api/v3/repos/team/demo/pulls/1/reviews":
				output = []any{
					map[string]any{"id": 1, "user": map[string]any{"login": "faros-pilot[bot]", "type": "Bot"}, "commit_id": commit, "state": "COMMENTED", "body": "All good", "submitted_at": "2026-09-13T11:00:00Z"},
					map[string]any{"id": 2, "user": map[string]any{"login": "faros-pilot[bot]", "type": "Bot"}, "commit_id": commit, "state": "COMMENTED", "body": "2 findings", "submitted_at": "2026-09-13T11:01:00Z"},
				}
			case "/api/v3/repos/team/demo/pulls/1/reviews/1/comments":
				output = []any{}
			case "/api/v3/repos/team/demo/pulls/1/reviews/2/comments":
				output = []any{
					map[string]any{"id": 10, "pull_request_review_id": 2, "commit_id": commit, "path": "a.go", "line": 1, "body": "one"},
					map[string]any{"id": 11, "pull_request_review_id": 2, "commit_id": commit, "path": "b.go", "line": 2, "body": "two"},
				}
			default:
				t.Errorf("unexpected route %s", r.URL.Path)
				w.WriteHeader(500)
				return
			}
			_ = json.NewEncoder(w).Encode(output)
		}))
		defer server.Close()
		conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
		repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
		return New().PullRequestFeedback(context.Background(), conn, backend.Credential{Token: "test-token"}, repo, 1, commit)
	}

	fb, err := runCase(t, commit)
	if err != nil {
		t.Fatalf("PullRequestFeedback: %v", err)
	}
	if len(fb.Checks) != 5 {
		t.Fatalf("checks count = %d, want 5: %+v", len(fb.Checks), fb.Checks)
	}
	byName := map[string]backend.Check{}
	for _, c := range fb.Checks {
		byName[c.Name] = c
	}
	if c := byName["pull-railgrid-v2-build"]; c.ID != -100 || c.Status != "in_progress" || c.Conclusion != "" || c.DetailsURL != "https://prow.example/build" || c.Output != "Job triggered." {
		t.Errorf("pending status = %+v", c)
	}
	if c := byName["pull-railgrid-v2-lint"]; c.ID != -101 || c.Status != "completed" || c.Conclusion != "success" {
		t.Errorf("success status = %+v", c)
	}
	if c := byName["pull-railgrid-v2-test"]; c.ID != -102 || c.Status != "completed" || c.Conclusion != "failure" {
		t.Errorf("failure status = %+v", c)
	}
	if c := byName["pull-railgrid-v2-e2e"]; c.ID != -103 || c.Status != "completed" || c.Conclusion != "failure" {
		t.Errorf("error status = %+v", c)
	}
	if len(fb.Reviews) != 2 {
		t.Fatalf("reviews count = %d, want 2", len(fb.Reviews))
	}
	if fb.Reviews[0].InlineComments == nil || *fb.Reviews[0].InlineComments != 0 {
		t.Errorf("review 1 InlineComments = %v, want 0", fb.Reviews[0].InlineComments)
	}
	if fb.Reviews[1].InlineComments == nil || *fb.Reviews[1].InlineComments != 2 {
		t.Errorf("review 2 InlineComments = %v, want 2", fb.Reviews[1].InlineComments)
	}

	if _, err := runCase(t, strings.Repeat("b", 40)); !errors.Is(err, backend.ErrRepositoryIdentityConflict) {
		t.Fatalf("mismatched status SHA error = %v, want ErrRepositoryIdentityConflict", err)
	}
	if _, err := runCase(t, ""); !errors.Is(err, backend.ErrRepositoryIdentityConflict) {
		t.Fatalf("empty status SHA error = %v, want ErrRepositoryIdentityConflict", err)
	}
}

func TestFeedbackCommitStatusEdgeCases(t *testing.T) {
	commit := strings.Repeat("c", 40)
	run := func(t *testing.T, statusHandler func(w http.ResponseWriter, r *http.Request)) (*backend.Feedback, error) {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v3/repos/team/demo":
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "full_name": "team/demo"})
			case "/api/v3/repos/team/demo/pulls/1":
				_ = json.NewEncoder(w).Encode(collaborationPR(commit))
			case "/api/v3/repos/team/demo/commits/" + commit + "/check-runs":
				_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "check_runs": []any{
					map[string]any{"id": 100, "name": "faros review", "head_sha": commit, "status": "completed", "conclusion": "success", "app": map[string]any{"id": 22}, "output": map[string]any{"summary": "ok", "annotations_count": 0}},
				}})
			case "/api/v3/repos/team/demo/commits/" + commit + "/status":
				statusHandler(w, r)
			case "/api/v3/repos/team/demo/pulls/1/reviews":
				_ = json.NewEncoder(w).Encode([]any{
					map[string]any{"id": 1, "user": map[string]any{"login": "faros-pilot[bot]", "type": "Bot"}, "commit_id": commit, "state": "COMMENTED", "body": "All good", "submitted_at": "2026-09-13T11:00:00Z"},
				})
			case "/api/v3/repos/team/demo/pulls/1/reviews/1/comments":
				_ = json.NewEncoder(w).Encode([]any{})
			default:
				t.Errorf("unexpected route %s", r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))
		defer server.Close()
		conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
		repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
		return New().PullRequestFeedback(context.Background(), conn, backend.Credential{Token: "test-token"}, repo, 1, commit)
	}

	t.Run("403 forbidden on page 1 is tolerated", func(t *testing.T) {
		fb, err := run(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Resource not accessible by integration"})
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(fb.Checks) != 1 || len(fb.Reviews) != 1 {
			t.Fatalf("got %d checks, %d reviews; want 1, 1", len(fb.Checks), len(fb.Reviews))
		}
	})

	t.Run("404 not found on page 1 is tolerated", func(t *testing.T) {
		fb, err := run(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Not Found"})
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(fb.Checks) != 1 || len(fb.Reviews) != 1 {
			t.Fatalf("got %d checks, %d reviews; want 1, 1", len(fb.Checks), len(fb.Reviews))
		}
	})

	t.Run("403 secondary rate limit is not swallowed", func(t *testing.T) {
		_, err := run(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"message":           "You have exceeded a secondary rate limit.",
				"documentation_url": "https://docs.github.com/rest/overview/rate-limits-for-the-rest-api#about-secondary-rate-limits",
			})
		})
		var limited *backend.RateLimitError
		if !errors.As(err, &limited) {
			t.Fatalf("error = %v, want *backend.RateLimitError", err)
		}
	})

	t.Run("paginated commit statuses across two pages", func(t *testing.T) {
		fb, err := run(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "2" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"sha":         commit,
					"total_count": 2,
					"statuses": []any{
						map[string]any{"id": 202, "context": "ci/page-2", "state": "success", "description": "ok"},
					},
				})
				return
			}
			w.Header().Set("Link", `<http://`+r.Host+r.URL.Path+`?page=2>; rel="next"`)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sha":         commit,
				"total_count": 2,
				"statuses": []any{
					map[string]any{"id": 201, "context": "ci/page-1", "state": "success", "description": "ok"},
				},
			})
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(fb.Checks) != 3 {
			t.Fatalf("checks count = %d, want 3: %+v", len(fb.Checks), fb.Checks)
		}
	})

	t.Run("changed total_count across pages fails", func(t *testing.T) {
		_, err := run(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "2" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"sha":         commit,
					"total_count": 3,
					"statuses": []any{
						map[string]any{"id": 202, "context": "ci/page-2", "state": "success", "description": "ok"},
					},
				})
				return
			}
			w.Header().Set("Link", `<http://`+r.Host+r.URL.Path+`?page=2>; rel="next"`)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sha":         commit,
				"total_count": 2,
				"statuses": []any{
					map[string]any{"id": 201, "context": "ci/page-1", "state": "success", "description": "ok"},
				},
			})
		})
		if err == nil || !strings.Contains(err.Error(), "commit status count changed") {
			t.Fatalf("error = %v, want commit status count changed", err)
		}
	})

	invalidCases := []struct {
		name     string
		statuses []any
		wantErr  string
	}{
		{
			name:     "unknown state",
			statuses: []any{map[string]any{"id": 1, "context": "ci/a", "state": "queued", "description": "ok"}},
			wantErr:  "invalid commit status state",
		},
		{
			name:     "empty context",
			statuses: []any{map[string]any{"id": 1, "context": "", "state": "success", "description": "ok"}},
			wantErr:  "invalid commit status identity",
		},
		{
			name: "duplicate context",
			statuses: []any{
				map[string]any{"id": 1, "context": "ci/dup", "state": "success", "description": "ok"},
				map[string]any{"id": 2, "context": "ci/dup", "state": "failure", "description": "fail"},
			},
			wantErr: "duplicate commit status identity",
		},
		{
			name:     "zero ID",
			statuses: []any{map[string]any{"id": 0, "context": "ci/a", "state": "success", "description": "ok"}},
			wantErr:  "invalid commit status identity",
		},
		{
			name:     "invalid control char description",
			statuses: []any{map[string]any{"id": 1, "context": "ci/a", "state": "success", "description": "bad\x1bdesc"}},
			wantErr:  "invalid or oversized diagnostic text",
		},
		{
			name:     "oversized description",
			statuses: []any{map[string]any{"id": 1, "context": "ci/a", "state": "success", "description": strings.Repeat("x", 16385)}},
			wantErr:  "invalid or oversized diagnostic text",
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := run(t, func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"sha":         commit,
					"total_count": len(tc.statuses),
					"statuses":    tc.statuses,
				})
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

// A 403 that is a secondary rate limit is retried, not recorded as "none";
// a plain 403 still means the credential cannot vouch for write access.
func TestRepositoryPermissionDoesNotTreatARateLimitAsNone(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/team/demo":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "full_name": "team/demo"})
		case "/api/v3/repos/team/demo/collaborators/limited/permission":
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "You have exceeded a secondary rate limit.", "documentation_url": "https://docs.github.com/rest/overview/rate-limits-for-the-rest-api#about-secondary-rate-limits"})
		case "/api/v3/repos/team/demo/collaborators/hidden/permission":
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "Must have push access to view collaborator permission."})
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
	repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
	permission, err := New().RepositoryPermission(context.Background(), conn, backend.Credential{Token: "test-token"}, repo, "limited")
	var limited *backend.RateLimitError
	if !errors.As(err, &limited) || permission != "" {
		t.Fatalf("rate-limited lookup = %q, %v; want a rate-limit error to retry", permission, err)
	}
	permission, err = New().RepositoryPermission(context.Background(), conn, backend.Credential{Token: "test-token"}, repo, "hidden")
	if err != nil || permission != "none" {
		t.Fatalf("forbidden lookup = %q, %v; want none", permission, err)
	}
}

func TestExistingOnlyRegistrationNeverCreatesOrDeletesRemote(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "GET" {
			t.Error("existing-only registration mutated remote")
		}
		w.WriteHeader(404)
	}))
	defer server.Close()
	conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
	repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}}
	repo.Annotations = map[string]string{"code.railgrid.ai/existing-only": "true"}
	implementation := New()
	cred := backend.Credential{Token: "test-token"}
	if _, err := implementation.EnsureRepository(context.Background(), conn, cred, repo); err == nil {
		t.Fatal("missing existing-only repository accepted")
	}
	if err := implementation.DeleteRepository(context.Background(), conn, cred, repo); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("existing-only registration made %d remote calls", calls)
	}
}

func TestDefaultRetainPolicyStillCreatesRepositoryButSkipsDelete(t *testing.T) {
	var created, deleted bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			w.WriteHeader(http.StatusNotFound)
		case http.MethodPost:
			created = true
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id": 99, "name": "demo", "html_url": "https://github.com/team/demo"}`))
		case http.MethodDelete:
			deleted = true
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer server.Close()
	conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
	repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}}
	implementation := New()
	cred := backend.Credential{Token: "test-token"}
	if res, err := implementation.EnsureRepository(context.Background(), conn, cred, repo); err != nil || res.RepoID != "99" {
		t.Fatalf("EnsureRepository = %+v, %v; want created repo 99", res, err)
	}
	if !created {
		t.Fatal("default Retain policy prevented creating a new repository on GitHub")
	}
	if err := implementation.DeleteRepository(context.Background(), conn, cred, repo); err != nil {
		t.Fatalf("DeleteRepository = %v", err)
	}
	if deleted {
		t.Fatal("default Retain policy deleted the remote repository on GitHub")
	}
}

func TestFindPullRequestFiltersHistoricalBranchUses(t *testing.T) {
	for _, scenario := range []string{"historical then current", "current then historical", "historical only", "ambiguous"} {
		t.Run(scenario, func(t *testing.T) {
			commit := strings.Repeat("a", 40)
			current := collaborationPR(commit)
			old := collaborationPR(strings.Repeat("b", 40))
			old["number"] = 2
			matches := []any{old, current}
			switch scenario {
			case "current then historical":
				matches = []any{current, old}
			case "historical only":
				matches = []any{old}
			case "ambiguous":
				matches = []any{current, current}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/pulls") {
					_ = json.NewEncoder(w).Encode(matches)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "full_name": "team/demo"})
			}))
			defer server.Close()
			conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
			repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
			result, err := New().FindPullRequest(context.Background(), conn, backend.Credential{Token: "test"}, repo, backend.PullRequestInput{Head: "feature", Base: "main", Commit: commit})
			if scenario == "ambiguous" {
				if err == nil {
					t.Fatal("ambiguous exact matches accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "historical only" {
				if result != nil {
					t.Fatal("historical PR adopted")
				}
				return
			}
			if result == nil || result.Commit != commit || result.Number != 1 {
				t.Fatalf("wrong match: %+v", result)
			}
		})
	}
}

func TestBranchListingPinsIdentityAndBoundsPages(t *testing.T) {
	for _, kind := range []string{"page", "replaced repository", "bad branch", "bad cursor", "invalid page"} {
		t.Run(kind, func(t *testing.T) {
			listings := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Fatal("branch discovery must be read only")
				}
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/api/v3/repos/team/demo" {
					id := 42
					if kind == "replaced repository" {
						id = 43
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "full_name": "team/demo"})
					return
				}
				if r.URL.Path != "/api/v3/repos/team/demo/branches" {
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(404)
					return
				}
				listings++
				if r.URL.Query().Get("page") != "2" || r.URL.Query().Get("per_page") != "50" {
					t.Error("pagination bounds lost")
				}
				next := "3"
				if kind == "bad cursor" {
					next = "2"
				}
				w.Header().Set("Link", "<http://example.test/repos/team/demo/branches?page="+next+">; rel=\"next\"")
				name := "release/v1"
				if kind == "bad branch" {
					name = "../invalid"
				}
				_ = json.NewEncoder(w).Encode([]map[string]string{{"name": "main"}, {"name": name}})
			}))
			defer server.Close()
			conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
			repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
			page := 2
			if kind == "invalid page" {
				page = -1
			}
			result, err := New().ListBranches(context.Background(), conn, backend.Credential{Token: "test-token"}, repo, page)
			if kind == "page" {
				if err != nil || result.NextPage != 3 || len(result.Branches) != 2 || result.Branches[1] != "release/v1" {
					t.Fatalf("result=%#v error=%v", result, err)
				}
			} else if err == nil {
				t.Fatal("invalid branch observation accepted")
			}
			if (kind == "replaced repository" || kind == "invalid page") && listings != 0 {
				t.Fatal("invalid identity or page reached branch listing")
			}
		})
	}
}

// GitHub reports a merge_commit_sha for an OPEN pull request (its trial-merge
// commit). It must not surface as merge proof: consumers treat a merge commit
// on an unmerged pull request as a malformed observation.
func TestOpenPullRequestCarriesNoMergeProof(t *testing.T) {
	open := &gh.PullRequest{Number: gh.Int(1), State: gh.String("open"), Merged: gh.Bool(false), MergeCommitSHA: gh.String(strings.Repeat("d", 40)), MergedBy: &gh.User{Login: gh.String("nobody")}}
	if got := pullResult(open); got.MergeCommit != "" || got.Merger != "" || got.Merged {
		t.Fatalf("open pull request observation = %+v, want no merge proof", got)
	}
	merged := &gh.PullRequest{Number: gh.Int(1), State: gh.String("closed"), Merged: gh.Bool(true), MergeCommitSHA: gh.String(strings.Repeat("c", 40)), MergedBy: &gh.User{Login: gh.String("human"), Type: gh.String("User")}}
	if got := pullResult(merged); got.MergeCommit != strings.Repeat("c", 40) || got.Merger != "human" {
		t.Fatalf("merged pull request observation = %+v, want merge proof", got)
	}
}

func TestOperationMarkerMustBeAppendedAfterCallerBody(t *testing.T) {
	prefix := "<!-- railgrid-review-key:scope:key:"
	marker := prefix + strings.Repeat("a", 64) + " -->"
	another := "<!-- railgrid-review-key:scope:another:" + strings.Repeat("b", 64) + " -->"
	if hasOperationMarker("user text\n"+marker+"\n\n"+another, prefix) {
		t.Fatal("a marker in the caller body matched the operation")
	}
	if !hasOperationMarker("user text\n\n"+marker, prefix) {
		t.Fatal("the appended operation marker did not match")
	}
}

func TestReviewWriteClassificationReleasesOnlyUnattemptedOrDefinitiveWrites(t *testing.T) {
	writeErr := errors.New("host request failed")
	for _, tc := range []struct {
		name           string
		writeAttempted bool
		wantRejected   bool
		wantPermanent  bool
	}{
		{name: "before write", writeAttempted: false, wantRejected: true},
		{name: "ambiguous attempted write", writeAttempted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyReviewWrite(writeErr, tc.writeAttempted)
			var rejected *backend.ReviewWriteRejected
			if errors.As(got, &rejected) != tc.wantRejected {
				t.Fatalf("classification = %T %v, rejected=%t", got, got, tc.wantRejected)
			}
			if rejected != nil && rejected.Permanent != tc.wantPermanent {
				t.Fatalf("permanent = %t, want %t", rejected.Permanent, tc.wantPermanent)
			}
		})
	}
}

func TestManagedCommentRecoveryEditsKnownIDAndFencesCreates(t *testing.T) {
	for _, mode := range []string{"known with removed marker", "known missing", "listing stale", "replacement marker", "replacement marker by another author", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			patches, creates := 0, 0
			input := backend.ManagedCommentInput{Number: 7, Scope: "pr-uid", Key: "key", Body: "updated", RecoverOnly: true}
			markerBody := "edited without marker"
			if mode == "replacement marker" || mode == "replacement marker by another author" {
				marker := "<!-- railgrid-managed-comment:" + scopeDigest(input.Scope) + ":" + input.Key + ":" + strings.Repeat("a", 64) + " -->"
				input.CommentID = 99
				markerBody = "updated\n\n" + marker
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				commentID := 99
				if mode == "replacement marker" || mode == "replacement marker by another author" {
					commentID = 100
				}
				login := "bot"
				if mode == "replacement marker by another author" {
					login = "someone-else"
				}
				comment := map[string]any{"id": commentID, "body": markerBody, "user": map[string]any{"login": login, "type": "User"}}
				switch {
				case r.URL.Path == "/api/v3/repos/team/demo":
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "full_name": "team/demo"})
				case r.URL.Path == "/api/v3/repos/team/demo/issues/7/comments" && r.Method == http.MethodGet:
					items := []any{}
					if mode == "known with removed marker" || mode == "replacement marker" || mode == "replacement marker by another author" {
						items = append(items, comment)
					}
					_ = json.NewEncoder(w).Encode(items)
				case r.URL.Path == "/api/v3/repos/team/demo/issues/comments/99" && r.Method == http.MethodGet:
					if mode == "listing stale" {
						_ = json.NewEncoder(w).Encode(comment)
					} else {
						w.WriteHeader(http.StatusNotFound)
					}
				case (r.URL.Path == "/api/v3/repos/team/demo/issues/comments/99" || r.URL.Path == "/api/v3/repos/team/demo/issues/comments/100") && r.Method == http.MethodPatch:
					patches++
					_ = json.NewEncoder(w).Encode(comment)
				case r.Method == http.MethodPost:
					creates++
					w.WriteHeader(http.StatusCreated)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
			repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
			if mode != "unknown" && mode != "replacement marker" && mode != "replacement marker by another author" {
				input.CommentID = 99
			}
			got, err := New().UpsertManagedComment(t.Context(), conn, backend.Credential{Token: "test-token", ActorLogin: "bot", ActorType: "Bot"}, repo, input)
			switch mode {
			case "known with removed marker":
				if err != nil || got == nil || got.ID != 99 || patches != 1 {
					t.Fatalf("recoverable edit = %+v, patches=%d, err=%v", got, patches, err)
				}
			case "known missing":
				if !errors.Is(err, backend.ErrManagedCommentMissing) {
					t.Fatalf("missing pinned comment = %v", err)
				}
			case "listing stale":
				if err != nil || got == nil || got.ID != 99 || patches != 1 {
					t.Fatalf("ID lookup did not recover stale listing = %+v, patches=%d, err=%v", got, patches, err)
				}
			case "replacement marker":
				if err != nil || got == nil || got.ID != 100 || patches != 1 {
					t.Fatalf("replacement marker was not adopted = %+v, patches=%d, err=%v", got, patches, err)
				}
			case "replacement marker by another author":
				if !errors.Is(err, backend.ErrManagedCommentMissing) || patches != 0 {
					t.Fatalf("foreign replacement marker was adopted or patched: patches=%d, err=%v", patches, err)
				}
			case "unknown":
				if err == nil || errors.Is(err, backend.ErrManagedCommentMissing) {
					t.Fatalf("uncertain create = %v", err)
				}
			}
			if creates != 0 {
				t.Fatalf("recovery issued %d creates", creates)
			}
		})
	}
}

func TestIssueCommentReadsTheCommentAndItsPullRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/team/demo":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "full_name": "team/demo"})
		case "/api/v3/repos/team/demo/issues/comments/77":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 77, "body": "/railgrid review", "html_url": "https://github.example/team/demo/pull/5#issuecomment-77", "issue_url": "https://github.example/api/v3/repos/team/demo/issues/5", "user": map[string]any{"login": "maintainer", "type": "User"}, "created_at": "2026-11-14T11:59:00Z"})
		case "/api/v3/repos/team/demo/issues/comments/78":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
	repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
	cred := backend.Credential{Token: "test-token"}
	comment, err := New().IssueComment(context.Background(), conn, cred, repo, 77)
	if err != nil || comment.IssueNumber != 5 || comment.Author != "maintainer" || comment.AuthorType != "User" || comment.Body != "/railgrid review" || comment.CreatedAt.IsZero() {
		t.Fatalf("comment = %+v, err %v", comment, err)
	}
	if _, err := New().IssueComment(context.Background(), conn, cred, repo, 78); !errors.Is(err, backend.ErrCommentNotFound) {
		t.Fatalf("missing comment err = %v", err)
	}
}

func TestContainsCommitReadsTheComparison(t *testing.T) {
	ancestor, ahead, diverged := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/team/demo":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "full_name": "team/demo"})
		case "/api/v3/repos/team/demo/compare/" + ancestor + "..." + ahead:
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ahead", "ahead_by": 1, "behind_by": 0, "base_commit": map[string]any{"sha": ancestor}})
		case "/api/v3/repos/team/demo/compare/" + ancestor + "..." + diverged:
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "diverged", "ahead_by": 1, "behind_by": 1, "base_commit": map[string]any{"sha": ancestor}})
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
	repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
	cred := backend.Credential{Token: "test-token"}
	if contains, err := New().ContainsCommit(context.Background(), conn, cred, repo, ancestor, ahead); err != nil || !contains {
		t.Fatalf("ahead = %v, %v", contains, err)
	}
	if contains, err := New().ContainsCommit(context.Background(), conn, cred, repo, ancestor, diverged); err != nil || contains {
		t.Fatalf("diverged = %v, %v", contains, err)
	}
	if _, err := New().ContainsCommit(context.Background(), conn, cred, repo, "main", ahead); err == nil {
		t.Fatal("a branch name was accepted as a commit")
	}
}

func TestPullRequestListingIsOpenOnlyPinnedAndCarriesForks(t *testing.T) {
	commit := strings.Repeat("a", 40)
	entry := func(number int, headRepo any, repo string) map[string]any {
		return map[string]any{"number": number, "title": "Fix it", "html_url": "https://github.com/team/demo/pull/1", "state": "open", "merge_commit_sha": strings.Repeat("c", 40), "user": map[string]any{"login": "alice", "type": "User"}, "head": map[string]any{"ref": "fix", "sha": commit, "repo": headRepo}, "base": map[string]any{"ref": "main", "sha": strings.Repeat("b", 40), "repo": map[string]any{"full_name": repo}}}
	}
	for _, kind := range []string{"page", "replaced repository", "another repository", "bad cursor", "invalid page", "invalid base"} {
		t.Run(kind, func(t *testing.T) {
			listings := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Fatal("pull request discovery must be read only")
				}
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/api/v3/repos/team/demo" {
					id := 42
					if kind == "replaced repository" {
						id = 43
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "full_name": "team/demo"})
					return
				}
				if r.URL.Path != "/api/v3/repos/team/demo/pulls" {
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(404)
					return
				}
				listings++
				q := r.URL.Query()
				if q.Get("state") != "open" || q.Get("base") != "main" || q.Get("page") != "2" || q.Get("per_page") != "50" {
					t.Errorf("listing bounds lost: %s", r.URL.RawQuery)
				}
				next := "3"
				if kind == "bad cursor" {
					next = "2"
				}
				w.Header().Set("Link", "<http://example.test/repos/team/demo/pulls?page="+next+">; rel=\"next\"")
				repo := "team/demo"
				if kind == "another repository" {
					repo = "team/other"
				}
				_ = json.NewEncoder(w).Encode([]any{
					entry(1, map[string]any{"full_name": "team/demo"}, repo),
					entry(2, map[string]any{"full_name": "alice/demo"}, repo),
					entry(3, nil, repo),
				})
			}))
			defer server.Close()
			conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
			repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
			in := backend.PullRequestListInput{Base: "main", Continue: "2"}
			switch kind {
			case "invalid page":
				in.Continue = "-1"
			case "invalid base":
				in.Base = "../main"
			}
			result, err := New().ListPullRequests(context.Background(), conn, backend.Credential{Token: "test-token"}, repo, in)
			if kind == "page" {
				if err != nil || result.Metadata.Continue != "3" || len(result.Items) != 3 {
					t.Fatalf("result=%#v error=%v", result, err)
				}
				own, fork, gone := result.Items[0], result.Items[1], result.Items[2]
				if own.HeadRepository != "team/demo" || fork.HeadRepository != "alice/demo" || gone.HeadRepository != "" {
					t.Fatalf("head repositories = %q %q %q", own.HeadRepository, fork.HeadRepository, gone.HeadRepository)
				}
				if fork.Title != "Fix it" || fork.Author != "alice" || fork.AuthorType != "User" || fork.Commit != commit || fork.Head != "fix" || fork.Base != "main" {
					t.Fatalf("fork entry = %#v", fork)
				}
				if fork.Merged || fork.MergeCommit != "" {
					t.Fatalf("a listing carried merge proof: %#v", fork)
				}
			} else if err == nil {
				t.Fatal("invalid pull request listing accepted")
			}
			if (kind == "replaced repository" || kind == "invalid page" || kind == "invalid base") && listings != 0 {
				t.Fatal("invalid identity or input reached the listing")
			}
		})
	}
}

// A review reaches a fork's pull request only when the caller's record names
// that fork: by default, and under any other name, it is refused before
// anything is read or written about reviews.
func TestSubmitReviewOnAForkNeedsItsHeadRepositoryNamed(t *testing.T) {
	commit := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name, head string
		want       bool
	}{
		{"not named", "", false},
		{"another fork named", "mallory/demo", false},
		{"named", "alice/demo", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			creates, reviewReads := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v3/repos/team/demo":
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "full_name": "team/demo"})
				case "/api/v3/repos/team/demo/pulls/7":
					_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "html_url": "https://github.com/team/demo/pull/7", "state": "open", "merged": false, "head": map[string]any{"ref": "feature", "sha": commit, "repo": map[string]any{"full_name": "alice/demo"}}, "base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "team/demo"}}})
				case "/api/v3/repos/team/demo/pulls/7/reviews":
					if r.Method == http.MethodPost {
						creates++
						_ = json.NewEncoder(w).Encode(map[string]any{"id": 5, "commit_id": commit, "state": "COMMENTED", "user": map[string]any{"login": "railgrid-helper[bot]", "type": "Bot"}})
						return
					}
					reviewReads++
					_ = json.NewEncoder(w).Encode([]any{})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			conn := &api.Connection{Spec: api.ConnectionSpec{Owner: "team", BaseURL: server.URL}}
			repo := &api.Repository{Spec: api.RepositorySpec{Name: "demo"}, Status: api.RepositoryStatus{RepoID: "42"}}
			input := backend.ReviewInput{Number: 7, ExpectedHead: commit, IdempotencyKey: "consumer-key-1", Body: "Review summary", Scope: "pr-uid-a", HeadRepository: tc.head}
			_, err := New().SubmitReview(context.Background(), conn, backend.Credential{Token: "test-token", ActorLogin: "railgrid-helper[bot]", ActorType: "Bot"}, repo, input)
			if !tc.want {
				if !errors.Is(err, backend.ErrRepositoryIdentityConflict) || creates != 0 || reviewReads != 0 {
					t.Fatalf("a fork's pull request was reviewed without being named: err=%v creates=%d reads=%d", err, creates, reviewReads)
				}
				return
			}
			if errors.Is(err, backend.ErrRepositoryIdentityConflict) || creates != 1 {
				t.Fatalf("the named fork's pull request was not reviewed: err=%v creates=%d", err, creates)
			}
		})
	}
}
