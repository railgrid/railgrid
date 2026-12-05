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
	"strings"

	"github.com/cloudwego/eino-ext/components/model/agenticopenai"
	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/components"
	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	openaischema "github.com/cloudwego/eino/schema/openai"
	"github.com/openai/openai-go/v3/responses"

	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

const (
	responsesItemIDKey    = "railgrid_openai_responses_item_id"
	responsesReasoningKey = "railgrid_openai_responses_reasoning"
	responsesToolStateKey = "railgrid_openai_responses_tool_state"
)

// responsesModel adapts eino's native Responses model to the chat model
// boundary the agent, its middleware and its callbacks use. Eino owns the
// HTTP protocol, the SSE parsing and the conversion of provider items.
//
// Nothing is stored at the provider: the encrypted reasoning a tool round
// needs to continue travels on the tool calls' Extra, so a checkpoint carries
// it and a resumed turn sends it back.
type responsesModel struct {
	model     einomodel.AgenticModel
	modelName string
}

var _ einomodel.BaseChatModel = (*responsesModel)(nil)

func newResponsesModel(ctx context.Context, s resolve.Settings) (einomodel.BaseChatModel, error) {
	if s.BaseURL == "" {
		return nil, fmt.Errorf("model %q has no base URL", s.Model)
	}
	store, retries := false, 0
	var reasoning *responses.ReasoningParam
	if effort := reasoningEffort(s); effort != "" {
		reasoning = &responses.ReasoningParam{Effort: responses.ReasoningEffort(effort)}
	}
	m, err := agenticopenai.NewResponsesModel(ctx, &agenticopenai.ResponsesConfig{
		APIKey:     strings.TrimSpace(s.APIKey),
		BaseURL:    strings.TrimRight(strings.TrimSpace(s.BaseURL), "/"),
		Model:      strings.TrimSpace(s.ModelID),
		HTTPClient: &http.Client{Transport: &responsesTransport{base: &providerTransport{base: http.DefaultTransport}}},
		// Retries are the agent's (ModelRetryConfig), which knows a context
		// overflow from a dropped connection.
		MaxRetries: &retries,
		Store:      &store,
		Include:    []responses.ResponseIncludable{responses.ResponseIncludableReasoningEncryptedContent},
		Reasoning:  reasoning,
	})
	if err != nil {
		return nil, fmt.Errorf("create eino OpenAI Responses model: %w", err)
	}
	return &responsesModel{model: m, modelName: strings.TrimSpace(s.ModelID)}, nil
}

func (*responsesModel) GetType() string { return "OpenAIResponses" }

func (*responsesModel) IsCallbacksEnabled() bool { return true }

func (m *responsesModel) Generate(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.Message, error) {
	ctx, config := m.start(ctx, input, opts)
	messages, err := responsesInput(input)
	var native []einomodel.Option
	if err == nil {
		native, err = responsesOptions(opts)
	}
	if err != nil {
		callbacks.OnError(ctx, err)
		return nil, err
	}
	result, err := m.model.Generate(responsesNativeContext(ctx), messages, native...)
	if err == nil {
		err = responsesCompletionError(result, true)
	}
	if err == nil {
		err = responsesValidateContinuation(result)
	}
	if err != nil {
		callbacks.OnError(ctx, err)
		return nil, err
	}
	out := responsesOutput(result)
	responsesCompleteOutput(out, result, false)
	callbacks.OnEnd(ctx, responsesCallbackOutput(out, config))
	return out, nil
}

