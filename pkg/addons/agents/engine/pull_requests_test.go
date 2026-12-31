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
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	storememory "github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
)

type countingListItemsStore struct {
	assistantstore.Store
	listItemsCalls atomic.Int32
}

func (s *countingListItemsStore) ListItems(ctx context.Context, cluster, sessionID string, opts assistantstore.ListOptions) ([]assistant.Item, error) {
	s.listItemsCalls.Add(1)
	return s.Store.ListItems(ctx, cluster, sessionID, opts)
}

func TestParsePullRequestURL(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		wantOK   bool
		wantKey  string
		wantURL  string
		wantProv string
		wantOwn  string
		wantRepo string
		wantNum  int
	}{
		{
			name:     "github standard with subpath and punctuation",
			raw:      "https://github.com/Railgrid/Railgrid/pull/1412/files?diff=split#diff-abc).",
			wantOK:   true,
			wantKey:  "github:github.com/railgrid/railgrid#1412",
			wantURL:  "https://github.com/Railgrid/Railgrid/pull/1412",
			wantProv: "github",
			wantOwn:  "Railgrid",
			wantRepo: "Railgrid",
			wantNum:  1412,
		},
		{
			name:     "github enterprise",
			raw:      "https://ghe.acme.internal:8443/team/service/pull/77/commits",
			wantOK:   true,
			wantKey:  "github:ghe.acme.internal:8443/team/service#77",
			wantURL:  "https://ghe.acme.internal:8443/team/service/pull/77",
			wantProv: "github",
			wantOwn:  "team",
			wantRepo: "service",
			wantNum:  77,
		},
		{
			name:     "gitlab nested subgroup merge request",
			raw:      "https://gitlab.acme.internal/group/sub/repo/-/merge_requests/42/diffs",
			wantOK:   true,
			wantKey:  "gitlab:gitlab.acme.internal/group/sub/repo#42",
			wantURL:  "https://gitlab.acme.internal/group/sub/repo/-/merge_requests/42",
			wantProv: "gitlab",
			wantOwn:  "group/sub",
			wantRepo: "repo",
			wantNum:  42,
		},
		{
			name:     "bitbucket pull request",
			raw:      "https://bitbucket.org/acme/widget/pull-requests/9/overview",
			wantOK:   true,
			wantKey:  "bitbucket:bitbucket.org/acme/widget#9",
			wantURL:  "https://bitbucket.org/acme/widget/pull-requests/9",
			wantProv: "bitbucket",
			wantOwn:  "acme",
			wantRepo: "widget",
			wantNum:  9,
		},
		{
			name:     "github explicit default https port stripped",
			raw:      "https://github.com:443/o/r/pull/1",
			wantOK:   true,
			wantKey:  "github:github.com/o/r#1",
			wantURL:  "https://github.com/o/r/pull/1",
			wantProv: "github",
			wantOwn:  "o",
			wantRepo: "r",
			wantNum:  1,
		},
		{
			name:     "http explicit default port stripped",
			raw:      "http://git.local:80/o/r/pull/1",
			wantOK:   true,
			wantKey:  "github:git.local/o/r#1",
			wantURL:  "http://git.local/o/r/pull/1",
			wantProv: "github",
			wantOwn:  "o",
			wantRepo: "r",
			wantNum:  1,
		},
		{
			name:     "https non-default port 80 preserved",
			raw:      "https://github.com:80/o/r/pull/1",
			wantOK:   true,
			wantKey:  "github:github.com:80/o/r#1",
			wantURL:  "https://github.com:80/o/r/pull/1",
			wantProv: "github",
			wantOwn:  "o",
			wantRepo: "r",
			wantNum:  1,
		},
		{
			name:     "ipv6 default https port stripped",
			raw:      "https://[::1]:443/o/r/pull/1",
			wantOK:   true,
			wantKey:  "github:[::1]/o/r#1",
			wantURL:  "https://[::1]/o/r/pull/1",
			wantProv: "github",
			wantOwn:  "o",
			wantRepo: "r",
			wantNum:  1,
		},
		{
			name:     "percent-encoded owner and repo preserved",
			raw:      "https://github.com/my%20org/my%2erepo/pull/1",
			wantOK:   true,
			wantKey:  "github:github.com/my%20org/my%2erepo#1",
			wantURL:  "https://github.com/my%20org/my%2erepo/pull/1",
			wantProv: "github",
			wantOwn:  "my%20org",
			wantRepo: "my%2erepo",
			wantNum:  1,
		},
		{
			name:     "unicode owner matches percent-encoded key",
			raw:      "https://github.com/café/repo/pull/1",
			wantOK:   true,
			wantKey:  "github:github.com/caf%c3%a9/repo#1",
			wantURL:  "https://github.com/caf%C3%A9/repo/pull/1",
			wantProv: "github",
			wantOwn:  "caf%C3%A9",
			wantRepo: "repo",
			wantNum:  1,
		},
		{
			name:     "percent-encoded utf-8 owner matches unicode key",
			raw:      "https://github.com/caf%c3%a9/repo/pull/1",
			wantOK:   true,
			wantKey:  "github:github.com/caf%c3%a9/repo#1",
			wantURL:  "https://github.com/caf%c3%a9/repo/pull/1",
			wantProv: "github",
			wantOwn:  "caf%c3%a9",
			wantRepo: "repo",
			wantNum:  1,
		},
		{
			name:     "encoded slash in repo segment preserved",
			raw:      "https://github.com/o/r%2Fx/pull/1",
			wantOK:   true,
			wantKey:  "github:github.com/o/r%2fx#1",
			wantURL:  "https://github.com/o/r%2Fx/pull/1",
			wantProv: "github",
			wantOwn:  "o",
			wantRepo: "r%2Fx",
			wantNum:  1,
		},
		{name: "reject trailing backslash stripped or invalid", raw: "https://gitlab.acme.internal/org/sub/api/-/merge_requests/99\\foo", wantOK: false},
		{name: "reject trailing backslash", raw: "https://gitlab.acme.internal/org/sub/api/-/merge_requests/99\\", wantOK: false},
		{name: "reject example.com host", raw: "https://gitlab.example.com/org/sub/api/-/merge_requests/99", wantOK: false},
		{name: "reject example.org host", raw: "https://example.org/org/repo/pull/1", wantOK: false},
		{name: "reject example.net host", raw: "https://git.example.net/org/repo/pull/1", wantOK: false},
		{name: "reject .example tld", raw: "https://git.example/org/repo/pull/1", wantOK: false},
		{name: "reject .invalid tld", raw: "https://foo.invalid/org/repo/pull/1", wantOK: false},
		{name: "reject .test tld", raw: "https://foo.test/org/repo/pull/1", wantOK: false},
		{name: "reject out of range port", raw: "https://github.com:99999/o/r/pull/1", wantOK: false},
		{name: "reject javascript scheme", raw: "javascript:alert(1)", wantOK: false},
		{name: "reject non-http scheme", raw: "ftp://github.com/a/b/pull/1", wantOK: false},
		{name: "reject issue url", raw: "https://github.com/a/b/issues/1", wantOK: false},
		{name: "reject zero pr number", raw: "https://github.com/a/b/pull/0", wantOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parsePullRequestURL(tc.raw)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (got %+v)", ok, tc.wantOK, got)
			}
			if !ok {
				return
			}
			if got.key != tc.wantKey || got.url != tc.wantURL || got.provider != tc.wantProv || got.owner != tc.wantOwn || got.repo != tc.wantRepo || got.number != tc.wantNum {
				t.Fatalf("got %+v, want key=%s url=%s prov=%s owner=%s repo=%s num=%d", got, tc.wantKey, tc.wantURL, tc.wantProv, tc.wantOwn, tc.wantRepo, tc.wantNum)
			}
		})
	}
}

