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

package seed

import (
	"slices"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/apps/utils/codecommit"
)

func TestScopeCheckout(t *testing.T) {
	raw := codecommit.Checkout{
		Ref:       "main",
		CommitSHA: "abc123",
		Files: []codecommit.CheckoutFile{
			{Path: "README.md", Content: "monorepo root"},
			{Path: "addons/billing/go.mod", Content: "module billing"},
			{Path: "addons/billing/portal/package.json", Content: "{}"},
			{Path: "addons/billing-v2/go.mod", Content: "module billing-v2"},
			{Path: "addons/other/main.go", Content: "package main"},
		},
		Skipped: []string{
			"addons/billing/assets/logo.png (binary)",
			"addons/other/huge.bin (file too large)",
			"(tree truncated by the host: repository has more entries than the tree API returns)",
		},
	}

	// Empty subPath leaves the checkout untouched.
	unscoped, err := ScopeCheckout(raw, "")
	if err != nil {
		t.Fatalf("ScopeCheckout empty: %v", err)
	}
	if len(unscoped.Files) != len(raw.Files) || len(unscoped.Skipped) != len(raw.Skipped) {
		t.Fatalf("empty subPath modified checkout: %+v", unscoped)
	}

	// Valid subPath filters strictly to files beneath it and strips the prefix.
	scoped, err := ScopeCheckout(raw, "addons/billing")
	if err != nil {
		t.Fatalf("ScopeCheckout addons/billing: %v", err)
	}
	var gotPaths []string
	for _, f := range scoped.Files {
		gotPaths = append(gotPaths, f.Path)
	}
	wantPaths := []string{"go.mod", "portal/package.json"}
	if !slices.Equal(gotPaths, wantPaths) {
		t.Errorf("scoped files = %v, want %v", gotPaths, wantPaths)
	}
	wantSkipped := []string{
		"assets/logo.png (binary)",
		"(tree truncated by the host: repository has more entries than the tree API returns)",
	}
	if !slices.Equal(scoped.Skipped, wantSkipped) {
		t.Errorf("scoped skipped = %v, want %v", scoped.Skipped, wantSkipped)
	}

	// Invalid traversal subPaths are rejected.
	for _, bad := range []string{"/addons/billing", "../escape", "addons/../billing", ".", "..", "addons\\billing", "addons/billing/"} {
		if _, err := ScopeCheckout(raw, bad); err == nil {
			t.Errorf("ScopeCheckout(%q) succeeded, want error", bad)
		}
	}
}

func TestCheckoutTruncated(t *testing.T) {
	// Per-file binary / oversized skips do not indicate global truncation.
	if reason, truncated := CheckoutTruncated(codecommit.Checkout{
		Skipped: []string{
			"addons/other/logo.png (binary)",
			"addons/other/huge.bin (file too large)",
		},
	}); truncated {
		t.Errorf("per-file skips falsely reported truncated: %q", reason)
	}

	for name, skipped := range map[string][]string{
		"tree truncated":    {"(tree truncated by the host: repository has more entries than the tree API returns)"},
		"more paths capped": {"addons/a.png (binary)", "(more paths skipped)"},
		"file-count cap":    {"other/file501.go (file-count cap)"},
		"total-size cap":    {"other/large.txt (total-size cap)"},
	} {
		t.Run(name, func(t *testing.T) {
			if reason, truncated := CheckoutTruncated(codecommit.Checkout{Skipped: skipped}); !truncated || reason == "" {
				t.Errorf("CheckoutTruncated(%s) = (%q, %v), want truncated", name, reason, truncated)
			}
		})
	}
}