func (m *responsesModel) Stream(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	ctx, config := m.start(ctx, input, opts)
	messages, err := responsesInput(input)
	var native []einomodel.Option
	if err == nil {
		native, err = responsesOptions(opts)
	}
	if err != nil {
		callbacks.OnError(ctx, err)
		return nil, err
	}
	metadata := &responsesStreamMetadata{}
	nativeCtx := context.WithValue(responsesNativeContext(ctx), responsesStreamMetadataKey{}, metadata)
	nativeCtx = context.WithValue(nativeCtx, streamRequestKey{}, true)
	stream, err := m.model.Stream(nativeCtx, messages, native...)
	if err != nil {
		err = metadata.wrapError(err)
		callbacks.OnError(ctx, err)
		return nil, err
	}
	var chunks []*schema.AgenticMessage
	callIndices := map[string]int{}
	completed := false
	out := schema.StreamReaderWithConvert(stream, func(chunk *schema.AgenticMessage) (*einomodel.CallbackOutput, error) {
		if chunk == nil {
			return nil, schema.ErrNoValue
		}
		if err := responsesCompletionError(chunk, false); err != nil {
			return nil, err
		}
		chunks = append(chunks, chunk)
		for _, block := range chunk.ContentBlocks {
			if block != nil && block.FunctionToolCall != nil && block.FunctionToolCall.CallID != "" && block.StreamingMeta != nil {
				callIndices[block.FunctionToolCall.CallID] = block.StreamingMeta.Index
			}
		}
		message := responsesOutput(chunk)
		if responsesCompleted(chunk) {
			full, err := schema.ConcatAgenticMessages(chunks)
			if err != nil {
				return nil, fmt.Errorf("assemble OpenAI Responses output: %w", err)
			}
			if err := metadata.restore(full); err != nil {
				return nil, err
			}
			// Native concatenation drops StreamingMeta. Restore each call's
			// original index so terminal metadata merges into the same call.
			for _, block := range full.ContentBlocks {
				if block != nil && block.FunctionToolCall != nil {
					if index, ok := callIndices[block.FunctionToolCall.CallID]; ok {
						block.StreamingMeta = &schema.StreamingMeta{Index: index}
					}
				}
			}
			responsesCompleteOutput(message, full, true)
			completed = true
			chunks = nil
		}
		return responsesCallbackOutput(message, config), nil
	}, schema.WithErrWrapper(metadata.wrapError), schema.WithOnEOF(func() (any, error) {
		if !completed {
			return nil, metadata.wrapError(fmt.Errorf("OpenAI Responses stream ended before response.completed: %w", io.ErrUnexpectedEOF))
		}
		return nil, io.EOF
	}))
	_, out = callbacks.OnEndWithStreamOutput(ctx, out)
	return schema.StreamReaderWithConvert(out, func(chunk *einomodel.CallbackOutput) (*schema.Message, error) {
		return chunk.Message, nil
	}), nil
}

func (m *responsesModel) start(ctx context.Context, input []*schema.Message, opts []einomodel.Option) (context.Context, *einomodel.Config) {
	options := einomodel.GetCommonOptions(nil, opts...)
	config := &einomodel.Config{Model: m.modelName}
	if options.Model != nil {
		config.Model = *options.Model
	}
	if options.MaxTokens != nil {
		config.MaxTokens = *options.MaxTokens
	}
	ctx = callbacks.EnsureRunInfo(ctx, m.GetType(), components.ComponentOfChatModel)
	return callbacks.OnStart(ctx, &einomodel.CallbackInput{
		Messages: input, Tools: options.Tools, ToolChoice: options.ToolChoice, Config: config,
	}), config
}

// responsesNativeContext keeps the run's callbacks to this wrapper: they
// consume schema.Message, and the native agentic model must not invoke the
// same handlers a second time.
func responsesNativeContext(ctx context.Context) context.Context {
	return callbacks.InitCallbacks(ctx, &callbacks.RunInfo{
		Type: "AgenticOpenAI/Responses", Component: components.ComponentOfAgenticModel,
	})
}

func responsesCallbackOutput(message *schema.Message, config *einomodel.Config) *einomodel.CallbackOutput {
	out := &einomodel.CallbackOutput{Message: message, Config: config}
	if message.ResponseMeta != nil && message.ResponseMeta.Usage != nil {
		usage := message.ResponseMeta.Usage
		out.TokenUsage = &einomodel.TokenUsage{
			PromptTokens: usage.PromptTokens, CompletionTokens: usage.CompletionTokens, TotalTokens: usage.TotalTokens,
			PromptTokenDetails:      einomodel.PromptTokenDetails{CachedTokens: usage.PromptTokenDetails.CachedTokens},
			CompletionTokensDetails: einomodel.CompletionTokensDetails{ReasoningTokens: usage.CompletionTokensDetails.ReasoningTokens},
		}
	}
	return out
}

