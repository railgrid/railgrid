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

package model

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

func anthropic(name, url string) resolve.Settings {
	s := settings(name, url, aiv1alpha1.ModelWireMessages)
	s.Type, s.ModelID = aiv1alpha1.ModelProviderAnthropic, name
	s.InputPerMillion, s.OutputPerMillion = "3", "15"
	return s
}

// thinkingThenCall is a response that thinks, says something and calls a
// tool, the way the Messages API streams one.
func thinkingThenCall() func(http.ResponseWriter) {
	return sse(
		`{"type":"message_start","message":{"usage":{"input_tokens":100,"cache_read_input_tokens":50,"cache_creation_input_tokens":10,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"look first"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-1"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"opaque"}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`,
		`{"type":"ping"}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"Let me "}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"look."}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"toolu_1","name":"look","input":{}}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"{\"q\":"}}`,
		`{"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"\"x\"}"}}`,
		`{"type":"content_block_stop","index":3}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":40}}`,
		`{"type":"message_stop"}`,
	)
}

func answer(text string) func(http.ResponseWriter) {
	return sse(
		`{"type":"message_start","message":{"usage":{"input_tokens":10,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"`+text+`"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
		`{"type":"message_stop"}`,
	)
}

func TestMessagesWire(t *testing.T) {
	f := &fake{replies: []func(http.ResponseWriter){thinkingThenCall()}}
	c, err := New([]resolve.Settings{anthropic("claude-x", serve(t, f))}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var text, thought strings.Builder
	resp, err := c.Stream(context.Background(), request(), func(d Delta) { text.WriteString(d.Text); thought.WriteString(d.Reasoning) })
	if err != nil {
		t.Fatal(err)
	}
	if resp.Content != "Let me look." || text.String() != "Let me look." || resp.Reasoning != "look first" || thought.String() != "look first" {
		t.Fatalf("response %+v, streamed %q / %q", resp, text.String(), thought.String())
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0] != (runtime.ToolCall{ID: "toolu_1", Name: "look", Arguments: `{"q":"x"}`}) {
		t.Fatalf("tool calls %+v", resp.ToolCalls)
	}
	// Input is every token read, cache included: 100 + 50 + 10. Priced at
	// $3/M with reads at a tenth and writes at a quarter more: 3 * (100 + 5 +
	// 12.5) + 15 * 40 = 952.5 micro-dollars.
	if resp.Usage != (assistant.Usage{InputTokens: 160, OutputTokens: 40, CacheReadTokens: 50, CacheWriteTokens: 10, USDMicros: 952, Completeness: assistant.UsageComplete, CostBasis: assistant.CostCatalogEstimate}) {
		t.Fatalf("usage %+v", resp.Usage)
	}
	var cont continuation
	if err := json.Unmarshal(resp.Continuation, &cont); err != nil || cont.Model != "claude-x" || len(cont.Blocks) != 2 {
		t.Fatalf("continuation %s: %v", resp.Continuation, err)
	}
	if !strings.Contains(string(cont.Blocks[0]), `"signature":"sig-1"`) || !strings.Contains(string(cont.Blocks[1]), `"redacted_thinking"`) {
		t.Fatalf("continuation blocks %s", resp.Continuation)
	}

	h, body := f.headers[0], f.bodies[0]
	if f.paths[0] != "/v1/messages" || h.Get("x-api-key") != "key" || h.Get("anthropic-version") != anthropicVersion ||
		h.Get("Authorization") != "" || h.Get("anthropic-beta") != "" {
		t.Fatalf("request %s %v", f.paths[0], h)
	}
	tools := body["tools"].([]any)
	systemBlocks, ok := body["system"].([]any)
	if !ok || len(systemBlocks) != 1 || systemBlocks[0].(map[string]any)["text"] != "be brief" ||
		systemBlocks[0].(map[string]any)["cache_control"].(map[string]any)["type"] != "ephemeral" {
		t.Fatalf("system %v", body["system"])
	}
	if body["model"] != "claude-x" || body["stream"] != true || body["max_tokens"] != float64(defaultMaxTokens) ||
		body["thinking"] != nil || body["output_config"] != nil || tools[0].(map[string]any)["input_schema"] == nil ||
		tools[0].(map[string]any)["cache_control"].(map[string]any)["type"] != "ephemeral" {
		t.Fatalf("body %v", body)
	}
	msgBlocks := body["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if msgBlocks[0].(map[string]any)["cache_control"].(map[string]any)["type"] != "ephemeral" {
		t.Fatalf("message block %v missing cache_control", msgBlocks[0])
	}
}

// A tool round sends the thinking blocks back, first in the assistant
// message that made the calls, and the call's result in the user message
// after it; a model other than the one that signed them is sent none.
func TestMessagesThinkingCarriedAcrossToolRounds(t *testing.T) {
	f := &fake{replies: []func(http.ResponseWriter){thinkingThenCall(), answer("done"), answer("done")}}
	url := serve(t, f)
	c, err := New([]resolve.Settings{anthropic("claude-x", url)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	req := request()
	first, err := c.Stream(context.Background(), req, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Messages = append(req.Messages,
		runtime.Message{Role: runtime.RoleAssistant, Content: first.Content, ToolCalls: first.ToolCalls, Continuation: first.Continuation},
		runtime.Message{Role: runtime.RoleTool, ToolCallID: "toolu_1", Name: "look", Content: "seen"},
		runtime.Message{Role: runtime.RoleUser, Content: "and then?"},
	)
	if resp, err := c.Stream(context.Background(), req, nil); err != nil || resp.Content != "done" || resp.Continuation != nil {
		t.Fatalf("second response %+v: %v", resp, err)
	}
	messages := f.bodies[1]["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("messages %v", messages)
	}
	assistantBlocks := messages[1].(map[string]any)["content"].([]any)
	var types []string
	for _, b := range assistantBlocks {
		types = append(types, b.(map[string]any)["type"].(string))
	}
	if strings.Join(types, ",") != "thinking,redacted_thinking,text,tool_use" || assistantBlocks[0].(map[string]any)["signature"] != "sig-1" {
		t.Fatalf("assistant blocks %v", assistantBlocks)
	}
	if input := assistantBlocks[3].(map[string]any)["input"].(map[string]any); input["q"] != "x" {
		t.Fatalf("tool input %v", input)
	}
	userBlocks := messages[2].(map[string]any)["content"].([]any)
	if len(userBlocks) != 2 || userBlocks[0].(map[string]any)["type"] != "tool_result" || userBlocks[0].(map[string]any)["tool_use_id"] != "toolu_1" ||
		userBlocks[1].(map[string]any)["text"] != "and then?" {
		t.Fatalf("user blocks %v", userBlocks)
	}

	other, err := New([]resolve.Settings{anthropic("claude-y", url)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Stream(context.Background(), req, nil); err != nil {
		t.Fatal(err)
	}
	blocks := f.bodies[2]["messages"].([]any)[1].(map[string]any)["content"].([]any)
	if len(blocks) != 2 || blocks[0].(map[string]any)["type"] != "text" {
		t.Fatalf("another model was sent %v", blocks)
	}
}

func TestMessagesThinkingAndEffort(t *testing.T) {
	for _, tc := range []struct {
		model, effort string
		maxTokens     float64
		thinking      string
		budget        float64
		beta          bool
	}{
		{model: "claude-opus-5-5", maxTokens: defaultMaxTokens, thinking: "adaptive", beta: true},
		{model: "claude-sonnet-4-6", effort: "high", maxTokens: defaultMaxTokens, thinking: "adaptive"},
		{model: "claude-opus-4-5", effort: "medium", maxTokens: defaultMaxTokens, thinking: "enabled", budget: maxThinkingBudget},
		{model: "claude-sonnet-4-5", effort: "max", maxTokens: defaultMaxTokensHighEffort},
	} {
		t.Run(tc.model, func(t *testing.T) {
			f := &fake{replies: []func(http.ResponseWriter){answer("ok")}}
			s := anthropic(tc.model, serve(t, f))
			s.ReasoningEffort = tc.effort
			c, err := New([]resolve.Settings{s}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Stream(context.Background(), request(), nil); err != nil {
				t.Fatal(err)
			}
			body := f.bodies[0]
			if body["max_tokens"] != tc.maxTokens || (f.headers[0].Get("anthropic-beta") == thinkingBindingBeta) != tc.beta {
				t.Fatalf("body %v headers %v", body, f.headers[0])
			}
			thinking, _ := body["thinking"].(map[string]any)
			if tc.thinking == "" && thinking != nil || tc.thinking != "" && (thinking["type"] != tc.thinking || tc.budget != 0 && thinking["budget_tokens"] != tc.budget) {
				t.Fatalf("thinking %v", thinking)
			}
			if tc.beta && thinking["block_binding"] == nil {
				t.Fatalf("thinking %v binds no blocks", thinking)
			}
			effort, _ := body["output_config"].(map[string]any)
			if tc.effort == "" && effort != nil || tc.effort != "" && effort["effort"] != tc.effort {
				t.Fatalf("output_config %v", effort)
			}
		})
	}
}

func TestMessagesFailures(t *testing.T) {
	t.Run("overloaded is retried, in the stream and over HTTP", func(t *testing.T) {
		f := &fake{replies: []func(http.ResponseWriter){
			status(529, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`),
			sse(`{"type":"message_start","message":{"usage":{"input_tokens":1}}}`, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`),
			answer("ok"),
		}}
		c, err := New([]resolve.Settings{anthropic("claude-x", serve(t, f))}, Options{Backoff: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		if resp, err := c.Stream(context.Background(), request(), nil); err != nil || resp.Content != "ok" || f.calls.Load() != 3 {
			t.Fatalf("response %+v err %v after %d calls", resp, err, f.calls.Load())
		}
	})
	t.Run("a long prompt is an overflow, not fallen over", func(t *testing.T) {
		primary := &fake{replies: []func(http.ResponseWriter){
			status(400, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`),
		}}
		secondary := &fake{}
		c, err := New([]resolve.Settings{anthropic("a", serve(t, primary)), anthropic("b", serve(t, secondary))}, Options{Backoff: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Stream(context.Background(), request(), nil)
		var overflow *OverflowError
		if !errors.As(err, &overflow) || secondary.calls.Load() != 0 {
			t.Fatalf("err %v, secondary %d", err, secondary.calls.Load())
		}
	})
	t.Run("a stream cut after the first token is not fallen over", func(t *testing.T) {
		primary := &fake{replies: []func(http.ResponseWriter){sse(
			`{"type":"message_start","message":{"usage":{"input_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"half"}}`,
		)}}
		secondary := &fake{}
		c, err := New([]resolve.Settings{anthropic("a", serve(t, primary)), anthropic("b", serve(t, secondary))}, Options{Backoff: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Stream(context.Background(), request(), nil); !errors.Is(err, io.ErrUnexpectedEOF) || secondary.calls.Load() != 0 {
			t.Fatalf("err %v, secondary %d", err, secondary.calls.Load())
		}
	})
	t.Run("a bad key falls over to the next model", func(t *testing.T) {
		primary := &fake{replies: []func(http.ResponseWriter){
			status(401, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`),
		}}
		secondary := &fake{replies: []func(http.ResponseWriter){answer("ok")}}
		c, err := New([]resolve.Settings{anthropic("a", serve(t, primary)), anthropic("b", serve(t, secondary))}, Options{Backoff: time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		if resp, err := c.Stream(context.Background(), request(), nil); err != nil || resp.Model != "b" || primary.calls.Load() != 1 {
			t.Fatalf("response %+v err %v after %d primary calls", resp, err, primary.calls.Load())
		}
	})
}

func TestMessagesBase(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.anthropic.com/v1":  "https://api.anthropic.com/v1",
		"https://api.anthropic.com/":    "https://api.anthropic.com/v1",
		"http://gateway:8080/anthropic": "http://gateway:8080/anthropic",
	} {
		if got := messagesBase(resolve.Settings{BaseURL: in}); got != want {
			t.Errorf("messagesBase(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAnthropicDefaultsToMessages(t *testing.T) {
	if w := aiv1alpha1.ModelProviderAnthropic.DefaultWire(); w != aiv1alpha1.ModelWireMessages {
		t.Fatalf("anthropic's default wire is %q", w)
	}
}

func countCacheControl(v any) int {
	switch x := v.(type) {
	case map[string]any:
		n := 0
		if cc, ok := x["cache_control"].(map[string]any); ok && cc["type"] == "ephemeral" {
			n++
		}
		for _, val := range x {
			n += countCacheControl(val)
		}
		return n
	case []any:
		n := 0
		for _, item := range x {
			n += countCacheControl(item)
		}
		return n
	default:
		return 0
	}
}

func TestMessagesPromptCaching(t *testing.T) {
	s := anthropic("claude-x", "https://api.anthropic.com")
	thinkingCont, _ := json.Marshal(continuation{
		Model:  "claude-x",
		Blocks: []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":"hmm","signature":"sig-1"}`)},
	})

	t.Run("static system, dynamic system, last tool, and trailing non-thinking block", func(t *testing.T) {
		req := Request{
			System:        []string{"static-1"},
			DynamicSystem: []string{"turn-ts: 123"},
			Messages: []runtime.Message{
				{Role: runtime.RoleSystem, Content: "static-2"},
				{Role: runtime.RoleUser, Content: "first"},
				{Role: runtime.RoleAssistant, Content: "calling", ToolCalls: []runtime.ToolCall{{ID: "t1", Name: "a", Arguments: "{}"}}},
				{Role: runtime.RoleTool, ToolCallID: "t1", Name: "a", Content: "result-1"},
				{Role: runtime.RoleAssistant, Continuation: thinkingCont},
			},
			Tools: []ToolSpec{
				{Name: "a", Schema: json.RawMessage(`{"type":"object"}`)},
				{Name: "b", Schema: json.RawMessage(`{"type":"object"}`)},
			},
		}
		body, _, err := messagesBody(s, req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		if got := countCacheControl(m); got != 3 || got > 4 {
			t.Fatalf("cache_control count = %d, want 3 (<=4): %s", got, raw)
		}

		sys := m["system"].([]any)
		if len(sys) != 1 {
			t.Fatalf("system = %v, want 1 static block", sys)
		}
		staticBlock := sys[0].(map[string]any)
		if staticBlock["text"] != "static-1\n\nstatic-2" || staticBlock["cache_control"].(map[string]any)["type"] != "ephemeral" {
			t.Fatalf("static block = %v", staticBlock)
		}

		tools := m["tools"].([]any)
		if tools[0].(map[string]any)["cache_control"] != nil || tools[1].(map[string]any)["cache_control"].(map[string]any)["type"] != "ephemeral" {
			t.Fatalf("tools = %v", tools)
		}

		msgs := m["messages"].([]any)
		// msg 2 is tool_result (should be marked), msg 3 is thinking-only assistant (must NOT be marked),
		// msg 4 is trailing volatile <turn_context> user message (must NOT be marked).
		toolResult := msgs[2].(map[string]any)["content"].([]any)[0].(map[string]any)
		if toolResult["type"] != "tool_result" || toolResult["cache_control"].(map[string]any)["type"] != "ephemeral" {
			t.Fatalf("tool_result = %v", toolResult)
		}
		thinkingBlock := msgs[3].(map[string]any)["content"].([]any)[0].(map[string]any)
		if thinkingBlock["type"] != "thinking" || thinkingBlock["cache_control"] != nil {
			t.Fatalf("thinking block = %v", thinkingBlock)
		}
		if len(msgs) != 5 {
			t.Fatalf("messages = %v, want 5", msgs)
		}
		turnCtxMsg := msgs[4].(map[string]any)
		turnCtxBlock := turnCtxMsg["content"].([]any)[0].(map[string]any)
		if turnCtxMsg["role"] != "user" || turnCtxBlock["text"] != "<turn_context>\nturn-ts: 123\n</turn_context>" || turnCtxBlock["cache_control"] != nil {
			t.Fatalf("turn context block = %v", turnCtxMsg)
		}

		// Changing DynamicSystem between turns leaves [tools, system, prior messages] byte-identical.
		req2 := req
		req2.DynamicSystem = []string{"turn-ts: 456"}
		body2, _, err := messagesBody(s, req2)
		if err != nil {
			t.Fatal(err)
		}
		raw2, _ := json.Marshal(body2)
		var m2 map[string]any
		_ = json.Unmarshal(raw2, &m2)
		b1Sys, _ := json.Marshal(m["system"])
		b2Sys, _ := json.Marshal(m2["system"])
		b1Tools, _ := json.Marshal(m["tools"])
		b2Tools, _ := json.Marshal(m2["tools"])
		b1Prior, _ := json.Marshal(m["messages"].([]any)[:4])
		b2Prior, _ := json.Marshal(m2["messages"].([]any)[:4])
		if string(b1Sys) != string(b2Sys) || string(b1Tools) != string(b2Tools) || string(b1Prior) != string(b2Prior) {
			t.Fatalf("prefix changed when DynamicSystem changed")
		}
	})

	t.Run("trailing tool_use and image blocks are cacheable", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			messages []runtime.Message
			wantType string
		}{
			{
				name: "tool_use",
				messages: []runtime.Message{
					{Role: runtime.RoleUser, Content: "go"},
					{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "c1", Name: "a", Arguments: "{}"}}},
				},
				wantType: "tool_use",
			},
			{
				name: "image",
				messages: []runtime.Message{
					{Role: runtime.RoleUser, Content: "look", Images: []runtime.Image{{MediaType: "image/png", Data: []byte("png")}}},
				},
				wantType: "image",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if tc.name == "image" {
					tc.messages[0].Content = ""
				}
				body, _, err := messagesBody(s, Request{Messages: tc.messages})
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := json.Marshal(body)
				var m map[string]any
				_ = json.Unmarshal(raw, &m)
				msgs := m["messages"].([]any)
				lastMsg := msgs[len(msgs)-1].(map[string]any)["content"].([]any)
				lastBlock := lastMsg[len(lastMsg)-1].(map[string]any)
				if lastBlock["type"] != tc.wantType || lastBlock["cache_control"].(map[string]any)["type"] != "ephemeral" {
					t.Fatalf("last block = %v, want %s with cache_control", lastBlock, tc.wantType)
				}
			})
		}
	})

	t.Run("empty tool_result blocks are skipped by markLastCacheableMessageBlock", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			content any
		}{
			{name: "empty string", content: ""},
			{name: "whitespace string", content: "   \n\t"},
			{name: "empty slice", content: []any{}},
			{name: "nil content", content: nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				msgs := []messagesMessage{
					{Role: "user", Content: []any{textBlock{Type: "text", Text: "prior"}}},
					{Role: "user", Content: []any{toolResultBlock{Type: "tool_result", ToolUseID: "t1", Content: tc.content}}},
				}
				markLastCacheableMessageBlock(msgs)
				emptyTR := msgs[1].Content[0].(toolResultBlock)
				if emptyTR.CacheControl != nil {
					t.Fatalf("empty tool_result received cache_control: %+v", emptyTR)
				}
				prior := msgs[0].Content[0].(textBlock)
				if prior.CacheControl == nil || prior.CacheControl.Type != "ephemeral" {
					t.Fatalf("prior textBlock missing cache_control: %+v", prior)
				}
			})
		}
	})

	t.Run("dynamic system without static system goes to uncached trailing turn_context", func(t *testing.T) {
		body, _, err := messagesBody(s, Request{DynamicSystem: []string{"volatile"}})
		if err != nil {
			t.Fatal(err)
		}
		if len(body.System) != 0 {
			t.Fatalf("system = %+v, want empty", body.System)
		}
		if len(body.Messages) != 1 || body.Messages[0].Role != "user" {
			t.Fatalf("messages = %+v, want 1 trailing user message", body.Messages)
		}
		tb, ok := body.Messages[0].Content[0].(textBlock)
		if !ok || tb.Text != "<turn_context>\nvolatile\n</turn_context>" || tb.CacheControl != nil {
			t.Fatalf("turn context block = %+v", body.Messages[0].Content[0])
		}
	})
}

