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
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
	sdkmetrics "github.com/railgrid/railgrid/pkg/addons/sdk/metrics"
)

// fake is an OpenAI-shaped server that answers each request with the next
// scripted reply and records what it was sent.
type fake struct {
	t       *testing.T
	replies []func(w http.ResponseWriter)
	calls   atomic.Int32
	bodies  []map[string]any
	paths   []string
	headers []http.Header
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer key" && r.Header.Get("x-api-key") != "key" {
		f.t.Errorf("request without the key: %q", r.Header.Get("Authorization"))
	}
	f.headers = append(f.headers, r.Header.Clone())
	var body map[string]any
	data, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(data, &body)
	f.bodies = append(f.bodies, body)
	f.paths = append(f.paths, r.URL.Path)
	n := int(f.calls.Add(1)) - 1
	if n >= len(f.replies) {
		http.Error(w, "no more replies", http.StatusTeapot)
		return
	}
	f.replies[n](w)
}

func sse(events ...string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range events {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", e)
			w.(http.Flusher).Flush()
		}
	}
}

func status(code int, body string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
}

func settings(name, url string, wire aiv1alpha1.ModelWire) resolve.Settings {
	return resolve.Settings{
		Model: name, Provider: "p", Type: aiv1alpha1.ModelProviderOpenAICompatible, BaseURL: url,
		ModelID: name + "-id", Wire: wire, APIKey: "key",
		InputPerMillion: "2.50", OutputPerMillion: "10",
	}
}

