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
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
			raw:      "https://ghe.example.com:8443/team/service/pull/77/commits",
			wantOK:   true,
			wantKey:  "github:ghe.example.com:8443/team/service#77",
			wantURL:  "https://ghe.example.com:8443/team/service/pull/77",
			wantProv: "github",
			wantOwn:  "team",
			wantRepo: "service",
			wantNum:  77,
		},
		{
			name:     "gitlab nested subgroup merge request",
			raw:      "https://gitlab.example.com/group/sub/repo/-/merge_requests/42/diffs",
			wantOK:   true,
			wantKey:  "gitlab:gitlab.example.com/group/sub/repo#42",
			wantURL:  "https://gitlab.example.com/group/sub/repo/-/merge_requests/42",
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

func TestMergeSessionPullRequestsSettings(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

	t.Run("extracts gh create, view, merge, markdown priority, subagents and preserves settings", func(t *testing.T) {
		rawSettings := json.RawMessage(`{"project":"demo","edgeWorkspace":{"primaryFolderId":"railgrid","mode":"worktree"},"reasoningEffortByModel":{"m1":"high"}}`)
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
				Content:   "Opened [casual link text](https://github.com/railgrid/railgrid/pull/1412) and [#1413](https://github.com/railgrid/railgrid/pull/1413) and [fix sidebar spacing](https://github.com/railgrid/railgrid/pull/1414).",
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
				Seq:    6,
				Type:   "subagent",
				Status: assistant.ItemCompleted,
				Data: json.RawMessage(`{
					"role":"Reviewer",
					"steps":[{"id":"s1","kind":"tool","name":"run_command","status":"completed","args":"{\"command\":\"gh pr view 99 --json url,title,state\"}","result":"{\"url\":\"https://gitlab.example.com/org/sub/api/-/merge_requests/99\",\"title\":\"Add rate limit\",\"state\":\"OPEN\"}"}],
					"final":"Checked https://github.com/railgrid/railgrid/pull/1414"
				}`),
				UpdatedAt: t0.Add(5 * time.Second),
			},
		}

		merged, changed := mergeSessionPullRequestsSettings(rawSettings, items)
		if !changed {
			t.Fatal("expected changed=true")
		}
		var settings map[string]any
		if err := json.Unmarshal(merged, &settings); err != nil {
			t.Fatal(err)
		}
		if settings["project"] != "demo" {
			t.Fatalf("lost project key: %v", settings)
		}
		if _, ok := settings["edgeWorkspace"]; !ok {
			t.Fatalf("lost edgeWorkspace key: %v", settings)
		}
		if _, ok := settings["reasoningEffortByModel"]; !ok {
			t.Fatalf("lost reasoningEffortByModel key: %v", settings)
		}

		_, entries := existingSessionPullRequests(settings)
		byNum := map[int]TrackedPullRequest{}
		for _, e := range entries {
			byNum[e.pr.Number] = e.pr
		}

		pr1412 := byNum[1412]
		if pr1412.State != "merged" || pr1412.Title != "feat(edges,portal): remove single-edge limit v2" {
			t.Fatalf("pr1412 = %+v", pr1412)
		}
		pr1413 := byNum[1413]
		if pr1413.State != "closed" || pr1413.Title != "chore: clean up docs" {
			t.Fatalf("pr1413 = %+v", pr1413)
		}
		pr1414 := byNum[1414]
		if pr1414.Title != "fix sidebar spacing" {
			t.Fatalf("pr1414 = %+v", pr1414)
		}
		mr99 := byNum[99]
		if mr99.Provider != "gitlab" || mr99.Owner != "org/sub" || mr99.State != "open" || mr99.Title != "Add rate limit" {
			t.Fatalf("mr99 = %+v", mr99)
		}

		// Re-running with identical items reports changed=false.
		if _, changedAgain := mergeSessionPullRequestsSettings(merged, items); changedAgain {
			t.Fatal("expected changed=false on idempotent re-sync")
		}
	})

	t.Run("bulk list enriches existing PRs without adding >3 new ones", func(t *testing.T) {
		seed := json.RawMessage(`{"pullRequests":[{"key":"github:github.com/acme/app#2","url":"https://github.com/acme/app/pull/2","provider":"github","host":"github.com","owner":"acme","repo":"app","number":2,"state":"open"}]}`)
		bulkJSON := `[
			{"html_url":"https://github.com/acme/app/pull/1","title":"PR One","state":"open"},
			{"html_url":"https://github.com/acme/app/pull/2","title":"PR Two Enriched","state":"merged"},
			{"html_url":"https://github.com/acme/app/pull/3","title":"PR Three","state":"open"},
			{"html_url":"https://github.com/acme/app/pull/4","title":"PR Four","state":"open"}
		]`
		items := []assistant.Item{{
			Seq:       10,
			Type:      assistant.ItemToolCall,
			Status:    assistant.ItemCompleted,
			Data:      json.RawMessage(`{"name":"github__list_pull_requests","arguments":{}}`),
			Content:   bulkJSON,
			UpdatedAt: t0,
		}}
		merged, changed := mergeSessionPullRequestsSettings(seed, items)
		if !changed {
			t.Fatal("expected enrichment change=true")
		}
		var settings map[string]any
		_ = json.Unmarshal(merged, &settings)
		prev, _ := existingSessionPullRequests(settings)
		if len(prev) != 1 || prev[0].Number != 2 || prev[0].Title != "PR Two Enriched" || prev[0].State != "merged" {
			t.Fatalf("unexpected bulk result: %+v", prev)
		}

		// Small list (<=3) adds new PRs.
		smallJSON := `[
			{"html_url":"https://github.com/acme/app/pull/11","title":"Small 1","state":"open"},
			{"html_url":"https://github.com/acme/app/pull/12","title":"Small 2","state":"open"}
		]`
		smallMerged, smallChanged := mergeSessionPullRequestsSettings(nil, []assistant.Item{{
			Seq:       1,
			Type:      assistant.ItemToolCall,
			Status:    assistant.ItemCompleted,
			Data:      json.RawMessage(`{"name":"run_command","arguments":{"command":"gh pr list --json url,title,state"}}`),
			Content:   smallJSON,
			UpdatedAt: t0,
		}})
		if !smallChanged {
			t.Fatal("expected small list change=true")
		}
		var smallSettings map[string]any
		_ = json.Unmarshal(smallMerged, &smallSettings)
		smallPRs, _ := existingSessionPullRequests(smallSettings)
		if len(smallPRs) != 2 {
			t.Fatalf("expected 2 PRs from small list, got %+v", smallPRs)
		}
	})

	t.Run("caps tracked pull requests at 50 newest", func(t *testing.T) {
		var items []assistant.Item
		for i := 1; i <= 55; i++ {
			items = append(items, assistant.Item{
				Seq:       int64(i),
				Type:      assistant.ItemAgentMessage,
				Status:    assistant.ItemCompleted,
				Content:   fmt.Sprintf("See https://github.com/acme/app/pull/%d", i),
				UpdatedAt: t0.Add(time.Duration(i) * time.Second),
			})
		}
		merged, changed := mergeSessionPullRequestsSettings(nil, items)
		if !changed {
			t.Fatal("expected changed=true")
		}
		var settings map[string]any
		_ = json.Unmarshal(merged, &settings)
		prs, _ := existingSessionPullRequests(settings)
		if len(prs) != maxTrackedPullRequests {
			t.Fatalf("got %d PRs, want %d", len(prs), maxTrackedPullRequests)
		}
		if prs[0].Number != 55 || prs[len(prs)-1].Number != 6 {
			t.Fatalf("unexpected ordering/cap: first=%d last=%d", prs[0].Number, prs[len(prs)-1].Number)
		}
	})

	t.Run("gh pr ready and close transitions", func(t *testing.T) {
		raw := json.RawMessage(`{"pullRequests":[{"key":"github:github.com/acme/app#5","url":"https://github.com/acme/app/pull/5","provider":"github","host":"github.com","owner":"acme","repo":"app","number":5,"title":"WIP","state":"draft"}]}`)
		readyOut, changed := mergeSessionPullRequestsSettings(raw, []assistant.Item{{
			Seq:     2,
			Type:    assistant.ItemToolCall,
			Status:  assistant.ItemCompleted,
			Data:    json.RawMessage(`{"name":"run_command","arguments":{"CommandLine":"gh pr ready 5"}}`),
			Content: "✓ Pull request acme/app#5 is marked as \"ready for review\"\n",
		}})
		if !changed {
			t.Fatal("expected ready transition change=true")
		}
		var s map[string]any
		_ = json.Unmarshal(readyOut, &s)
		prs, _ := existingSessionPullRequests(s)
		if prs[0].State != "open" {
			t.Fatalf("expected state=open after ready, got %+v", prs[0])
		}
		closedOut, changed := mergeSessionPullRequestsSettings(readyOut, []assistant.Item{{
			Seq:     3,
			Type:    assistant.ItemToolCall,
			Status:  assistant.ItemCompleted,
			Data:    json.RawMessage(`{"name":"run_command","arguments":{"CommandLine":"gh pr close 5"}}`),
			Content: "Closed pull request acme/app#5 (WIP final)\n",
		}})
		if !changed {
			t.Fatal("expected close transition change=true")
		}
		_ = json.Unmarshal(closedOut, &s)
		prs, _ = existingSessionPullRequests(s)
		if prs[0].State != "closed" || prs[0].Title != "WIP final" {
			t.Fatalf("expected state=closed title='WIP final', got %+v", prs[0])
		}
	})
}

