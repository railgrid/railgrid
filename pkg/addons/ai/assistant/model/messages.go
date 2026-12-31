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
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// messagesWire is Anthropic's Messages API: POST {base}/messages, streamed.
//
// A model that thinks writes signed thinking blocks, and a tool round has to
// send the blocks of the response that made the calls back unchanged, or the
// model refuses it. They travel as the response's Continuation, tagged with
// the model id that wrote them: a fallback to another model, which could not
// verify them, sends the response without them.
type messagesWire struct{}

const (
	anthropicVersion = "2023-06-01"
	// thinkingBindingBeta lets the 5.5 models drop a signed thinking block
	// whose conversation prefix changed (a compaction, a resumed turn with a
	// new system prompt) instead of refusing the request.
	thinkingBindingBeta = "thinking-binding-controls-2026-08-01"

	// defaultMaxTokens is the output cap of a request that names none: the
	// API requires one. Explicit xhigh and max effort get room to think.
	defaultMaxTokens           = 16384
	defaultMaxTokensHighEffort = 65536

	// Opus 4.5 thinks only within an explicit budget, sized to the request's
	// output cap and kept within these bounds.
	maxThinkingBudget = 8192
	minThinkingBudget = 1024
	minThinkingOutput = 1024
)

type cacheControl struct {
	Type string `json:"type"`
}

var ephemeralCache = &cacheControl{Type: "ephemeral"}

type systemTextBlock struct {
	Type         string        `json:"type"`
	Text         string        `json:"text"`
	CacheControl *cacheControl `json:"cache_control,omitempty"`
}

type messagesRequest struct {
	Model        string            `json:"model"`
	System       []systemTextBlock `json:"system,omitempty"`
	Messages     []messagesMessage `json:"messages"`
	Tools        []messagesTool    `json:"tools,omitempty"`
	MaxTokens    int64             `json:"max_tokens"`
	Stream       bool              `json:"stream"`
	Thinking     *messagesThinking `json:"thinking,omitempty"`
	OutputConfig *outputConfig     `json:"output_config,omitempty"`
}

type messagesThinking struct {
	// Type is adaptive, or enabled with a budget.
	Type         string        `json:"type"`
	BudgetTokens int64         `json:"budget_tokens,omitempty"`
	BlockBinding *blockBinding `json:"block_binding,omitempty"`
}

type blockBinding struct {
	PrefixMismatchBehavior string `json:"prefix_mismatch_behavior"`
}

type outputConfig struct {
	Effort string `json:"effort"`
}

type messagesMessage struct {
	Role    string `json:"role"`
	Content []any  `json:"content"`
}

type messagesTool struct {
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	InputSchema  json.RawMessage `json:"input_schema"`
	CacheControl *cacheControl   `json:"cache_control,omitempty"`
}

type textBlock struct {
	Type         string        `json:"type"`
	Text         string        `json:"text"`
	CacheControl *cacheControl `json:"cache_control,omitempty"`
}

// imageBlock is an image a user message shows, inline.
type imageBlock struct {
	Type         string        `json:"type"`
	Source       imageSource   `json:"source"`
	CacheControl *cacheControl `json:"cache_control,omitempty"`
}

type imageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type toolUseBlock struct {
	Type         string          `json:"type"`
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Input        json.RawMessage `json:"input"`
	CacheControl *cacheControl   `json:"cache_control,omitempty"`
}

// toolResultBlock is a tool's answer. Content is its text, or, when the call
// showed images, a text block and an image block for each.
type toolResultBlock struct {
	Type         string        `json:"type"`
	ToolUseID    string        `json:"tool_use_id"`
	Content      any           `json:"content"`
	CacheControl *cacheControl `json:"cache_control,omitempty"`
}

// continuation is a Response.Continuation of this wire: the thinking and
// redacted thinking blocks of one response, verbatim, and the model that
// signed them.
type continuation struct {
	Model  string            `json:"model"`
	Blocks []json.RawMessage `json:"blocks"`
}

type messagesUsage struct {
	InputTokens              *int64 `json:"input_tokens"`
	OutputTokens             *int64 `json:"output_tokens"`
	CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
}

// fold takes every count u states: message_start reports the input and
// message_delta the running totals, so the later word is the right one.
func (t *messagesUsage) fold(u *messagesUsage) {
	if u == nil {
		return
	}
	for _, f := range []struct{ dst, src **int64 }{
		{&t.InputTokens, &u.InputTokens}, {&t.OutputTokens, &u.OutputTokens},
		{&t.CacheCreationInputTokens, &u.CacheCreationInputTokens}, {&t.CacheReadInputTokens, &u.CacheReadInputTokens},
	} {
		if *f.src != nil {
			*f.dst = *f.src
		}
	}
}

type messagesEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message *struct {
		Usage *messagesUsage `json:"usage"`
	} `json:"message"`
	ContentBlock *struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Text      string          `json:"text"`
		Thinking  string          `json:"thinking"`
		Signature string          `json:"signature"`
		Data      string          `json:"data"`
		Input     json.RawMessage `json:"input"`
	} `json:"content_block"`
	Delta *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *messagesUsage `json:"usage"`
	Error *errorBody     `json:"error"`
}

// block is one content block as it streams.
type block struct {
	typ, id, name       string
	text, thinking, sig strings.Builder
	data                string
	input               strings.Builder
	startInput          json.RawMessage
}

// messagesBase is the API root. One without a path is the API's origin,
// which serves the API under /v1.
func messagesBase(s resolve.Settings) string {
	base := strings.TrimRight(s.BaseURL, "/")
	if _, rest, ok := strings.Cut(base, "://"); ok && !strings.Contains(rest, "/") {
		base += "/v1"
	}
	return base
}

func messagesHeaders(s resolve.Settings, beta string) func(*http.Request) {
	return func(r *http.Request) {
		r.Header.Set("x-api-key", s.APIKey)
		r.Header.Set("anthropic-version", anthropicVersion)
		if beta != "" {
			r.Header.Set("anthropic-beta", beta)
		}
	}
}

// thinkingOf is how a model is asked to think, and the beta it needs. The
// 5.5 models think adaptively and bind their blocks; Opus 4.5 thinks only
// within a budget; the 4.6 to 4.8 models think adaptively once an effort is
// named. Any other model is left to its default, with the effort passed on.
func thinkingOf(modelID, effort string, maxTokens int64) (*messagesThinking, string, error) {
	switch id := strings.ToLower(strings.TrimSpace(modelID)); {
	case id == "claude-opus-5-5" || id == "claude-sonnet-5-5" || id == "claude-haiku-5-5":
		return &messagesThinking{Type: "adaptive", BlockBinding: &blockBinding{PrefixMismatchBehavior: "drop_block"}}, thinkingBindingBeta, nil
	case effort == "":
		return nil, "", nil
	case id == "claude-opus-4-5" || strings.HasPrefix(id, "claude-opus-4-5-"):
		if maxTokens < minThinkingBudget+minThinkingOutput {
			return nil, "", fmt.Errorf("model %s thinks within a budget and needs max tokens of at least %d", modelID, minThinkingBudget+minThinkingOutput)
		}
		return &messagesThinking{Type: "enabled", BudgetTokens: min(maxThinkingBudget, maxTokens-minThinkingOutput)}, "", nil
	case id == "claude-opus-4-6" || id == "claude-sonnet-4-6" || id == "claude-opus-4-7" || id == "claude-opus-4-8":
		return &messagesThinking{Type: "adaptive"}, "", nil
	}
	return nil, "", nil
}