func TestFoldPullRequests(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	t.Run("extracts authoritative tools, messages, subagents and ignores read/search/fenced code", func(t *testing.T) {
		entries := map[string]trackedPREntry{}
		items := []assistant.Item{
			{
				Seq:       1,
				Type:      assistant.ItemToolCall,
				Status:    assistant.ItemCompleted,
				Data:      json.RawMessage(`{"name":"run_command","arguments":{"CommandLine":"gh pr create --draft --title \"feat(edges,portal): remove single-edge limit\""}}`),
				Content:   "Creating pull request for feat/x into main in railgrid/railgrid\n\nhttps://github.com/railgrid/railgrid/pull/1412\n",
				UpdatedAt: t0,
			},
			{
				Seq:       2,
				Type:      assistant.ItemAgentMessage,
				Status:    assistant.ItemCompleted,
				Content:   "Opened [casual link text](https://github.com/railgrid/railgrid/pull/1412) and [#1413](https://github.com/railgrid/railgrid/pull/1413) and [fix sidebar spacing](https://github.com/railgrid/railgrid/pull/1414).\n```go\n\"https://github.com/acme/fake-in-code/pull/777\"\n```",
				UpdatedAt: t0.Add(time.Second),
			},
			{
				Seq:       3,
				Type:      assistant.ItemToolCall,
				Status:    assistant.ItemCompleted,
				Data:      json.RawMessage(`{"name":"run_command","arguments":"{\"command\":\"gh pr view 1412\"}"}`),
				Content:   "title:\tfeat(edges,portal): remove single-edge limit v2\nstate:\tOPEN\ndraft:\tfalse\nurl:\thttps://github.com/railgrid/railgrid/pull/1412\n",
				UpdatedAt: t0.Add(2 * time.Second),
			},
			{
				Seq:       4,
				Type:      assistant.ItemToolCall,
				Status:    assistant.ItemCompleted,
				Data:      json.RawMessage(`{"name":"run_command","arguments":{"CommandLine":"gh pr merge 1412 --squash"}}`),
				Content:   "✓ Squashed and merged pull request railgrid/railgrid#1412 (feat(edges,portal): remove single-edge limit v2)\n",
				UpdatedAt: t0.Add(3 * time.Second),
			},
			{
				Seq:       5,
				Type:      assistant.ItemToolCall,
				Status:    assistant.ItemCompleted,
				Data:      json.RawMessage(`{"name":"github__get_pull_request","arguments":{}}`),
				Content:   `[{"type":"text","text":"{\"html_url\":\"https://github.com/railgrid/railgrid/pull/1413\",\"title\":\"chore: clean up docs\",\"state\":\"closed\",\"merged_at\":null}"}]`,
				UpdatedAt: t0.Add(4 * time.Second),
			},
			{
				Seq:       6,
				Type:      assistant.ItemToolCall,
				Status:    assistant.ItemCompleted,
				Data:      json.RawMessage(`{"name":"code__get_pullrequest","arguments":{}}`),
				Content:   `{"url":"https://github.com/railgrid/railgrid/pull/1452","title":"feat: code addon pr","state":"open"}`,
				UpdatedAt: t0.Add(4500 * time.Millisecond),
			},
			{
				Seq:       7,
				Type:      assistant.ItemToolCall,
				Status:    assistant.ItemCompleted,
				Data:      json.RawMessage(`{"name":"factory__watch_pr","arguments":{}}`),
				Content:   `{"url":"https://github.com/railgrid/railgrid/pull/1453","title":"feat: factory watched pr","state":"open"}`,
				UpdatedAt: t0.Add(4700 * time.Millisecond),
			},
			{
				Seq:    8,
				Type:   "subagent",
				Status: assistant.ItemCompleted,
				Data: json.RawMessage(`{
					"role":"Reviewer",
					"steps":[
						{"id":"s1","kind":"tool","name":"run_command","status":"completed","args":"{\"command\":\"gh pr view 99 --json url,title,state\"}","result":"{\"url\":\"https://gitlab.acme.internal/org/sub/api/-/merge_requests/99\",\"title\":\"Add rate limit\",\"state\":\"OPEN\"}"},
						{"id":"s2","kind":"tool","name":"git grep -n result pkg/","status":"completed","args":"{\"CommandLine\":\"git grep -n result pkg/\"}","result":"\"result\":\"{\\\"url\\\":\\\"https://gitlab.acme.internal/noise/repo/-/merge_requests/888\\\"}\""}
					],
					"final":"Checked https://github.com/railgrid/railgrid/pull/1414"
				}`),
				UpdatedAt: t0.Add(5 * time.Second),
			},
			// Regression cases: grep, read_file, edit_file, go test, and harness read/search kinds must be ignored!
			{
				Seq:       9,
				Type:      assistant.ItemToolCall,
				Status:    assistant.ItemCompleted,
				Data:      json.RawMessage(`{"kind":"execute","name":"git grep -n 'result' pkg/addons/agents/engine/","arguments":"{\"CommandLine\":\"git grep -n 'result' pkg/addons/agents/engine/\"}"}`),
				Content:   `pkg/addons/agents/engine/pull_requests_test.go:265: "result":"{\"url\":\"https://gitlab.acme.internal/org/sub/api/-/merge_requests/999\",\"title\":\"Add rate limit\",\"state\":\"OPEN\"}"`,
				UpdatedAt: t0.Add(6 * time.Second),
			},
			{
				Seq:       10,
				Type:      assistant.ItemToolCall,
				Status:    assistant.ItemCompleted,
				Data:      json.RawMessage(`{"kind":"read","name":"read_file","arguments":"{\"Path\":\"pkg/foo/bar.go\"}"}`),
				Content:   `see https://github.com/acme/read-noise/pull/555`,
				UpdatedAt: t0.Add(7 * time.Second),
			},
			{
				Seq:       11,
				Type:      assistant.ItemToolCall,
				Status:    assistant.ItemCompleted,
				Data:      json.RawMessage(`{"kind":"execute","name":"go test ./...","arguments":"{\"CommandLine\":\"go test ./...\"}"}`),
				Content:   `FAIL https://github.com/acme/test-noise/pull/666`,
				UpdatedAt: t0.Add(8 * time.Second),
			},
		}

		touched := foldPullRequests(entries, items)
		byNum := map[int]TrackedPullRequest{}
		for _, e := range entries {
			if !touched[e.pr.Key] {
				t.Fatalf("missing touched key %s", e.pr.Key)
			}
			byNum[e.pr.Number] = e.pr
		}
		for _, unwanted := range []int{555, 666, 777, 888, 999} {
			if _, found := byNum[unwanted]; found {
				t.Fatalf("noise PR #%d should not have been extracted: %+v", unwanted, byNum[unwanted])
			}
		}

		pr1412 := byNum[1412]
		if pr1412.State != "merged" || pr1412.Title != "feat(edges,portal): remove single-edge limit v2" || pr1412.Source != "tool" {
			t.Fatalf("pr1412 = %+v", pr1412)
		}
		pr1413 := byNum[1413]
		if pr1413.State != "closed" || pr1413.Title != "chore: clean up docs" {
			t.Fatalf("pr1413 = %+v", pr1413)
		}
		pr1414 := byNum[1414]
		if pr1414.Title != "fix sidebar spacing" || pr1414.Source != "message" {
			t.Fatalf("pr1414 = %+v", pr1414)
		}
		if byNum[1452].Source != "tool" || byNum[1453].Source != "tool" {
			t.Fatalf("expected code/factory MCP PRs tracked: 1452=%+v 1453=%+v", byNum[1452], byNum[1453])
		}
		mr99 := byNum[99]
		if mr99.Provider != "gitlab" || mr99.Owner != "org/sub" || mr99.State != "open" || mr99.Title != "Add rate limit" {
			t.Fatalf("mr99 = %+v", mr99)
		}
	})

	t.Run("bulk list enriches existing PRs without adding >3 new ones", func(t *testing.T) {
		entries := map[string]trackedPREntry{
			"github:github.com/acme/app#2": {
				pr: TrackedPullRequest{
					Key:      "github:github.com/acme/app#2",
					URL:      "https://github.com/acme/app/pull/2",
					Provider: "github",
					Host:     "github.com",
					Owner:    "acme",
					Repo:     "app",
					Number:   2,
					State:    "open",
				},
			},
		}
		bulkJSON := `[
			{"html_url":"https://github.com/acme/app/pull/1","title":"PR One","state":"open"},
			{"html_url":"https://github.com/acme/app/pull/2","title":"PR Two Enriched","state":"merged"},
			{"html_url":"https://github.com/acme/app/pull/3","title":"PR Three","state":"open"},
			{"html_url":"https://github.com/acme/app/pull/4","title":"PR Four","state":"open"}
		]`
		foldPullRequests(entries, []assistant.Item{{
			Seq:       10,
			Type:      assistant.ItemToolCall,
			Status:    assistant.ItemCompleted,
			Data:      json.RawMessage(`{"name":"github__list_pull_requests","arguments":{}}`),
			Content:   bulkJSON,
			UpdatedAt: t0,
		}})
		if len(entries) != 1 || entries["github:github.com/acme/app#2"].pr.Title != "PR Two Enriched" || entries["github:github.com/acme/app#2"].pr.State != "merged" {
			t.Fatalf("unexpected bulk result: %+v", entries)
		}

		smallEntries := map[string]trackedPREntry{}
		foldPullRequests(smallEntries, []assistant.Item{{
			Seq:       1,
			Type:      assistant.ItemToolCall,
			Status:    assistant.ItemCompleted,
			Data:      json.RawMessage(`{"name":"run_command","arguments":{"command":"gh pr list --json url,title,state"}}`),
			Content:   `[{"html_url":"https://github.com/acme/app/pull/11","title":"Small 1","state":"open"},{"html_url":"https://github.com/acme/app/pull/12","title":"Small 2","state":"open"}]`,
			UpdatedAt: t0,
		}})
		if len(smallEntries) != 2 {
			t.Fatalf("expected 2 PRs from small list, got %+v", smallEntries)
		}
	})

	t.Run("glab mr and git push commands are authoritative while git grep mentioning gh pr is rejected", func(t *testing.T) {
		if !isAuthoritativePRToolCall("run_command", "execute", "glab mr view 12") {
			t.Fatal("expected glab mr accepted")
		}
		if !isAuthoritativePRToolCall("run_command", "execute", "git push -u origin feat/x") {
			t.Fatal("expected git push accepted")
		}
		if !isAuthoritativePRToolCall("run_command", "execute", "git -C /repo push origin feat") {
			t.Fatal("expected git -C push accepted")
		}
		if !isAuthoritativePRToolCall("run_command", "execute", "env FOO=1 gh pr create") {
			t.Fatal("expected env FOO=1 gh pr create accepted")
		}
		if !isAuthoritativePRToolCall("run_command", "execute", "gh api repos/o/r/pulls/12") {
			t.Fatal("expected gh api pulls accepted")
		}
		if isAuthoritativePRToolCall("run_command", "execute", `git grep -n "gh pr view" pkg/`) {
			t.Fatal("expected git grep mentioning gh pr rejected")
		}
		if isAuthoritativePRToolCall("run_command", "execute", `git grep -n "foo; gh pr view 1" pkg/`) {
			t.Fatal("expected quoted semicolon command rejected")
		}
		if isAuthoritativePRToolCall("apps__get_project", "", `{"project":"demo"}`) {
			t.Fatal("expected apps__get_project NOT mistaken for PR tool")
		}
		for _, nonPRTool := range []string{"gitlab__get_file", "github__get_job_logs", "github__get_issue_comments", "bitbucket__get_file"} {
			if isExplicitPRMCPTool(nonPRTool) {
				t.Fatalf("expected non-PR forge tool %s rejected", nonPRTool)
			}
		}
	})

	t.Run("strips tilde fences, 4-backtick fences, and inline code URLs while preserving link label code and paragraph breaks", func(t *testing.T) {
		msg := strings.Join([]string{
			"See real https://github.com/railgrid/railgrid/pull/101.",
			"~~~md",
			"https://github.com/acme/tilde/pull/202",
			"~~~",
			"````md",
			"```",
			"https://github.com/acme/nested/pull/303",
			"```",
			"````",
			"Inline `https://github.com/acme/inline/pull/404` and `[fake](https://github.com/acme/fake/pull/405)` and ``https://github.com/acme/double/pull/505``.",
			"Opened [Fix `auth` token](https://github.com/railgrid/railgrid/pull/1412).",
			"Stray ` backtick here",
			"",
			"Real https://github.com/railgrid/railgrid/pull/1415 between paragraphs.",
			"",
			"Another stray ` backtick here",
		}, "\n")
		sigs := extractPRMessageSignals(msg, 5, "")
		byNum := map[int]pullRequestSignal{}
		for _, sig := range sigs {
			if existing, ok := byNum[sig.number]; !ok || sig.titlePriority > existing.titlePriority {
				byNum[sig.number] = sig
			}
		}
		if len(byNum) != 3 {
			t.Fatalf("expected PRs #101, #1412, #1415, got %+v", sigs)
		}
		if byNum[1412].title != "Fix `auth` token" {
			t.Fatalf("pr1412 title = %q, want %q", byNum[1412].title, "Fix `auth` token")
		}
		if _, ok := byNum[101]; !ok {
			t.Fatalf("missing #101: %+v", byNum)
		}
		if _, ok := byNum[1415]; !ok {
			t.Fatalf("missing #1415 (stray backtick swallowed across paragraph break): %+v", byNum)
		}
	})

	t.Run("isValidPullRequestKey enforces lowercase canonical hosts and provider path depths", func(t *testing.T) {
		for _, valid := range []string{
			"github:github.com/railgrid/railgrid#1420",
			"gitlab:gitlab.acme.internal/a/b/c#42",
			"bitbucket:bitbucket.org/acme/widget#9",
			"github:[::1]/o/r#1",
			"github:[::1]:8443/o/r#1",
		} {
			if !isValidPullRequestKey(valid) {
				t.Fatalf("expected valid key %q", valid)
			}
		}
		for _, invalid := range []string{
			"github:GitHub.com/o/r#1",
			"github:a:b:c/o/r#1",
			"github:user@github.com/o/r#1",
			"github:github.com:/o/r#1",
			"github:github.com/a/b/c#1",
			"bitbucket:bitbucket.org/a/b/c#1",
			"gitlab:gitlab.example.com/a/b#1",
		} {
			if isValidPullRequestKey(invalid) {
				t.Fatalf("expected invalid key %q rejected", invalid)
			}
		}
	})

	t.Run("gh global flags and quote-aware bulk list detection", func(t *testing.T) {
		if !isAuthoritativePRShellCommand("gh --repo=o/r pr view 1") {
			t.Fatal("expected gh --repo=o/r pr view 1 accepted")
		}
		title, _, ok := parseGhPrCreateArgs(`gh -R=o/r pr create --title "Flag PR"`)
		if !ok || title != "Flag PR" {
			t.Fatalf("parseGhPrCreateArgs = (%q, %v), want (\"Flag PR\", true)", title, ok)
		}
		if isBulkPRListToolCall("run_command", `gh pr view 1 && echo "gh pr list"`) {
			t.Fatal("expected quoted gh pr list NOT treated as bulk list")
		}
		if !isBulkPRListToolCall("run_command", "gh --repo=o/r pr list") {
			t.Fatal("expected gh --repo=o/r pr list detected as bulk list")
		}
	})

	t.Run("storedPRToTracked re-validates full PR URL", func(t *testing.T) {
		if _, ok := storedPRToTracked(store.SessionPullRequest{URL: "https://gitlab.example.com/org/sub/api/-/merge_requests/99"}); ok {
			t.Fatal("expected example.com stored row rejected")
		}
		if _, ok := storedPRToTracked(store.SessionPullRequest{URL: "https://evil.invalid/phish"}); ok {
			t.Fatal("expected non-PR stored row rejected")
		}
		if got, ok := storedPRToTracked(store.SessionPullRequest{Key: "github:github.com/o/r#1", URL: "https://github.com/o/r/pull/1/files"}); !ok || got.URL != "https://github.com/o/r/pull/1" {
			t.Fatalf("unexpected canonicalized stored row: %+v ok=%v", got, ok)
		}
	})
}

