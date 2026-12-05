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
	"errors"
	"io"
	"net"
	"regexp"
	"strings"
	"syscall"
	"time"

	openaimodel "github.com/cloudwego/eino-ext/components/model/openai"
	"github.com/cloudwego/eino/adk"
	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
	openaisdk "github.com/openai/openai-go/v3"
	"google.golang.org/genai"
)

// overflowAttempts bounds how often a request the model refused for its
// size is retried, each time with its oldest message group dropped.
const overflowAttempts = 3

// TimeoutError is a model that produced no first response, or stopped
// producing, within the stream timeout.
type TimeoutError struct {
	Code     string
	Duration time.Duration
}

func (e *TimeoutError) Error() string {
	if e.Code == "model_stream_idle_timeout" {
		return "model_stream_idle_timeout: the model stream produced no new data for " + e.Duration.String()
	}
	return "model_first_response_timeout: the model produced no first response for " + e.Duration.String()
}

func (*TimeoutError) Timeout() bool   { return true }
func (*TimeoutError) Temporary() bool { return true }

// IncompleteStreamError is a stream that ended without a finish reason.
type IncompleteStreamError struct{}

func (*IncompleteStreamError) Error() string {
	return "model_stream_incomplete: the model stream ended before a completion marker"
}

func (*IncompleteStreamError) Unwrap() error { return io.ErrUnexpectedEOF }

// OverflowError is a request the model refused for its size even after the
// oldest history was dropped from it.
type OverflowError struct {
	Cause error
}

func (e *OverflowError) Error() string {
	if e.Cause == nil {
		return "context_window_exceeded: the model's context window was exceeded"
	}
	return "context_window_exceeded: " + e.Cause.Error()
}

func (e *OverflowError) Unwrap() error { return e.Cause }

// boundedModel fails a model call that produces no first response, or whose
// stream goes idle, within the timeout, and a stream that ends without a
// finish reason. A stalled provider would otherwise hold the turn forever.
type boundedModel struct {
	einomodel.BaseChatModel
	timeout time.Duration
}

func (m *boundedModel) Generate(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.Message, error) {
	type result struct {
		message *schema.Message
		err     error
	}
	modelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan result)
	go func() {
		message, err := m.BaseChatModel.Generate(modelCtx, input, opts...)
		select {
		case results <- result{message, err}:
		case <-modelCtx.Done():
		}
	}()
	timer := time.NewTimer(m.timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, &TimeoutError{Code: "model_first_response_timeout", Duration: m.timeout}
	case r := <-results:
		return r.message, r.err
	}
}

func (m *boundedModel) Stream(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	type result struct {
		reader *schema.StreamReader[*schema.Message]
		err    error
	}
	started := time.Now()
	modelCtx, cancel := context.WithCancel(ctx)
	streaming := false
	defer func() {
		if !streaming {
			cancel()
		}
	}()
	results := make(chan result)
	go func() {
		reader, err := m.BaseChatModel.Stream(modelCtx, input, opts...)
		select {
		case results <- result{reader, err}:
		case <-modelCtx.Done():
			if reader != nil {
				reader.Close()
			}
		}
	}()
	timer := time.NewTimer(m.timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, &TimeoutError{Code: "model_first_response_timeout", Duration: m.timeout}
	case r := <-results:
		if r.err != nil {
			return nil, r.err
		}
		if r.reader == nil {
			return nil, errors.New("the model returned no response stream")
		}
		streaming = true
		return boundedStream(ctx, modelCtx, cancel, r.reader, m.timeout-time.Since(started), m.timeout), nil
	}
}

func boundedStream(ctx, modelCtx context.Context, cancel context.CancelFunc, source *schema.StreamReader[*schema.Message], first, idle time.Duration) *schema.StreamReader[*schema.Message] {
	reader, writer := schema.Pipe[*schema.Message](1)
	go func() {
		defer cancel()
		defer source.Close()
		defer writer.Close()
		type received struct {
			message *schema.Message
			err     error
		}
		// One receive pump for the life of the source: closing or canceling
		// the source releases it through the StreamReader contract.
		pump := make(chan received)
		go func() {
			defer close(pump)
			for {
				message, err := source.Recv()
				select {
				case pump <- received{message, err}:
				case <-modelCtx.Done():
					return
				}
				if err != nil {
					return
				}
			}
		}()
		wait, isFirst, completed := first, true, false
		for {
			if wait <= 0 {
				writer.Send(nil, &TimeoutError{Code: "model_first_response_timeout", Duration: first})
				return
			}
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				writer.Send(nil, ctx.Err())
				return
			case <-modelCtx.Done():
				timer.Stop()
				writer.Send(nil, modelCtx.Err())
				return
			case <-timer.C:
				code := "model_stream_idle_timeout"
				if isFirst {
					code = "model_first_response_timeout"
				}
				writer.Send(nil, &TimeoutError{Code: code, Duration: wait})
				return
			case r, ok := <-pump:
				timer.Stop()
				if !ok || errors.Is(r.err, io.EOF) {
					if !completed {
						writer.Send(nil, &IncompleteStreamError{})
					}
					return
				}
				if r.err != nil {
					writer.Send(nil, r.err)
					return
				}
				if writer.Send(r.message, nil) {
					return
				}
				if r.message != nil && r.message.ResponseMeta != nil && strings.TrimSpace(r.message.ResponseMeta.FinishReason) != "" {
					completed = true
				}
				isFirst, wait = false, idle
			}
		}
	}()
	return reader
}

