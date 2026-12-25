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

package storeutil

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

func TestSanitizeText(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "clean fast path", in: "hello world ✓", want: "hello world ✓"},
		{name: "strips vite nul byte", in: "transforming (3) \x00vite/modulepreload-polyfill.js", want: "transforming (3) vite/modulepreload-polyfill.js"},
		{name: "strips multiple nuls", in: "\x00a\x00\x00b\x00", want: "ab"},
		{name: "replaces invalid utf8", in: "ok\xff\xfe!", want: "ok\uFFFD!"},
		{name: "strips nul and replaces invalid utf8", in: "a\x00b\xffc", want: "ab\uFFFDc"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizeText(tc.in); got != tc.want {
				t.Fatalf("SanitizeText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSanitizeJSON(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "clean fast path", in: `{"a":"b","n":1}`, want: `{"a":"b","n":1}`},
		{name: "strips escaped nul in value", in: `{"output":"a\u0000b"}`, want: `{"output":"ab"}`},
		{name: "strips escaped nul in key", in: `{"k\u0000ey":"v\u0000al"}`, want: `{"key":"val"}`},
		{name: "preserves literal backslash u0000", in: `{"escaped":"a\\u0000b"}`, want: `{"escaped":"a\\u0000b"}`},
		{name: "triple backslash u0000 keeps escaped backslash", in: `{"s":"a\\\u0000b"}`, want: `{"s":"a\\b"}`},
		{name: "strips raw nul byte", in: "{\"a\":\"x\x00y\"}", want: `{"a":"xy"}`},
		{name: "backslash followed by raw nul drops both", in: "{\"a\":\"x\\\x00\"}", want: `{"a":"x"}`},
		{name: "nested structures remain valid", in: `{"arr":["\u0000x",{"k":"y\u0000z","lit":"\\u0000"}]}`, want: `{"arr":["x",{"k":"yz","lit":"\\u0000"}]}`},
		{name: "replaces invalid utf8", in: "{\"a\":\"x\xffy\"}", want: "{\"a\":\"x\uFFFDy\"}"},
		{name: "invalid utf8 right after backslash", in: "{\"a\":\"x\\\xffy\"}", want: "{\"a\":\"x\\\uFFFDy\"}"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var raw json.RawMessage
			if tc.in != "" {
				raw = json.RawMessage(tc.in)
			}
			got := SanitizeJSON(raw)
			if tc.in == "" {
				if got != nil {
					t.Fatalf("SanitizeJSON(empty) = %q, want nil", got)
				}
				return
			}
			if string(got) != tc.want {
				t.Fatalf("SanitizeJSON(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if json.Valid(raw) && !json.Valid(got) {
				t.Fatalf("SanitizeJSON produced invalid JSON: %q", got)
			}
		})
	}
}

func TestIsSearchableItemType(t *testing.T) {
	tests := []struct {
		typ  assistant.ItemType
		want bool
	}{
		{assistant.ItemUserMessage, true},
		{assistant.ItemAgentMessage, true},
		{assistant.ItemToolCall, false},
		{assistant.ItemReasoning, false},
		{assistant.ItemSubagent, false},
		{assistant.ItemCompaction, false},
		{assistant.ItemNotice, false},
		{"", false},
	}
	for _, tc := range tests {
		if got := IsSearchableItemType(tc.typ); got != tc.want {
			t.Errorf("IsSearchableItemType(%q) = %v, want %v", tc.typ, got, tc.want)
		}
	}
}

func TestTruncateRunes(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		maxRunes int
		want     string
	}{
		{name: "empty", in: "", maxRunes: 10, want: ""},
		{name: "zero max", in: "hello", maxRunes: 0, want: ""},
		{name: "negative max", in: "hello", maxRunes: -5, want: ""},
		{name: "shorter than max", in: "hello", maxRunes: 10, want: "hello"},
		{name: "exact max", in: "hello", maxRunes: 5, want: "hello"},
		{name: "ascii truncated", in: "hello world", maxRunes: 5, want: "hello"},
		{name: "cjk truncated", in: "日本語テスト", maxRunes: 3, want: "日本語"},
		{name: "emoji truncated", in: "a🚀b🎯c", maxRunes: 3, want: "a🚀b"},
		{name: "accented truncated", in: "café naïve", maxRunes: 4, want: "café"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := TruncateRunes(tc.in, tc.maxRunes)
			if !utf8.ValidString(got) {
				t.Fatalf("TruncateRunes(%q, %d) produced invalid UTF-8: %q", tc.in, tc.maxRunes, got)
			}
			if got != tc.want {
				t.Fatalf("TruncateRunes(%q, %d) = %q, want %q", tc.in, tc.maxRunes, got, tc.want)
			}
		})
	}
}

