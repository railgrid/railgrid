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

package main

import (
	"strings"
	"testing"
)

// TestTagSet covers the shapes git actually emits: `git tag -l` prints bare
// names, `git ls-remote --tags` prints "<sha>\trefs/tags/<name>" and repeats
// annotated tags with a "^{}" suffix for the dereferenced commit.
func TestTagSet(t *testing.T) {
	tests := []struct {
		name string
		out  string
		trim string
		want []string
		miss []string
	}{
		{
			name: "git tag -l",
			out:  "v0.1.0\nauth-node/v0.1.1\n\n  actions-node/v0.3.0  \n",
			want: []string{"v0.1.0", "auth-node/v0.1.1", "actions-node/v0.3.0"},
			miss: []string{"", "v0.2.0"},
		},
		{
			name: "ls-remote strips sha and deref suffix",
			out: "3f9bdca\trefs/tags/auth-node/v0.1.1\n" +
				"b01a9a1\trefs/tags/v0.1.0\n" +
				"6a153a7\trefs/tags/v0.1.0^{}\n",
			trim: "refs/tags/",
			want: []string{"auth-node/v0.1.1", "v0.1.0"},
			miss: []string{"v0.1.0^{}", "refs/tags/v0.1.0"},
		},
		{
			name: "non-tag refs are ignored",
			out:  "3f9bdca\trefs/heads/main\nb01a9a1\trefs/tags/v0.1.0\n",
			trim: "refs/tags/",
			want: []string{"v0.1.0"},
			miss: []string{"refs/heads/main", "main"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tagSet(tc.out, tc.trim)
			for _, w := range tc.want {
				if !got[w] {
					t.Errorf("tagSet missing %q; got %v", w, got)
				}
			}
			for _, m := range tc.miss {
				if got[m] {
					t.Errorf("tagSet unexpectedly contains %q", m)
				}
			}
			if len(got) != len(tc.want) {
				t.Errorf("tagSet size = %d, want %d (%v)", len(got), len(tc.want), got)
			}
		})
	}
}

// TestMultipleComponentTargets covers the argument parsing that lets a run name
// several components: the pseudo-targets stay exclusive, and anything that is
// not a component is rejected before a tag is created.
func TestMultipleComponentTargets(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"all is exclusive", []string{"all", "platform", "--dry-run"}, "`all` already covers every component"},
		{"current is exclusive", []string{"current", "platform"}, "`current` prints every component's latest tag"},
		{"unknown component", []string{"platform", "bogus", "--dry-run"}, `unknown component "bogus"`},
		{"flags only", []string{"--dry-run"}, "no component given"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := run(tc.args)
			if err == nil {
				t.Fatalf("run(%q) = nil, want error containing %q", tc.args, tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("run(%q) = %v, want error containing %q", tc.args, err, tc.want)
			}
		})
	}
}

// TestParseVersion: the platform's prefix is a bare "v", which tags that are
// not versions start with too.
func TestParseVersion(t *testing.T) {
	for in, want := range map[string]string{
		"v0.3.1":        "v0.3.1",
		"v1.2.3-rc.1":   "v1.2.3-rc.1",
		"v2.finalizers": "",
		"v1.2":          "",
		"vfoo":          "",
	} {
		got := ""
		if v, ok := parseVersion(in); ok {
			got = v.String()
		}
		if got != want {
			t.Errorf("parseVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestComponentsHaveDistinctPrefixes keeps one tag from belonging to two
// release lines, and componentOrder in step with components.
func TestComponentsHaveDistinctPrefixes(t *testing.T) {
	if len(componentOrder) != len(components) {
		t.Fatalf("componentOrder has %d entries, components %d", len(componentOrder), len(components))
	}
	seen := map[string]string{}
	for _, name := range componentOrder {
		comp, ok := components[name]
		if !ok {
			t.Fatalf("%s is in componentOrder but not in components", name)
		}
		if other, dup := seen[comp.prefix]; dup {
			t.Fatalf("%s and %s share the tag prefix %q", name, other, comp.prefix)
		}
		seen[comp.prefix] = name
	}
}