// overflowModel answers a request the model refused for its size by
// dropping the oldest message group and asking again, a bounded number of
// times. It shapes one request; the conversation it was given is unchanged,
// which is summarization's to replace.
type overflowModel struct {
	einomodel.BaseChatModel
}

func (m *overflowModel) Generate(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.Message, error) {
	current := append([]*schema.Message(nil), input...)
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out, err := m.BaseChatModel.Generate(ctx, current, opts...)
		if err == nil || !IsContextOverflow(err) {
			return out, err
		}
		trimmed, ok := evictOldest(current, false)
		if attempt >= overflowAttempts || !ok {
			return nil, &OverflowError{Cause: err}
		}
		current = trimmed
	}
}

func (m *overflowModel) Stream(ctx context.Context, input []*schema.Message, opts ...einomodel.Option) (*schema.StreamReader[*schema.Message], error) {
	current := append([]*schema.Message(nil), input...)
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out, err := m.BaseChatModel.Stream(ctx, current, opts...)
		if err == nil || !IsContextOverflow(err) {
			return out, err
		}
		trimmed, ok := evictOldest(current, false)
		if attempt >= overflowAttempts || !ok {
			return nil, &OverflowError{Cause: err}
		}
		current = trimmed
	}
}

// evictOldest drops the oldest message after the system prompt, with every
// tool message answering it when it is a call, so what is left still pairs.
// An ordinary request keeps its newest message; a compaction request keeps
// its trailing compaction prompt instead.
func evictOldest(input []*schema.Message, compaction bool) ([]*schema.Message, bool) {
	start := 0
	for start < len(input) && input[start] != nil && input[start].Role == schema.System {
		start++
	}
	end := len(input)
	if compaction && end > start {
		if last := input[end-1]; last != nil && last.Role == schema.User && last.Content == compactionPrompt {
			end--
		}
	}
	if start >= end {
		return input, false
	}
	latest := end - 1
	if !compaction {
		for latest >= start && input[latest] != nil && input[latest].Role == schema.System {
			latest--
		}
		if latest <= start {
			return input, false
		}
	}
	remove := start + 1
	if first := input[start]; first != nil && first.Role == schema.Assistant && len(first.ToolCalls) > 0 {
		for remove < end && input[remove] != nil && input[remove].Role == schema.Tool {
			remove++
		}
	}
	if !compaction && remove > latest {
		return input, false
	}
	out := make([]*schema.Message, 0, len(input)-(remove-start))
	out = append(out, input[:start]...)
	return append(out, input[remove:]...), true
}

