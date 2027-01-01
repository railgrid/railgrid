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

// Package resutil holds small helpers shared by the typed add-on SDK clients.
package resutil

import (
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ValidateObjectName rejects empty names, dot segments, path separators,
// query/fragment delimiters, and ASCII control characters before building
// apiserver or virtual-workspace URLs.
func ValidateObjectName(name string) error {
	if name == "" || name == "." || name == ".." {
		return fmt.Errorf("invalid object name %q", name)
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r == '?' || r == '#' || r < 0x20 || r == 0x7f {
			return fmt.Errorf("invalid object name %q", name)
		}
	}
	return nil
}

// FindCondition returns the status, reason, and message for condType in
// obj.status.conditions.
func FindCondition(obj *unstructured.Unstructured, condType string) (status, reason, message string, found bool) {
	if obj == nil {
		return "", "", "", false
	}
	conditions, ok, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	if !ok {
		return "", "", "", false
	}
	for _, raw := range conditions {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := m["type"].(string); t == condType {
			status, _ = m["status"].(string)
			reason, _ = m["reason"].(string)
			message, _ = m["message"].(string)
			return status, reason, message, true
		}
	}
	return "", "", "", false
}

// ParseTimePtr parses an RFC3339Nano or RFC3339 timestamp string, returning nil
// when raw is empty or unparseable.
func ParseTimePtr(raw string) *time.Time {
	if raw == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return nil
		}
	}
	return &t
}
