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

package appauth

import "testing"

func TestRedactURLs(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "authorize redacts state and token but keeps code and cluster",
			in:   "go https://hub.example" + PathAuthorize + "?state=s1&code=c1&token=t1&cluster=x.",
			want: "go https://hub.example" + PathAuthorize + "?state=[redacted]&code=c1&token=[redacted]&cluster=x.",
		},
		{
			name: "handoff redacts code state and token with fragment and punctuation",
			in:   "failed (https://console.example" + PathHandoff + "?code=c1&state=s1&token=t1#sec).",
			want: "failed (https://console.example" + PathHandoff + "?code=[redacted]&state=[redacted]&token=[redacted]#sec).",
		},
		{
			name: "legacy handoff redacts code and token",
			in:   "open https://console.example" + LegacyHandoffPath + "?code=old&token=tok",
			want: "open https://console.example" + LegacyHandoffPath + "?code=[redacted]&token=[redacted]",
		},
		{
			name: "callback relative path redacts url-encoded keys case-insensitively",
			in:   "redirect " + CallbackPath + "?%53tate=abc&CODE=def&%74oken=ghi&ok=1;",
			want: "redirect " + CallbackPath + "?%53tate=[redacted]&CODE=[redacted]&%74oken=[redacted]&ok=1;",
		},
		{
			name: "url without query unchanged",
			in:   "see https://console.example" + PathHandoff + " now",
			want: "see https://console.example" + PathHandoff + " now",
		},
		{
			name: "ordinary non-auth url untouched",
			in:   "visit https://example.org/search?code=keep&state=keep&token=keep",
			want: "visit https://example.org/search?code=keep&state=keep&token=keep",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RedactURLs(tc.in); got != tc.want {
				t.Fatalf("RedactURLs(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}
