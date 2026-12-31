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

// responsesWire is the Responses API: POST {base}/responses, streamed, and
// stateless (store: false): every request carries the whole conversation, the
// same as Chat Completions, so either wire resumes from the same transcript.
type responsesWire struct{}

type responsesRequest struct {
	Model           string            `json:"model"`
	Instructions    string            `json:"instructions,omitempty"`
	Input           []responsesItem   `json:"input"`
	Tools           []responsesTool   `json:"tools,omitempty"`
	Stream          bool              `json:"stream"`
	Store           bool              `json:"store"`
	MaxOutputTokens int64             `json:"max_output_tokens,omitempty"`
	Reasoning       map[string]string `json:"reasoning,omitempty"`
	PromptCacheKey  string            `json:"prompt_cache_key,omitempty"`
}

type responsesItem struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
	Role string `json:"role,omitempty"`
	// Content is a message's text, or the parts of a user message that
	// shows images.
	Content   any    `json:"content,omitempty"`
	CallID    string `json:"call_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	Output    string `json:"output,omitempty"`
}

type responsesTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
}

type responsesEvent struct {
	Type         string        `json:"type"`
	Delta        string        `json:"delta"`
	Refusal      string        `json:"refusal"`
	ItemID       string        `json:"item_id"`
	OutputIndex  int           `json:"output_index"`
	ContentIndex int           `json:"content_index"`
	Item         responsesItem `json:"item"`
	Code         any           `json:"code"`
	Message      string        `json:"message"`
	Response     struct {
		Error             *errorBody `json:"error"`
		IncompleteDetails *struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Usage *struct {
			InputTokens        int64 `json:"input_tokens"`
			OutputTokens       int64 `json:"output_tokens"`
			InputTokensDetails *struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
	} `json:"response"`
}

func responsesBody(s resolve.Settings, req Request) responsesRequest {
	body := responsesRequest{
		Model:           s.ModelID,
		Instructions:    systemText(req.System),
		Stream:          true,
		MaxOutputTokens: req.MaxOutputTokens,
		PromptCacheKey:  req.CacheKey,
		Input:           []responsesItem{},
	}
	if s.ReasoningEffort != "" {
		body.Reasoning = map[string]string{"effort": s.ReasoningEffort}
	}
	// As on the chat wire, a tool's answer is text and the images its call
	// showed follow the round's answers in a message of the user's role.
	var shown []runtime.Message
	flush := func() {
		if parts := toolImageParts(shown, "input_text", func(img runtime.Image) any {
			return map[string]string{"type": "input_image", "image_url": dataURL(img)}
		}); parts != nil {
			body.Input = append(body.Input, responsesItem{Type: "message", Role: "user", Content: parts})
		}
		shown = nil
	}
	for _, m := range req.Messages {
		if m.Role != runtime.RoleTool {
			flush()
		} else if len(m.Images) > 0 {
			shown = append(shown, m)
		}
		switch m.Role {
		case runtime.RoleTool:
			body.Input = append(body.Input, responsesItem{Type: "function_call_output", CallID: m.ToolCallID, Output: m.Content})
		case runtime.RoleAssistant:
			if m.Content != "" {
				body.Input = append(body.Input, responsesItem{Type: "message", Role: "assistant", Content: m.Content})
			}
			for _, call := range m.ToolCalls {
				body.Input = append(body.Input, responsesItem{Type: "function_call", CallID: call.ID, Name: call.Name, Arguments: call.Arguments})
			}
		default:
			item := responsesItem{Type: "message", Role: string(m.Role), Content: m.Content}
			if m.Role == runtime.RoleUser && len(m.Images) > 0 {
				parts := []any{}
				if m.Content != "" {
					parts = append(parts, map[string]string{"type": "input_text", "text": m.Content})
				}
				for _, img := range m.Images {
					parts = append(parts, map[string]string{"type": "input_image", "image_url": dataURL(img)})
				}
				item.Content = parts
			}
			body.Input = append(body.Input, item)
		}
	}
	flush()
	if tc := turnContextText(req.DynamicSystem); tc != "" {
		body.Input = append(body.Input, responsesItem{Type: "message", Role: "user", Content: tc})
	}
	for _, t := range req.Tools {
		body.Tools = append(body.Tools, responsesTool{Type: "function", Name: t.Name, Description: t.Description, Parameters: t.Schema})
	}
	return body
}

func (responsesWire) call(ctx context.Context, c *http.Client, s resolve.Settings, req Request, on func(Delta), onStart func(), now func() time.Time) (Response, error) {
	resp, err := postAt(ctx, c, apiBase(s)+"/responses", bearer(s), responsesBody(s, req), now)
	if err != nil {
		return Response{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	var out Response
	var content, reasoning strings.Builder
	type pending struct {
		index int
		call  runtime.ToolCall
	}
	calls := map[string]*pending{}
	refusalDeltaSeen := map[[2]int]bool{}
	refusalDoneSeen := map[[2]int]bool{}
	refused, reported, done, incomplete := false, false, false, false
	err = readEvents(resp.Body, func(_, data string) (bool, error) {
		var ev responsesEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return false, fmt.Errorf("decoding a stream event: %w", err)
		}
		switch ev.Type {
		case "response.output_text.delta":
			if ev.Delta != "" {
				onStart()
				content.WriteString(ev.Delta)
				on(Delta{Text: ev.Delta})
			}
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			if ev.Delta != "" {
				onStart()
				reasoning.WriteString(ev.Delta)
				on(Delta{Reasoning: ev.Delta})
			}
		case "response.refusal.delta":
			if ev.Delta != "" {
				refused = true
				refusalDeltaSeen[[2]int{ev.OutputIndex, ev.ContentIndex}] = true
				onStart()
				content.WriteString(ev.Delta)
				on(Delta{Text: ev.Delta})
			}
		case "response.refusal.done":
			refused = true
			key := [2]int{ev.OutputIndex, ev.ContentIndex}
			if !refusalDeltaSeen[key] && !refusalDoneSeen[key] && ev.Refusal != "" {
				refusalDoneSeen[key] = true
				onStart()
				content.WriteString(ev.Refusal)
				on(Delta{Text: ev.Refusal})
			}
		case "response.output_item.added":
			if ev.Item.Type == "function_call" {
				onStart()
				calls[ev.Item.ID] = &pending{index: ev.OutputIndex, call: runtime.ToolCall{ID: ev.Item.CallID, Name: ev.Item.Name, Arguments: ev.Item.Arguments}}
			}
		case "response.function_call_arguments.delta":
			if p := calls[ev.ItemID]; p != nil {
				p.call.Arguments += ev.Delta
			}
		case "response.output_item.done":
			switch ev.Item.Type {
			case "function_call":
				onStart()
				calls[ev.Item.ID] = &pending{index: ev.OutputIndex, call: runtime.ToolCall{ID: ev.Item.CallID, Name: ev.Item.Name, Arguments: ev.Item.Arguments}}
			case "message":
				if parts, ok := ev.Item.Content.([]any); ok {
					for ci, raw := range parts {
						part, ok := raw.(map[string]any)
						if !ok || part["type"] != "refusal" {
							continue
						}
						refused = true
						key := [2]int{ev.OutputIndex, ci}
						text, _ := part["refusal"].(string)
						if !refusalDeltaSeen[key] && !refusalDoneSeen[key] && text != "" {
							refusalDoneSeen[key] = true
							onStart()
							content.WriteString(text)
							on(Delta{Text: text})
						}
					}
				}
			}
		case "response.completed", "response.incomplete":
			if ev.Type == "response.incomplete" {
				incomplete = true
				reason := ""
				if ev.Response.IncompleteDetails != nil {
					reason = ev.Response.IncompleteDetails.Reason
				}
				switch reason {
				case "", "max_output_tokens":
					out.StopReason = StopReasonMaxTokens
				case "content_filter":
					out.StopReason = StopReasonRefusal
				default:
					out.StopReason = ""
				}
			}
			if u := ev.Response.Usage; u != nil {
				out.Usage.InputTokens, out.Usage.OutputTokens = u.InputTokens, u.OutputTokens
				if u.InputTokensDetails != nil {
					out.cache.read = u.InputTokensDetails.CachedTokens
				}
				reported = true
			}
			done = true
			return true, nil
		case "response.failed":
			if ev.Response.Error != nil {
				return false, ev.Response.Error.apiError(0)
			}
			return false, &APIError{Code: "server_error", Message: "the response failed"}
		case "error":
			return false, (&errorBody{Code: ev.Code, Message: ev.Message}).apiError(0)
		}
		return false, nil
	})
	if err != nil {
		return Response{}, err
	}
	if !done {
		return Response{}, fmt.Errorf("stream ended before the response completed: %w", io.ErrUnexpectedEOF)
	}
	ordered := make([]*pending, 0, len(calls))
	for _, p := range calls {
		ordered = append(ordered, p)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].index < ordered[j].index })
	for _, p := range ordered {
		out.ToolCalls = append(out.ToolCalls, p.call)
	}
	if !incomplete {
		switch {
		case refused:
			out.StopReason = StopReasonRefusal
		case len(out.ToolCalls) > 0:
			out.StopReason = StopReasonToolUse
		default:
			out.StopReason = StopReasonEndTurn
		}
	}
	out.Content, out.Reasoning = content.String(), reasoning.String()
	out.Usage.Completeness = assistant.UsageComplete
	if !reported {
		out.Usage.Completeness = assistant.UsageUnavailable
	}
	return out, nil
}
