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
	"io"
	"sync"

	openaimodel "github.com/cloudwego/eino-ext/components/model/openai"
	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	openaisdk "github.com/openai/openai-go/v3"
	"google.golang.org/genai"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

const maxSchemaRetries = 5

// toolSchemaModel wraps an eino chat model to isolate tool-declaration schema
// rejections. When a provider refuses a request because one or more tool
// parameter schemas are invalid, it disables the offending tools for the rest
// of the turn, writes a notice to the transcript, and retries so the
// conversation can proceed.
type toolSchemaModel struct {
	einomodel.BaseChatModel
	turn *turnState

	mu       sync.Mutex
	disabled map[string]bool
}

func (m *toolSchemaModel) Generate(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.Message, error) {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		callOpts, active := m.filterOpts(opts)
		out, err := m.BaseChatModel.Generate(ctx, input, callOpts...)
		if err == nil {
			return out, nil
		}
		if ctx.Err() != nil || attempt >= maxSchemaRetries || len(active) == 0 {
			return nil, err
		}
		dropped, noticeErr := m.handleSchemaError(ctx, err, active)
		if noticeErr != nil {
			return nil, noticeErr
		}
		if !dropped {
			return nil, err
		}
	}
}

func (m *toolSchemaModel) Stream(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		callOpts, active := m.filterOpts(opts)
		stream, err := m.BaseChatModel.Stream(ctx, input, callOpts...)
		if err == nil {
			if stream == nil {
				return nil, errors.New("the model returned no response stream")
			}
			// Providers like eino-ext/gemini launch their stream goroutine and
			// surface HTTP 400 errors on the first Recv() rather than from Stream().
			first, recvErr := stream.Recv()
			if recvErr == nil {
				return prependStreamChunk(first, stream), nil
			}
			stream.Close()
			if errors.Is(recvErr, io.EOF) {
				return schema.StreamReaderFromArray([]*schema.Message(nil)), nil
			}
			err = recvErr
		}
		if ctx.Err() != nil || attempt >= maxSchemaRetries || len(active) == 0 {
			return nil, err
		}
		dropped, noticeErr := m.handleSchemaError(ctx, err, active)
		if noticeErr != nil {
			return nil, noticeErr
		}
		if !dropped {
			return nil, err
		}
	}
}

func prependStreamChunk(first *schema.Message, rest *schema.StreamReader[*schema.Message]) *schema.StreamReader[*schema.Message] {
	reader, writer := schema.Pipe[*schema.Message](1)
	go func() {
		defer rest.Close()
		defer writer.Close()
		if writer.Send(first, nil) {
			return
		}
		for {
			chunk, err := rest.Recv()
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil {
				writer.Send(nil, err)
				return
			}
			if writer.Send(chunk, nil) {
				return
			}
		}
	}()
	return reader
}

func (m *toolSchemaModel) filterOpts(opts []einomodel.Option) ([]einomodel.Option, []*schema.ToolInfo) {
	co := einomodel.GetCommonOptions(nil, opts...)
	if len(co.Tools) == 0 && len(co.DeferredTools) == 0 {
		return opts, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.disabled) == 0 {
		active := make([]*schema.ToolInfo, 0, len(co.Tools)+len(co.DeferredTools))
		active = append(active, co.Tools...)
		active = append(active, co.DeferredTools...)
		return opts, active
	}
	remainingTools, toolsChanged := filterToolList(co.Tools, m.disabled)
	remainingDeferred, deferredChanged := filterToolList(co.DeferredTools, m.disabled)

	active := make([]*schema.ToolInfo, 0, len(remainingTools)+len(remainingDeferred))
	active = append(active, remainingTools...)
	active = append(active, remainingDeferred...)

	var filteredAllowed []string
	allowedChanged := false
	downgradeForced := false
	if co.ToolChoice != nil {
		if len(active) == 0 && *co.ToolChoice == schema.ToolChoiceForced {
			downgradeForced = true
		} else if len(co.AllowedToolNames) > 0 {
			filteredAllowed = make([]string, 0, len(co.AllowedToolNames))
			for _, name := range co.AllowedToolNames {
				if m.disabled[name] {
					allowedChanged = true
					continue
				}
				filteredAllowed = append(filteredAllowed, name)
			}
		}
	}

	if !toolsChanged && !deferredChanged && !allowedChanged && !downgradeForced {
		return opts, active
	}
	out := append(make([]einomodel.Option, 0, len(opts)+3), opts...)
	if toolsChanged {
		out = append(out, einomodel.WithTools(remainingTools))
	}
	if deferredChanged {
		out = append(out, einomodel.WithDeferredTools(remainingDeferred))
	}
	switch {
	case downgradeForced:
		out = append(out, einomodel.WithToolChoice(schema.ToolChoiceAllowed))
	case allowedChanged:
		out = append(out, einomodel.WithToolChoice(*co.ToolChoice, filteredAllowed...))
	}
	return out, active
}

