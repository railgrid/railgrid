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
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// chatWire is Chat Completions: POST {base}/chat/completions, streamed.
type chatWire struct{}

type chatMessage struct {
	Role string `json:"role"`
	// Content is text, null for an assistant message of calls only, or the
	// parts of a user message that shows images.
	Content    any            `json:"content"`
	ToolCalls  []chatToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
}

const googleSkipThoughtSignature = "skip_thought_signature_validator"

type chatToolCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
	ExtraContent *chatToolCallExtra `json:"extra_content,omitempty"`
}

type chatToolCallExtra struct {
	Google *chatToolCallGoogleExtra `json:"google,omitempty"`
}

type chatToolCallGoogleExtra struct {
	ThoughtSignature string `json:"thought_signature,omitempty"`
}

func sendGoogleThoughtSignature(s resolve.Settings) bool {
	return s.Type == aiv1alpha1.ModelProviderGoogle
}

func fallbackGoogleThoughtSignature(s resolve.Settings) bool {
	return s.Type == aiv1alpha1.ModelProviderGoogle
}

type chatTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

type chatRequest struct {
	Model               string         `json:"model"`
	Messages            []chatMessage  `json:"messages"`
	Tools               []chatTool     `json:"tools,omitempty"`
	Stream              bool           `json:"stream"`
	StreamOptions       map[string]any `json:"stream_options,omitempty"`
	MaxTokens           int64          `json:"max_tokens,omitempty"`
	MaxCompletionTokens int64          `json:"max_completion_tokens,omitempty"`
	ReasoningEffort     string         `json:"reasoning_effort,omitempty"`
}