// responsesOptions forwards the common options. Chat-specific ones cannot
// be: the native agentic model refuses ToolChoice and takes its typed
// AgenticToolChoice instead.
func responsesOptions(opts []einomodel.Option) ([]einomodel.Option, error) {
	common := einomodel.GetCommonOptions(nil, opts...)
	var result []einomodel.Option
	if common.Model != nil {
		result = append(result, einomodel.WithModel(*common.Model))
	}
	if common.Temperature != nil {
		result = append(result, einomodel.WithTemperature(*common.Temperature))
	}
	if common.TopP != nil {
		result = append(result, einomodel.WithTopP(*common.TopP))
	}
	if common.MaxTokens != nil {
		result = append(result, einomodel.WithMaxTokens(*common.MaxTokens))
	}
	if common.Stop != nil {
		result = append(result, einomodel.WithStop(common.Stop))
	}
	if common.Tools != nil {
		tools, err := responsesTools(common.Tools)
		if err != nil {
			return nil, err
		}
		result = append(result, einomodel.WithTools(tools))
	}
	if common.DeferredTools != nil {
		tools, err := responsesTools(common.DeferredTools)
		if err != nil {
			return nil, err
		}
		result = append(result, einomodel.WithDeferredTools(tools))
	}
	if common.ToolSearchTool != nil {
		tools, err := responsesTools([]*schema.ToolInfo{common.ToolSearchTool})
		if err != nil {
			return nil, err
		}
		result = append(result, einomodel.WithToolSearchTool(tools[0]))
	}
	// Responses normalizes function schemas to strict mode unless told not
	// to; tools with optional fields and free-form objects keep their
	// declared schema only with strict off.
	if count := len(common.Tools) + len(common.DeferredTools); count > 0 {
		fields := make(map[string]any, count)
		for i := range count {
			fields[fmt.Sprintf("tools.%d.strict", i)] = false
		}
		result = append(result, agenticopenai.WithExtraFields(fields))
	}
	choice := common.AgenticToolChoice
	if common.ToolChoice != nil {
		choice = &schema.AgenticToolChoice{Type: *common.ToolChoice}
		if len(common.AllowedToolNames) > 0 {
			tools := make([]*schema.AllowedTool, 0, len(common.AllowedToolNames))
			for _, name := range common.AllowedToolNames {
				tools = append(tools, &schema.AllowedTool{FunctionName: name})
			}
			if *common.ToolChoice == schema.ToolChoiceForced {
				choice.Forced = &schema.AgenticForcedToolChoice{Tools: tools}
			} else {
				choice.Allowed = &schema.AgenticAllowedToolChoice{Tools: tools}
			}
		}
	}
	if choice != nil {
		result = append(result, einomodel.WithAgenticToolChoice(choice))
	}
	return result, nil
}

func responsesTools(tools []*schema.ToolInfo) ([]*schema.ToolInfo, error) {
	normalized := make([]*schema.ToolInfo, len(tools))
	for i, tool := range tools {
		if tool == nil {
			return nil, errors.New("OpenAI Responses tool definition is nil")
		}
		c := *tool
		if c.ParamsOneOf == nil {
			c.ParamsOneOf = schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{})
		}
		normalized[i] = &c
	}
	return normalized, nil
}

func responsesInput(input []*schema.Message) ([]*schema.AgenticMessage, error) {
	messages := make([]*schema.AgenticMessage, 0, len(input))
	for _, message := range input {
		if message == nil {
			continue
		}
		native := &schema.AgenticMessage{Role: schema.AgenticRoleType(message.Role)}
		switch message.Role {
		case schema.Assistant:
			calls, err := responsesToolCalls(message)
			if err != nil {
				return nil, err
			}
			for _, call := range calls {
				if encoded, ok := call.Extra[responsesReasoningKey].(string); ok && encoded != "" {
					var reasoning []opaqueReasoning
					if err := json.Unmarshal([]byte(encoded), &reasoning); err != nil {
						return nil, fmt.Errorf("restore OpenAI Responses reasoning: %w", err)
					}
					// Eino leaves out provider reasoning on messages it cannot
					// identify as OpenAI output; keep that origin marker.
					native.ResponseMeta = &schema.AgenticResponseMeta{OpenAIExtension: &openaischema.ResponseMetaExtension{}}
					for _, item := range reasoning {
						native.ContentBlocks = append(native.ContentBlocks, &schema.ContentBlock{
							Type:      schema.ContentBlockTypeReasoning,
							Reasoning: &schema.Reasoning{Signature: item.EncryptedContent},
							Extra:     map[string]any{"openai-item-id": item.ID},
						})
					}
				}
			}
			if message.Content != "" {
				native.ContentBlocks = append(native.ContentBlocks, schema.NewContentBlock(&schema.AssistantGenText{Text: message.Content}))
			}
			for _, call := range calls {
				block := schema.NewContentBlock(&schema.FunctionToolCall{CallID: call.ID, Name: call.Function.Name, Arguments: call.Function.Arguments})
				if id, ok := call.Extra[responsesItemIDKey].(string); ok && id != "" {
					block.Extra = map[string]any{"openai-item-id": id}
				}
				native.ContentBlocks = append(native.ContentBlocks, block)
			}
		case schema.Tool:
			native.Role = schema.AgenticRoleTypeUser
			native.ContentBlocks = []*schema.ContentBlock{schema.NewContentBlock(&schema.FunctionToolResult{
				CallID: message.ToolCallID, Name: message.ToolName,
				Content: []*schema.FunctionToolResultContentBlock{{Type: schema.FunctionToolResultContentBlockTypeText, Text: &schema.UserInputText{Text: message.Content}}},
			})}
		case schema.System, schema.User:
			blocks, err := responsesInputContent(message)
			if err != nil {
				return nil, err
			}
			native.ContentBlocks = blocks
		default:
			return nil, fmt.Errorf("OpenAI Responses does not support message role %q", message.Role)
		}
		messages = append(messages, native)
	}
	return messages, nil
}