// Retryable reports a failure the same request may not meet again: a rate
// limit, a server error, a dropped or timed-out connection.
func Retryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, adk.ErrStreamCanceled) {
		return false
	}
	var provider *ProviderHTTPError
	if errors.As(err, &provider) {
		// A non-stream success is an answer, the same one next time.
		return provider.Status >= 400 && (retryableStatus(provider.Status) || provider.Code == "server_error" || provider.Code == "rate_limit_exceeded")
	}
	var openAI *openaimodel.APIError
	if errors.As(err, &openAI) {
		return retryableStatus(openAI.HTTPStatusCode)
	}
	var sdk *openaisdk.Error
	if errors.As(err, &sdk) {
		return retryableStatus(sdk.StatusCode)
	}
	var failure *ResponsesFailure
	if errors.As(err, &failure) {
		return failure.Code == "server_error" || failure.Code == "rate_limit_exceeded"
	}
	var gemini genai.APIError
	if errors.As(err, &gemini) {
		return retryableStatus(gemini.Code)
	}
	var geminiPointer *genai.APIError
	if errors.As(err, &geminiPointer) {
		return retryableStatus(geminiPointer.Code)
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	// A timeout is what is left of net.Error.Temporary's transient cases.
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func retryableStatus(status int) bool {
	return status == 408 || status == 409 || status == 425 || status == 429 || (status >= 500 && status <= 599)
}

// IsContextOverflow reports a request the model refused for its size. The
// providers say so in different words, and gateways keep the words while
// losing the code, so the message is read too.
func IsContextOverflow(err error) bool {
	if err == nil {
		return false
	}
	var overflow *OverflowError
	if errors.As(err, &overflow) {
		return true
	}
	var provider *ProviderHTTPError
	if errors.As(err, &provider) {
		return overflowStatus(provider.Status) && (provider.Code == "context_length_exceeded" || overflowMessage(provider.Message))
	}
	var openAI *openaimodel.APIError
	if errors.As(err, &openAI) && overflowMessage(openAI.Message) {
		return overflowStatus(openAI.HTTPStatusCode)
	}
	var sdk *openaisdk.Error
	if errors.As(err, &sdk) && (sdk.Code == "context_length_exceeded" || overflowMessage(sdk.Message)) {
		return overflowStatus(sdk.StatusCode)
	}
	var failure *ResponsesFailure
	if errors.As(err, &failure) && failure.Code == "context_length_exceeded" {
		return true
	}
	var gemini genai.APIError
	if errors.As(err, &gemini) && overflowMessage(gemini.Message) {
		return overflowStatus(gemini.Code)
	}
	var geminiPointer *genai.APIError
	if errors.As(err, &geminiPointer) && overflowMessage(geminiPointer.Message) {
		return overflowStatus(geminiPointer.Code)
	}
	return overflowMessage(err.Error())
}

func overflowStatus(status int) bool { return status == 0 || status == 400 || status == 413 }

func overflowMessage(message string) bool {
	message = strings.ToLower(strings.TrimSpace(message))
	if message == "" {
		return false
	}
	for _, phrase := range []string{
		"context window", "context length", "maximum context",
		"too many tokens", "prompt is too long", "input is too long",
	} {
		if strings.Contains(message, phrase) {
			return true
		}
	}
	return strings.Contains(message, "token") && (strings.Contains(message, "limit") || strings.Contains(message, "maximum"))
}

// retryConfig retries a model call that failed for a reason the next
// attempt may not meet, with exponential backoff capped at ten seconds. A
// response that arrived is never retried.
func retryConfig(maxRetries int, backoff time.Duration) *adk.ModelRetryConfig {
	return &adk.ModelRetryConfig{
		MaxRetries: maxRetries,
		BackoffFunc: func(_ context.Context, attempt int) time.Duration {
			return backoffDelay(backoff, attempt)
		},
		ShouldRetry: func(ctx context.Context, rc *adk.RetryContext) *adk.RetryDecision {
			if rc == nil || ctx.Err() != nil || rc.Err == nil || rc.RetryAttempt > maxRetries || !Retryable(rc.Err) {
				return &adk.RetryDecision{}
			}
			return &adk.RetryDecision{Retry: true, RejectReason: "transport failure"}
		},
	}
}

func backoffDelay(base time.Duration, attempt int) time.Duration {
	attempt = max(attempt, 1)
	return min(base*time.Duration(1<<min(attempt-1, 6)), 10*time.Second)
}

// willRetry is an event error the agent retries itself.
func willRetry(err error) bool {
	var retry *adk.WillRetryError
	return errors.As(err, &retry)
}

var secretPatterns = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`(?i)(\\?["']?\bauthorization\b\\?["']?[ \t]*:[ \t]*\\?["']?(?:bearer|basic)[ \t]+)[^ \t\r\n,;\\"'}]+`), `${1}[REDACTED]`},
	{regexp.MustCompile(`(?i)(\bbearer[ \t]+)[^ \t\r\n,;]+`), `${1}[REDACTED]`},
	{regexp.MustCompile(`(?i)(\b(?:set-cookie|cookie)\b[ \t]*:[ \t]*)[^\r\n]+`), `${1}[REDACTED]`},
	{regexp.MustCompile(`(?i)(\\?["']?\b(?:api[_-]?key|access[_-]?token|token|secret|password)\b\\?["']?[ \t]*[:=][ \t]*)(?:\\"(?:[^"\\\r\n]|\\.)*\\"|\\'(?:[^'\\\r\n]|\\.)*\\'|"[^"\r\n]*"|'[^'\r\n]*'|[^ \t\r\n&,;]+)`), `${1}[REDACTED]`},
	{regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://[^:/@\s]+:)[^@/\s]+(@)`), `${1}[REDACTED]${2}`},
	{regexp.MustCompile(`\bsk-[A-Za-z0-9][A-Za-z0-9_-]*\b`), `[REDACTED]`},
}

// maxFailureText bounds the failure text a model is shown for a call.
const maxFailureText = 2000

// safeFailure is the text a model is shown for a failed call: the error with
// credentials, cookies and secrets redacted, bounded.
func safeFailure(err error) string {
	text := err.Error()
	for _, p := range secretPatterns {
		text = p.pattern.ReplaceAllString(text, p.replacement)
	}
	if len(text) > maxFailureText {
		cut := maxFailureText - 3
		for cut > 0 && !utf8RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "..."
	}
	return "error: " + text
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }
