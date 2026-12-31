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

package resutil

import (
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestValidateObjectName(t *testing.T) {
	for _, ok := range []string{"repo-1", "my.app_v2", "a"} {
		if err := ValidateObjectName(ok); err != nil {
			t.Errorf("ValidateObjectName(%q) unexpected error: %v", ok, err)
		}
	}
	for _, bad := range []string{"", ".", "..", "a/b", `a\b`, "a?b", "a#b", "a\nb", "a\x00b", "a\x7fb"} {
		if err := ValidateObjectName(bad); err == nil {
			t.Errorf("ValidateObjectName(%q) expected error", bad)
		}
	}
}

func TestFindCondition(t *testing.T) {
	if _, _, _, ok := FindCondition(nil, "Ready"); ok {
		t.Fatal("expected false for nil object")
	}
	u := &unstructured.Unstructured{
		Object: map[string]any{
			"status": map[string]any{
				"conditions": []any{
					"ignored",
					map[string]any{"type": "Ready", "status": "True", "reason": "Synced", "message": "ok"},
				},
			},
		},
	}
	status, reason, msg, ok := FindCondition(u, "Ready")
	if !ok || status != "True" || reason != "Synced" || msg != "ok" {
		t.Fatalf("unexpected condition: ok=%v status=%q reason=%q msg=%q", ok, status, reason, msg)
	}
	if _, _, _, ok := FindCondition(u, "Missing"); ok {
		t.Fatal("expected false for missing condition")
	}
}

func TestParseTimePtr(t *testing.T) {
	if ParseTimePtr("") != nil || ParseTimePtr("not-a-time") != nil {
		t.Fatal("expected nil for empty or invalid timestamp")
	}
	got := ParseTimePtr("2026-12-31T22:00:00.123456Z")
	if got == nil || got.UTC().Format(time.RFC3339Nano) != "2026-12-31T22:00:00.123456Z" {
		t.Fatalf("unexpected RFC3339Nano parse: %v", got)
	}
	got = ParseTimePtr("2026-12-31T22:00:00Z")
	if got == nil || got.UTC().Format(time.RFC3339) != "2026-12-31T22:00:00Z" {
		t.Fatalf("unexpected RFC3339 parse: %v", got)
	}
}