type chatChunk struct {
	Choices []struct {
		Index        int    `json:"index"`
		FinishReason string `json:"finish_reason"`
		Delta        struct {
			Content          string         `json:"content"`
			Refusal          string         `json:"refusal"`
			ReasoningContent string         `json:"reasoning_content"`
			Reasoning        string         `json:"reasoning"`
			ToolCalls        []chatToolCall `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        int64 `json:"prompt_tokens"`
		CompletionTokens    int64 `json:"completion_tokens"`
		PromptTokensDetails *struct {
			CachedTokens int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Error *errorBody `json:"error"`
}

type errorBody struct {
	Message string `json:"message"`
	Code    any    `json:"code"`
	Type    string `json:"type"`
}

func (e *errorBody) apiError(status int) *APIError {
	code := ""
	if e.Code != nil {
		code = strings.Trim(fmt.Sprint(e.Code), `"`)
	}
	return &APIError{Status: status, Code: code, Type: e.Type, Message: e.Message}
}

func chatBody(s resolve.Settings, req Request) chatRequest {
	body := chatRequest{
		Model:           s.ModelID,
		Stream:          true,
		StreamOptions:   map[string]any{"include_usage": true},
		ReasoningEffort: s.ReasoningEffort,
	}
	if req.MaxOutputTokens > 0 {
		// OpenAI renamed the field for its reasoning models; everything
		// else OpenAI-shaped still reads the old one.
		if s.Type == aiv1alpha1.ModelProviderOpenAI {
			body.MaxCompletionTokens = req.MaxOutputTokens
		} else {
			body.MaxTokens = req.MaxOutputTokens
		}
	}
	text := func(s string) *string { return &s }
	if system := systemText(req.System); system != "" {
		body.Messages = append(body.Messages, chatMessage{Role: "system", Content: text(system)})
	}
	// A tool's answer is text on this wire. The images its call showed
	// follow the answers of the round they came in, as a message of the
	// user's role that says which tool each is from.
	var shown []runtime.Message
	flush := func() {
		if parts := toolImageParts(shown, "text", func(img runtime.Image) any {
			return map[string]any{"type": "image_url", "image_url": map[string]string{"url": dataURL(img)}}
		}); parts != nil {
			body.Messages = append(body.Messages, chatMessage{Role: "user", Content: parts})
		}
		shown = nil
	}
	for _, m := range req.Messages {
		if m.Role != runtime.RoleTool {
			flush()
		} else if len(m.Images) > 0 {
			shown = append(shown, m)
		}
		cm := chatMessage{Role: string(m.Role), Content: text(m.Content), ToolCallID: m.ToolCallID}
		for _, call := range m.ToolCalls {
			var tc chatToolCall
			tc.ID, tc.Type = call.ID, "function"
			tc.Function.Name, tc.Function.Arguments = call.Name, call.Arguments
			if call.ThoughtSignature != "" && sendGoogleThoughtSignature(s) {
				tc.ExtraContent = &chatToolCallExtra{
					Google: &chatToolCallGoogleExtra{ThoughtSignature: call.ThoughtSignature},
				}
			}
			cm.ToolCalls = append(cm.ToolCalls, tc)
		}
		if m.Role == runtime.RoleAssistant && len(cm.ToolCalls) > 0 && cm.ToolCalls[0].ExtraContent == nil && fallbackGoogleThoughtSignature(s) {
			cm.ToolCalls[0].ExtraContent = &chatToolCallExtra{
				Google: &chatToolCallGoogleExtra{ThoughtSignature: googleSkipThoughtSignature},
			}
		}
		if m.Role == runtime.RoleAssistant && m.Content == "" && len(m.ToolCalls) > 0 {
			cm.Content = nil
		}
		if m.Role == runtime.RoleUser && len(m.Images) > 0 {
			parts := []any{}
			if m.Content != "" {
				parts = append(parts, map[string]string{"type": "text", "text": m.Content})
			}
			for _, img := range m.Images {
				parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": dataURL(img)}})
			}
			cm.Content = parts
		}
		body.Messages = append(body.Messages, cm)
	}
	flush()
	if tc := turnContextText(req.DynamicSystem); tc != "" {
		if n := len(body.Messages); n > 0 && body.Messages[n-1].Role == "user" {
			switch c := body.Messages[n-1].Content.(type) {
			case []any:
				body.Messages[n-1].Content = append(c, map[string]string{"type": "text", "text": tc})
			case *string:
				if c == nil || *c == "" {
					body.Messages[n-1].Content = text(tc)
				} else {
					body.Messages[n-1].Content = text(*c + "\n\n" + tc)
				}
			default:
				body.Messages = append(body.Messages, chatMessage{Role: "user", Content: text(tc)})
			}
		} else {
			body.Messages = append(body.Messages, chatMessage{Role: "user", Content: text(tc)})
		}
	}
	for _, t := range req.Tools {
		var ct chatTool
		ct.Type = "function"
		ct.Function.Name, ct.Function.Description, ct.Function.Parameters = t.Name, t.Description, t.Schema
		body.Tools = append(body.Tools, ct)
	}
	return body
}

func chatStopReason(reason string) StopReason {
	switch reason {
	case "length":
		return StopReasonMaxTokens
	case "content_filter":
		return StopReasonRefusal
	case "tool_calls", "function_call":
		return StopReasonToolUse
	case "stop":
		return StopReasonEndTurn
	default:
		return ""
	}
}

func (chatWire) call(ctx context.Context, c *http.Client, s resolve.Settings, req Request, on func(Delta), onStart func(), now func() time.Time) (Response, error) {
	resp, err := postAt(ctx, c, apiBase(s)+"/chat/completions", bearer(s), chatBody(s, req), now)
	if err != nil {
		return Response{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	var out Response
	var content, reasoning strings.Builder
	calls := map[int]*runtime.ToolCall{}
	lastIndex := -1
	finishReason := ""
	refused, reported, done := false, false, false
	err = readEvents(resp.Body, func(_, data string) (bool, error) {
		if data == "[DONE]" {
			done = true
			return true, nil
		}
		var chunk chatChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return false, fmt.Errorf("decoding a stream chunk: %w", err)
		}
		if chunk.Error != nil {
			return false, chunk.Error.apiError(0)
		}
		if chunk.Usage != nil {
			out.Usage.InputTokens, out.Usage.OutputTokens = chunk.Usage.PromptTokens, chunk.Usage.CompletionTokens
			out.cache.read = 0
			if chunk.Usage.PromptTokensDetails != nil {
				out.cache.read = chunk.Usage.PromptTokensDetails.CachedTokens
			}
			reported = true
		}
		for _, choice := range chunk.Choices {
			if choice.Index != 0 {
				continue
			}
			if choice.FinishReason != "" {
				finishReason = choice.FinishReason
			}
			d := choice.Delta
			if r := d.ReasoningContent + d.Reasoning; r != "" {
				onStart()
				reasoning.WriteString(r)
				on(Delta{Reasoning: r})
			}
			if d.Content != "" {
				onStart()
				content.WriteString(d.Content)
				on(Delta{Text: d.Content})
			}
			if d.Refusal != "" {
				refused = true
				onStart()
				content.WriteString(d.Refusal)
				on(Delta{Text: d.Refusal})
			}
			for _, tc := range d.ToolCalls {
				onStart()
				var index int
				switch {
				case tc.Index != nil:
					index = *tc.Index
				case lastIndex >= 0 && tc.ID == "" && tc.Function.Name == "":
					index = lastIndex
				default:
					index = len(calls)
				}
				lastIndex = index
				call := calls[index]
				if call == nil {
					call = &runtime.ToolCall{}
					calls[index] = call
				}
				if tc.ID != "" {
					call.ID = tc.ID
				}
				if tc.Function.Name != "" {
					call.Name += tc.Function.Name
				}
				call.Arguments += tc.Function.Arguments
				if tc.ExtraContent != nil && tc.ExtraContent.Google != nil && tc.ExtraContent.Google.ThoughtSignature != "" {
					call.ThoughtSignature = tc.ExtraContent.Google.ThoughtSignature
				}
			}
		}
		return false, nil
	})
	if err != nil {
		return Response{}, err
	}
	if !done {
		return Response{}, fmt.Errorf("stream ended before [DONE]: %w", io.ErrUnexpectedEOF)
	}
	out.Content, out.Reasoning = content.String(), reasoning.String()
	indexes := make([]int, 0, len(calls))
	for i := range calls {
		indexes = append(indexes, i)
	}
	sort.Ints(indexes)
	for _, i := range indexes {
		out.ToolCalls = append(out.ToolCalls, *calls[i])
	}
	out.StopReason = chatStopReason(finishReason)
	if refused {
		out.StopReason = StopReasonRefusal
	} else if len(out.ToolCalls) > 0 && (out.StopReason == StopReasonEndTurn || out.StopReason == "") {
		out.StopReason = StopReasonToolUse
	}
	out.Usage.Completeness = assistant.UsageComplete
	if !reported {
		out.Usage.Completeness = assistant.UsageUnavailable
	}
	return out, nil
}

// toolImageParts is the content of the message that carries the images tool
// calls showed, on a wire whose tool answers are text: for each tool, a line
// naming it (a part of type textType) and its images, as part makes them.
// Nil when no message has an image.
func toolImageParts(messages []runtime.Message, textType string, part func(runtime.Image) any) []any {
	var parts []any
	for _, m := range messages {
		if len(m.Images) == 0 {
			continue
		}
		parts = append(parts, map[string]string{"type": textType, "text": fmt.Sprintf("Shown by the tool %s (call %s) with its result above:", m.Name, m.ToolCallID)})
		for _, img := range m.Images {
			parts = append(parts, part(img))
		}
	}
	return parts
}

// dataURL is an image inline, as Chat Completions and Responses take one.
func dataURL(img runtime.Image) string {
	return "data:" + img.MediaType + ";base64," + base64.StdEncoding.EncodeToString(img.Data)
}

// post sends body with the wire's headers and returns a 2xx response, or the
// provider's error.
func post(ctx context.Context, c *http.Client, url string, headers func(*http.Request), body any) (*http.Response, error) {
	return postAt(ctx, c, url, headers, body, time.Now)
}

func postAt(ctx context.Context, c *http.Client, url string, headers func(*http.Request), body any, now func() time.Time) (*http.Response, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "text/event-stream")
	headers(r)
	resp, err := c.Do(r)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var wrapped struct {
		Error *errorBody `json:"error"`
	}
	failure := &APIError{Status: resp.StatusCode, Message: strings.TrimSpace(string(data))}
	if json.Unmarshal(data, &wrapped) == nil && wrapped.Error != nil {
		failure = wrapped.Error.apiError(resp.StatusCode)
	}
	if now == nil {
		now = time.Now
	}
	at := retryAt(resp.StatusCode, resp.Header, now())
	if !at.IsZero() {
		failure.RetryAt = wholeSecond(at)
		return nil, &retryAfterError{err: failure, at: at}
	}
	return nil, failure
}

// readEvents reads a server-sent event stream and hands each event's name
// and data to fn, until fn says stop or the stream ends.
func readEvents(r io.Reader, fn func(event, data string) (stop bool, err error)) error {
	reader := bufio.NewReaderSize(r, 64<<10)
	var event string
	var data []string
	dispatch := func() (bool, error) {
		if len(data) == 0 {
			event = ""
			return false, nil
		}
		stop, err := fn(event, strings.Join(data, "\n"))
		event, data = "", nil
		return stop, err
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		eof := errors.Is(err, io.EOF)
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if stop, err := dispatch(); err != nil || stop {
				return err
			}
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
		if eof {
			_, err := dispatch()
			return err
		}
	}
}