func serve(t *testing.T, f *fake) string {
	f.t = t
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

func request() Request {
	return Request{
		System:   []string{"be brief"},
		Messages: []runtime.Message{{Role: runtime.RoleUser, Content: "hi"}},
		Tools:    []ToolSpec{{Name: "look", Description: "look", Schema: json.RawMessage(`{"type":"object"}`)}},
	}
}

func TestChatWire(t *testing.T) {
	f := &fake{replies: []func(http.ResponseWriter){sse(
		`{"choices":[{"delta":{"reasoning_content":"think"}}]}`,
		`{"choices":[{"delta":{"content":"Hel"}}]}`,
		`{"choices":[{"delta":{"content":"lo"}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"look","arguments":"{\"a\""}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":":1}"}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"c2","function":{"name":"look","arguments":"{}"}}]}}]}`,
		`{"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":200}}`,
		`[DONE]`,
	)}}
	c, err := New([]resolve.Settings{settings("m", serve(t, f), aiv1alpha1.ModelWireChat)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var text, thought strings.Builder
	resp, err := c.Stream(context.Background(), request(), func(d Delta) { text.WriteString(d.Text); thought.WriteString(d.Reasoning) })
	if err != nil {
		t.Fatal(err)
	}
	if resp.Content != "Hello" || text.String() != "Hello" || thought.String() != "think" || resp.Model != "m" {
		t.Fatalf("response %+v, streamed %q / %q", resp, text.String(), thought.String())
	}
	want := []runtime.ToolCall{{ID: "c1", Name: "look", Arguments: `{"a":1}`}, {ID: "c2", Name: "look", Arguments: "{}"}}
	if fmt.Sprint(resp.ToolCalls) != fmt.Sprint(want) {
		t.Fatalf("tool calls %+v, want %+v", resp.ToolCalls, want)
	}
	// 1000 * 2.50 + 200 * 10 = 4500 micro-dollars.
	if resp.Usage != (assistant.Usage{InputTokens: 1000, OutputTokens: 200, USDMicros: 4500, Completeness: assistant.UsageComplete, CostBasis: assistant.CostCatalogEstimate}) {
		t.Fatalf("usage %+v", resp.Usage)
	}
	body := f.bodies[0]
	messages := body["messages"].([]any)
	if f.paths[0] != "/v1/chat/completions" || body["model"] != "m-id" || body["stream"] != true ||
		messages[0].(map[string]any)["role"] != "system" || len(body["tools"].([]any)) != 1 {
		t.Fatalf("request %s %v", f.paths[0], body)
	}
}

func TestResponsesWire(t *testing.T) {
	f := &fake{replies: []func(http.ResponseWriter){sse(
		`{"type":"response.created"}`,
		`{"type":"response.reasoning_summary_text.delta","delta":"plan"}`,
		`{"type":"response.output_text.delta","delta":"Sure"}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc1","call_id":"call_1","name":"look"}}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc1","delta":"{\"q\":"}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc1","delta":"\"x\"}"}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","id":"fc1","call_id":"call_1","name":"look","arguments":"{\"q\":\"x\"}"}}`,
		`{"type":"response.completed","response":{"usage":{"input_tokens":10,"output_tokens":5}}}`,
	)}}
	c, err := New([]resolve.Settings{settings("m", serve(t, f), aiv1alpha1.ModelWireResponses)}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	req := request()
	req.Messages = append(req.Messages,
		runtime.Message{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "call_0", Name: "look", Arguments: "{}"}}},
		runtime.Message{Role: runtime.RoleTool, ToolCallID: "call_0", Name: "look", Content: "seen"},
	)
	resp, err := c.Stream(context.Background(), req, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Content != "Sure" || resp.Reasoning != "plan" || len(resp.ToolCalls) != 1 ||
		resp.ToolCalls[0] != (runtime.ToolCall{ID: "call_1", Name: "look", Arguments: `{"q":"x"}`}) || resp.Usage.InputTokens != 10 {
		t.Fatalf("response %+v", resp)
	}
	body := f.bodies[0]
	input := body["input"].([]any)
	if f.paths[0] != "/v1/responses" || body["instructions"] != "be brief" || body["store"] != false || len(input) != 3 ||
		input[1].(map[string]any)["type"] != "function_call" || input[2].(map[string]any)["type"] != "function_call_output" {
		t.Fatalf("request %s %v", f.paths[0], body)
	}
}

func TestFallbackBeforeFirstToken(t *testing.T) {
	primary := &fake{replies: []func(http.ResponseWriter){
		status(503, `{"error":{"message":"overloaded"}}`),
		status(503, `{"error":{"message":"overloaded"}}`),
	}}
	secondary := &fake{replies: []func(http.ResponseWriter){sse(`{"choices":[{"delta":{"content":"ok"}}]}`, `[DONE]`)}}
	c, err := New([]resolve.Settings{
		settings("a", serve(t, primary), aiv1alpha1.ModelWireChat),
		settings("b", serve(t, secondary), aiv1alpha1.ModelWireChat),
	}, Options{MaxRetries: 1, Backoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Stream(context.Background(), request(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Content != "ok" || resp.Model != "b" || primary.calls.Load() != 2 {
		t.Fatalf("response %+v after %d primary calls", resp, primary.calls.Load())
	}
	if resp.Usage.Completeness != assistant.UsageUnavailable || resp.Usage.CostBasis != assistant.CostUnavailable {
		t.Fatalf("unreported usage %+v", resp.Usage)
	}
}

func TestNoFallbackAfterFirstToken(t *testing.T) {
	primary := &fake{replies: []func(http.ResponseWriter){sse(`{"choices":[{"delta":{"content":"half"}}]}`)}}
	secondary := &fake{}
	c, err := New([]resolve.Settings{
		settings("a", serve(t, primary), aiv1alpha1.ModelWireChat),
		settings("b", serve(t, secondary), aiv1alpha1.ModelWireChat),
	}, Options{Backoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Stream(context.Background(), request(), nil)
	if !errors.Is(err, io.ErrUnexpectedEOF) || secondary.calls.Load() != 0 || primary.calls.Load() != 1 {
		t.Fatalf("err %v, primary %d, secondary %d", err, primary.calls.Load(), secondary.calls.Load())
	}
}

func TestRetryThenSucceed(t *testing.T) {
	f := &fake{replies: []func(http.ResponseWriter){
		status(429, `{"error":{"message":"slow down","code":"rate_limit_exceeded"}}`),
		sse(`{"type":"error","code":"server_error","message":"boom"}`),
		sse(`{"type":"response.output_text.delta","delta":"done"}`, `{"type":"response.completed","response":{}}`),
	}}
	c, err := New([]resolve.Settings{settings("m", serve(t, f), aiv1alpha1.ModelWireResponses)}, Options{Backoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Stream(context.Background(), request(), nil)
	if err != nil || resp.Content != "done" || f.calls.Load() != 3 {
		t.Fatalf("response %+v err %v after %d calls", resp, err, f.calls.Load())
	}
}

func TestOverflowIsNotRetriedOrFallenOver(t *testing.T) {
	primary := &fake{replies: []func(http.ResponseWriter){
		status(400, `{"error":{"message":"This model's maximum context length is 8192 tokens","code":"context_length_exceeded"}}`),
	}}
	secondary := &fake{}
	c, err := New([]resolve.Settings{
		settings("a", serve(t, primary), aiv1alpha1.ModelWireChat),
		settings("b", serve(t, secondary), aiv1alpha1.ModelWireChat),
	}, Options{Backoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Stream(context.Background(), request(), nil)
	var overflow *OverflowError
	if !errors.As(err, &overflow) || primary.calls.Load() != 1 || secondary.calls.Load() != 0 {
		t.Fatalf("err %v, primary %d, secondary %d", err, primary.calls.Load(), secondary.calls.Load())
	}
}

func TestClassification(t *testing.T) {
	for _, tc := range []struct {
		err                 error
		retryable, overflow bool
	}{
		{&APIError{Status: 429}, true, false},
		{&APIError{Status: 500}, true, false},
		{&APIError{Status: 401, Message: "bad key"}, false, false},
		{&APIError{Status: 400, Message: "prompt is too long: 210000 tokens > 200000 maximum"}, false, true},
		{&APIError{Status: 429, Message: "rate limit on tokens per minute"}, true, false},
		{&APIError{Code: "context_length_exceeded"}, false, true},
		{fmt.Errorf("gateway: %w", errors.New("input exceeds the context window of this model")), false, true},
		{io.ErrUnexpectedEOF, true, false},
		{context.Canceled, false, false},
	} {
		if got := Retryable(tc.err); got != tc.retryable {
			t.Errorf("Retryable(%v) = %v", tc.err, got)
		}
		if got := IsContextOverflow(tc.err); got != tc.overflow {
			t.Errorf("IsContextOverflow(%v) = %v", tc.err, got)
		}
	}
}

func TestHarnessCredentialRefused(t *testing.T) {
	s := settings("m", "http://x", "")
	s.Type = aiv1alpha1.ModelProviderClaudeCode
	if _, err := New([]resolve.Settings{s}, Options{}); err == nil {
		t.Fatal("a harness credential was accepted")
	}
}

func googleSettings(name, url string) resolve.Settings {
	s := settings(name, url, aiv1alpha1.ModelWireChat)
	s.Type = aiv1alpha1.ModelProviderGoogle
	return s
}

func TestGoogleThoughtSignatureRoundTrip(t *testing.T) {
	f := &fake{replies: []func(http.ResponseWriter){
		sse(
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"look","arguments":"{\"a\""},"extra_content":{"google":{"thought_signature":"sig-xyz"}}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":":1}"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"c2","function":{"name":"look","arguments":"{}"}}]}}]}`,
			`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`,
			`[DONE]`,
		),
		sse(
			`{"choices":[{"delta":{"content":"done"}}]}`,
			`{"choices":[],"usage":{"prompt_tokens":20,"completion_tokens":3}}`,
			`[DONE]`,
		),
	}}
	c, err := New([]resolve.Settings{googleSettings("gemini-4-hydrogen", serve(t, f))}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	firstReq := request()
	first, err := c.Stream(context.Background(), firstReq, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantCalls := []runtime.ToolCall{
		{ID: "c1", Name: "look", Arguments: `{"a":1}`, ThoughtSignature: "sig-xyz"},
		{ID: "c2", Name: "look", Arguments: `{}`},
	}
	if len(first.ToolCalls) != 2 || first.ToolCalls[0] != wantCalls[0] || first.ToolCalls[1] != wantCalls[1] {
		t.Fatalf("captured tool calls = %+v, want %+v", first.ToolCalls, wantCalls)
	}

	followReq := request()
	followReq.Messages = append(followReq.Messages,
		runtime.Message{Role: runtime.RoleAssistant, ToolCalls: first.ToolCalls},
		runtime.Message{Role: runtime.RoleTool, ToolCallID: "c1", Name: "look", Content: "ok1"},
		runtime.Message{Role: runtime.RoleTool, ToolCallID: "c2", Name: "look", Content: "ok2"},
	)
	if _, err := c.Stream(context.Background(), followReq, nil); err != nil {
		t.Fatal(err)
	}
	messages := f.bodies[1]["messages"].([]any)
	assistantMsg := messages[2].(map[string]any)
	toolCalls := assistantMsg["tool_calls"].([]any)
	tc0 := toolCalls[0].(map[string]any)
	tc1 := toolCalls[1].(map[string]any)
	extra0, _ := tc0["extra_content"].(map[string]any)
	google0, _ := extra0["google"].(map[string]any)
	if google0["thought_signature"] != "sig-xyz" {
		t.Fatalf("tool_calls[0] extra_content = %v, want sig-xyz", tc0["extra_content"])
	}
	if _, hasExtra := tc1["extra_content"]; hasExtra {
		t.Fatalf("expected tool_calls[1] to omit extra_content, got %v", tc1["extra_content"])
	}
}

func TestGoogleUnsignedHistoryFallback(t *testing.T) {
	f := &fake{replies: []func(http.ResponseWriter){sse(
		`{"choices":[{"delta":{"content":"ok"}}]}`,
		`[DONE]`,
	)}}
	c, err := New([]resolve.Settings{googleSettings("gemini-4-hydrogen", serve(t, f))}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	req := request()
	req.Messages = append(req.Messages,
		runtime.Message{
			Role: runtime.RoleAssistant,
			ToolCalls: []runtime.ToolCall{
				{ID: "c1", Name: "look", Arguments: "{}"},
				{ID: "c2", Name: "look", Arguments: "{}"},
			},
		},
		runtime.Message{Role: runtime.RoleTool, ToolCallID: "c1", Name: "look", Content: "r1"},
		runtime.Message{Role: runtime.RoleTool, ToolCallID: "c2", Name: "look", Content: "r2"},
	)
	if _, err := c.Stream(context.Background(), req, nil); err != nil {
		t.Fatal(err)
	}
	messages := f.bodies[0]["messages"].([]any)
	assistantMsg := messages[2].(map[string]any)
	toolCalls := assistantMsg["tool_calls"].([]any)
	tc0 := toolCalls[0].(map[string]any)
	tc1 := toolCalls[1].(map[string]any)
	extra0, _ := tc0["extra_content"].(map[string]any)
	google0, _ := extra0["google"].(map[string]any)
	if google0["thought_signature"] != googleSkipThoughtSignature {
		t.Fatalf("tool_calls[0] extra_content = %v, want %q", tc0["extra_content"], googleSkipThoughtSignature)
	}
	if _, hasExtra := tc1["extra_content"]; hasExtra {
		t.Fatalf("expected tool_calls[1] to omit extra_content fallback, got %v", tc1["extra_content"])
	}
}

func TestNonGoogleOmitsExtraContent(t *testing.T) {
	for _, providerType := range []aiv1alpha1.ModelProviderType{aiv1alpha1.ModelProviderOpenAI, aiv1alpha1.ModelProviderOpenAICompatible} {
		f := &fake{replies: []func(http.ResponseWriter){sse(
			`{"choices":[{"delta":{"content":"ok"}}]}`,
			`[DONE]`,
		)}}
		s := settings("gpt-m", serve(t, f), aiv1alpha1.ModelWireChat)
		s.Type = providerType
		c, err := New([]resolve.Settings{s}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		req := request()
		req.Messages = append(req.Messages,
			runtime.Message{
				Role: runtime.RoleAssistant,
				ToolCalls: []runtime.ToolCall{
					{ID: "c1", Name: "look", Arguments: "{}", ThoughtSignature: "sig-xyz"},
				},
			},
			runtime.Message{Role: runtime.RoleTool, ToolCallID: "c1", Name: "look", Content: "r1"},
		)
		if _, err := c.Stream(context.Background(), req, nil); err != nil {
			t.Fatal(err)
		}
		messages := f.bodies[0]["messages"].([]any)
		assistantMsg := messages[2].(map[string]any)
		tc0 := assistantMsg["tool_calls"].([]any)[0].(map[string]any)
		if _, hasExtra := tc0["extra_content"]; hasExtra {
			t.Fatalf("%s leaked extra_content: %v", providerType, tc0["extra_content"])
		}
	}
}

func TestGoogleNilIndexStreamingAndFirstParallelFallback(t *testing.T) {
	// Chunk 1 omits index and starts call c1; chunk 2 omits index/id/name and
	// appends arguments + trailing thought_signature onto c1 (must not create
	// a second bogus tool call).
	f := &fake{replies: []func(http.ResponseWriter){
		sse(
			`{"choices":[{"delta":{"tool_calls":[{"id":"c1","function":{"name":"look","arguments":"{\"a\":"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"1}"},"extra_content":{"google":{"thought_signature":"nil-idx-sig"}}}]}}]}`,
			`{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":2}}`,
			`[DONE]`,
		),
		sse(
			`{"choices":[{"delta":{"content":"ok"}}]}`,
			`[DONE]`,
		),
	}}
	c, err := New([]resolve.Settings{googleSettings("gemini-4-hydrogen", serve(t, f))}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	first, err := c.Stream(context.Background(), request(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []runtime.ToolCall{{ID: "c1", Name: "look", Arguments: `{"a":1}`, ThoughtSignature: "nil-idx-sig"}}
	if len(first.ToolCalls) != 1 || first.ToolCalls[0] != want[0] {
		t.Fatalf("nil-index tool calls = %+v, want %+v", first.ToolCalls, want)
	}

	// If ToolCalls[0] lacks ThoughtSignature even while ToolCalls[1] has one,
	// ToolCalls[0] must still receive skip_thought_signature_validator.
	req := request()
	req.Messages = append(req.Messages,
		runtime.Message{
			Role: runtime.RoleAssistant,
			ToolCalls: []runtime.ToolCall{
				{ID: "c1", Name: "look", Arguments: "{}"},
				{ID: "c2", Name: "look", Arguments: "{}", ThoughtSignature: "sig-second"},
			},
		},
		runtime.Message{Role: runtime.RoleTool, ToolCallID: "c1", Name: "look", Content: "1"},
		runtime.Message{Role: runtime.RoleTool, ToolCallID: "c2", Name: "look", Content: "2"},
	)
	if _, err := c.Stream(context.Background(), req, nil); err != nil {
		t.Fatal(err)
	}
	messages := f.bodies[1]["messages"].([]any)
	tcs := messages[2].(map[string]any)["tool_calls"].([]any)
	extra0 := tcs[0].(map[string]any)["extra_content"].(map[string]any)["google"].(map[string]any)
	extra1 := tcs[1].(map[string]any)["extra_content"].(map[string]any)["google"].(map[string]any)
	if extra0["thought_signature"] != googleSkipThoughtSignature || extra1["thought_signature"] != "sig-second" {
		t.Fatalf("parallel fallback mismatch: tc0=%v tc1=%v", tcs[0], tcs[1])
	}
}

func TestResponsesPromptCaching(t *testing.T) {
	f := &fake{replies: []func(http.ResponseWriter){sse(
		`{"type":"response.output_text.delta","delta":"cached"}`,
		`{"type":"response.completed","response":{"usage":{"input_tokens":1000,"output_tokens":100,"input_tokens_details":{"cached_tokens":600}}}}`,
	)}}
	s := settings("gpt-5", serve(t, f), aiv1alpha1.ModelWireResponses)
	s.Type = aiv1alpha1.ModelProviderOpenAI
	s.InputPerMillion, s.OutputPerMillion = "2", "10"
	c, err := New([]resolve.Settings{s}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	req := request()
	req.DynamicSystem = []string{"turn-context"}
	req.CacheKey = "session-abc"
	resp, err := c.Stream(context.Background(), req, nil)
	if err != nil {
		t.Fatal(err)
	}
	body := f.bodies[0]
	if body["prompt_cache_key"] != "session-abc" || body["instructions"] != "be brief" {
		t.Fatalf("body = %v", body)
	}
	inputItems := body["input"].([]any)
	lastInput := inputItems[len(inputItems)-1].(map[string]any)
	if lastInput["role"] != "user" || lastInput["content"] != "<turn_context>\nturn-context\n</turn_context>" {
		t.Fatalf("trailing turn context = %v", lastInput)
	}
	// Changing DynamicSystem leaves instructions and prior input byte-identical.
	req2 := req
	req2.DynamicSystem = []string{"turn-context-2"}
	b1, _ := json.Marshal(responsesBody(s, req).Input[:len(responsesBody(s, req).Input)-1])
	b2, _ := json.Marshal(responsesBody(s, req2).Input[:len(responsesBody(s, req2).Input)-1])
	if string(b1) != string(b2) || responsesBody(s, req).Instructions != responsesBody(s, req2).Instructions {
		t.Fatalf("responses prefix changed when DynamicSystem changed")
	}
	// gpt-5: uncached=400, cached=600 at 1/10 => billed input = 400 + 60 = 460.
	// 460 * 2 + 100 * 10 = 920 + 1000 = 1920 micro-dollars.
	wantUsage := assistant.Usage{
		InputTokens:     1000,
		OutputTokens:    100,
		CacheReadTokens: 600,
		USDMicros:       1920,
		Completeness:    assistant.UsageComplete,
		CostBasis:       assistant.CostCatalogEstimate,
	}
	if resp.Usage != wantUsage {
		t.Fatalf("usage = %+v, want %+v", resp.Usage, wantUsage)
	}

	// Empty CacheKey omits prompt_cache_key.
	reqNoKey := responsesBody(s, Request{System: []string{"s"}})
	raw, _ := json.Marshal(reqNoKey)
	if strings.Contains(string(raw), "prompt_cache_key") {
		t.Fatalf("expected prompt_cache_key to be omitted, got %s", raw)
	}
}

func assertNoConsecutiveUsers(t *testing.T, msgs []chatMessage) {
	t.Helper()
	for i := 1; i < len(msgs); i++ {
		if msgs[i-1].Role == "user" && msgs[i].Role == "user" {
			t.Fatalf("consecutive user messages at %d and %d: %+v", i-1, i, msgs)
		}
	}
}

func TestChatPromptCaching(t *testing.T) {
	f := &fake{replies: []func(http.ResponseWriter){
		sse(
			`{"choices":[{"delta":{"content":"hi"}}]}`,
			`{"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":50,"prompt_tokens_details":{"cached_tokens":400}}}`,
			`[DONE]`,
		),
		sse(
			`{"choices":[{"delta":{"content":"again"}}]}`,
			`{"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":50,"prompt_tokens_details":{"cached_tokens":400}}}`,
			`{"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":60}}`,
			`[DONE]`,
		),
	}}
	s := googleSettings("gemini-2.5", serve(t, f))
	s.InputPerMillion, s.OutputPerMillion = "4", "10"
	c, err := New([]resolve.Settings{s}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	req := request()
	req.DynamicSystem = []string{"dynamic-part"}
	resp, err := c.Stream(context.Background(), req, nil)
	if err != nil {
		t.Fatal(err)
	}
	msgs := f.bodies[0]["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages = %v, want 2 (system + merged user)", msgs)
	}
	sysMsg := msgs[0].(map[string]any)
	if sysMsg["role"] != "system" || sysMsg["content"] != "be brief" {
		t.Fatalf("system message = %v", sysMsg)
	}
	lastMsg := msgs[len(msgs)-1].(map[string]any)
	if lastMsg["role"] != "user" || lastMsg["content"] != "hi\n\n<turn_context>\ndynamic-part\n</turn_context>" {
		t.Fatalf("merged trailing user message = %v", lastMsg)
	}
	// Changing DynamicSystem leaves system and prior messages byte-identical.
	req2 := req
	req2.DynamicSystem = []string{"dynamic-part-2"}
	body1, body2 := chatBody(s, req), chatBody(s, req2)
	assertNoConsecutiveUsers(t, body1.Messages)
	assertNoConsecutiveUsers(t, body2.Messages)
	cm1, _ := json.Marshal(body1.Messages[:len(body1.Messages)-1])
	cm2, _ := json.Marshal(body2.Messages[:len(body2.Messages)-1])
	if string(cm1) != string(cm2) {
		t.Fatalf("chat prefix changed when DynamicSystem changed")
	}
	// gemini-2.5: uncached=600, cached=400 at 1/10 => billed input = 600 + 40 = 640.
	// 640 * 4 + 50 * 10 = 2560 + 500 = 3060 micro-dollars.
	wantUsage := assistant.Usage{
		InputTokens:     1000,
		OutputTokens:    50,
		CacheReadTokens: 400,
		USDMicros:       3060,
		Completeness:    assistant.UsageComplete,
		CostBasis:       assistant.CostCatalogEstimate,
	}
	if resp.Usage != wantUsage {
		t.Fatalf("usage = %+v, want %+v", resp.Usage, wantUsage)
	}

	// A later usage chunk omitting prompt_tokens_details resets cache.read to 0.
	resp2, err := c.Stream(context.Background(), req, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp2.Usage.CacheReadTokens != 0 || resp2.Usage.OutputTokens != 60 {
		t.Fatalf("usage after chunk omitting prompt_tokens_details = %+v, want CacheReadTokens=0 OutputTokens=60", resp2.Usage)
	}

	// Multipart user message with image merges <turn_context> into parts.
	imgReq := Request{
		System:        []string{"sys"},
		DynamicSystem: []string{"ctx"},
		Messages: []runtime.Message{
			{Role: runtime.RoleUser, Content: "see", Images: []runtime.Image{{MediaType: "image/png", Data: []byte("png")}}},
		},
	}
	imgBody := chatBody(s, imgReq)
	assertNoConsecutiveUsers(t, imgBody.Messages)
	if len(imgBody.Messages) != 2 {
		t.Fatalf("img messages len = %d, want 2", len(imgBody.Messages))
	}
	parts, ok := imgBody.Messages[1].Content.([]any)
	if !ok || len(parts) != 3 {
		t.Fatalf("img parts = %#v, want 3 parts", imgBody.Messages[1].Content)
	}
	if last, ok := parts[2].(map[string]string); !ok || last["type"] != "text" || last["text"] != "<turn_context>\nctx\n</turn_context>" {
		t.Fatalf("last img part = %#v", parts[2])
	}

	// Empty trailing user message sets <turn_context> directly without leading blank lines.
	emptyUserBody := chatBody(s, Request{
		DynamicSystem: []string{"ctx"},
		Messages:      []runtime.Message{{Role: runtime.RoleUser, Content: ""}},
	})
	assertNoConsecutiveUsers(t, emptyUserBody.Messages)
	if got := *emptyUserBody.Messages[0].Content.(*string); got != "<turn_context>\nctx\n</turn_context>" {
		t.Fatalf("empty user merged content = %q", got)
	}

	// Tool image message (trailing user []any) merges <turn_context> into parts.
	toolImgReq := Request{
		System:        []string{"sys"},
		DynamicSystem: []string{"ctx"},
		Messages: []runtime.Message{
			{Role: runtime.RoleUser, Content: "go"},
			{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "c1", Name: "shot", Arguments: "{}"}}},
			{Role: runtime.RoleTool, ToolCallID: "c1", Name: "shot", Content: "ok", Images: []runtime.Image{{MediaType: "image/png", Data: []byte("png")}}},
		},
	}
	toolImgBody := chatBody(s, toolImgReq)
	assertNoConsecutiveUsers(t, toolImgBody.Messages)
	if len(toolImgBody.Messages) != 5 {
		t.Fatalf("toolImg messages len = %d, want 5: %+v", len(toolImgBody.Messages), toolImgBody.Messages)
	}
	toolImgParts, ok := toolImgBody.Messages[4].Content.([]any)
	if !ok || len(toolImgParts) != 3 {
		t.Fatalf("toolImg parts = %#v, want 3", toolImgBody.Messages[4].Content)
	}
	if last, ok := toolImgParts[2].(map[string]string); !ok || last["text"] != "<turn_context>\nctx\n</turn_context>" {
		t.Fatalf("last toolImg part = %#v", toolImgParts[2])
	}

	// Plain tool result (no images) still appends a separate user <turn_context> message
	// and leaves prior turns byte-identical when DynamicSystem changes.
	toolReq := Request{
		System:        []string{"sys"},
		DynamicSystem: []string{"ctx-1"},
		Messages: []runtime.Message{
			{Role: runtime.RoleUser, Content: "go"},
			{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "c1", Name: "look", Arguments: "{}"}}},
			{Role: runtime.RoleTool, ToolCallID: "c1", Name: "look", Content: "ok"},
		},
	}
	toolReq2 := toolReq
	toolReq2.DynamicSystem = []string{"ctx-2"}
	tb1, tb2 := chatBody(s, toolReq), chatBody(s, toolReq2)
	assertNoConsecutiveUsers(t, tb1.Messages)
	if len(tb1.Messages) != 5 || tb1.Messages[3].Role != "tool" || tb1.Messages[4].Role != "user" {
		t.Fatalf("tool messages = %+v", tb1.Messages)
	}
	if got := *tb1.Messages[4].Content.(*string); got != "<turn_context>\nctx-1\n</turn_context>" {
		t.Fatalf("tool turn context = %q", got)
	}
	tRaw1, _ := json.Marshal(tb1.Messages[:4])
	tRaw2, _ := json.Marshal(tb2.Messages[:4])
	if string(tRaw1) != string(tRaw2) {
		t.Fatalf("tool prefix changed when DynamicSystem changed")
	}
}

func TestPrice(t *testing.T) {
	for _, tc := range []struct {
		name      string
		settings  resolve.Settings
		usage     assistant.Usage
		cache     cacheTokens
		wantRead  int64
		wantWrite int64
		wantMicro int64
		wantBasis assistant.CostBasis
	}{
		{
			name:      "anthropic wire read 1/10 write 5/4",
			settings:  resolve.Settings{Wire: aiv1alpha1.ModelWireMessages, InputPerMillion: "10", OutputPerMillion: "20"},
			usage:     assistant.Usage{InputTokens: 1000, OutputTokens: 100, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 500, write: 200},
			wantRead:  500,
			wantWrite: 200,
			wantMicro: 10*(300+50+250) + 20*100,
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "anthropic provider type read 1/10 write 5/4",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderAnthropic, InputPerMillion: "10", OutputPerMillion: "0"},
			usage:     assistant.Usage{InputTokens: 1000, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 400, write: 400},
			wantRead:  400,
			wantWrite: 400,
			wantMicro: 10 * (200 + 40 + 500),
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "gpt-5 read 1/10 write 1",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAI, Wire: aiv1alpha1.ModelWireResponses, ModelID: "gpt-5-2025-08-07", InputPerMillion: "10", OutputPerMillion: "20"},
			usage:     assistant.Usage{InputTokens: 1000, OutputTokens: 10, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 600, write: 100},
			wantRead:  600,
			wantWrite: 100,
			wantMicro: 10*(300+60+100) + 20*10,
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "gpt-6 read 1/10 write 1",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAI, Wire: aiv1alpha1.ModelWireResponses, ModelID: "gpt-6-luna", InputPerMillion: "10", OutputPerMillion: "20"},
			usage:     assistant.Usage{InputTokens: 1000, OutputTokens: 10, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 600, write: 100},
			wantRead:  600,
			wantWrite: 100,
			wantMicro: 10*(300+60+100) + 20*10,
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "bare gpt-6 read 1/10 write 1",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAI, Wire: aiv1alpha1.ModelWireResponses, ModelID: "gpt-6", InputPerMillion: "10", OutputPerMillion: "0"},
			usage:     assistant.Usage{InputTokens: 1000, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 500, write: 0},
			wantRead:  500,
			wantWrite: 0,
			wantMicro: 10 * (500 + 50),
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "multi-slash dated gpt-6 read 1/10 write 1",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAICompatible, Wire: aiv1alpha1.ModelWireChat, ModelID: "openrouter/openai/gpt-6-2026-09-01", InputPerMillion: "10", OutputPerMillion: "0"},
			usage:     assistant.Usage{InputTokens: 1000, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 500, write: 0},
			wantRead:  500,
			wantWrite: 0,
			wantMicro: 10 * (500 + 50),
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "gpt-60 negative boundary read 1/2 write 1",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAI, Wire: aiv1alpha1.ModelWireResponses, ModelID: "gpt-60", InputPerMillion: "2", OutputPerMillion: "0"},
			usage:     assistant.Usage{InputTokens: 1000, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 600, write: 0},
			wantRead:  600,
			wantWrite: 0,
			wantMicro: 2 * (400 + 300),
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "multi-slash gpt-5 read 1/10 write 1",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAICompatible, Wire: aiv1alpha1.ModelWireChat, ModelID: "openrouter/openai/gpt-5.1", InputPerMillion: "10", OutputPerMillion: "0"},
			usage:     assistant.Usage{InputTokens: 1000, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 500, write: 0},
			wantRead:  500,
			wantWrite: 0,
			wantMicro: 10 * (500 + 50),
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "gpt-4.1 read 1/4 write 1",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAI, Wire: aiv1alpha1.ModelWireResponses, ModelID: "gpt-4.1-mini", InputPerMillion: "4", OutputPerMillion: "0"},
			usage:     assistant.Usage{InputTokens: 1000, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 400, write: 0},
			wantRead:  400,
			wantWrite: 0,
			wantMicro: 4 * (600 + 100),
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "o3 read 1/4 write 1",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAI, Wire: aiv1alpha1.ModelWireResponses, ModelID: "o3", InputPerMillion: "4", OutputPerMillion: "0"},
			usage:     assistant.Usage{InputTokens: 1000, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 400, write: 0},
			wantRead:  400,
			wantWrite: 0,
			wantMicro: 4 * (600 + 100),
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "o4-mini read 1/4 write 1",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAI, Wire: aiv1alpha1.ModelWireResponses, ModelID: "o4-mini-2025-04-16", InputPerMillion: "4", OutputPerMillion: "0"},
			usage:     assistant.Usage{InputTokens: 1000, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 400, write: 0},
			wantRead:  400,
			wantWrite: 0,
			wantMicro: 4 * (600 + 100),
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "o3-mini read 1/2 write 1",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAI, Wire: aiv1alpha1.ModelWireResponses, ModelID: "o3-mini-2025-01-31", InputPerMillion: "2", OutputPerMillion: "0"},
			usage:     assistant.Usage{InputTokens: 1000, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 600, write: 0},
			wantRead:  600,
			wantWrite: 0,
			wantMicro: 2 * (400 + 300),
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "gpt-4o read 1/2 write 1",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAI, Wire: aiv1alpha1.ModelWireResponses, ModelID: "gpt-4o", InputPerMillion: "2", OutputPerMillion: "10"},
			usage:     assistant.Usage{InputTokens: 1000, OutputTokens: 10, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 600, write: 100},
			wantRead:  600,
			wantWrite: 100,
			wantMicro: 2*(300+300+100) + 10*10,
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "gemini-2.5 read 1/10 write 1",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderGoogle, ModelID: "gemini-2.5-pro", InputPerMillion: "10", OutputPerMillion: "8"},
			usage:     assistant.Usage{InputTokens: 1000, OutputTokens: 50, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 400, write: 200},
			wantRead:  400,
			wantWrite: 200,
			wantMicro: 10*(400+40+200) + 8*50,
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "gemini-3 read 1/10 write 1",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderGoogle, ModelID: "vertex/publishers/google/models/gemini-3-flash", InputPerMillion: "10", OutputPerMillion: "0"},
			usage:     assistant.Usage{InputTokens: 1000, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 500, write: 0},
			wantRead:  500,
			wantWrite: 0,
			wantMicro: 10 * (500 + 50),
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "gemini-2.0 read 1/4 write 1",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderGoogle, ModelID: "gemini-2.0-flash", InputPerMillion: "4", OutputPerMillion: "8"},
			usage:     assistant.Usage{InputTokens: 1000, OutputTokens: 50, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 400, write: 200},
			wantRead:  400,
			wantWrite: 200,
			wantMicro: 4*(400+100+200) + 8*50,
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "other provider read 1/2 write 1",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAICompatible, Wire: aiv1alpha1.ModelWireChat, ModelID: "llama-3.3", InputPerMillion: "2", OutputPerMillion: "0"},
			usage:     assistant.Usage{InputTokens: 1000, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 500, write: 0},
			wantRead:  500,
			wantWrite: 0,
			wantMicro: 2 * (500 + 250),
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "negative uncached clamped to zero",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAI, ModelID: "gpt-4o", InputPerMillion: "2", OutputPerMillion: "0"},
			usage:     assistant.Usage{InputTokens: 100, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: 120, write: 40},
			wantRead:  120,
			wantWrite: 40,
			wantMicro: 2 * (0 + 60 + 40),
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "negative cache counts clamped to zero",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAI, ModelID: "gpt-5", InputPerMillion: "2", OutputPerMillion: "0"},
			usage:     assistant.Usage{InputTokens: 100, Completeness: assistant.UsageComplete},
			cache:     cacheTokens{read: -50, write: -20},
			wantRead:  0,
			wantWrite: 0,
			wantMicro: 2 * 100,
			wantBasis: assistant.CostCatalogEstimate,
		},
		{
			name:      "records cache counts even when cost unavailable",
			settings:  resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAI},
			usage:     assistant.Usage{InputTokens: 100, Completeness: assistant.UsageUnavailable},
			cache:     cacheTokens{read: 30, write: 10},
			wantRead:  30,
			wantWrite: 10,
			wantMicro: 0,
			wantBasis: assistant.CostUnavailable,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := price(tc.usage, tc.cache, tc.settings)
			if got.CacheReadTokens != tc.wantRead || got.CacheWriteTokens != tc.wantWrite {
				t.Fatalf("cache counts = (%d, %d), want (%d, %d)", got.CacheReadTokens, got.CacheWriteTokens, tc.wantRead, tc.wantWrite)
			}
			if got.USDMicros != tc.wantMicro || got.CostBasis != tc.wantBasis {
				t.Fatalf("price = (%d, %q), want (%d, %q)", got.USDMicros, got.CostBasis, tc.wantMicro, tc.wantBasis)
			}
		})
	}
}

