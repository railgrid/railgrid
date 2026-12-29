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
	"regexp"
	"slices"
	"strings"
)

type pullRequestSourceRankEntry struct {
	source string
	rank   int
}

// pullRequestSourceRanks is the single authoritative precedence table for pull
// request discovery sources, shared across engine extraction, the in-memory
// store, and the Postgres upsert SQL.
var pullRequestSourceRanks = []pullRequestSourceRankEntry{
	{source: "code", rank: 3},
	{source: "tool", rank: 2},
	{source: "message", rank: 1},
}

var safeSQLColumnExprRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$`)

// PullRequestSourceRank returns the merge precedence rank for a tracked pull
// request discovery source ("code" > "tool" > "message" > unknown).
func PullRequestSourceRank(source string) int {
	for _, entry := range pullRequestSourceRanks {
		if entry.source == source {
			return entry.rank
		}
	}
	return 0
}

// PullRequestSourceRankSQL builds a SQL CASE expression for columnExpr derived
// from the same authoritative source-rank table as PullRequestSourceRank.
// columnExpr must be a simple or table-qualified SQL identifier (for example
// "EXCLUDED.source" or "agents_session_pull_requests.source").
func PullRequestSourceRankSQL(columnExpr string) string {
	if !safeSQLColumnExprRe.MatchString(columnExpr) {
		panic(fmt.Sprintf("store.PullRequestSourceRankSQL: invalid SQL column expression %q", columnExpr))
	}
	var b strings.Builder
	b.WriteString("(CASE ")
	b.WriteString(columnExpr)
	for _, entry := range pullRequestSourceRanks {
		fmt.Fprintf(&b, " WHEN '%s' THEN %d", entry.source, entry.rank)
	}
	b.WriteString(" ELSE 0 END)")
	return b.String()
}

// HasHTTPURLScheme reports whether raw starts with an http:// or https://
// scheme after trimming surrounding whitespace.
func HasHTTPURLScheme(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	return strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://")
}

// PrepareSessionPullRequestUpserts filters invalid pull request rows, trims
// canonical keys and URLs, and stably sorts surviving rows by Key so Postgres
// transactions lock rows in a deterministic order without deadlocks.
func PrepareSessionPullRequestUpserts(prs []SessionPullRequest) []SessionPullRequest {
	if len(prs) == 0 {
		return nil
	}
	filtered := make([]SessionPullRequest, 0, len(prs))
	for _, pr := range prs {
		key := strings.TrimSpace(pr.Key)
		if key == "" || len(key) > MaxPullRequestKeyLength || pr.Number <= 0 || !HasHTTPURLScheme(pr.URL) {
			continue
		}
		pr.Key = key
		pr.URL = strings.TrimSpace(pr.URL)
		filtered = append(filtered, pr)
	}
	if len(filtered) == 0 {
		return nil
	}
	slices.SortStableFunc(filtered, func(a, b SessionPullRequest) int {
		return strings.Compare(a.Key, b.Key)
	})
	return filtered
}
