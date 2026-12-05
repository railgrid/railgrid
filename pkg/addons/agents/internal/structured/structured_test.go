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

package structured

import (
	"encoding/json"
	"strings"
	"testing"
)

const schema = `{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`

func TestValidateSchema(t *testing.T) {
	if err := ValidateSchema(json.RawMessage(schema)); err != nil {
		t.Fatalf("a plain schema: %v", err)
	}
	for name, raw := range map[string]string{
		"not JSON":  `{`,
		"reference": `{"$ref":"https://example.com/s.json"}`,
		"too large": `{"description":"` + strings.Repeat("x", MaxSchemaBytes) + `"}`,
		"too deep":  strings.Repeat(`{"items":`, 20) + `{}` + strings.Repeat(`}`, 20),
	} {
		if err := ValidateSchema(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestJudge(t *testing.T) {
	for _, tc := range []struct {
		answer string
		state  string
	}{
		{`{"ok":true}`, Valid},
		{"```json\n{\"ok\":false}\n```", Valid},
		{"", Missing},
		{`not json`, Invalid},
		{`{"ok":"yes"}`, Invalid},
		{`{}`, Invalid},
	} {
		v, err := Judge(json.RawMessage(schema), tc.answer)
		if v.State != tc.state || (tc.state == Valid) != (err == nil) {
			t.Errorf("Judge(%q) = %+v, %v; want %s", tc.answer, v, err, tc.state)
		}
		if tc.state == Valid && (v.Digest == "" || v.Size == 0) {
			t.Errorf("Judge(%q): a valid verdict without its digest: %+v", tc.answer, v)
		}
		if err != nil && strings.Contains(err.Error(), "yes") {
			t.Errorf("the error quotes the answer: %v", err)
		}
	}
}

func TestTask(t *testing.T) {
	if got := Task("do it", nil); got != "do it" {
		t.Errorf("no schema changed the task: %q", got)
	}
	if got := Task("do it", json.RawMessage(`{ "type" : "object" }`)); !strings.Contains(got, `{"type":"object"}`) || !strings.HasPrefix(got, "do it") {
		t.Errorf("Task = %q", got)
	}
}