func TestSessionPullRequestsIntegration(t *testing.T) {
	ctx := context.Background()
	as := &countingListItemsStore{Store: assistantmemory.New()}
	own := storememory.New()
	adapter, err := New(Options{
		Hooks:    &Hooks{Store: own},
		Store:    as,
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: nil},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)

	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: "coder", OwnerUID: "u1"}
	alice := assistant.Viewer{User: "alice"}
	bob := assistant.Viewer{User: "bob"}
	sys := assistant.Viewer{User: "alice", System: true}

	// Private session: PRs are stored in agents store, NOT session.Settings.
	sess, err := adapter.Engine().CreateSession(ctx, scope, alice, assistantengine.SessionSpec{
		ID:         "s-local-pr",
		Visibility: assistant.VisibilityPrivate,
		Settings:   json.RawMessage(`{"edgeWorkspace":{"primaryFolderId":"railgrid","mode":"worktree"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	turn := assistant.Turn{ID: "t1", Cluster: "c1", SessionID: sess.ID, Trigger: "chat"}

	// Subscribe to ephemeral x.agents.pull_requests events.
	evCh, cancelSub, err := as.WatchEphemeral(ctx, scope.Cluster, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer cancelSub()

	if _, err := as.AppendItem(ctx, assistant.Item{
		Cluster:   scope.Cluster,
		ID:        "i-local-pr-1",
		SessionID: sess.ID,
		TurnID:    turn.ID,
		Type:      assistant.ItemToolCall,
		Status:    assistant.ItemCompleted,
		Data:      json.RawMessage(`{"name":"run_command","arguments":{"CommandLine":"gh pr create --title \"feat: track PRs\""}}`),
		Content:   "https://github.com/railgrid/railgrid/pull/1420\n",
	}); err != nil {
		t.Fatal(err)
	}
	adapter.syncTurnEndSessionSettings(ctx, sess, turn)

	select {
	case ev := <-evCh:
		if ev.Type != EventSessionPullRequests {
			t.Fatalf("event type = %s, want %s", ev.Type, EventSessionPullRequests)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for x.agents.pull_requests event")
	}

	updated, err := adapter.Engine().Session(ctx, scope, sys, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(updated.Settings, &got); err != nil {
		t.Fatal(err)
	}
	if _, hasPRs := got["pullRequests"]; hasPRs {
		t.Fatalf("pullRequests should NOT be persisted in session.Settings: %s", updated.Settings)
	}
	if _, hasEW := got["edgeWorkspace"]; !hasEW {
		t.Fatalf("edgeWorkspace key was dropped: %s", updated.Settings)
	}

	// Private session access control.
	if _, _, err := adapter.ListSessionPullRequests(ctx, scope, bob, nil, sess.ID); err == nil {
		t.Fatal("expected bob denied access to alice's private session PRs")
	}
	prs, canDismiss, err := adapter.ListSessionPullRequests(ctx, scope, alice, nil, sess.ID)
	if err != nil || !canDismiss || len(prs) != 1 || prs[0].Number != 1420 || prs[0].Title != "feat: track PRs" || prs[0].State != "open" || prs[0].Source != "tool" {
		t.Fatalf("unexpected PRs: %+v canDismiss=%v err=%v", prs, canDismiss, err)
	}

	// Mid-turn harness MCP recording (both MCP tool and shell command json.RawMessage args, plus empty args).
	adapter.RecordHarnessPRToolCall(ctx, scope, turn, "github__get_pull_request", json.RawMessage(`{}`), `{"html_url":"https://github.com/railgrid/railgrid/pull/1455","title":"Mid-turn PR","state":"open"}`)
	adapter.RecordHarnessPRToolCall(ctx, scope, turn, "github__get_pull_request", nil, `{"html_url":"https://github.com/railgrid/railgrid/pull/1456","title":"Empty args PR","state":"open"}`)
	adapter.RecordHarnessPRToolCall(ctx, scope, turn, "run_command", json.RawMessage(`{"CommandLine":"gh pr create --title \"Shell PR\""}`), `https://github.com/railgrid/railgrid/pull/1457`)
	prs, _, err = adapter.ListSessionPullRequests(ctx, scope, alice, nil, sess.ID)
	if err != nil || len(prs) != 4 {
		t.Fatalf("expected 4 PRs after RecordHarnessPRToolCall, got %+v err=%v", prs, err)
	}

	// Dismiss rejects invalid/oversized keys, prevents resurrection on subsequent turns, and enforces MayAct.
	if err := adapter.DismissSessionPullRequest(ctx, scope, alice, sess.ID, "not-a-valid-key"); !errors.Is(err, assistantengine.ErrInvalid) {
		t.Fatalf("expected ErrInvalid for bad key, got %v", err)
	}
	if err := adapter.DismissSessionPullRequest(ctx, scope, alice, sess.ID, "github:github.com/railgrid/railgrid#"+strings.Repeat("9", 520)); !errors.Is(err, assistantengine.ErrInvalid) {
		t.Fatalf("expected ErrInvalid for oversized key, got %v", err)
	}
	if err := adapter.DismissSessionPullRequest(ctx, scope, bob, sess.ID, prs[0].Key); err == nil {
		t.Fatal("expected bob denied dismissing alice's private session PR")
	}
	targetKey := "github:github.com/railgrid/railgrid#1420"
	if err := adapter.DismissSessionPullRequest(ctx, scope, alice, sess.ID, targetKey); err != nil {
		t.Fatal(err)
	}
	adapter.syncTurnEndSessionSettings(ctx, sess, turn)
	prs, _, err = adapter.ListSessionPullRequests(ctx, scope, alice, nil, sess.ID)
	if err != nil || len(prs) != 3 {
		t.Fatalf("dismissed PR resurrected or missing rows: %+v err=%v", prs, err)
	}
	for _, p := range prs {
		if p.Number == 1420 {
			t.Fatalf("dismissed PR #1420 resurrected: %+v", prs)
		}
	}

	// Non-edge session reconciles project affinity (via SettingsPatch) and PRs in one ListItems pass, preserving unrelated settings.
	combined, err := adapter.Engine().CreateSession(ctx, scope, sys, assistantengine.SessionSpec{
		ID:         "s-combined-sync",
		Title:      "Combined sync",
		Visibility: assistant.VisibilityShared,
		Settings:   json.RawMessage(`{"customKey":"keep-me"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	combinedTurn := assistant.Turn{ID: "t-combined", Cluster: "c1", SessionID: combined.ID, Trigger: "chat"}
	if _, err := as.AppendItem(ctx, assistant.Item{
		Cluster:   scope.Cluster,
		ID:        "i-combined-proj",
		SessionID: combined.ID,
		TurnID:    combinedTurn.ID,
		Type:      assistant.ItemToolCall,
		Status:    assistant.ItemCompleted,
		Content:   `{"name":"demo-app"}`,
		Data:      json.RawMessage(`{"name":"apps__create_project","arguments":"{}"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := as.AppendItem(ctx, assistant.Item{
		Cluster:   scope.Cluster,
		ID:        "i-combined-pr",
		SessionID: combined.ID,
		TurnID:    combinedTurn.ID,
		Type:      assistant.ItemToolCall,
		Status:    assistant.ItemCompleted,
		Data:      json.RawMessage(`{"name":"run_command","arguments":{"CommandLine":"gh pr create --title \"feat: combined\""}}`),
		Content:   "https://github.com/railgrid/railgrid/pull/1451\n",
	}); err != nil {
		t.Fatal(err)
	}
	as.listItemsCalls.Store(0)
	adapter.onTurnEnd(ctx, combined, combinedTurn)
	if calls := as.listItemsCalls.Load(); calls != 1 {
		t.Fatalf("ListItems calls = %d, want 1", calls)
	}
	combinedAfter, err := adapter.Engine().Session(ctx, scope, sys, combined.ID)
	if err != nil {
		t.Fatal(err)
	}
	var combinedSettings map[string]any
	if err := json.Unmarshal(combinedAfter.Settings, &combinedSettings); err != nil {
		t.Fatal(err)
	}
	if combinedSettings["customKey"] != "keep-me" || combinedSettings["project"] != "demo-app" || !reflect.DeepEqual(combinedSettings["touchedProjects"], []any{"demo-app"}) {
		t.Fatalf("project affinity/settings wrong: %s", combinedAfter.Settings)
	}
	if _, hasLegacy := combinedSettings["projects"]; hasLegacy {
		t.Fatalf("must not write legacy projects key: %s", combinedAfter.Settings)
	}
	if _, hasPRs := combinedSettings["pullRequests"]; hasPRs {
		t.Fatalf("pullRequests leaked into session.Settings: %s", combinedAfter.Settings)
	}
	if _, hasUnlinked := combinedSettings["projectUnlinked"]; hasUnlinked {
		t.Fatalf("projectUnlinked should not be written when session was never unlinked: %s", combinedAfter.Settings)
	}
	combinedPRs, combinedCanDismiss, err := adapter.ListSessionPullRequests(ctx, scope, sys, nil, combined.ID)
	if err != nil || !combinedCanDismiss || len(combinedPRs) != 1 || combinedPRs[0].Number != 1451 || combinedPRs[0].Title != "feat: combined" {
		t.Fatalf("unexpected combined PRs: %+v canDismiss=%v err=%v", combinedPRs, combinedCanDismiss, err)
	}

	// Legacy settings entries: valid entries surface, example.com entries are filtered, live code PR enriches + discovers by worktree branch with pagination + caching.
	legacy, err := adapter.Engine().CreateSession(ctx, scope, sys, assistantengine.SessionSpec{
		ID:         "s-legacy-code",
		Visibility: assistant.VisibilityShared,
		Settings: json.RawMessage(`{"pullRequests":[
			{"url":"https://github.com/railgrid/railgrid/pull/1500","title":"Old title","state":"open"},
			{"url":"https://gitlab.example.com/org/sub/api/-/merge_requests/99","title":"Bogus","state":"open"}
		]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := as.UpdateSession(ctx, scope, legacy.ID, assistantstore.SessionUpdate{
		RuntimeState: json.RawMessage(`{"harness":{"folderWorkspace":{"mode":"worktree","branch":"railgrid/feat-live","primaryFolderId":"railgrid"}}}`),
	}); err != nil {
		t.Fatal(err)
	}
	var codeRequests atomic.Int32
	codeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/code.railgrid.ai/v1alpha1/pullrequests" {
			http.NotFound(w, r)
			return
		}
		codeRequests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("continue") == "page2" {
			_, _ = fmt.Fprint(w, `{
				"apiVersion":"code.railgrid.ai/v1alpha1",
				"kind":"PullRequestList",
				"items":[
					{"metadata":{"name":"pr-1501"},"spec":{"title":"Branch PR","branch":"railgrid/feat-live","repositoryRef":"railgrid"},"status":{"url":"https://github.com/railgrid/railgrid/pull/1501","phase":"Open","draft":true}},
					{"metadata":{"name":"pr-direct"},"spec":{"title":"Direct Main PR","branch":"main","repositoryRef":"railgrid"},"status":{"url":"https://github.com/railgrid/railgrid/pull/1502","phase":"Open"}},
					{"metadata":{"name":"pr-collide-a"},"spec":{"title":"Collide A","branch":"feat/shared","repositoryRef":"repo-a"},"status":{"url":"https://github.com/acme/repo-a/pull/1601","phase":"Open"}},
					{"metadata":{"name":"pr-collide-b"},"spec":{"title":"Collide B","branch":"feat/shared","repositoryRef":"repo-b"},"status":{"url":"https://github.com/acme/repo-b/pull/1602","phase":"Open"}}
				]
			}`)
			return
		}
		_, _ = fmt.Fprint(w, `{
			"apiVersion":"code.railgrid.ai/v1alpha1",
			"kind":"PullRequestList",
			"metadata":{"continue":"page2"},
			"items":[
				{"metadata":{"name":"pr-1500"},"spec":{"title":"Live enriched title","branch":"other","repositoryRef":"railgrid"},"status":{"url":"https://github.com/railgrid/railgrid/pull/1500","phase":"Merged","merged":true}}
			]
		}`)
	}))
	defer codeSrv.Close()
	cfg := &rest.Config{Host: codeSrv.URL}
	enriched, _, err := adapter.ListSessionPullRequests(ctx, scope, sys, cfg, legacy.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(enriched) != 2 {
		t.Fatalf("expected 2 enriched PRs, got %+v", enriched)
	}
	if got := codeRequests.Load(); got != 2 {
		t.Fatalf("expected 2 paginated requests, got %d", got)
	}
	// Second call hits cache (no extra HTTP requests).
	if _, _, err := adapter.ListSessionPullRequests(ctx, scope, sys, cfg, legacy.ID); err != nil {
		t.Fatal(err)
	}
	if got := codeRequests.Load(); got != 2 {
		t.Fatalf("expected cached PR list (2 total requests), got %d", got)
	}
	byNum := map[int]TrackedPullRequest{}
	for _, pr := range enriched {
		byNum[pr.Number] = pr
	}
	if byNum[1500].Title != "Live enriched title" || byNum[1500].State != "merged" || byNum[1500].Source != "code" {
		t.Fatalf("unexpected enriched #1500: %+v", byNum[1500])
	}
	if byNum[1501].Title != "Branch PR" || byNum[1501].State != "draft" || byNum[1501].Source != "code" {
		t.Fatalf("unexpected branch PR #1501: %+v", byNum[1501])
	}

	// Direct-mode session on main does NOT auto-attach untracked code PRs.
	directSess, err := adapter.Engine().CreateSession(ctx, scope, sys, assistantengine.SessionSpec{
		ID:         "s-direct-main",
		Visibility: assistant.VisibilityShared,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := as.UpdateSession(ctx, scope, directSess.ID, assistantstore.SessionUpdate{
		RuntimeState: json.RawMessage(`{"harness":{"folderWorkspace":{"mode":"direct","branch":"main","primaryFolderId":"railgrid"}}}`),
	}); err != nil {
		t.Fatal(err)
	}
	if directPRs, _, err := adapter.ListSessionPullRequests(ctx, scope, sys, cfg, directSess.ID); err != nil || len(directPRs) != 0 {
		t.Fatalf("direct-mode session should not auto-attach PRs, got %+v err=%v", directPRs, err)
	}

	// Multi-repo branch collision does not attach unrelated repos.
	collideSess, err := adapter.Engine().CreateSession(ctx, scope, sys, assistantengine.SessionSpec{
		ID:         "s-collide",
		Visibility: assistant.VisibilityShared,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := as.UpdateSession(ctx, scope, collideSess.ID, assistantstore.SessionUpdate{
		RuntimeState: json.RawMessage(`{"harness":{"folderWorkspace":{"mode":"worktree","branch":"feat/shared","primaryFolderId":"repo-c"}}}`),
	}); err != nil {
		t.Fatal(err)
	}
	if collidePRs, _, err := adapter.ListSessionPullRequests(ctx, scope, sys, cfg, collideSess.ID); err != nil || len(collidePRs) != 0 {
		t.Fatalf("colliding branch with unmatched repo should not attach PRs, got %+v err=%v", collidePRs, err)
	}

	// Unbound code server degrades gracefully.
	brokenSrv := httptest.NewServer(http.NotFoundHandler())
	defer brokenSrv.Close()
	brokenCfg := &rest.Config{Host: brokenSrv.URL}
	degraded, _, err := adapter.ListSessionPullRequests(ctx, scope, sys, brokenCfg, legacy.ID)
	if err != nil || len(degraded) != 1 || degraded[0].Number != 1500 {
		t.Fatalf("expected graceful fallback, got %+v err=%v", degraded, err)
	}

	// Session deletion cleans up PR rows.
	adapter.onSessionDeleted(ctx, scope, sess.ID)
	if rows, err := own.ListSessionPullRequests(ctx, scope.Cluster, scope.Owner, sess.ID, true); err != nil || len(rows) != 0 {
		t.Fatalf("expected session PRs deleted, got %+v err=%v", rows, err)
	}
	// Agent purge cleans up remaining PR rows.
	if err := own.DeleteSessionPullRequestsByAgent(ctx, scope.Cluster, scope.Owner); err != nil {
		t.Fatal(err)
	}
	if rows, err := own.ListSessionPullRequests(ctx, scope.Cluster, scope.Owner, combined.ID, true); err != nil || len(rows) != 0 {
		t.Fatalf("expected agent PRs purged, got %+v err=%v", rows, err)
	}

	// Side-question sessions are skipped.
	sq, err := adapter.Engine().CreateSession(ctx, scope, sys, assistantengine.SessionSpec{
		ID:         "s-sq-pr",
		Visibility: assistant.VisibilityShared,
		Settings:   json.RawMessage(`{"kind":"side-question","parentSessionId":"s-local-pr"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := as.AppendItem(ctx, assistant.Item{
		Cluster:   scope.Cluster,
		ID:        "i-sq-pr-1",
		SessionID: sq.ID,
		TurnID:    "t-sq",
		Type:      assistant.ItemAgentMessage,
		Status:    assistant.ItemCompleted,
		Content:   "https://github.com/railgrid/railgrid/pull/9999",
	}); err != nil {
		t.Fatal(err)
	}
	adapter.syncTurnEndSessionSettings(ctx, sq, assistant.Turn{ID: "t-sq", Cluster: "c1", SessionID: sq.ID, Trigger: "chat"})
	sqRows, _ := own.ListSessionPullRequests(ctx, scope.Cluster, scope.Owner, sq.ID, true)
	if len(sqRows) != 0 {
		t.Fatalf("side-question session should not store PRs: %+v", sqRows)
	}

	// Confirm empty list returns non-nil empty slice and canDismiss=false on hidden child sessions.
	emptyPRs, sqCanDismiss, err := adapter.ListSessionPullRequests(ctx, scope, sys, nil, sq.ID)
	if err != nil || sqCanDismiss || emptyPRs == nil || len(emptyPRs) != 0 {
		t.Fatalf("expected non-nil empty slice with canDismiss=false, got %#v canDismiss=%v err=%v", emptyPRs, sqCanDismiss, err)
	}
	if err := adapter.DismissSessionPullRequest(ctx, scope, sys, sq.ID, "github:github.com/railgrid/railgrid#9999"); !errors.Is(err, assistantengine.ErrForbidden) {
		t.Fatalf("expected ErrForbidden dismissing on hidden child session, got %v", err)
	}

	// Shared kind:"subagent" session returns empty list, canDismiss=false, and rejects DELETE even for ServiceAccounts.
	sharedSub, err := adapter.Engine().CreateSession(ctx, scope, sys, assistantengine.SessionSpec{
		ID:         "s-shared-sub-pr",
		Visibility: assistant.VisibilityShared,
		Settings:   json.RawMessage(`{"kind":"subagent","parentSessionId":"s-local-pr","parentAgentRef":"coder","owner":"alice"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	subPRs, subCanDismiss, err := adapter.ListSessionPullRequests(ctx, scope, assistant.Viewer{User: "system:serviceaccount:default:other"}, nil, sharedSub.ID)
	if err != nil || subCanDismiss || subPRs == nil || len(subPRs) != 0 {
		t.Fatalf("shared subagent ListSessionPullRequests = (%#v, %v, %v), want ([], false, nil)", subPRs, subCanDismiss, err)
	}
	if err := adapter.DismissSessionPullRequest(ctx, scope, assistant.Viewer{User: "system:serviceaccount:default:other"}, sharedSub.ID, "github:github.com/railgrid/railgrid#1451"); !errors.Is(err, assistantengine.ErrForbidden) {
		t.Fatalf("expected ErrForbidden dismissing on shared subagent session, got %v", err)
	}

	// Confirm missing store error on dismiss.
	noStoreAdapter, _ := New(Options{Hooks: &Hooks{}, Store: as, Runtimes: map[string]runtime.Runtime{modelruntime.Name: nil}})
	t.Cleanup(noStoreAdapter.Close)
	if err := noStoreAdapter.DismissSessionPullRequest(ctx, scope, sys, combined.ID, "github:github.com/railgrid/railgrid#1451"); !errors.Is(err, assistantengine.ErrInvalid) {
		t.Fatalf("expected ErrInvalid when store nil, got %v", err)
	}
	if strings.Contains(string(combinedAfter.Settings), "pullRequests") {
		t.Fatalf("unexpected pullRequests key in %s", combinedAfter.Settings)
	}
}

func TestListCodePRsCachedPartialAndSingleflight(t *testing.T) {
	ctx := context.Background()
	as := assistantmemory.New()
	own := storememory.New()
	adapter, err := New(Options{
		Hooks:    &Hooks{Store: own},
		Store:    as,
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: nil},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)

	// Mid-pagination error returns page 0 without caching it.
	var partialHits atomic.Int32
	partialSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		partialHits.Add(1)
		if r.URL.Query().Get("continue") == "p2" {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{
			"apiVersion":"code.railgrid.ai/v1alpha1",
			"kind":"PullRequestList",
			"metadata":{"continue":"p2"},
			"items":[{"metadata":{"name":"pr-1"},"spec":{"title":"Page 1"},"status":{"url":"https://github.com/railgrid/railgrid/pull/1","phase":"Open"}}]
		}`)
	}))
	defer partialSrv.Close()
	partialCfg := &rest.Config{Host: partialSrv.URL}

	recs := adapter.listCodePRsCached(ctx, "c-partial", partialCfg)
	if len(recs) != 1 || recs[0].parsed.number != 1 {
		t.Fatalf("expected partial page 0 returned, got %+v", recs)
	}
	if got := partialHits.Load(); got != 2 {
		t.Fatalf("expected 2 requests (p1 + failing p2), got %d", got)
	}
	// Because p2 failed, the result must NOT have been cached.
	_ = adapter.listCodePRsCached(ctx, "c-partial", partialCfg)
	if got := partialHits.Load(); got != 4 {
		t.Fatalf("expected partial result NOT cached (4 total requests), got %d", got)
	}

	// Concurrent cache misses coalesce into a single upstream request.
	var sfHits atomic.Int32
	sfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sfHits.Add(1)
		time.Sleep(50 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{
			"apiVersion":"code.railgrid.ai/v1alpha1",
			"kind":"PullRequestList",
			"items":[{"metadata":{"name":"pr-2"},"spec":{"title":"Coalesced"},"status":{"url":"https://github.com/railgrid/railgrid/pull/2","phase":"Open"}}]
		}`)
	}))
	defer sfSrv.Close()
	sfCfg := &rest.Config{Host: sfSrv.URL}

	var wg sync.WaitGroup
	results := make([][]codePRRecord, 5)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = adapter.listCodePRsCached(ctx, "c-sf", sfCfg)
		}(i)
	}
	wg.Wait()
	if got := sfHits.Load(); got != 1 {
		t.Fatalf("expected singleflight to coalesce 5 callers into 1 request, got %d", got)
	}
	for i, res := range results {
		if len(res) != 1 || res[0].parsed.number != 2 {
			t.Fatalf("caller %d got unexpected records: %+v", i, res)
		}
	}
}
