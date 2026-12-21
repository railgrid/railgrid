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

package acp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestParseCapabilitiesSystemPrompt(t *testing.T) {
	claudeCaps := ParseCapabilities(json.RawMessage(`{"agentCapabilities":{"sessionCapabilities":{"systemPrompt":{"mode":{"override":{}}}}}}`))
	if !claudeCaps.SystemPrompt || claudeCaps.AntigravitySystemPrompt || !claudeCaps.SupportsSystemPrompt() {
		t.Fatalf("claude caps = %+v", claudeCaps)
	}
	codexCaps := ParseCapabilities(json.RawMessage(`{"agentCapabilities":{"sessionCapabilities":{"systemPrompt":{}}}}`))
	if !codexCaps.SystemPrompt || codexCaps.AntigravitySystemPrompt || !codexCaps.SupportsSystemPrompt() {
		t.Fatalf("codex caps = %+v", codexCaps)
	}
	agyCaps := ParseCapabilities(json.RawMessage(`{"agentCapabilities":{"_meta":{"antigravity":{"systemPrompt":{"append":true}}}}}`))
	if agyCaps.SystemPrompt || !agyCaps.AntigravitySystemPrompt || !agyCaps.SupportsSystemPrompt() {
		t.Fatalf("antigravity caps = %+v", agyCaps)
	}
	oldCaps := ParseCapabilities(json.RawMessage(`{"agentCapabilities":{"loadSession":true}}`))
	if oldCaps.SupportsSystemPrompt() {
		t.Fatalf("old caps should not advertise systemPrompt: %+v", oldCaps)
	}
}

func TestBuildSystemAndUserPrompts(t *testing.T) {
	stdCaps := Capabilities{SystemPrompt: true}
	sys, user := BuildSystemAndUserPrompts(stdCaps, "You are Railgrid.", "Build a todo app.")
	if !strings.Contains(sys, "You are Railgrid.") || !strings.Contains(sys, strings.TrimSpace(ClarificationPreamble)) {
		t.Fatalf("native systemPrompt missing content: %q", sys)
	}
	if user != "Build a todo app." {
		t.Fatalf("native userPrompt should be clean, got %q", user)
	}

	agyCaps := Capabilities{AntigravitySystemPrompt: true}
	sys, user = BuildSystemAndUserPrompts(agyCaps, "You are Railgrid.", "Fix bug.")
	if !strings.Contains(sys, "You are Railgrid.") || user != "Fix bug." {
		t.Fatalf("antigravity split mismatch: sys=%q user=%q", sys, user)
	}

	oldCaps := Capabilities{}
	sys, user = BuildSystemAndUserPrompts(oldCaps, "You are Railgrid.", "Hello.")
	if sys != "" {
		t.Fatalf("fallback sysPrompt = %q, want empty", sys)
	}
	if !strings.Contains(user, "[standing instructions]\nYou are Railgrid.") ||
		!strings.Contains(user, strings.TrimSpace(ClarificationPreamble)) ||
		!strings.HasSuffix(user, "Hello.") {
		t.Fatalf("fallback userPrompt mismatch: %q", user)
	}
}

func TestOpenSessionSendsNativeSystemPrompt(t *testing.T) {
	t.Run("standard session/new and session/resume", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			sessionID string
			wantMeth  string
		}{
			{name: "new", sessionID: "", wantMeth: "session/new"},
			{name: "resume", sessionID: "s-1", wantMeth: "session/resume"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var gotMethod string
				var gotParams map[string]any
				srv := startPipeServer(t, func(req WireMessage, send func(any)) {
					gotMethod = req.Method
					_ = json.Unmarshal(req.Params, &gotParams)
					send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"sessionId": "s-1"}})
				})
				caps := Capabilities{SystemPrompt: true, ResumeSession: true}
				_, err := OpenSession(context.Background(), srv.conn, caps, OpenSessionParams{
					SessionID:    tc.sessionID,
					Cwd:          "/tmp",
					SystemPrompt: "standing rules",
				}, nil)
				if err != nil {
					t.Fatalf("OpenSession: %v", err)
				}
				if gotMethod != tc.wantMeth {
					t.Fatalf("method = %q, want %q", gotMethod, tc.wantMeth)
				}
				sp, ok := gotParams["systemPrompt"].(map[string]any)
				if !ok || sp["mode"] != "append" {
					t.Fatalf("systemPrompt = %#v, want mode=append", gotParams["systemPrompt"])
				}
				content, _ := sp["content"].([]any)
				if len(content) != 1 {
					t.Fatalf("content = %#v, want 1 text block", sp["content"])
				}
				block, _ := content[0].(map[string]any)
				if block["type"] != "text" || block["text"] != "standing rules" {
					t.Fatalf("content[0] = %#v", block)
				}
			})
		}
	})

	t.Run("antigravity _meta.antigravity.systemPrompt.append", func(t *testing.T) {
		var gotParams map[string]any
		srv := startPipeServer(t, func(req WireMessage, send func(any)) {
			_ = json.Unmarshal(req.Params, &gotParams)
			send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"sessionId": "a-1"}})
		})
		caps := Capabilities{AntigravitySystemPrompt: true}
		_, err := OpenSession(context.Background(), srv.conn, caps, OpenSessionParams{
			Cwd:          "/tmp",
			Meta:         map[string]any{"existing": "keep", "antigravity": map[string]any{"flag": true}},
			SystemPrompt: "agy rules",
		}, nil)
		if err != nil {
			t.Fatalf("OpenSession: %v", err)
		}
		meta, _ := gotParams["_meta"].(map[string]any)
		if meta["existing"] != "keep" {
			t.Fatalf("existing _meta lost: %#v", meta)
		}
		agy, _ := meta["antigravity"].(map[string]any)
		if agy["flag"] != true {
			t.Fatalf("existing _meta.antigravity key lost: %#v", agy)
		}
		sp, _ := agy["systemPrompt"].(map[string]any)
		if sp["append"] != "agy rules" {
			t.Fatalf("_meta.antigravity.systemPrompt = %#v, want append=agy rules", sp)
		}
	})

	t.Run("omits systemPrompt when unsupported", func(t *testing.T) {
		var gotParams map[string]any
		srv := startPipeServer(t, func(req WireMessage, send func(any)) {
			_ = json.Unmarshal(req.Params, &gotParams)
			send(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"sessionId": "o-1"}})
		})
		_, err := OpenSession(context.Background(), srv.conn, Capabilities{}, OpenSessionParams{
			Cwd:          "/tmp",
			SystemPrompt: "should not send",
		}, nil)
		if err != nil {
			t.Fatalf("OpenSession: %v", err)
		}
		if _, exists := gotParams["systemPrompt"]; exists {
			t.Fatalf("unexpected systemPrompt on unsupported server: %#v", gotParams)
		}
		if _, exists := gotParams["_meta"]; exists {
			t.Fatalf("unexpected _meta on unsupported server: %#v", gotParams)
		}
	})
}
