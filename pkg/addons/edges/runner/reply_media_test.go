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

package runner

import (
	"reflect"
	"strings"
	"testing"
)

func TestIsLocalMarkdownImageDestination(t *testing.T) {
	tests := []struct {
		dest string
		want bool
	}{
		{"/home/tarkin/.railgrid/edges/brain/cat.jpg", true},
		{"artifacts/screenshots/home.png", true},
		{"./cat.png", true},
		{"file:///home/tarkin/cat.png", true},
		{"FILE:///tmp/cat%20pic.jpg", true},
		{`C:\Users\tarkin\cat.png`, true},
		{"C:/Users/tarkin/cat.png", true},
		{"", false},
		{"   ", false},
		{"#section", false},
		{"//cdn.example.com/cat.png", false},
		{"http://example.com/cat.png", false},
		{"https://example.com/cat.png", false},
		{"data:image/png;base64,AQI=", false},
		{"blob:https://app.railgrid.ai/123", false},
		{"railgrid-attachment://out-abc123", false},
		{"javascript:alert(1)", false},
		{"ftp://example.com/cat.png", false},
	}
	for _, tc := range tests {
		if got := IsLocalMarkdownImageDestination(tc.dest); got != tc.want {
			t.Errorf("IsLocalMarkdownImageDestination(%q) = %v, want %v", tc.dest, got, tc.want)
		}
	}
}

func TestExtractAndRewriteMarkdownImageDestinations(t *testing.T) {
	brainPath := "/home/tarkin/.railgrid/edges/deathstar/antigravity-home/.gemini/antigravity-cli/brain/1e95b02d/orange_tabby_cat_windowsill_1797994634169.jpg"
	md := "" +
		"Here is your cat:\n" +
		"![Generated cat](" + brainPath + ")\n" +
		"![Cat with spaces](</tmp/my cat.png> \"Cute cat\")\n" +
		"![Single title](/tmp/single.png 'Title')\n" +
		"![Paren title](/tmp/paren.png (Paren))\n" +
		"![Balanced](/tmp/cat(1).png)\n" +
		"![Nested [alt] text](/tmp/nested.webp)\n" +
		"![File URI](file:///tmp/from%20uri.jpg)\n" +
		"![Ref img][catref]\n" +
		"![Collapsed][]\n" +
		"![Shortcut]\n" +
		"![Duplicate](" + brainPath + ")\n" +
		"![Remote](https://example.com/cat.png)\n" +
		"![Inline data](data:image/png;base64,AQI=)\n" +
		"Escaped: \\![not an image](/tmp/escaped.png)\n" +
		"Inline code: `![code img](/tmp/inline-code.png)` and ``![dbl](/tmp/dbl.png)``\n" +
		"```markdown\n" +
		"![fenced img](/tmp/fenced.png)\n" +
		"```\n" +
		"   ~~~\n" +
		"![tilde fenced](/tmp/tilde.png)\n" +
		"   ~~~\n" +
		"[catref]: </tmp/ref cat.jpg> \"Ref Title\"\n" +
		"[collapsed]: /tmp/collapsed.png\n" +
		"[shortcut]: /tmp/shortcut.webp\n" +
		"[unused]: /tmp/unused.png\n"

	got := ExtractMarkdownImageDestinations(md)
	want := []string{
		brainPath,
		"/tmp/my cat.png",
		"/tmp/single.png",
		"/tmp/paren.png",
		"/tmp/cat(1).png",
		"/tmp/nested.webp",
		"file:///tmp/from%20uri.jpg",
		"/tmp/ref cat.jpg",
		"/tmp/collapsed.png",
		"/tmp/shortcut.webp",
		"https://example.com/cat.png",
		"data:image/png;base64,AQI=",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ExtractMarkdownImageDestinations mismatch:\ngot:  %#v\nwant: %#v", got, want)
	}

	replacements := map[string]string{
		brainPath:              "railgrid-attachment://out-1",
		"/tmp/my cat.png":      "railgrid-attachment://out-2",
		"/tmp/ref cat.jpg":     "railgrid-attachment://out-3",
		"/tmp/collapsed.png":   "railgrid-attachment://out-4",
		"/tmp/shortcut.webp":   "railgrid-attachment://out-5",
		"/tmp/unused.png":      "railgrid-attachment://out-unused",
		"/tmp/fenced.png":      "railgrid-attachment://out-fenced",
		"/tmp/inline-code.png": "railgrid-attachment://out-code",
		"/tmp/escaped.png":     "railgrid-attachment://out-escaped",
	}
	rewritten := RewriteMarkdownImageDestinations(md, replacements)
	wantRewritten := "" +
		"Here is your cat:\n" +
		"![Generated cat](railgrid-attachment://out-1)\n" +
		"![Cat with spaces](railgrid-attachment://out-2 \"Cute cat\")\n" +
		"![Single title](/tmp/single.png 'Title')\n" +
		"![Paren title](/tmp/paren.png (Paren))\n" +
		"![Balanced](/tmp/cat(1).png)\n" +
		"![Nested [alt] text](/tmp/nested.webp)\n" +
		"![File URI](file:///tmp/from%20uri.jpg)\n" +
		"![Ref img][catref]\n" +
		"![Collapsed][]\n" +
		"![Shortcut]\n" +
		"![Duplicate](railgrid-attachment://out-1)\n" +
		"![Remote](https://example.com/cat.png)\n" +
		"![Inline data](data:image/png;base64,AQI=)\n" +
		"Escaped: \\![not an image](/tmp/escaped.png)\n" +
		"Inline code: `![code img](/tmp/inline-code.png)` and ``![dbl](/tmp/dbl.png)``\n" +
		"```markdown\n" +
		"![fenced img](/tmp/fenced.png)\n" +
		"```\n" +
		"   ~~~\n" +
		"![tilde fenced](/tmp/tilde.png)\n" +
		"   ~~~\n" +
		"[catref]: railgrid-attachment://out-3 \"Ref Title\"\n" +
		"[collapsed]: railgrid-attachment://out-4\n" +
		"[shortcut]: railgrid-attachment://out-5\n" +
		"[unused]: /tmp/unused.png\n"
	if rewritten != wantRewritten {
		t.Fatalf("RewriteMarkdownImageDestinations mismatch:\ngot:\n%s\nwant:\n%s", rewritten, wantRewritten)
	}

	titleMD := `![cat](/a/cat.png "title ![fake](/a/fake.png)")`
	if gotTitle := ExtractMarkdownImageDestinations(titleMD); !reflect.DeepEqual(gotTitle, []string{"/a/cat.png"}) {
		t.Fatalf("expected only outer image destination, got %#v", gotTitle)
	}
	gotTitleRewritten := RewriteMarkdownImageDestinations(titleMD, map[string]string{
		"/a/cat.png":  "railgrid-attachment://out-cat",
		"/a/fake.png": "railgrid-attachment://out-fake",
	})
	wantTitleRewritten := `![cat](railgrid-attachment://out-cat "title ![fake](/a/fake.png)")`
	if gotTitleRewritten != wantTitleRewritten {
		t.Fatalf("title rewrite mismatch:\ngot:  %s\nwant: %s", gotTitleRewritten, wantTitleRewritten)
	}
}