func TestChatStopReasons(t *testing.T) {
	for _, tc := range []struct {
		name   string
		chunks []string
		want   StopReason
	}{
		{
			name: "stop maps to end_turn",
			chunks: []string{
				`{"choices":[{"delta":{"content":"hi"}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
				`[DONE]`,
			},
			want: StopReasonEndTurn,
		},
		{
			name: "length maps to max_tokens",
			chunks: []string{
				`{"choices":[{"delta":{"content":"cut"},"finish_reason":"length"}]}`,
				`[DONE]`,
			},
			want: StopReasonMaxTokens,
		},
		{
			name: "content_filter maps to refusal",
			chunks: []string{
				`{"choices":[{"delta":{},"finish_reason":"content_filter"}]}`,
				`[DONE]`,
			},
			want: StopReasonRefusal,
		},
		{
			name: "tool_calls maps to tool_use",
			chunks: []string{
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"look","arguments":"{}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
				`[DONE]`,
			},
			want: StopReasonToolUse,
		},
		{
			name: "function_call maps to tool_use",
			chunks: []string{
				`{"choices":[{"delta":{},"finish_reason":"function_call"}]}`,
				`[DONE]`,
			},
			want: StopReasonToolUse,
		},
		{
			name: "last non-empty finish_reason wins",
			chunks: []string{
				`{"choices":[{"delta":{"content":"a"},"finish_reason":"stop"}]}`,
				`{"choices":[{"delta":{"content":"b"},"finish_reason":""}]}`,
				`{"choices":[{"delta":{"content":"c"},"finish_reason":"length"}]}`,
				`{"choices":[{"delta":{},"finish_reason":null}]}`,
				`[DONE]`,
			},
			want: StopReasonMaxTokens,
		},
		{
			name: "choice index > 0 ignored",
			chunks: []string{
				`{"choices":[{"index":0,"delta":{"content":"a"},"finish_reason":"stop"},{"index":1,"delta":{"content":"ignored"},"finish_reason":"length"}]}`,
				`[DONE]`,
			},
			want: StopReasonEndTurn,
		},
		{
			name: "negative choice index ignored",
			chunks: []string{
				`{"choices":[{"index":0,"delta":{"content":"a"},"finish_reason":"stop"},{"index":-1,"delta":{"content":"neg"},"finish_reason":"content_filter"}]}`,
				`[DONE]`,
			},
			want: StopReasonEndTurn,
		},
		{
			name: "stop with tool_calls normalizes to tool_use",
			chunks: []string{
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"look","arguments":"{}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
				`[DONE]`,
			},
			want: StopReasonToolUse,
		},
		{
			name: "empty finish_reason with tool_calls normalizes to tool_use",
			chunks: []string{
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"look","arguments":"{}"}}]}}]}`,
				`[DONE]`,
			},
			want: StopReasonToolUse,
		},
		{
			name: "length with tool_calls stays max_tokens",
			chunks: []string{
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"look","arguments":"{"}}]},"finish_reason":"length"}]}`,
				`[DONE]`,
			},
			want: StopReasonMaxTokens,
		},
		{
			name: "content_filter with tool_calls stays refusal",
			chunks: []string{
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"look","arguments":"{}"}}]},"finish_reason":"content_filter"}]}`,
				`[DONE]`,
			},
			want: StopReasonRefusal,
		},
		{
			name: "structured delta.refusal with finish_reason stop maps to refusal",
			chunks: []string{
				`{"choices":[{"delta":{"refusal":"I cannot "}}]}`,
				`{"choices":[{"delta":{"refusal":"comply."},"finish_reason":"stop"}]}`,
				`[DONE]`,
			},
			want: StopReasonRefusal,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fake{replies: []func(http.ResponseWriter){sse(tc.chunks...)}}
			c, err := New([]resolve.Settings{settings("m", serve(t, f), aiv1alpha1.ModelWireChat)}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			var streamed strings.Builder
			resp, err := c.Stream(context.Background(), request(), func(d Delta) { streamed.WriteString(d.Text) })
			if err != nil {
				t.Fatal(err)
			}
			if resp.StopReason != tc.want {
				t.Fatalf("StopReason = %q, want %q", resp.StopReason, tc.want)
			}
			if (tc.name == "choice index > 0 ignored" || tc.name == "negative choice index ignored") && resp.Content != "a" {
				t.Fatalf("Content = %q, want %q (non-zero choice should be ignored)", resp.Content, "a")
			}
			if tc.name == "structured delta.refusal with finish_reason stop maps to refusal" && (resp.Content != "I cannot comply." || streamed.String() != "I cannot comply.") {
				t.Fatalf("refusal content=%q streamed=%q", resp.Content, streamed.String())
			}
		})
	}
}

