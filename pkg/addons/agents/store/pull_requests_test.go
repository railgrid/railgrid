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

package store

import (
	"fmt"
	"strings"
	"testing"
)

func TestPullRequestSourceRank(t *testing.T) {
	cases := []struct {
		source string
		want   int
	}{
		{source: "code", want: 3},
		{source: "tool", want: 2},
		{source: "message", want: 1},
		{source: "", want: 0},
		{source: "unknown", want: 0},
		{source: "CODE", want: 0},
	}
	for _, tc := range cases {
		if got := PullRequestSourceRank(tc.source); got != tc.want {
			t.Errorf("PullRequestSourceRank(%q) = %d, want %d", tc.source, got, tc.want)
		}
	}
}

func TestPullRequestSourceRankSQLParity(t *testing.T) {
	got := PullRequestSourceRankSQL("EXCLUDED.source")
	want := "(CASE EXCLUDED.source WHEN 'code' THEN 3 WHEN 'tool' THEN 2 WHEN 'message' THEN 1 ELSE 0 END)"
	if got != want {
		t.Fatalf("PullRequestSourceRankSQL(EXCLUDED.source) = %q, want %q", got, want)
	}

	// Verify every table entry in pullRequestSourceRanks matches both helpers.
	sqlExpr := PullRequestSourceRankSQL("agents_session_pull_requests.source")
	if !strings.HasPrefix(sqlExpr, "(CASE agents_session_pull_requests.source ") || !strings.HasSuffix(sqlExpr, " ELSE 0 END)") {
		t.Fatalf("unexpected SQL CASE wrapper: %q", sqlExpr)
	}
	for _, entry := range pullRequestSourceRanks {
		if rank := PullRequestSourceRank(entry.source); rank != entry.rank {
			t.Errorf("PullRequestSourceRank(%q) = %d, want %d", entry.source, rank, entry.rank)
		}
		clause := fmt.Sprintf("WHEN '%s' THEN %d", entry.source, entry.rank)
		if !strings.Contains(sqlExpr, clause) {
			t.Errorf("SQL expression %q missing clause %q", sqlExpr, clause)
		}
	}

	// Invalid SQL expressions must panic rather than interpolate arbitrary SQL.
	for _, bad := range []string{"", "source; DROP TABLE users", "a.b.c", "1bad", "EXCLUDED.source --"} {
		func() {
			defer func() {
				if r := recover(); r == nil {
					t.Errorf("PullRequestSourceRankSQL(%q) did not panic", bad)
				}
			}()
			_ = PullRequestSourceRankSQL(bad)
		}()
	}
}

func TestHasHTTPURLScheme(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{raw: "https://github.com/acme/app/pull/1", want: true},
		{raw: "http://gitlab.internal/acme/app/-/merge_requests/2", want: true},
		{raw: "  https://github.com/acme/app/pull/3  ", want: true},
		{raw: "", want: false},
		{raw: "   ", want: false},
		{raw: "javascript:alert(1)", want: false},
		{raw: "ftp://github.com/acme/app/pull/1", want: false},
		{raw: "HTTPS://github.com/acme/app/pull/1", want: false},
	}
	for _, tc := range cases {
		if got := HasHTTPURLScheme(tc.raw); got != tc.want {
			t.Errorf("HasHTTPURLScheme(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestPrepareSessionPullRequestUpserts(t *testing.T) {
	if got := PrepareSessionPullRequestUpserts(nil); got != nil {
		t.Fatalf("PrepareSessionPullRequestUpserts(nil) = %v, want nil", got)
	}

	overlongKey := strings.Repeat("k", MaxPullRequestKeyLength+1)
	maxKey := strings.Repeat("m", MaxPullRequestKeyLength)
	input := []SessionPullRequest{
		// Invalid rows: empty key, overlong key, non-positive number, non-HTTP URL.
		{Key: "   ", URL: "https://github.com/acme/app/pull/1", Number: 1},
		{Key: overlongKey, URL: "https://github.com/acme/app/pull/2", Number: 2},
		{Key: "github:github.com:acme/app#0", URL: "https://github.com/acme/app/pull/0", Number: 0},
		{Key: "github:github.com:acme/app#-1", URL: "https://github.com/acme/app/pull/1", Number: -1},
		{Key: "github:github.com:acme/app#3", URL: "javascript:alert(1)", Number: 3},
		// Valid rows with whitespace, out-of-order keys, max-length key, and duplicate keys.
		{Key: "  " + maxKey + "  ", URL: "  https://github.com/acme/app/pull/9  ", Number: 9, Title: "max-len"},
		{Key: "github:github.com:acme/app#2", URL: "https://github.com/acme/app/pull/2", Number: 2, Title: "second-first"},
		{Key: " github:github.com:acme/app#1 ", URL: " https://github.com/acme/app/pull/1 ", Number: 1, Title: "first"},
		{Key: "github:github.com:acme/app#2", URL: "https://github.com/acme/app/pull/2", Number: 2, Title: "second-later"},
	}

	got := PrepareSessionPullRequestUpserts(input)
	if len(got) != 4 {
		t.Fatalf("len(got) = %d, want 4 (%+v)", len(got), got)
	}

	// Sorted lexicographically by trimmed Key, preserving input order for duplicates.
	wantOrder := []struct {
		key   string
		url   string
		title string
	}{
		{key: "github:github.com:acme/app#1", url: "https://github.com/acme/app/pull/1", title: "first"},
		{key: "github:github.com:acme/app#2", url: "https://github.com/acme/app/pull/2", title: "second-first"},
		{key: "github:github.com:acme/app#2", url: "https://github.com/acme/app/pull/2", title: "second-later"},
		{key: maxKey, url: "https://github.com/acme/app/pull/9", title: "max-len"},
	}
	for i, w := range wantOrder {
		if got[i].Key != w.key || got[i].URL != w.url || got[i].Title != w.title {
			t.Errorf("got[%d] = {Key:%q URL:%q Title:%q}, want {Key:%q URL:%q Title:%q}",
				i, got[i].Key, got[i].URL, got[i].Title, w.key, w.url, w.title)
		}
	}

	// All-invalid slice returns nil.
	if allBad := PrepareSessionPullRequestUpserts([]SessionPullRequest{
		{Key: "", URL: "https://github.com/acme/app/pull/1", Number: 1},
		{Key: "github:github.com:acme/app#1", URL: "ftp://example.com/1", Number: 1},
	}); allBad != nil {
		t.Fatalf("all-invalid PrepareSessionPullRequestUpserts = %+v, want nil", allBad)
	}
}