// responsesToolCalls hydrates the continuation metadata a streamed message
// carries at message level back onto its calls, without mutating it.
func responsesToolCalls(message *schema.Message) ([]schema.ToolCall, error) {
	encoded, _ := message.Extra[responsesToolStateKey].(string)
	if encoded == "" {
		return message.ToolCalls, nil
	}
	var state map[string]map[string]string
	if err := json.Unmarshal([]byte(encoded), &state); err != nil {
		return nil, fmt.Errorf("restore OpenAI Responses tool state: %w", err)
	}
	calls := make([]schema.ToolCall, len(message.ToolCalls))
	copy(calls, message.ToolCalls)
	for i := range calls {
		stored := state[calls[i].ID]
		if len(stored) == 0 {
			continue
		}
		extra := make(map[string]any, len(calls[i].Extra)+len(stored))
		for k, v := range calls[i].Extra {
			extra[k] = v
		}
		for _, k := range []string{responsesItemIDKey, responsesReasoningKey} {
			if v := stored[k]; v != "" {
				extra[k] = v
			}
		}
		calls[i].Extra = extra
	}
	return calls, nil
}

func responsesInputContent(message *schema.Message) ([]*schema.ContentBlock, error) {
	var blocks []*schema.ContentBlock
	if len(message.UserInputMultiContent) > 0 {
		for _, part := range message.UserInputMultiContent {
			switch part.Type {
			case schema.ChatMessagePartTypeText:
				blocks = append(blocks, schema.NewContentBlock(&schema.UserInputText{Text: part.Text}))
			case schema.ChatMessagePartTypeImageURL:
				if part.Image == nil {
					return nil, errors.New("OpenAI Responses image input is missing image data")
				}
				image := &schema.UserInputImage{MIMEType: part.Image.MIMEType, Detail: part.Image.Detail}
				if part.Image.URL != nil {
					image.URL = *part.Image.URL
				}
				if part.Image.Base64Data != nil {
					image.Base64Data = *part.Image.Base64Data
				}
				blocks = append(blocks, schema.NewContentBlock(image))
			default:
				return nil, fmt.Errorf("unsupported OpenAI Responses input content type %q", part.Type)
			}
		}
		return blocks, nil
	}
	if len(message.MultiContent) > 0 {
		for _, part := range message.MultiContent {
			switch part.Type {
			case schema.ChatMessagePartTypeText:
				blocks = append(blocks, schema.NewContentBlock(&schema.UserInputText{Text: part.Text}))
			case schema.ChatMessagePartTypeImageURL:
				if part.ImageURL == nil {
					return nil, errors.New("OpenAI Responses image input is missing image data")
				}
				blocks = append(blocks, schema.NewContentBlock(&schema.UserInputImage{URL: part.ImageURL.URL, Detail: part.ImageURL.Detail}))
			default:
				return nil, fmt.Errorf("unsupported OpenAI Responses input content type %q", part.Type)
			}
		}
		return blocks, nil
	}
	return []*schema.ContentBlock{schema.NewContentBlock(&schema.UserInputText{Text: message.Content})}, nil
}

func responsesOutput(native *schema.AgenticMessage) *schema.Message {
	message := &schema.Message{Role: schema.Assistant}
	for index, block := range native.ContentBlocks {
		if block == nil {
			continue
		}
		if block.AssistantGenText != nil {
			message.Content += block.AssistantGenText.Text
			if ext := block.AssistantGenText.OpenAIExtension; ext != nil && ext.Refusal != nil {
				message.Content += ext.Refusal.Reason
			}
		}
		if block.FunctionToolCall != nil {
			if block.StreamingMeta != nil {
				index = block.StreamingMeta.Index
			}
			call := block.FunctionToolCall
			message.ToolCalls = append(message.ToolCalls, schema.ToolCall{
				Index: &index, ID: call.CallID, Type: "function",
				Function: schema.FunctionCall{Name: call.Name, Arguments: call.Arguments},
			})
		}
	}
	return message
}

type opaqueReasoning struct {
	ID               string `json:"id"`
	EncryptedContent string `json:"encrypted_content"`
}