func TestMarkdownScannerLinearOnAdversarialInput(t *testing.T) {
	// Many unmatched "![" tokens should not trigger quadratic bracket rescans.
	unmatched := strings.Repeat("![", 20000) + "]![ok](/a/ok.png)"
	if got := ExtractMarkdownImageDestinations(unmatched); !reflect.DeepEqual(got, []string{"/a/ok.png"}) {
		t.Fatalf("unmatched brackets: got %#v, want [/a/ok.png]", got)
	}
	// Many balanced backtick runs should also scan linearly and keep trailing image.
	balancedTicks := strings.Repeat("` ", 10000) + "![ok](/a/ok.png)"
	if got := ExtractMarkdownImageDestinations(balancedTicks); !reflect.DeepEqual(got, []string{"/a/ok.png"}) {
		t.Fatalf("balanced ticks: got %#v, want [/a/ok.png]", got)
	}
	var oddTicks strings.Builder
	for i := 1; i <= 200; i++ {
		oddTicks.WriteString(strings.Repeat("`", i))
		oddTicks.WriteByte(' ')
	}
	oddTicks.WriteString("![ok](/a/ok.png)")
	if got := ExtractMarkdownImageDestinations(oddTicks.String()); !reflect.DeepEqual(got, []string{"/a/ok.png"}) {
		t.Fatalf("odd unmatched ticks: got %#v, want [/a/ok.png]", got)
	}
	// Oversized input is skipped cleanly.
	huge := strings.Repeat("a", MaxReplyMediaMarkdownBytes) + "![ok](/a/ok.png)"
	if got := ExtractMarkdownImageDestinations(huge); got != nil {
		t.Fatalf("expected nil for oversized input, got %#v", got)
	}
	if got := RewriteMarkdownImageDestinations(huge, map[string]string{"/a/ok.png": "railgrid-attachment://out-1"}); got != huge {
		t.Fatal("expected oversized input to be returned unchanged")
	}
}
