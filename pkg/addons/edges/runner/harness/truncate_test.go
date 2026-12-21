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

package harness

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateUTF8(t *testing.T) {
	const suffix = "…[truncated]"
	tests := []struct {
		name     string
		input    string
		maxBytes int
		suffix   string
		want     string
	}{
		{name: "zero max", input: "hello", maxBytes: 0, suffix: suffix, want: ""},
		{name: "negative max", input: "hello", maxBytes: -3, suffix: suffix, want: ""},
		{name: "fits exactly", input: "hello", maxBytes: 5, suffix: suffix, want: "hello"},
		{name: "no suffix rune boundary", input: "aéé", maxBytes: 4, suffix: "", want: "aé"},
		{name: "with suffix", input: "abcdefghijklmnopqrs", maxBytes: len(suffix) + 3, suffix: suffix, want: "abc" + suffix},
		{name: "with suffix rune boundary", input: "aééééééééé", maxBytes: len(suffix) + 2, suffix: suffix, want: "a" + suffix},
		{name: "max smaller than suffix omits suffix", input: "aééééééé", maxBytes: 4, suffix: suffix, want: "aé"},
		{name: "max equals suffix omits suffix", input: strings.Repeat("x", len(suffix)+5), maxBytes: len(suffix), suffix: suffix, want: strings.Repeat("x", len(suffix))},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := TruncateUTF8(tc.input, tc.maxBytes, tc.suffix)
			if got != tc.want {
				t.Fatalf("TruncateUTF8(%q, %d, %q) = %q, want %q", tc.input, tc.maxBytes, tc.suffix, got, tc.want)
			}
			if tc.maxBytes > 0 && len(got) > tc.maxBytes {
				t.Fatalf("len(%q) = %d > maxBytes %d", got, len(got), tc.maxBytes)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("result is not valid UTF-8: %q", got)
			}
		})
	}
}