func filterToolList(list []*schema.ToolInfo, disabled map[string]bool) ([]*schema.ToolInfo, bool) {
	if len(list) == 0 {
		return list, false
	}
	remaining := make([]*schema.ToolInfo, 0, len(list))
	changed := false
	for _, t := range list {
		if t != nil && disabled[t.Name] {
			changed = true
			continue
		}
		remaining = append(remaining, t)
	}
	return remaining, changed
}

func (m *toolSchemaModel) handleSchemaError(ctx context.Context, err error, active []*schema.ToolInfo) (bool, error) {
	status, message, ok := extractADKErrorStatusAndMessage(err)
	if !ok {
		return false, nil
	}
	refs := toolSchemaRefs(active)
	isSchemaErr, matched := tools.MatchSchemaRejection(status, message, refs)
	if !isSchemaErr {
		return false, nil
	}
	drop := matched
	if len(drop) == 0 {
		drop = tools.SelectFallbackDrop(refs)
	}
	if len(drop) == 0 {
		return false, nil
	}
	var names []string
	m.mu.Lock()
	if m.disabled == nil {
		m.disabled = map[string]bool{}
	}
	for _, idx := range drop {
		if idx >= 0 && idx < len(active) && active[idx] != nil {
			name := active[idx].Name
			if name != "" && !m.disabled[name] {
				m.disabled[name] = true
				names = append(names, name)
			}
		}
	}
	m.mu.Unlock()
	if len(names) == 0 {
		return false, nil
	}
	if m.turn != nil {
		m.turn.disableTools(names)
	}
	if m.turn != nil && m.turn.sink != nil {
		if ns, ok := m.turn.sink.(runtime.NoticeSink); ok {
			if nerr := ns.Notice(ctx, tools.FormatDisabledToolsNotice(names, message)); nerr != nil {
				return false, nerr
			}
		}
	}
	return true, nil
}

func toolSchemaRefs(list []*schema.ToolInfo) []tools.SchemaRef {
	refs := make([]tools.SchemaRef, len(list))
	for i, t := range list {
		if t == nil {
			continue
		}
		ref := tools.SchemaRef{Name: t.Name}
		if js, err := t.ToJSONSchema(); err == nil && js != nil {
			if raw, err := json.Marshal(js); err == nil {
				ref.Schema = raw
			}
		}
		refs[i] = ref
	}
	return refs
}

func extractADKErrorStatusAndMessage(err error) (status int, message string, ok bool) {
	if err == nil || IsContextOverflow(err) {
		return 0, "", false
	}
	var provider *ProviderHTTPError
	if errors.As(err, &provider) {
		return provider.Status, provider.Message, true
	}
	var gemini genai.APIError
	if errors.As(err, &gemini) {
		return gemini.Code, gemini.Message, true
	}
	var geminiPtr *genai.APIError
	if errors.As(err, &geminiPtr) && geminiPtr != nil {
		return geminiPtr.Code, geminiPtr.Message, true
	}
	var openAI *openaimodel.APIError
	if errors.As(err, &openAI) {
		return openAI.HTTPStatusCode, openAI.Message, true
	}
	var sdk *openaisdk.Error
	if errors.As(err, &sdk) {
		return sdk.StatusCode, sdk.Message, true
	}
	var failure *ResponsesFailure
	if errors.As(err, &failure) {
		return 0, failure.Message, true
	}
	return 0, "", false
}