func TestMessagesStopReasons(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want StopReason
	}{
		{raw: "end_turn", want: StopReasonEndTurn},
		{raw: "stop_sequence", want: StopReasonEndTurn},
		{raw: "tool_use", want: StopReasonToolUse},
		{raw: "max_tokens", want: StopReasonMaxTokens},
		{raw: "model_context_window_exceeded", want: StopReasonMaxTokens},
		{raw: "refusal", want: StopReasonRefusal},
		{raw: "unknown_future_reason", want: ""},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			f := &fake{replies: []func(http.ResponseWriter){sse(
				`{"type":"message_start","message":{"usage":{"input_tokens":5,"output_tokens":1}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"message_delta","delta":{"stop_reason":"`+tc.raw+`"},"usage":{"output_tokens":2}}`,
				`{"type":"message_stop"}`,
			)}}
			c, err := New([]resolve.Settings{anthropic("claude-x", serve(t, f))}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			resp, err := c.Stream(context.Background(), request(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StopReason != tc.want {
				t.Fatalf("StopReason = %q, want %q", resp.StopReason, tc.want)
			}
		})
	}
}

func TestMessagesEmptyDeltasDoNotStartStream(t *testing.T) {
	primary := &fake{replies: []func(http.ResponseWriter){sse(
		`{"type":"message_start","message":{"usage":{"input_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":""}}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":""}}`,
	)}}
	secondary := &fake{replies: []func(http.ResponseWriter){answer("recovered")}}
	c, err := New([]resolve.Settings{anthropic("a", serve(t, primary)), anthropic("b", serve(t, secondary))}, Options{MaxRetries: -1})
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	resp, err := c.Stream(context.Background(), request(), func(Delta) { calls++ })
	if err != nil || resp.Model != "b" || resp.Content != "recovered" || calls != 1 {
		t.Fatalf("resp %+v err %v deltaCalls=%d, want fallback to b with 1 delta", resp, err, calls)
	}
}
