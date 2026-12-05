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

package templates

import (
	"regexp"
	"strings"
)

// placeholderRE is {{key}}, inner whitespace allowed. The console's
// instantiator uses the same expression.
var placeholderRE = regexp.MustCompile(`\{\{\s*([A-Za-z][A-Za-z0-9_]*)\s*\}\}`)

// placeholders is the distinct keys s refers to, in order of first use.
func placeholders(s string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range placeholderRE.FindAllStringSubmatch(s, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

// render substitutes every placeholder of s with a value. An unknown key is
// left as it is: Validate leaves none in a catalog template.
func render(s string, values map[string]string) string {
	return placeholderRE.ReplaceAllStringFunc(s, func(m string) string {
		if v, ok := values[placeholderRE.FindStringSubmatch(m)[1]]; ok {
			return v
		}
		return m
	})
}

// ListItems is a list parameter's items: one per line, trimmed, blank lines
// dropped.
func ListItems(raw string) []string {
	var out []string
	for line := range strings.SplitSeq(raw, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// renderList is a list parameter in prose: a markdown bullet list.
func renderList(raw string) string {
	items := ListItems(raw)
	for i := range items {
		items[i] = "- " + items[i]
	}
	return strings.Join(items, "\n")
}

// textFields is every string of a template that may carry a placeholder:
// what Validate scans and Instantiate renders.
func textFields(t *Template) []*string {
	fields := []*string{&t.Spec.Agent.Description, &t.Spec.Agent.SystemPrompt}
	for i := range t.Spec.Schedules {
		s := &t.Spec.Schedules[i].Spec
		fields = append(fields, &s.Schedule, &s.TimeZone, &s.Task, &s.Checklist)
	}
	return fields
}
