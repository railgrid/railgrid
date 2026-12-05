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
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/adk/middlewares/summarization"
	"github.com/cloudwego/eino/callbacks"
	"github.com/cloudwego/eino/components"
	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
)

// compactionPrompt and the summary preamble are the shared runtime's, which
// adapts them from OpenAI Codex, so a conversation compacted here reads the
// same as one the model runtime or the engine's transcript compacted.
const compactionPrompt = runtime.CompactionPrompt

// reservePercent of the context window is left for the answer and for the
// estimate being an estimate; summarization starts past the rest.
const reservePercent = 25

// syntheticKey marks a message the runtime or an add-on's middleware wrote
// into the conversation rather than the user: compaction keeps none of them.
const syntheticKey = "railgrid_synthetic"

// compaction is the summarization middleware's half that knows the turn: the
// context window, the tools' share of it, and the sink to report to.
type compaction struct {
	turn   *turnState
	window int
}

// newSummarization replaces the conversation with the user messages that
// fit and a summary the model writes of the whole of it, once the
// conversation outgrows the context window less the reserve. The summary
// request is the exact history the model saw followed by the compaction
// prompt, with no tools, so nothing it says can be a call.
func newSummarization(ctx context.Context, m einomodel.BaseChatModel, opts []einomodel.Option, retry *summarization.RetryConfig, c *compaction) (adk.ChatModelAgentMiddleware, error) {
	return summarization.New(ctx, &summarization.Config{
		Model:           &compactionModel{BaseChatModel: m},
		ModelOptions:    opts,
		Retry:           retry,
		TokenCounter:    c.count,
		Trigger:         &summarization.TriggerCondition{ContextTokens: c.window * (100 - reservePercent) / 100},
		UserInstruction: compactionPrompt,
		GenModelInput: func(_ context.Context, _, _ *schema.Message, original []*schema.Message) ([]*schema.Message, error) {
			input := append(make([]*schema.Message, 0, len(original)+1), original...)
			return append(input, schema.UserMessage(compactionPrompt)), nil
		},
		Finalize: c.finalize,
	})
}

// count is the conversation's tokens: what the provider reported for the
// last response, plus an estimate of everything after it and of the tools.
func (c *compaction) count(_ context.Context, in *summarization.TokenCounterInput) (int, error) {
	if in == nil {
		return 0, nil
	}
	base, from := 0, 0
	for i := len(in.Messages) - 1; i >= 0; i-- {
		m := in.Messages[i]
		if m == nil || m.Role != schema.Assistant || m.ResponseMeta == nil || m.ResponseMeta.Usage == nil || m.ResponseMeta.Usage.TotalTokens <= 0 {
			continue
		}
		base, from = m.ResponseMeta.Usage.TotalTokens, i+1
		break
	}
	tools := toolTokens(in.Tools)
	c.turn.setToolTokens(tools)
	return base + messageTokens(in.Messages[from:]) + tools, nil
}

// finalize keeps the newest user messages that fit beside the summary and
// reports the compaction to the sink, so the transcript compacts the same
// way. The system prompt is not kept: it is put back before every model
// call, rebuilt for the turn's current authority.
func (c *compaction) finalize(ctx context.Context, original []*schema.Message, summary *schema.Message) ([]*schema.Message, error) {
	if summary == nil || summary.Role != schema.Assistant {
		return nil, errors.New("the compaction model returned no assistant message")
	}
	// Calls in a summary response are inert: never run, never kept.
	text := summaryText(summary)
	overhead := messageTokens(leadingSystem(original)) + c.turn.toolTokens() + tokens(runtime.SummaryPrefix+"\n"+text)
	retained := recentUserMessages(original, max(c.window*(100-reservePercent)/100-overhead, 0))
	if err := c.turn.sink.Compacted(ctx, text, retained); err != nil {
		return nil, err
	}
	out := make([]*schema.Message, 0, len(retained)+1)
	for _, m := range runtime.Compacted(retained, text) {
		out = append(out, schema.UserMessage(m.Content))
	}
	// A compaction between a tool result and the model's next look at it
	// takes steering at the boundary after, not this one.
	if lastNonSystemIsTool(original) {
		c.turn.deferSteeringOnce()
	}
	return out, nil
}