func TestSyncSessionPullRequestsIntegration(t *testing.T) {
	ctx := context.Background()
	store := &countingListItemsStore{Store: assistantmemory.New()}
	adapter, err := New(Options{
		Hooks:    &Hooks{},
		Store:    store,
		Runtimes: map[string]runtime.Runtime{modelruntime.Name: nil},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)

	scope := assistant.Scope{Cluster: "c1", OwnerKind: OwnerKind, Owner: "coder", OwnerUID: "u1"}
	viewer := assistant.Viewer{User: "alice", System: true}

	// Edge workspace sessions MUST still track pull requests (unlike project affinity).
	sess, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{
		ID:         "s-local-pr",
		Visibility: assistant.VisibilityShared,
		Settings:   json.RawMessage(`{"edgeWorkspace":{"primaryFolderId":"railgrid","mode":"worktree"}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	turn := assistant.Turn{ID: "t1", Cluster: "c1", SessionID: sess.ID, Trigger: "chat"}
	if _, err := store.AppendItem(ctx, assistant.Item{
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

	updated, err := adapter.Engine().Session(ctx, scope, viewer, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(updated.Settings, &got); err != nil {
		t.Fatal(err)
	}
	if _, hasEW := got["edgeWorkspace"]; !hasEW {
		t.Fatalf("edgeWorkspace key was dropped: %s", updated.Settings)
	}
	prs, _ := existingSessionPullRequests(got)
	if len(prs) != 1 || prs[0].Number != 1420 || prs[0].Title != "feat: track PRs" || prs[0].State != "open" {
		t.Fatalf("unexpected persisted PRs: %+v (settings=%s)", prs, updated.Settings)
	}
	if !reflect.DeepEqual(prs[0].Key, "github:github.com/railgrid/railgrid#1420") {
		t.Fatalf("unexpected key: %s", prs[0].Key)
	}

	// Non-edge session with both project creation and PR reference reconciles both in a single ListItems pass.
	combined, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{
		ID:         "s-combined-sync",
		Visibility: assistant.VisibilityShared,
	})
	if err != nil {
		t.Fatal(err)
	}
	combinedTurn := assistant.Turn{ID: "t-combined", Cluster: "c1", SessionID: combined.ID, Trigger: "chat"}
	if _, err := store.AppendItem(ctx, assistant.Item{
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
	if _, err := store.AppendItem(ctx, assistant.Item{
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
	store.listItemsCalls.Store(0)
	adapter.onTurnEnd(ctx, combined, combinedTurn)
	if calls := store.listItemsCalls.Load(); calls != 1 {
		t.Fatalf("ListItems calls = %d, want 1", calls)
	}
	combinedAfter, err := adapter.Engine().Session(ctx, scope, viewer, combined.ID)
	if err != nil {
		t.Fatal(err)
	}
	var combinedSettings map[string]any
	if err := json.Unmarshal(combinedAfter.Settings, &combinedSettings); err != nil {
		t.Fatal(err)
	}
	if combinedSettings["project"] != "demo-app" || !reflect.DeepEqual(combinedSettings["projects"], []any{"demo-app"}) {
		t.Fatalf("project affinity missing or wrong: %s", combinedAfter.Settings)
	}
	combinedPRs, _ := existingSessionPullRequests(combinedSettings)
	if len(combinedPRs) != 1 || combinedPRs[0].Number != 1451 || combinedPRs[0].Title != "feat: combined" {
		t.Fatalf("unexpected combined PRs: %+v (settings=%s)", combinedPRs, combinedAfter.Settings)
	}

	// Side-question sessions are skipped.
	sq, err := adapter.Engine().CreateSession(ctx, scope, viewer, assistantengine.SessionSpec{
		ID:         "s-sq-pr",
		Visibility: assistant.VisibilityShared,
		Settings:   json.RawMessage(`{"kind":"side-question","parentSessionId":"s-local-pr"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendItem(ctx, assistant.Item{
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
	sqAfter, _ := adapter.Engine().Session(ctx, scope, viewer, sq.ID)
	if strings.Contains(string(sqAfter.Settings), "9999") {
		t.Fatalf("side-question session should not persist PRs: %s", sqAfter.Settings)
	}
}
