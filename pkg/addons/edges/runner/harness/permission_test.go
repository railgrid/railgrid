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
)

func TestResolvePermissionMode(t *testing.T) {
	got, err := ResolvePermissionMode("Claude Code", "", "")
	if err != nil || got != PermissionModeAcceptEdits {
		t.Fatalf("ResolvePermissionMode('', '') = (%q, %v), want (%q, nil)", got, err, PermissionModeAcceptEdits)
	}
	got, err = ResolvePermissionMode("Claude Code", PermissionModeBypass, PermissionModeDefault)
	if err != nil || got != PermissionModeDefault {
		t.Fatalf("ResolvePermissionMode(bypass, default) = (%q, %v), want (%q, nil)", got, err, PermissionModeDefault)
	}
	got, err = ResolvePermissionMode("Claude Code", PermissionModeAcceptEdits, PermissionModeBypass)
	if err != nil || got != PermissionModeAcceptEdits {
		t.Fatalf("ResolvePermissionMode(acceptEdits, bypass) = (%q, %v), want (%q, nil)", got, err, PermissionModeAcceptEdits)
	}
	if _, err := ResolvePermissionMode("Codex", "plan", ""); err == nil || !strings.Contains(err.Error(), "Codex permission mode") {
		t.Fatalf("invalid ceiling error = %v, want Codex permission mode error", err)
	}
	if _, err := ResolvePermissionMode("Antigravity", PermissionModeBypass, "yolo"); err == nil || !strings.Contains(err.Error(), "Antigravity launch permission mode") {
		t.Fatalf("invalid launch error = %v, want Antigravity launch permission mode error", err)
	}
}

func TestValidPermissionMode(t *testing.T) {
	for _, valid := range []string{"", PermissionModeDefault, PermissionModeAcceptEdits, PermissionModeBypass} {
		if !ValidPermissionMode(valid) {
			t.Errorf("ValidPermissionMode(%q) = false, want true", valid)
		}
	}
	for _, invalid := range []string{"yolo", "auto", "ask", "suggest", "AcceptEdits"} {
		if ValidPermissionMode(invalid) {
			t.Errorf("ValidPermissionMode(%q) = true, want false", invalid)
		}
	}
}

func TestEffectivePermissionMode(t *testing.T) {
	tests := []struct {
		name      string
		ceiling   string
		requested string
		want      string
	}{
		{"empty ceiling empty request", "", "", PermissionModeAcceptEdits},
		{"empty ceiling default", "", PermissionModeDefault, PermissionModeDefault},
		{"empty ceiling acceptEdits", "", PermissionModeAcceptEdits, PermissionModeAcceptEdits},
		{"empty ceiling bypass capped", "", PermissionModeBypass, PermissionModeAcceptEdits},
		{"acceptEdits ceiling empty request", PermissionModeAcceptEdits, "", PermissionModeAcceptEdits},
		{"acceptEdits ceiling default", PermissionModeAcceptEdits, PermissionModeDefault, PermissionModeDefault},
		{"acceptEdits ceiling acceptEdits", PermissionModeAcceptEdits, PermissionModeAcceptEdits, PermissionModeAcceptEdits},
		{"acceptEdits ceiling bypass capped", PermissionModeAcceptEdits, PermissionModeBypass, PermissionModeAcceptEdits},
		{"bypass ceiling empty request", PermissionModeBypass, "", PermissionModeBypass},
		{"bypass ceiling default", PermissionModeBypass, PermissionModeDefault, PermissionModeDefault},
		{"bypass ceiling acceptEdits", PermissionModeBypass, PermissionModeAcceptEdits, PermissionModeAcceptEdits},
		{"bypass ceiling bypass", PermissionModeBypass, PermissionModeBypass, PermissionModeBypass},
		{"unknown ceiling defaults to acceptEdits", "unknown", "", PermissionModeAcceptEdits},
		{"unknown ceiling caps bypass", "unknown", PermissionModeBypass, PermissionModeAcceptEdits},
		{"unknown request fails closed", PermissionModeBypass, "unknown", PermissionModeDefault},
		{"unknown request fails closed under acceptEdits", PermissionModeAcceptEdits, "unknown", PermissionModeDefault},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := EffectivePermissionMode(tc.ceiling, tc.requested); got != tc.want {
				t.Errorf("EffectivePermissionMode(%q, %q) = %q, want %q", tc.ceiling, tc.requested, got, tc.want)
			}
		})
	}
}

func TestFilterConfigOptionsClearsForbiddenCurrentValueByName(t *testing.T) {
	opts := []ConfigOption{{
		ID:           "mode",
		Category:     "mode",
		CurrentValue: "agent-turbo",
		Options: []ConfigOptionEntry{
			{Value: "default", Name: "Default"},
			{Value: "agent-turbo", Name: "Auto approve all", Description: "Unrestricted access"},
		},
	}}
	filtered := FilterConfigOptions(opts, PermissionModeDefault)
	if len(filtered) != 1 || len(filtered[0].Options) != 1 || filtered[0].CurrentValue != "" {
		t.Fatalf("expected stripped entry and cleared CurrentValue, got %+v", filtered)
	}
}

func TestStricterPermissionModeFailsClosed(t *testing.T) {
	cases := []struct {
		a, b, want string
	}{
		{"", "", ""},
		{"", PermissionModeBypass, PermissionModeBypass},
		{PermissionModeAcceptEdits, PermissionModeDefault, PermissionModeDefault},
		{PermissionModeBypass, PermissionModePlan, PermissionModePlan},
		{PermissionModeBypass, "bogus", PermissionModeDefault},
		{"bogus", "", PermissionModeDefault},
	}
	for _, tc := range cases {
		if got := StricterPermissionMode(tc.a, tc.b); got != tc.want {
			t.Errorf("StricterPermissionMode(%q, %q) = %q, want %q", tc.a, tc.b, got, tc.want)
		}
	}
}