func messagesBody(s resolve.Settings, req Request) (messagesRequest, string, error) {
	body := messagesRequest{Model: s.ModelID, Stream: true, MaxTokens: req.MaxOutputTokens, Messages: []messagesMessage{}}
	if body.MaxTokens <= 0 {
		body.MaxTokens = defaultMaxTokens
		if s.ReasoningEffort == "xhigh" || s.ReasoningEffort == "max" {
			body.MaxTokens = defaultMaxTokensHighEffort
		}
	}
	thinking, beta, err := thinkingOf(s.ModelID, s.ReasoningEffort, body.MaxTokens)
	if err != nil {
		return messagesRequest{}, "", err
	}
	body.Thinking = thinking
	if s.ReasoningEffort != "" {
		body.OutputConfig = &outputConfig{Effort: s.ReasoningEffort}
	}

	system := append([]string(nil), req.System...)
	add := func(role string, blocks ...any) {
		if len(blocks) == 0 {
			return
		}
		// The API alternates roles: tool results and the user's words after
		// them are one user message, results first.
		if n := len(body.Messages); n > 0 && body.Messages[n-1].Role == role {
			body.Messages[n-1].Content = append(body.Messages[n-1].Content, blocks...)
			return
		}
		body.Messages = append(body.Messages, messagesMessage{Role: role, Content: blocks})
	}
	for _, m := range req.Messages {
		switch m.Role {
		case runtime.RoleSystem:
			system = append(system, m.Content)
		case runtime.RoleTool:
			var content any = m.Content
			if len(m.Images) > 0 {
				blocks := []any{}
				if strings.TrimSpace(m.Content) != "" {
					blocks = append(blocks, textBlock{Type: "text", Text: m.Content})
				}
				for _, img := range m.Images {
					blocks = append(blocks, imageBlock{Type: "image", Source: imageSource{
						Type: "base64", MediaType: img.MediaType, Data: base64.StdEncoding.EncodeToString(img.Data),
					}})
				}
				content = blocks
			}
			add("user", toolResultBlock{Type: "tool_result", ToolUseID: m.ToolCallID, Content: content})
		case runtime.RoleAssistant:
			var blocks []any
			var c continuation
			if len(m.Continuation) > 0 && json.Unmarshal(m.Continuation, &c) == nil && c.Model == s.ModelID {
				for _, b := range c.Blocks {
					blocks = append(blocks, b)
				}
			}
			if strings.TrimSpace(m.Content) != "" {
				blocks = append(blocks, textBlock{Type: "text", Text: m.Content})
			}
			for _, call := range m.ToolCalls {
				blocks = append(blocks, toolUseBlock{Type: "tool_use", ID: call.ID, Name: call.Name, Input: toolInput(call.Arguments)})
			}
			add("assistant", blocks...)
		default:
			var blocks []any
			for _, img := range m.Images {
				blocks = append(blocks, imageBlock{Type: "image", Source: imageSource{
					Type: "base64", MediaType: img.MediaType, Data: base64.StdEncoding.EncodeToString(img.Data),
				}})
			}
			if strings.TrimSpace(m.Content) != "" {
				blocks = append(blocks, textBlock{Type: "text", Text: m.Content})
			}
			add("user", blocks...)
		}
	}
	if staticText := systemText(system); staticText != "" {
		body.System = append(body.System, systemTextBlock{Type: "text", Text: staticText, CacheControl: ephemeralCache})
	}
	for _, t := range req.Tools {
		body.Tools = append(body.Tools, messagesTool{Name: t.Name, Description: t.Description, InputSchema: t.Schema})
	}
	if len(body.Tools) > 0 {
		body.Tools[len(body.Tools)-1].CacheControl = ephemeralCache
	}
	markLastCacheableMessageBlock(body.Messages)
	if tc := turnContextText(req.DynamicSystem); tc != "" {
		add("user", textBlock{Type: "text", Text: tc})
	}
	return body, beta, nil
}

// markLastCacheableMessageBlock attaches an ephemeral cache breakpoint to the
// trailing cacheable content block, skipping raw continuation thinking blocks
// because Anthropic rejects cache_control on them.
func markLastCacheableMessageBlock(messages []messagesMessage) {
	for i := len(messages) - 1; i >= 0; i-- {
		content := messages[i].Content
		for j := len(content) - 1; j >= 0; j-- {
			switch b := content[j].(type) {
			case textBlock:
				b.CacheControl = ephemeralCache
				content[j] = b
				return
			case toolResultBlock:
				switch c := b.Content.(type) {
				case string:
					if strings.TrimSpace(c) == "" {
						continue
					}
				case []any:
					if len(c) == 0 {
						continue
					}
				case nil:
					continue
				}
				b.CacheControl = ephemeralCache
				content[j] = b
				return
			case toolUseBlock:
				b.CacheControl = ephemeralCache
				content[j] = b
				return
			case imageBlock:
				b.CacheControl = ephemeralCache
				content[j] = b
				return
			}
		}
	}
}

// toolInput is a call's arguments as the object the API takes: the model's
// JSON when it is one, else the text kept under "arguments".
func toolInput(arguments string) json.RawMessage {
	arguments = strings.TrimSpace(arguments)
	if arguments == "" {
		return json.RawMessage("{}")
	}
	var object map[string]json.RawMessage
	if json.Unmarshal([]byte(arguments), &object) == nil && object != nil {
		return json.RawMessage(arguments)
	}
	raw, _ := json.Marshal(map[string]string{"arguments": arguments})
	return raw
}

// streamError is an error event, with Anthropic's error types named the way
// Retryable reads a stream error's code.
func streamError(e *errorBody) *APIError {
	err := e.apiError(0)
	switch e.Type {
	case "overloaded_error", "api_error":
		err.Code = "server_error"
	case "rate_limit_error":
		err.Code = "rate_limit_exceeded"
	default:
		if err.Code == "" {
			err.Code = e.Type
		}
	}
	return err
}

func messagesStopReason(reason string) StopReason {
	switch reason {
	case "max_tokens", "model_context_window_exceeded":
		return StopReasonMaxTokens
	case "refusal":
		return StopReasonRefusal
	case "tool_use":
		return StopReasonToolUse
	case "end_turn", "stop_sequence":
		return StopReasonEndTurn
	default:
		return ""
	}
}

