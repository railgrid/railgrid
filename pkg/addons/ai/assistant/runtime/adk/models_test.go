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

package adk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	openaimodel "github.com/cloudwego/eino-ext/components/model/openai"
	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

func TestTransportOf(t *testing.T) {
	for _, tc := range []struct {
		s    resolve.Settings
		want Transport
	}{
		{resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAI, Wire: aiv1alpha1.ModelWireResponses}, TransportResponses},
		{resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAI, Wire: aiv1alpha1.ModelWireChat}, TransportChat},
		{resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAICompatible, Wire: aiv1alpha1.ModelWireChat}, TransportChat},
		{resolve.Settings{Type: aiv1alpha1.ModelProviderGoogle, Wire: aiv1alpha1.ModelWireChat}, TransportGemini},
		{resolve.Settings{Type: aiv1alpha1.ModelProviderAnthropic, Wire: aiv1alpha1.ModelWireChat}, TransportChat},
	} {
		if got := TransportOf(tc.s); got != tc.want {
			t.Errorf("%s/%s: %s, want %s", tc.s.Type, tc.s.Wire, got, tc.want)
		}
	}
	if _, err := NewChatModel(context.Background(), resolve.Settings{Type: aiv1alpha1.ModelProviderCodex, APIKey: "k"}); err == nil {
		t.Error("a harness credential built a chat model")
	}
}

func TestReasoningEffortAndTokens(t *testing.T) {
	chat := resolve.Settings{Wire: aiv1alpha1.ModelWireChat}
	for model, want := range map[string]string{"gpt-6-luna": "none", "openai/gpt-6-sol-2026-10-01": "none", "gpt-5.6-luna": "none", "gpt-4.1": ""} {
		s := chat
		s.ModelID = model
		if got := reasoningEffort(s); got != want {
			t.Errorf("%s: effort %q, want %q", model, got, want)
		}
	}
	s := chat
	s.ModelID, s.ReasoningEffort = "gpt-6-luna", "high"
	if reasoningEffort(s) != "high" {
		t.Error("the Model's effort is not kept")
	}
	responses := resolve.Settings{Wire: aiv1alpha1.ModelWireResponses, ModelID: "gpt-6-luna"}
	if reasoningEffort(responses) != "" {
		t.Error("Responses got the Chat Completions compatibility effort")
	}
	for model, want := range map[string]bool{"gpt-4o": true, "gpt-5": false, "o3-mini": false, "openai/gpt-6.1-sol": false, "llama-3": true} {
		if supportsTemperature(model) != want {
			t.Errorf("%s: temperature %v", model, !want)
		}
	}
}