func responsesCompleteOutput(message *schema.Message, native *schema.AgenticMessage, streaming bool) {
	message.ResponseMeta = &schema.ResponseMeta{FinishReason: "stop", Usage: native.ResponseMeta.TokenUsage}
	var reasoning []opaqueReasoning
	for _, block := range native.ContentBlocks {
		if block != nil && block.Reasoning != nil && block.Reasoning.Signature != "" {
			reasoning = append(reasoning, opaqueReasoning{ID: responsesItemID(block), EncryptedContent: block.Reasoning.Signature})
		}
	}
	var encodedReasoning string
	if len(reasoning) > 0 {
		encoded, _ := json.Marshal(reasoning)
		encodedReasoning = string(encoded)
	}
	callNumber := 0
	toolState := map[string]map[string]string{}
	for index, block := range native.ContentBlocks {
		if block == nil || block.FunctionToolCall == nil {
			continue
		}
		message.ResponseMeta.FinishReason = "tool_calls"
		extra := map[string]any{}
		if id := responsesItemID(block); id != "" {
			extra[responsesItemIDKey] = id
		}
		if callNumber == 0 && encodedReasoning != "" {
			extra[responsesReasoningKey] = encodedReasoning
		}
		if streaming {
			stored := make(map[string]string, len(extra))
			for k, v := range extra {
				stored[k] = v.(string)
			}
			toolState[block.FunctionToolCall.CallID] = stored
			if block.StreamingMeta != nil {
				index = block.StreamingMeta.Index
			}
			// A metadata-only chunk merges into the existing call without
			// repeating its name or arguments.
			message.ToolCalls = append(message.ToolCalls, schema.ToolCall{Index: &index, Extra: extra})
		} else {
			message.ToolCalls[callNumber].Extra = extra
		}
		callNumber++
	}
	if len(toolState) > 0 {
		// Eino's chat stream concatenator keeps only the first ToolCall.Extra.
		// Carry the opaque data once at message level, for the live graph and
		// its checkpoints; no plaintext reasoning, no native structs.
		encoded, _ := json.Marshal(toolState)
		message.Extra = map[string]any{responsesToolStateKey: string(encoded)}
	}
}

func responsesItemID(block *schema.ContentBlock) string {
	if v := block.Extra["openai-item-id"]; v != nil {
		// A private string alias in live messages, a plain string after a
		// checkpoint round trip: the same provider item id.
		return fmt.Sprint(v)
	}
	return ""
}

func responsesValidateContinuation(message *schema.AgenticMessage) error {
	hasTools, missingReasoning := false, false
	for _, block := range message.ContentBlocks {
		if block == nil {
			continue
		}
		hasTools = hasTools || block.FunctionToolCall != nil
		missingReasoning = missingReasoning || (block.Reasoning != nil && block.Reasoning.Signature == "")
	}
	if hasTools && missingReasoning {
		return errors.New("OpenAI Responses omitted encrypted reasoning required to continue tool calls")
	}
	return nil
}

func responsesCompleted(message *schema.AgenticMessage) bool {
	return message != nil && message.ResponseMeta != nil && message.ResponseMeta.OpenAIExtension != nil &&
		message.ResponseMeta.OpenAIExtension.Status == "completed"
}

// ResponsesFailure is a Responses API error event: the code decides whether
// it is retried and whether it is a context overflow.
type ResponsesFailure struct {
	Code    string
	Message string
	Err     error
}

func (e *ResponsesFailure) Error() string {
	return fmt.Sprintf("OpenAI Responses failed: %s: %s", e.Code, e.Message)
}

func (e *ResponsesFailure) Unwrap() error { return e.Err }

func responsesCompletionError(message *schema.AgenticMessage, requireComplete bool) error {
	if message != nil && message.ResponseMeta != nil && message.ResponseMeta.OpenAIExtension != nil {
		meta := message.ResponseMeta.OpenAIExtension
		if meta.Error != nil {
			return &ResponsesFailure{Code: string(meta.Error.Code), Message: meta.Error.Message}
		}
		switch meta.Status {
		case "completed":
			return nil
		case "incomplete":
			reason := "unknown reason"
			if meta.IncompleteDetails != nil {
				reason = meta.IncompleteDetails.Reason
			}
			return fmt.Errorf("OpenAI Responses incomplete: %s", reason)
		case "failed", "cancelled":
			return fmt.Errorf("OpenAI Responses %s", meta.Status)
		}
	}
	if requireComplete {
		return errors.New("OpenAI Responses returned without a completed response")
	}
	return nil
}