func (messagesWire) call(ctx context.Context, c *http.Client, s resolve.Settings, req Request, on func(Delta), onStart func(), now func() time.Time) (Response, error) {
	body, beta, err := messagesBody(s, req)
	if err != nil {
		return Response{}, err
	}
	resp, err := postAt(ctx, c, messagesBase(s)+"/messages", messagesHeaders(s, beta), body, now)
	if err != nil {
		return Response{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	blocks := map[int]*block{}
	var usage messagesUsage
	stopReason := ""
	done := false
	err = readEvents(resp.Body, func(_, data string) (bool, error) {
		var ev messagesEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return false, fmt.Errorf("decoding a stream event: %w", err)
		}
		switch ev.Type {
		case "message_start":
			if ev.Message != nil {
				usage.fold(ev.Message.Usage)
			}
		case "content_block_start":
			cb := ev.ContentBlock
			if cb == nil {
				return false, nil
			}
			b := &block{typ: cb.Type, id: cb.ID, name: cb.Name, data: cb.Data, startInput: cb.Input}
			blocks[ev.Index] = b
			switch cb.Type {
			case "text":
				if cb.Text != "" {
					onStart()
					b.text.WriteString(cb.Text)
					on(Delta{Text: cb.Text})
				}
			case "thinking":
				b.sig.WriteString(cb.Signature)
				if cb.Thinking != "" {
					onStart()
					b.thinking.WriteString(cb.Thinking)
					on(Delta{Reasoning: cb.Thinking})
				}
			case "tool_use":
				onStart()
			}
		case "content_block_delta":
			b, d := blocks[ev.Index], ev.Delta
			if b == nil || d == nil {
				return false, nil
			}
			switch d.Type {
			case "text_delta":
				if d.Text != "" {
					onStart()
					b.text.WriteString(d.Text)
					on(Delta{Text: d.Text})
				}
			case "thinking_delta":
				if d.Thinking != "" {
					onStart()
					b.thinking.WriteString(d.Thinking)
					on(Delta{Reasoning: d.Thinking})
				}
			case "signature_delta":
				b.sig.WriteString(d.Signature)
			case "input_json_delta":
				b.input.WriteString(d.PartialJSON)
			}
		case "message_delta":
			usage.fold(ev.Usage)
			if ev.Delta != nil && ev.Delta.StopReason != "" {
				stopReason = ev.Delta.StopReason
			}
		case "message_stop":
			done = true
			return true, nil
		case "error":
			if ev.Error == nil {
				return false, &APIError{Code: "server_error", Message: "the stream reported an error"}
			}
			return false, streamError(ev.Error)
		}
		return false, nil
	})
	if err != nil {
		return Response{}, err
	}
	if !done {
		return Response{}, fmt.Errorf("stream ended before message_stop: %w", io.ErrUnexpectedEOF)
	}

	var out Response
	var content, reasoning strings.Builder
	cont := continuation{Model: s.ModelID}
	indexes := make([]int, 0, len(blocks))
	for i := range blocks {
		indexes = append(indexes, i)
	}
	sort.Ints(indexes)
	for _, i := range indexes {
		b := blocks[i]
		switch b.typ {
		case "text":
			content.WriteString(b.text.String())
		case "tool_use":
			args := b.input.String()
			if strings.TrimSpace(args) == "" {
				args = string(b.startInput)
			}
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			out.ToolCalls = append(out.ToolCalls, runtime.ToolCall{ID: b.id, Name: b.name, Arguments: args})
		case "thinking":
			reasoning.WriteString(b.thinking.String())
			raw, err := json.Marshal(struct {
				Type      string `json:"type"`
				Thinking  string `json:"thinking"`
				Signature string `json:"signature"`
			}{"thinking", b.thinking.String(), b.sig.String()})
			if err != nil {
				return Response{}, err
			}
			cont.Blocks = append(cont.Blocks, raw)
		case "redacted_thinking":
			raw, err := json.Marshal(struct {
				Type string `json:"type"`
				Data string `json:"data"`
			}{"redacted_thinking", b.data})
			if err != nil {
				return Response{}, err
			}
			cont.Blocks = append(cont.Blocks, raw)
		}
	}
	out.Content, out.Reasoning = content.String(), reasoning.String()
	out.StopReason = messagesStopReason(stopReason)
	if len(cont.Blocks) > 0 {
		if out.Continuation, err = json.Marshal(cont); err != nil {
			return Response{}, err
		}
	}
	if usage.InputTokens == nil && usage.OutputTokens == nil {
		out.Usage.Completeness = assistant.UsageUnavailable
		return out, nil
	}
	read, write := deref(usage.CacheReadInputTokens), deref(usage.CacheCreationInputTokens)
	out.Usage = assistant.Usage{
		InputTokens:  deref(usage.InputTokens) + read + write,
		OutputTokens: deref(usage.OutputTokens),
		Completeness: assistant.UsageComplete,
	}
	out.cache = cacheTokens{read: read, write: write}
	return out, nil
}

func deref(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}