// recentUserMessages keeps the newest user messages that fit in budget,
// oldest first; the newest that does not fit whole is cut to fit. Summaries
// and synthetic messages are left out: the new summary covers them.
func recentUserMessages(messages []*schema.Message, budget int) []string {
	var kept []string
	for i := len(messages) - 1; i >= 0 && budget > 0; i-- {
		m := messages[i]
		if m == nil || m.Role != schema.User || synthetic(m) {
			continue
		}
		content := strings.TrimSpace(m.Content)
		if content == "" || runtime.IsSummary(runtime.Message{Role: runtime.RoleUser, Content: m.Content}) {
			continue
		}
		n := tokens(content)
		if n > budget {
			kept = append(kept, truncateTokens(content, budget))
			break
		}
		budget -= n
		kept = append(kept, m.Content)
	}
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}
	return kept
}

func synthetic(m *schema.Message) bool {
	set, _ := m.Extra[syntheticKey].(bool)
	return set
}

func leadingSystem(messages []*schema.Message) []*schema.Message {
	n := 0
	for n < len(messages) && messages[n] != nil && messages[n].Role == schema.System {
		n++
	}
	return messages[:n]
}

func lastNonSystemIsTool(messages []*schema.Message) bool {
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m == nil || m.Role == schema.System || synthetic(m) {
			continue
		}
		return m.Role == schema.Tool
	}
	return false
}

// summaryText is a summary response's text, its text parts joined.
func summaryText(m *schema.Message) string {
	var parts []string
	for _, part := range m.AssistantGenMultiContent {
		if part.Type == schema.ChatMessagePartTypeText && strings.TrimSpace(part.Text) != "" {
			parts = append(parts, strings.TrimSpace(part.Text))
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "\n")
	}
	return strings.TrimSpace(m.Content)
}

// tokens is the four-characters-a-token estimate; it only has to be right
// enough to compact before the provider refuses.
func tokens(s string) int { return (utf8.RuneCountInString(s) + 3) / 4 }

func messageTokens(messages []*schema.Message) int {
	if len(messages) == 0 {
		return 0
	}
	raw, err := json.Marshal(messages)
	if err != nil {
		return 0
	}
	return tokens(string(raw))
}

func toolTokens(infos []*schema.ToolInfo) int {
	n := 0
	for _, info := range infos {
		if info == nil {
			continue
		}
		c := *info
		c.Extra = nil
		if raw, err := json.Marshal(&c); err == nil {
			n += tokens(string(raw))
		}
	}
	return n
}

func truncateTokens(text string, n int) string {
	const marker = "\n[... user message truncated during compaction ...]"
	limit := n * 4
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	if m := []rune(marker); len(m) >= limit {
		return string(m[:limit])
	}
	return string(runes[:limit-utf8.RuneCountInString(marker)]) + marker
}

// compactionModel is the model a summary is asked of. Its callbacks are its
// own, so the agent's never see the summary request as a turn's response;
// it exposes no tools, explicitly, so a model that continues the history's
// pattern of calls has nothing to call; and a summary request that is itself
// too large is retried with its oldest history dropped.
type compactionModel struct {
	einomodel.BaseChatModel
}

func (m *compactionModel) Generate(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.Message, error) {
	ctx = callbacks.InitCallbacks(ctx, &callbacks.RunInfo{Name: "compaction", Type: "Compaction", Component: components.ComponentOfChatModel})
	opts = append(opts, einomodel.WithTools(nil), einomodel.WithDeferredTools(nil), einomodel.WithToolSearchTool(nil))
	current := append([]*schema.Message(nil), input...)
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out, err := m.BaseChatModel.Generate(ctx, current, opts...)
		if err == nil || !IsContextOverflow(err) {
			return out, err
		}
		trimmed, ok := evictOldest(current, true)
		if attempt >= overflowAttempts || !ok {
			return nil, &OverflowError{Cause: err}
		}
		current = trimmed
	}
}

// compactionRetry retries a summary request that failed for a reason the
// next attempt may not meet; one that produced output is kept.
func compactionRetry(maxRetries int, backoff time.Duration) *summarization.RetryConfig {
	return &summarization.RetryConfig{
		MaxRetries: &maxRetries,
		ShouldRetry: func(ctx context.Context, resp *schema.Message, err error) bool {
			return ctx.Err() == nil && err != nil && !hasOutput(resp) && Retryable(err)
		},
		BackoffFunc: func(_ context.Context, attempt int, _ *schema.Message, _ error) time.Duration {
			return backoffDelay(backoff, attempt)
		},
	}
}

func hasOutput(m *schema.Message) bool {
	return m != nil && (strings.TrimSpace(m.Content) != "" || len(m.ToolCalls) > 0 || summaryText(m) != "")
}