func TestChatCompletionsBackfillsContent(t *testing.T) {
	bodies := make(chan map[string]any, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies <- body
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"1","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`)
	}))
	defer server.Close()
	m, err := NewChatModel(context.Background(), resolve.Settings{Type: aiv1alpha1.ModelProviderOpenAICompatible, Wire: aiv1alpha1.ModelWireChat, BaseURL: server.URL, ModelID: "gpt-4o", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	index := 0
	out, err := m.Generate(context.Background(), []*schema.Message{
		schema.UserMessage("go"),
		schema.AssistantMessage("", []schema.ToolCall{{Index: &index, ID: "c", Type: "function", Function: schema.FunctionCall{Name: "f", Arguments: "{}"}}}),
		schema.ToolMessage("done", "c"),
	})
	if err != nil || out.Content != "OK" || out.ResponseMeta.Usage.PromptTokens != 3 {
		t.Fatalf("response %+v: %v", out, err)
	}
	body := <-bodies
	messages, _ := body["messages"].([]any)
	call, _ := messages[1].(map[string]any)
	if content, ok := call["content"]; !ok || content != "" {
		t.Fatalf("a call-only message is sent without content: %v", call)
	}
	if body["temperature"] == nil {
		t.Fatalf("a model that takes a temperature was sent none: %v", body)
	}
}

const responsesFixtureText = `{"id":"resp_1","object":"response","status":"completed","model":"gpt-6.1-sol","output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"OK","annotations":[]}]}],"usage":{"input_tokens":12,"output_tokens":5,"total_tokens":17,"input_tokens_details":{"cached_tokens":3},"output_tokens_details":{"reasoning_tokens":2}}}`

func responsesFixture(t *testing.T, handler http.HandlerFunc) einomodel.BaseChatModel {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	m, err := NewChatModel(context.Background(), resolve.Settings{
		Type: aiv1alpha1.ModelProviderOpenAI, Wire: aiv1alpha1.ModelWireResponses, BaseURL: server.URL + "/v1", ModelID: "gpt-6.1-sol", APIKey: "test-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func responsesRequest(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" {
		t.Errorf("request %s %s, want POST /v1/responses", r.Method, r.URL.Path)
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Errorf("decode request: %v", err)
	}
	return body
}

func TestResponsesGenerate(t *testing.T) {
	requests := make(chan map[string]any, 1)
	m := responsesFixture(t, func(w http.ResponseWriter, r *http.Request) {
		requests <- responsesRequest(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, responsesFixtureText)
	})
	s := resolve.Settings{Wire: aiv1alpha1.ModelWireResponses, ModelID: "gpt-6.1-sol"}
	out, err := m.Generate(context.Background(), []*schema.Message{schema.SystemMessage("Be concise."), schema.UserMessage("Status?")},
		maxTokensOption(s, 4096), einomodel.WithTools([]*schema.ToolInfo{{Name: "get_status", Desc: "Get status"}}))
	if err != nil {
		t.Fatal(err)
	}
	if out.Content != "OK" || out.ResponseMeta.Usage.TotalTokens != 17 {
		t.Fatalf("response %#v", out)
	}
	body := <-requests
	if body["store"] != false || body["max_output_tokens"] != float64(4096) {
		t.Fatalf("storage and budget %#v", body)
	}
	tools, _ := body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools %#v", body["tools"])
	}
	tool, _ := tools[0].(map[string]any)
	if parameters, _ := tool["parameters"].(map[string]any); tool["strict"] != false || parameters["type"] != "object" {
		t.Fatalf("a tool without arguments needs an object schema and strict off: %#v", tool)
	}
	for _, forbidden := range []string{"temperature", "max_tokens", "previous_response_id"} {
		if _, ok := body[forbidden]; ok {
			t.Errorf("unexpected request field %s", forbidden)
		}
	}
}

func responsesEvent(w io.Writer, payload string) { _, _ = fmt.Fprintf(w, "data: %s\n\n", payload) }

func responsesToolStream(w io.Writer, terminal string) {
	responsesEvent(w, `{"type":"response.created","response":{"id":"resp_tools","status":"in_progress","output":[]}}`)
	responsesEvent(w, `{"type":"response.output_item.added","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[]}}`)
	responsesEvent(w, `{"type":"response.reasoning_summary_text.delta","item_id":"rs_1","output_index":0,"summary_index":0,"delta":"private reasoning summary"}`)
	responsesEvent(w, `{"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"private reasoning summary"}],"encrypted_content":"opaque-signature"}}`)
	responsesEvent(w, `{"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read_file","arguments":"","status":"in_progress"}}`)
	responsesEvent(w, `{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"{\"path\":"}`)
	responsesEvent(w, `{"type":"response.function_call_arguments.delta","item_id":"fc_1","output_index":1,"delta":"\"README.md\"}"}`)
	responsesEvent(w, `{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"README.md\"}","status":"completed"}}`)
	if terminal != "" {
		responsesEvent(w, terminal)
	}
}

// TestResponsesContinuationSurvivesCheckpoint streams a tool round whose
// encrypted reasoning must go back with the tool's result, round-trips the
// response through the turn's JSON checkpoint, and continues from it.
func TestResponsesContinuationSurvivesCheckpoint(t *testing.T) {
	requests := make(chan map[string]any, 2)
	m := responsesFixture(t, func(w http.ResponseWriter, r *http.Request) {
		body := responsesRequest(t, r)
		requests <- body
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			responsesToolStream(w, `{"type":"response.completed","response":{"id":"resp_tools","status":"completed","output":[],"usage":{"input_tokens":10,"output_tokens":4,"total_tokens":14}}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, responsesFixtureText)
	})
	input := []*schema.Message{schema.UserMessage("Read README.md.")}
	stream, err := m.Stream(context.Background(), input, einomodel.WithTools([]*schema.ToolInfo{{Name: "read_file", Desc: "Read a file"}}))
	if err != nil {
		t.Fatal(err)
	}
	var chunks []*schema.Message
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		chunks = append(chunks, chunk)
	}
	stream.Close()
	response, err := schema.ConcatMessages(chunks)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.ToolCalls) != 1 || response.ToolCalls[0].Function.Arguments != `{"path":"README.md"}` || response.ResponseMeta.FinishReason == "" {
		t.Fatalf("streamed tool call %#v", response)
	}
	raw, err := json.Marshal(state{Version: stateVersion, Messages: append(input, response)})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "private reasoning summary") || !strings.Contains(string(raw), "opaque-signature") {
		t.Fatalf("the checkpoint keeps only the opaque continuation: %s", raw)
	}
	restored, err := readState(raw)
	if err != nil {
		t.Fatal(err)
	}
	history := append(restored.Messages, schema.ToolMessage("README contents", "call_1", schema.WithToolName("read_file")))
	if _, err := m.Generate(context.Background(), history); err != nil {
		t.Fatalf("continue after the checkpoint: %v", err)
	}
	<-requests
	continued, _ := json.Marshal((<-requests)["input"])
	for _, want := range []string{"opaque-signature", "rs_1", "fc_1", "function_call_output", "call_1", "README contents"} {
		if !strings.Contains(string(continued), want) {
			t.Errorf("the continued request omitted %q: %s", want, continued)
		}
	}
}

func TestResponsesUnfinishedStreamsFail(t *testing.T) {
	for _, tc := range []struct {
		name               string
		terminal           string
		retry, overflowing bool
	}{
		{name: "transport ended before completion", retry: true},
		{name: "incomplete", terminal: `{"type":"response.incomplete","response":{"id":"resp_tools","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}}`},
		{name: "server failure", retry: true, terminal: `{"type":"response.failed","response":{"id":"resp_tools","status":"failed","error":{"code":"server_error","message":"provider failed"},"output":[]}}`},
		{name: "rate limit", retry: true, terminal: `{"type":"response.failed","response":{"id":"resp_tools","status":"failed","error":{"code":"rate_limit_exceeded","message":"try later"},"output":[]}}`},
		{name: "context overflow", overflowing: true, terminal: `{"type":"response.failed","response":{"id":"resp_tools","status":"failed","error":{"code":"context_length_exceeded","message":"input is too large"},"output":[]}}`},
		{name: "error event server failure", retry: true, terminal: `{"type":"error","code":"server_error","message":"provider failed"}`},
		{name: "error event context overflow", overflowing: true, terminal: `{"type":"error","code":"context_length_exceeded","message":"input is too large"}`},
		{name: "error event invalid prompt", terminal: `{"type":"error","code":"invalid_prompt","message":"invalid request"}`},
		{name: "SDK error envelope", retry: true, terminal: `{"error":{"code":"server_error","message":"provider failed","type":"server_error"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := responsesFixture(t, func(w http.ResponseWriter, r *http.Request) {
				_ = responsesRequest(t, r)
				w.Header().Set("Content-Type", "text/event-stream")
				responsesToolStream(w, tc.terminal)
			})
			m := &boundedModel{BaseChatModel: base, timeout: 5 * time.Second}
			stream, err := m.Stream(context.Background(), []*schema.Message{schema.UserMessage("Read the file.")})
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			for {
				message, err := stream.Recv()
				if errors.Is(err, io.EOF) {
					t.Fatal("an unfinished response ended clean")
				}
				if err != nil {
					if Retryable(err) != tc.retry {
						t.Errorf("retry %v, want %v: %v", !tc.retry, tc.retry, err)
					}
					if IsContextOverflow(err) != tc.overflowing {
						t.Errorf("overflow %v, want %v: %v", !tc.overflowing, tc.overflowing, err)
					}
					return
				}
				if message != nil && message.ResponseMeta != nil && message.ResponseMeta.FinishReason != "" {
					t.Fatalf("an unfinished response carried finish %q", message.ResponseMeta.FinishReason)
				}
			}
		})
	}
}

func TestResponsesHTTPErrors(t *testing.T) {
	for _, tc := range []struct {
		name               string
		status             int
		message            string
		retry, overflowing bool
	}{
		{name: "invalid parameter", status: 400, message: "unsupported parameter"},
		{name: "invalid credential", status: 401, message: "incorrect API key"},
		{name: "rate limit", status: 429, message: "rate limit exceeded", retry: true},
		{name: "outage", status: 503, message: "service temporarily unavailable", retry: true},
		{name: "context overflow", status: 400, message: "maximum context length exceeded", overflowing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := responsesFixture(t, func(w http.ResponseWriter, r *http.Request) {
				_ = responsesRequest(t, r)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": tc.message, "type": "invalid_request_error", "code": "fixture_error"}})
			})
			_, err := m.Generate(context.Background(), []*schema.Message{schema.UserMessage("OK")})
			if err == nil {
				t.Fatal("no error")
			}
			if Retryable(err) != tc.retry || IsContextOverflow(err) != tc.overflowing {
				t.Errorf("retry %v overflow %v: %v", Retryable(err), IsContextOverflow(err), err)
			}
		})
	}
}

func TestCompactionModelOffersNoTools(t *testing.T) {
	requests := make(chan map[string]any, 1)
	base := responsesFixture(t, func(w http.ResponseWriter, r *http.Request) {
		requests <- responsesRequest(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, responsesFixtureText)
	})
	m := &compactionModel{BaseChatModel: base}
	if _, err := m.Generate(context.Background(), []*schema.Message{schema.UserMessage(compactionPrompt)},
		einomodel.WithTools([]*schema.ToolInfo{{Name: "read_file", Desc: "Read a file"}})); err != nil {
		t.Fatal(err)
	}
	body := <-requests
	if tools, ok := body["tools"].([]any); ok && len(tools) > 0 {
		t.Fatalf("the compaction request offered tools: %#v", tools)
	}
}

type fixtureRoundTripper func(*http.Request) (*http.Response, error)

func (f fixtureRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type fixtureBody struct {
	*strings.Reader
	closed bool
}

func (b *fixtureBody) Close() error { b.closed = true; return nil }

// TestResponsesStreamMetadataIsPerRequest interleaves two streams a byte at
// a time: every frame boundary is crossed, and each request keeps its own
// continuation.
func TestResponsesStreamMetadataIsPerRequest(t *testing.T) {
	const wire = ": comment\r\nevent: response.output_item.done\r\ndata: {\"type\":\"response.output_item.done\",\r\ndata: \"item\":{\"type\":\"reasoning\",\"id\":\"rs_%s\",\"encrypted_content\":\"old_%s\",\"summary\":[{\"text\":\"private summary\"}]}}\r\n\r\ndata: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"type\":\"reasoning\",\"id\":\"rs_%s\",\"encrypted_content\":\"signature_%s\"}]}}\r\n\r\n"
	wires := []string{fmt.Sprintf(wire, "first", "first", "first", "first"), fmt.Sprintf(wire, "second", "second", "second", "second")}
	sources := map[string]*fixtureBody{"/first": {Reader: strings.NewReader(wires[0])}, "/second": {Reader: strings.NewReader(wires[1])}}
	transport := &responsesTransport{base: fixtureRoundTripper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: sources[r.URL.Path]}, nil
	})}
	metadata := []*responsesStreamMetadata{{}, {}}
	responses := make([]*http.Response, 2)
	for i, path := range []string{"/first", "/second"} {
		ctx := context.WithValue(context.Background(), responsesStreamMetadataKey{}, metadata[i])
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://fixture.test"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if responses[i], err = transport.RoundTrip(r); err != nil {
			t.Fatal(err)
		}
	}
	var received [2]strings.Builder
	done := [2]bool{}
	for !done[0] || !done[1] {
		for i, r := range responses {
			if done[i] {
				continue
			}
			var b [1]byte
			n, err := r.Body.Read(b[:])
			received[i].Write(b[:n])
			if err == io.EOF {
				done[i] = true
			} else if err != nil {
				t.Fatal(err)
			}
		}
	}
	for i, name := range []string{"first", "second"} {
		if received[i].String() != wires[i] {
			t.Fatalf("%s body changed while observed", name)
		}
		message := &schema.AgenticMessage{Role: schema.AgenticRoleTypeAssistant}
		if err := metadata[i].restore(message); err != nil {
			t.Fatal(err)
		}
		if len(message.ContentBlocks) != 1 {
			t.Fatalf("%s reasoning items %d, want one", name, len(message.ContentBlocks))
		}
		block := message.ContentBlocks[0]
		if block.Reasoning == nil || block.Reasoning.Signature != "signature_"+name || block.Reasoning.Text != "" || responsesItemID(block) != "rs_"+name {
			t.Fatalf("%s reasoning %#v", name, block)
		}
		_ = responses[i].Body.Close()
		if !sources["/"+name].closed {
			t.Fatalf("%s body not closed", name)
		}
	}
}

// stall is a model whose stream sends one chunk and then nothing.
type stall struct{ einomodel.BaseChatModel }

func (stall) Stream(ctx context.Context, _ []*schema.Message, _ ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	reader, writer := schema.Pipe[*schema.Message](1)
	go func() {
		defer writer.Close()
		writer.Send(&schema.Message{Role: schema.Assistant, Content: "hel"}, nil)
		<-ctx.Done()
	}()
	return reader, nil
}

func TestBoundedModelTimesOutAnIdleStream(t *testing.T) {
	m := &boundedModel{BaseChatModel: stall{}, timeout: 50 * time.Millisecond}
	stream, err := m.Stream(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if chunk, err := stream.Recv(); err != nil || chunk.Content != "hel" {
		t.Fatalf("first chunk %v: %v", chunk, err)
	}
	_, err = stream.Recv()
	var timeout *TimeoutError
	if !errors.As(err, &timeout) || timeout.Code != "model_stream_idle_timeout" || !Retryable(err) {
		t.Fatalf("idle stream: %v", err)
	}
}

func TestErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		err                error
		retry, overflowing bool
	}{
		{&openaimodel.APIError{HTTPStatusCode: 429}, true, false},
		{&openaimodel.APIError{HTTPStatusCode: 500}, true, false},
		{&openaimodel.APIError{HTTPStatusCode: 401, Message: "bad key"}, false, false},
		{&openaimodel.APIError{HTTPStatusCode: 400, Message: "prompt is too long"}, false, true},
		{&openaimodel.APIError{HTTPStatusCode: 500, Message: "prompt is too long"}, true, false},
		{&ResponsesFailure{Code: "context_length_exceeded"}, false, true},
		{fmt.Errorf("gateway: %w", io.ErrUnexpectedEOF), true, false},
		{context.Canceled, false, false},
		{errors.New("upstream said: too many tokens"), false, true},
		{&OverflowError{Cause: errors.New("x")}, false, true},
	} {
		if Retryable(tc.err) != tc.retry || IsContextOverflow(tc.err) != tc.overflowing {
			t.Errorf("%v: retry %v overflow %v", tc.err, Retryable(tc.err), IsContextOverflow(tc.err))
		}
	}
}

func TestEvictOldestKeepsPairs(t *testing.T) {
	index := 0
	calls := schema.AssistantMessage("", []schema.ToolCall{{Index: &index, ID: "c", Function: schema.FunctionCall{Name: "f"}}})
	in := []*schema.Message{schema.SystemMessage("s"), calls, schema.ToolMessage("r", "c"), schema.UserMessage("u1"), schema.UserMessage("u2")}
	out, ok := evictOldest(in, false)
	if !ok || len(out) != 3 || out[0].Role != schema.System || out[1].Content != "u1" {
		t.Fatalf("evicted %+v", out)
	}
	out, ok = evictOldest(out, false)
	if !ok || len(out) != 2 || out[1].Content != "u2" {
		t.Fatalf("evicted %+v", out)
	}
	if _, ok := evictOldest(out, false); ok {
		t.Fatal("the newest message was evicted")
	}
	prompt := []*schema.Message{schema.UserMessage("old"), schema.UserMessage(compactionPrompt)}
	if out, ok := evictOldest(prompt, true); !ok || len(out) != 1 || out[0].Content != compactionPrompt {
		t.Fatalf("compaction eviction %+v", out)
	}
}

func TestNormalizeBatch(t *testing.T) {
	calls := []schema.ToolCall{
		{ID: "a", Function: schema.FunctionCall{Name: "f", Arguments: ` {"y":1,"x":2} `}},
		{Function: schema.FunctionCall{Name: "f", Arguments: ""}},
		{ID: "old", Function: schema.FunctionCall{Name: "g", Arguments: "{}"}},
	}
	out, err := normalizeBatch(calls, 3, map[string]bool{"old": true})
	if err != nil {
		t.Fatal(err)
	}
	if out[0].ID != "a" || out[0].Function.Arguments != `{"x":2,"y":1}` || out[0].Type != "function" {
		t.Fatalf("first %+v", out[0])
	}
	if out[1].ID == "" || out[1].Function.Arguments != "{}" || out[2].ID == "old" || *out[2].Index != 2 {
		t.Fatalf("renamed %+v %+v", out[1], out[2])
	}
	again, _ := normalizeBatch(calls, 3, map[string]bool{"old": true})
	if again[1].ID != out[1].ID {
		t.Fatal("a synthetic id is not stable")
	}
	for _, bad := range []schema.ToolCall{
		{ID: "x", Function: schema.FunctionCall{Name: "f", Arguments: "[1]"}},
		{ID: "x", Function: schema.FunctionCall{Name: "", Arguments: "{}"}},
		{ID: "x", Type: "custom", Function: schema.FunctionCall{Name: "f", Arguments: "{}"}},
	} {
		if _, err := normalizeBatch([]schema.ToolCall{bad}, 1, map[string]bool{}); !errors.Is(err, ErrInvalidToolBatch) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	conflict := []schema.ToolCall{
		{ID: "x", Function: schema.FunctionCall{Name: "f", Arguments: "{}"}},
		{ID: "x", Function: schema.FunctionCall{Name: "g", Arguments: "{}"}},
	}
	if _, err := normalizeBatch(conflict, 1, map[string]bool{}); !errors.Is(err, ErrInvalidToolBatch) {
		t.Errorf("one id for two calls: %v", err)
	}
}

func TestPlanFromWriteTodos(t *testing.T) {
	plan, err := planFromWriteTodos(`{"todos":[{"content":"  Read\nfiles ","activeForm":"Reading","status":"completed"},{"content":"Write","activeForm":"Writing","status":"in_progress"}]}`)
	if err != nil || len(plan.Steps) != 2 || plan.Steps[0].Content != "Read files" {
		t.Fatalf("plan %+v: %v", plan, err)
	}
	for _, bad := range []string{
		`{"todos":[]}`,
		`{"todos":[{"content":"a","activeForm":"a","status":"done"}]}`,
		`{"todos":[{"content":"a","activeForm":"a","status":"in_progress"},{"content":"b","activeForm":"b","status":"in_progress"}]}`,
		`{"todos":[{"content":"a","status":"pending"}]}`,
		`{"todos":[],"extra":1}`,
	} {
		if _, err := planFromWriteTodos(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestSafeFailureRedacts(t *testing.T) {
	got := safeFailure(errors.New(`call failed: Authorization: Bearer abc.def api_key="s3cret" https://u:p@host/x sk-live123`))
	for _, secret := range []string{"abc.def", "s3cret", "u:p@", "sk-live123"} {
		if strings.Contains(got, secret) {
			t.Errorf("%q leaks %q", got, secret)
		}
	}
	long := safeFailure(errors.New(strings.Repeat("é", 3000)))
	if len(long) > maxFailureText+len("error: ") || !strings.HasSuffix(long, "...") {
		t.Errorf("unbounded failure text of %d bytes", len(long))
	}
}

func TestUsagePricing(t *testing.T) {
	u := usageOf(&schema.TokenUsage{PromptTokens: 1000, CompletionTokens: 100}, resolve.Settings{InputPerMillion: "2.50", OutputPerMillion: "10"})
	if u.USDMicros != 3500 || u.CostBasis != "catalog_estimate" || u.Completeness != "complete" {
		t.Fatalf("usage %+v", u)
	}
	if u := usageOf(nil, resolve.Settings{}); u.Completeness != "unavailable" {
		t.Fatalf("unreported usage %+v", u)
	}
}

func TestGoogleLocation(t *testing.T) {
	for base, want := range map[string]string{
		"": "global",
		"https://europe-west4-aiplatform.googleapis.com":                                   "europe-west4",
		"https://aiplatform.googleapis.com/v1/projects/p/locations/us-central1/publishers": "us-central1",
	} {
		if got := googleCloudLocation(base); got != want {
			t.Errorf("%q: %q, want %q", base, got, want)
		}
	}
	if got := geminiNativeBaseURL("https://generativelanguage.googleapis.com/v1beta/openai"); got != "https://generativelanguage.googleapis.com" {
		t.Errorf("native base %q", got)
	}
	if _, err := geminiClientConfig(resolve.Settings{APIKey: `{"type":"service_account"}`}); err == nil {
		t.Error("an incomplete service account was accepted")
	}
	if c, err := geminiClientConfig(resolve.Settings{APIKey: "key"}); err != nil || c.APIKey != "key" {
		t.Errorf("API key config %+v: %v", c, err)
	}
}
