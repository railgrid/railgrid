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

package mcpapps

import (
	"strings"
	"testing"
)

func TestViewInputFiltersCredentialLikeKeys(t *testing.T) {
	got := ViewInput(`{"query":"select 1","apiKey":"must-not-enter-frame","api_key":"x","Authorization":"Bearer y",` +
		`"nested":{"token":"hidden","count":2,"list":[{"password":"p","keep":true}]},"__proto__":{"x":1},"none":null,` +
		`"id":12345678901234567890}`)
	want := `{"id":12345678901234567890,"nested":{"count":2,"list":[{"keep":true}]},"none":null,"query":"select 1"}`
	if got != want {
		t.Fatalf("ViewInput = %s\nwant      %s", got, want)
	}
	for _, leaked := range []string{"apiKey", "api_key", "must-not-enter-frame", "token", "hidden", "password", "Bearer", "__proto__"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("%q reached the app input: %s", leaked, got)
		}
	}
}

func TestViewInputBounds(t *testing.T) {
	for name, raw := range map[string]string{
		"empty":      "",
		"not json":   "not-json",
		"array":      `[1]`,
		"null":       `null`,
		"two values": `{} {}`,
		"too large":  `{"q":"` + strings.Repeat("a", MaxInputBytes) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if got := ViewInput(raw); got != "" {
				t.Fatalf("ViewInput(%s) = %q, want none", name, got)
			}
		})
	}
	deep := strings.Repeat(`{"a":`, 20) + `1` + strings.Repeat(`}`, 20)
	if got := ViewInput(deep); strings.Count(got, `"a"`) > maxInputDepth+1 {
		t.Fatalf("depth was not bounded: %s", got)
	}
}