func TestNormalizeSearchQuery(t *testing.T) {
	longASCII := strings.Repeat("a", MaxSearchQueryRunes-2) + "   " + strings.Repeat("b", 20)
	longCJK := strings.Repeat("漢", MaxSearchQueryRunes+10)

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "whitespace only", in: " \t\n  ", want: ""},
		{name: "trims surrounding", in: "  PR #1446 \n", want: "PR #1446"},
		{name: "caps and trims trailing space", in: longASCII, want: strings.Repeat("a", MaxSearchQueryRunes-2)},
		{name: "caps multibyte by runes", in: longCJK, want: strings.Repeat("漢", MaxSearchQueryRunes)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeSearchQuery(tc.in)
			if got != tc.want {
				t.Fatalf("NormalizeSearchQuery len=%d want=%d (%q != %q)", utf8.RuneCountInString(got), utf8.RuneCountInString(tc.want), got, tc.want)
			}
		})
	}
}

func TestTokenizeAlnum(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{name: "empty", in: "", want: nil},
		{name: "punctuation only", in: "???! ---", want: nil},
		{name: "pr and number", in: "PR #1446", want: []string{"pr", "1446"}},
		{name: "path and underscores", in: "pkg/foo_bar/Baz.go", want: []string{"pkg", "foo", "bar", "baz", "go"}},
		{name: "unicode letters and digits", in: "Café 日本42", want: []string{"café", "日本42"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := TokenizeAlnum(tc.in)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("TokenizeAlnum(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestSearchTokens(t *testing.T) {
	tooMany := "t1 t2 t3 t4 t5 t6 t7 t8 t9 t10 t11 t12 t13 t14"
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{name: "empty", in: "", want: nil},
		{name: "punctuation only", in: "!!! ???", want: nil},
		{name: "dedup preserves order", in: "Foo bar foo BAZ bar", want: []string{"foo", "bar", "baz"}},
		{name: "capped at MaxSearchTokens", in: tooMany, want: []string{"t1", "t2", "t3", "t4", "t5", "t6", "t7", "t8", "t9", "t10", "t11", "t12"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SearchTokens(tc.in)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("SearchTokens(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestMatchesTokens(t *testing.T) {
	if !MatchesToken("Sidebar navigation", "nav") {
		t.Fatal("expected prefix match for nav")
	}
	if !MatchesToken("anything", "") {
		t.Fatal("expected empty token to match")
	}
	if MatchesToken("Sidebar navigation", "missing") {
		t.Fatal("unexpected match for missing token")
	}
	if !MatchesAllTokens("alphaq betaq gamma", []string{"alpha", "beta"}) {
		t.Fatal("expected all tokens to prefix-match")
	}
	if MatchesAllTokens("alphaq only", []string{"alpha", "beta"}) {
		t.Fatal("expected MatchesAllTokens to fail when one token is missing")
	}
	if MatchesAllTokens("alphaq", nil) || MatchesAllTokens("", []string{"alpha"}) {
		t.Fatal("expected empty tokens or empty text to return false for MatchesAllTokens")
	}
	if !MatchesAnyToken("alphaq only", []string{"missing", "alpha"}) {
		t.Fatal("expected MatchesAnyToken to match alpha")
	}
	if MatchesAnyToken("alphaq only", []string{"beta", "gamma"}) || MatchesAnyToken("alphaq", nil) {
		t.Fatal("expected MatchesAnyToken to return false when nothing matches")
	}
}

func TestExtractSnippet(t *testing.T) {
	prefix := strings.Repeat("alpha beta gamma ", 10)
	suffix := strings.Repeat("delta epsilon zeta ", 10)
	middleDoc := prefix + "needle1446 " + suffix
	startDoc := "needle1446 " + suffix
	endDoc := prefix + "needle1446"
	noMatchDoc := strings.Repeat("ordinary words here ", 12)
	longWord := strings.Repeat("x", 100) + "needle1446" + strings.Repeat("y", 100)
	longWordNoMatch := strings.Repeat("z", 200)
	cjkDoc := strings.Repeat("東京大阪 ", 20) + "検索対象1446 " + strings.Repeat("🚀テスト ", 20)
	maxR := 80

	tests := []struct {
		name      string
		content   string
		query     string
		maxRunes  int
		wantEmpty bool
		wantSub   string
		wantLead  *bool
		wantTrail *bool
	}{
		{name: "empty content", content: "", query: "1446", maxRunes: maxR, wantEmpty: true},
		{name: "whitespace only", content: " \t\n  ", query: "1446", maxRunes: maxR, wantEmpty: true},
		{name: "collapses whitespace short", content: "one\n\ttwo   three", query: "two", maxRunes: maxR, wantSub: "one two three", wantLead: boolPtr(false), wantTrail: boolPtr(false)},
		{name: "exact maxRunes no ellipses", content: strings.Repeat("a", maxR), query: "a", maxRunes: maxR, wantSub: strings.Repeat("a", maxR), wantLead: boolPtr(false), wantTrail: boolPtr(false)},
		{name: "match near start", content: startDoc, query: "needle1446", maxRunes: maxR, wantSub: "needle1446", wantLead: boolPtr(false), wantTrail: boolPtr(true)},
		{name: "match in middle", content: middleDoc, query: "needle1446", maxRunes: maxR, wantSub: "needle1446", wantLead: boolPtr(true), wantTrail: boolPtr(true)},
		{name: "match near end", content: endDoc, query: "needle1446", maxRunes: maxR, wantSub: "needle1446", wantLead: boolPtr(true), wantTrail: boolPtr(false)},
		{name: "match not found fallback", content: noMatchDoc, query: "absenttoken", maxRunes: maxR, wantSub: "ordinary words", wantLead: boolPtr(false), wantTrail: boolPtr(true)},
		{name: "punctuation-only match", content: prefix + "Wait what??? " + suffix, query: "???", maxRunes: maxR, wantSub: "???", wantLead: boolPtr(true), wantTrail: boolPtr(true)},
		{name: "multibyte runes around match", content: cjkDoc, query: "検索対象1446", maxRunes: maxR, wantSub: "検索対象1446", wantLead: boolPtr(true), wantTrail: boolPtr(true)},
		{name: "single long word with match", content: longWord, query: "needle1446", maxRunes: maxR, wantSub: "needle1446", wantLead: boolPtr(true), wantTrail: boolPtr(true)},
		{name: "single long word without match", content: longWordNoMatch, query: "missing", maxRunes: maxR, wantSub: strings.Repeat("z", maxR), wantLead: boolPtr(false), wantTrail: boolPtr(true)},
		{name: "non-positive maxRunes uses default", content: strings.Repeat("word ", 60), query: "missing", maxRunes: 0, wantSub: "word word", wantLead: boolPtr(false), wantTrail: boolPtr(true)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractSnippet(tc.content, tc.query, tc.maxRunes)
			if tc.wantEmpty {
				if got != "" {
					t.Fatalf("ExtractSnippet = %q, want empty", got)
				}
				return
			}
			if !utf8.ValidString(got) {
				t.Fatalf("ExtractSnippet produced invalid UTF-8: %q", got)
			}
			if tc.wantSub != "" && !strings.Contains(got, tc.wantSub) {
				t.Fatalf("ExtractSnippet(%s) = %q, missing substring %q", tc.name, got, tc.wantSub)
			}
			if tc.wantLead != nil {
				if gotLead := strings.HasPrefix(got, "…"); gotLead != *tc.wantLead {
					t.Fatalf("ExtractSnippet(%s) = %q: leading ellipsis=%v, want %v", tc.name, got, gotLead, *tc.wantLead)
				}
			}
			if tc.wantTrail != nil {
				if gotTrail := strings.HasSuffix(got, "…"); gotTrail != *tc.wantTrail {
					t.Fatalf("ExtractSnippet(%s) = %q: trailing ellipsis=%v, want %v", tc.name, got, gotTrail, *tc.wantTrail)
				}
			}
			limit := tc.maxRunes
			if limit <= 0 {
				limit = SearchSnippetMaxRunes
			}
			trimmed := strings.Trim(got, "…")
			if n := utf8.RuneCountInString(trimmed); n > limit {
				t.Fatalf("ExtractSnippet(%s) body rune count = %d, want <= %d (%q)", tc.name, n, limit, got)
			}
		})
	}
}

func boolPtr(v bool) *bool { return &v }