func TestResponsesStopReasons(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []string
		want   StopReason
	}{
		{
			name: "completed without tool calls maps to end_turn",
			events: []string{
				`{"type":"response.output_text.delta","delta":"ok"}`,
				`{"type":"response.completed","response":{}}`,
			},
			want: StopReasonEndTurn,
		},
		{
			name: "completed with tool calls maps to tool_use",
			events: []string{
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc1","call_id":"call_1","name":"look","arguments":"{}"}}`,
				`{"type":"response.completed","response":{}}`,
			},
			want: StopReasonToolUse,
		},
		{
			name: "incomplete defaults to max_tokens",
			events: []string{
				`{"type":"response.output_text.delta","delta":"partial"}`,
				`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}`,
			},
			want: StopReasonMaxTokens,
		},
		{
			name: "incomplete without details maps to max_tokens",
			events: []string{
				`{"type":"response.incomplete","response":{}}`,
			},
			want: StopReasonMaxTokens,
		},
		{
			name: "incomplete content_filter maps to refusal",
			events: []string{
				`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"content_filter"}}}`,
			},
			want: StopReasonRefusal,
		},
		{
			name: "incomplete unknown reason maps to empty",
			events: []string{
				`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_tool_calls"}}}`,
			},
			want: "",
		},
		{
			name: "incomplete with partial function_call stays max_tokens",
			events: []string{
				`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc1","call_id":"call_1","name":"look","arguments":""}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc1","delta":"{\"q\":"}`,
				`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}`,
			},
			want: StopReasonMaxTokens,
		},
		{
			name: "refusal delta and done do not duplicate text",
			events: []string{
				`{"type":"response.refusal.delta","item_id":"m1","output_index":0,"content_index":0,"delta":"I cannot "}`,
				`{"type":"response.refusal.delta","item_id":"m1","output_index":0,"content_index":0,"delta":"help."}`,
				`{"type":"response.refusal.done","item_id":"m1","output_index":0,"content_index":0,"refusal":"I cannot help."}`,
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"m1","role":"assistant","content":[{"type":"refusal","refusal":"I cannot help."}]}}`,
				`{"type":"response.completed","response":{}}`,
			},
			want: StopReasonRefusal,
		},
		{
			name: "refusal done without deltas surfaces refusal text",
			events: []string{
				`{"type":"response.refusal.done","item_id":"m1","output_index":0,"content_index":0,"refusal":"Denied by policy."}`,
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"m1","role":"assistant","content":[{"type":"refusal","refusal":"Denied by policy."}]}}`,
				`{"type":"response.completed","response":{}}`,
			},
			want: StopReasonRefusal,
		},
		{
			name: "refusal content part on output_item.done only",
			events: []string{
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"m1","role":"assistant","content":[{"type":"refusal","refusal":"Blocked."}]}}`,
				`{"type":"response.completed","response":{}}`,
			},
			want: StopReasonRefusal,
		},
		{
			name: "refusal delta with incomplete max_output_tokens stays refusal",
			events: []string{
				`{"type":"response.refusal.delta","item_id":"m1","output_index":0,"content_index":0,"delta":"I cannot help with"}`,
				`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}`,
			},
			want: StopReasonRefusal,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fake{replies: []func(http.ResponseWriter){sse(tc.events...)}}
			c, err := New([]resolve.Settings{settings("m", serve(t, f), aiv1alpha1.ModelWireResponses)}, Options{})
			if err != nil {
				t.Fatal(err)
			}
			var streamed strings.Builder
			resp, err := c.Stream(context.Background(), request(), func(d Delta) { streamed.WriteString(d.Text) })
			if err != nil {
				t.Fatal(err)
			}
			if resp.StopReason != tc.want {
				t.Fatalf("StopReason = %q, want %q", resp.StopReason, tc.want)
			}
			switch tc.name {
			case "incomplete with partial function_call stays max_tokens":
				if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Arguments != `{"q":` {
					t.Fatalf("partial tool calls = %+v", resp.ToolCalls)
				}
			case "refusal delta and done do not duplicate text":
				if resp.Content != "I cannot help." || streamed.String() != "I cannot help." {
					t.Fatalf("refusal content=%q streamed=%q", resp.Content, streamed.String())
				}
			case "refusal done without deltas surfaces refusal text":
				if resp.Content != "Denied by policy." || streamed.String() != "Denied by policy." {
					t.Fatalf("refusal content=%q streamed=%q", resp.Content, streamed.String())
				}
			case "refusal content part on output_item.done only":
				if resp.Content != "Blocked." || streamed.String() != "Blocked." {
					t.Fatalf("refusal content=%q streamed=%q", resp.Content, streamed.String())
				}
			case "refusal delta with incomplete max_output_tokens stays refusal":
				if resp.Content != "I cannot help with" || streamed.String() != "I cannot help with" {
					t.Fatalf("refusal content=%q streamed=%q", resp.Content, streamed.String())
				}
			}
		})
	}
}

func TestResponsesEmptyDeltasDoNotStartStream(t *testing.T) {
	primary := &fake{replies: []func(http.ResponseWriter){sse(
		`{"type":"response.output_text.delta","delta":""}`,
		`{"type":"response.reasoning_summary_text.delta","delta":""}`,
		`{"type":"response.reasoning_text.delta","delta":""}`,
		`{"type":"response.refusal.delta","delta":""}`,
	)}}
	secondary := &fake{replies: []func(http.ResponseWriter){sse(
		`{"type":"response.output_text.delta","delta":"recovered"}`,
		`{"type":"response.completed","response":{}}`,
	)}}
	c, err := New([]resolve.Settings{
		settings("a", serve(t, primary), aiv1alpha1.ModelWireResponses),
		settings("b", serve(t, secondary), aiv1alpha1.ModelWireResponses),
	}, Options{MaxRetries: -1})
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	resp, err := c.Stream(context.Background(), request(), func(Delta) { calls++ })
	if err != nil || resp.Model != "b" || resp.Content != "recovered" || calls != 1 {
		t.Fatalf("resp %+v err %v deltaCalls=%d, want fallback to b with 1 delta", resp, err, calls)
	}
}

func histogramSampleCount(t *testing.T, metricName string, labels map[string]string) uint64 {
	t.Helper()
	g, ok := sdkmetrics.Registry.(prometheus.Gatherer)
	if !ok {
		t.Fatalf("sdkmetrics.Registry does not implement prometheus.Gatherer")
	}
	mfs, err := g.Gather()
	if err != nil {
		t.Fatalf("gather metrics: %v", err)
	}
	for _, mf := range mfs {
		if mf.GetName() != metricName {
			continue
		}
		for _, m := range mf.GetMetric() {
			if len(m.GetLabel()) != len(labels) {
				continue
			}
			match := true
			for _, lp := range m.GetLabel() {
				if labels[lp.GetName()] != lp.GetValue() {
					match = false
					break
				}
			}
			if match {
				return m.GetHistogram().GetSampleCount()
			}
		}
	}
	return 0
}

func TestModelMetrics(t *testing.T) {
	registerMetrics()

	// Ensure low-cardinality labels only and registration on sdkmetrics.Registry.
	g, ok := sdkmetrics.Registry.(prometheus.Gatherer)
	if !ok {
		t.Fatal("sdkmetrics.Registry does not implement prometheus.Gatherer")
	}

	const prov = aiv1alpha1.ModelProviderOpenAICompatible
	s := settings("m-secret-model-name", "", aiv1alpha1.ModelWireChat)
	s.Type = prov

	reqBefore := testutil.ToFloat64(modelRequestsTotal.WithLabelValues(string(prov), "chat", "ok", "end_turn"))
	toolReqBefore := testutil.ToFloat64(modelRequestsTotal.WithLabelValues(string(prov), "chat", "ok", "tool_use"))
	unknownStopBefore := testutil.ToFloat64(modelRequestsTotal.WithLabelValues(string(prov), "chat", "ok", "unknown"))
	errReqBefore := testutil.ToFloat64(modelRequestsTotal.WithLabelValues(string(prov), "chat", "rate_limit", ""))
	midErrBefore := testutil.ToFloat64(modelRequestsTotal.WithLabelValues(string(prov), "chat", "mid_stream_error", ""))
	retryBackoffBefore := testutil.ToFloat64(modelRetriesTotal.WithLabelValues(string(prov), "chat", "backoff"))
	inTokBefore := testutil.ToFloat64(modelTokensTotal.WithLabelValues(string(prov), "chat", "input"))
	outTokBefore := testutil.ToFloat64(modelTokensTotal.WithLabelValues(string(prov), "chat", "output"))
	crTokBefore := testutil.ToFloat64(modelTokensTotal.WithLabelValues(string(prov), "chat", "cache_read"))
	ttftBefore := histogramSampleCount(t, "railgrid_ai_model_ttft_seconds", map[string]string{"provider": string(prov), "wire": "chat"})
	durOkBefore := histogramSampleCount(t, "railgrid_ai_model_request_duration_seconds", map[string]string{"provider": string(prov), "wire": "chat", "outcome": "ok"})
	durRLBefore := histogramSampleCount(t, "railgrid_ai_model_request_duration_seconds", map[string]string{"provider": string(prov), "wire": "chat", "outcome": "rate_limit"})

	f := &fake{replies: []func(http.ResponseWriter){
		status(429, `{"error":{"message":"slow down","code":"rate_limit_exceeded"}}`),
		sse(
			`{"choices":[{"delta":{"content":"a"}}]}`,
			`{"choices":[{"delta":{"content":"b"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":40}}}`,
			`[DONE]`,
		),
		// Tool-call-only response (no usage -> UsageUnavailable must not emit tokens): TTFT must still be observed once.
		sse(
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"look","arguments":"{"}}]}}]}`,
			`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			`[DONE]`,
		),
		// Unknown finish_reason maps to "unknown" stop_reason label; empty content does NOT record TTFT.
		sse(
			`{"choices":[{"delta":{},"finish_reason":"mystery_reason"}]}`,
			`[DONE]`,
		),
		// Mid-stream error DOES record TTFT and outcome="mid_stream_error".
		sse(
			`{"choices":[{"delta":{"content":"partial"}}]}`,
		),
	}}
	s.BaseURL = serve(t, f)
	c, err := New([]resolve.Settings{s}, Options{MaxRetries: 1, Backoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stream(context.Background(), request(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stream(context.Background(), request(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stream(context.Background(), request(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Stream(context.Background(), request(), nil); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("mid-stream err = %v, want io.ErrUnexpectedEOF", err)
	}

	if got := testutil.ToFloat64(modelRequestsTotal.WithLabelValues(string(prov), "chat", "ok", "end_turn")) - reqBefore; got != 1 {
		t.Fatalf("ok/end_turn requests delta = %v, want 1", got)
	}
	if got := testutil.ToFloat64(modelRequestsTotal.WithLabelValues(string(prov), "chat", "ok", "tool_use")) - toolReqBefore; got != 1 {
		t.Fatalf("ok/tool_use requests delta = %v, want 1", got)
	}
	if got := testutil.ToFloat64(modelRequestsTotal.WithLabelValues(string(prov), "chat", "ok", "unknown")) - unknownStopBefore; got != 1 {
		t.Fatalf("ok/unknown requests delta = %v, want 1", got)
	}
	if got := testutil.ToFloat64(modelRequestsTotal.WithLabelValues(string(prov), "chat", "rate_limit", "")) - errReqBefore; got != 1 {
		t.Fatalf("rate_limit requests delta = %v, want 1", got)
	}
	if got := testutil.ToFloat64(modelRequestsTotal.WithLabelValues(string(prov), "chat", "mid_stream_error", "")) - midErrBefore; got != 1 {
		t.Fatalf("mid_stream_error requests delta = %v, want 1", got)
	}
	if got := testutil.ToFloat64(modelRetriesTotal.WithLabelValues(string(prov), "chat", "backoff")) - retryBackoffBefore; got != 1 {
		t.Fatalf("backoff retries delta = %v, want 1", got)
	}
	if got := testutil.ToFloat64(modelTokensTotal.WithLabelValues(string(prov), "chat", "input")) - inTokBefore; got != 100 {
		t.Fatalf("input tokens delta = %v, want 100", got)
	}
	if got := testutil.ToFloat64(modelTokensTotal.WithLabelValues(string(prov), "chat", "output")) - outTokBefore; got != 20 {
		t.Fatalf("output tokens delta = %v, want 20", got)
	}
	if got := testutil.ToFloat64(modelTokensTotal.WithLabelValues(string(prov), "chat", "cache_read")) - crTokBefore; got != 40 {
		t.Fatalf("cache_read tokens delta = %v, want 40", got)
	}
	if got := histogramSampleCount(t, "railgrid_ai_model_ttft_seconds", map[string]string{"provider": string(prov), "wire": "chat"}) - ttftBefore; got != 3 {
		t.Fatalf("ttft sample count delta = %d, want 3 (text, tool-call-only, mid-stream error; NOT empty response)", got)
	}
	if got := histogramSampleCount(t, "railgrid_ai_model_request_duration_seconds", map[string]string{"provider": string(prov), "wire": "chat", "outcome": "ok"}) - durOkBefore; got != 3 {
		t.Fatalf("duration ok sample count delta = %d, want 3", got)
	}
	if got := histogramSampleCount(t, "railgrid_ai_model_request_duration_seconds", map[string]string{"provider": string(prov), "wire": "chat", "outcome": "rate_limit"}) - durRLBefore; got != 1 {
		t.Fatalf("duration rate_limit sample count delta = %d, want 1", got)
	}

	// Verify TTFT and cache_write on messagesWire.
	msgProv := aiv1alpha1.ModelProviderAnthropic
	msgTTFTBefore := histogramSampleCount(t, "railgrid_ai_model_ttft_seconds", map[string]string{"provider": string(msgProv), "wire": "messages"})
	msgCWBefore := testutil.ToFloat64(modelTokensTotal.WithLabelValues(string(msgProv), "messages", "cache_write"))
	msgFake := &fake{replies: []func(http.ResponseWriter){sse(
		`{"type":"message_start","message":{"usage":{"input_tokens":10,"cache_creation_input_tokens":25,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
		`{"type":"message_stop"}`,
	)}}
	ms := settings("claude-m", serve(t, msgFake), aiv1alpha1.ModelWireMessages)
	ms.Type = msgProv
	mc, err := New([]resolve.Settings{ms}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mc.Stream(context.Background(), request(), nil); err != nil {
		t.Fatal(err)
	}
	if got := histogramSampleCount(t, "railgrid_ai_model_ttft_seconds", map[string]string{"provider": string(msgProv), "wire": "messages"}) - msgTTFTBefore; got != 1 {
		t.Fatalf("messages ttft delta = %d, want 1", got)
	}
	if got := testutil.ToFloat64(modelTokensTotal.WithLabelValues(string(msgProv), "messages", "cache_write")) - msgCWBefore; got != 25 {
		t.Fatalf("messages cache_write tokens delta = %v, want 25", got)
	}

	// Verify TTFT on responsesWire and StopReason preserved across fallback failover.
	respProv := aiv1alpha1.ModelProviderOpenAI
	respTTFTBefore := histogramSampleCount(t, "railgrid_ai_model_ttft_seconds", map[string]string{"provider": string(respProv), "wire": "responses"})
	respRefusalBefore := testutil.ToFloat64(modelRequestsTotal.WithLabelValues(string(respProv), "responses", "ok", "refusal"))
	respPrimary := &fake{replies: []func(http.ResponseWriter){status(503, `{"error":{"message":"down"}}`)}}
	respSecondary := &fake{replies: []func(http.ResponseWriter){sse(
		`{"type":"response.refusal.delta","delta":"nope"}`,
		`{"type":"response.completed","response":{}}`,
	)}}
	rs1 := settings("r1", serve(t, respPrimary), aiv1alpha1.ModelWireResponses)
	rs1.Type = respProv
	rs2 := settings("r2", serve(t, respSecondary), aiv1alpha1.ModelWireResponses)
	rs2.Type = respProv
	rc, err := New([]resolve.Settings{rs1, rs2}, Options{MaxRetries: -1})
	if err != nil {
		t.Fatal(err)
	}
	fbResp, err := rc.Stream(context.Background(), request(), nil)
	if err != nil || fbResp.Model != "r2" || fbResp.StopReason != StopReasonRefusal {
		t.Fatalf("fallback response = %+v, err = %v, want r2/refusal", fbResp, err)
	}
	if got := histogramSampleCount(t, "railgrid_ai_model_ttft_seconds", map[string]string{"provider": string(respProv), "wire": "responses"}) - respTTFTBefore; got != 1 {
		t.Fatalf("responses ttft delta = %d, want 1", got)
	}
	if got := testutil.ToFloat64(modelRequestsTotal.WithLabelValues(string(respProv), "responses", "ok", "refusal")) - respRefusalBefore; got != 1 {
		t.Fatalf("responses ok/refusal delta = %v, want 1", got)
	}

	// Verify none of our model metrics expose high-cardinality labels.
	mfs, err := g.Gather()
	if err != nil {
		t.Fatal(err)
	}
	wantFound := 0
	for _, mf := range mfs {
		if !strings.HasPrefix(mf.GetName(), "railgrid_ai_model_") {
			continue
		}
		wantFound++
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				switch lp.GetName() {
				case "model", "sessionID", "session_id", "cluster":
					t.Fatalf("metric %s has disallowed high-cardinality label %q", mf.GetName(), lp.GetName())
				}
			}
		}
	}
	if wantFound != 5 {
		t.Fatalf("found %d railgrid_ai_model_* metric families, want 5", wantFound)
	}

	// Empty or arbitrary unknown provider maps to "unknown"; empty wire defaults to "chat".
	if p, w := metricLabels(resolve.Settings{}); p != "unknown" || w != "chat" {
		t.Fatalf("metricLabels(empty) = (%q, %q), want (unknown, chat)", p, w)
	}
	if p, w := metricLabels(resolve.Settings{Type: aiv1alpha1.ModelProviderType("custom-high-cardinality-name")}); p != "unknown" || w != "chat" {
		t.Fatalf("metricLabels(unknown) = (%q, %q), want (unknown, chat)", p, w)
	}
	if p, w := metricLabels(resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAI, Wire: aiv1alpha1.ModelWire("custom-wire")}); p != "openai" || w != "unknown" {
		t.Fatalf("metricLabels(unknown wire) = (%q, %q), want (openai, unknown)", p, w)
	}
}
