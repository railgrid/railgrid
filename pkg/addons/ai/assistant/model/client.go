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

// Package model calls a language model: one streaming request, built from
// the resolve.Settings of a Model and its fallbacks, over the wire a Model
// names: Chat Completions, Responses, or Anthropic's Messages.
//
// A Client tries its models in order. It falls over to the next only before
// the first token: a response that has started streaming cannot be finished
// by a different model, so a failure after that is the caller's. Within one
// model it retries what is worth retrying (rate limits, server errors, a
// dropped connection) with backoff. A context overflow is neither retried
// nor fallen over: it comes back as *OverflowError, and the remedy is a
// smaller request, which is the caller's to build.
package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

// Request is one model request.
type Request struct {
	// System is the static system prompt in parts, joined with blank lines.
	System []string
	// DynamicSystem is volatile per-turn system prompt parts placed after
	// System so providers can cache the static prefix.
	DynamicSystem []string
	// CacheKey is an opaque session-scoped routing hint for prompt caching
	// (e.g. OpenAI's prompt_cache_key).
	CacheKey string
	Messages []runtime.Message
	Tools    []ToolSpec
	// MaxOutputTokens caps the response; 0 is the model's own cap, or the
	// provider's default.
	MaxOutputTokens int64
}

// ToolSpec is a tool as the model is told about it.
type ToolSpec struct {
	Name        string
	Description string
	// Schema is the JSON schema of the arguments, an object.
	Schema json.RawMessage
}

// Delta is a piece of a response as it streams.
type Delta struct {
	Text      string
	Reasoning string
}

// StopReason is why the model stopped generating a response.
type StopReason string

const (
	StopReasonEndTurn   StopReason = "end_turn"
	StopReasonToolUse   StopReason = "tool_use"
	StopReasonMaxTokens StopReason = "max_tokens"
	StopReasonRefusal   StopReason = "refusal"
)

// Response is a complete model response.
type Response struct {
	Content    string
	Reasoning  string
	ToolCalls  []runtime.ToolCall
	StopReason StopReason
	// Usage is the response's tokens, priced at the answering model's price.
	// Input tokens include those read from and written to a prompt cache.
	Usage assistant.Usage
	// Model is the Model that answered, after any fallback.
	Model string
	// Continuation is the wire's own state of the response, to be sent back
	// with it as runtime.Message.Continuation: Anthropic's signed thinking
	// blocks. Empty for the other wires.
	Continuation json.RawMessage

	// cache is how many of the input tokens a prompt cache served or took,
	// which are priced differently.
	cache cacheTokens
}

// cacheTokens are input tokens read from a prompt cache and written to one.
type cacheTokens struct{ read, write int64 }

// Options tunes a Client. Zero is the default.
type Options struct {
	// HTTPClient sends the requests. Its Timeout must be zero or long: a
	// streamed response lasts as long as the model writes.
	HTTPClient *http.Client
	// MaxRetries is how often one model is retried; default 2, negative 0.
	MaxRetries int
	// Backoff is the first retry's delay, doubled each time up to 10s;
	// default 200ms.
	Backoff time.Duration
	// MaxRetryWait caps how long a provider's Retry-After is waited in-process
	// per retry attempt before failing over to the next model; default 15s.
	// With MaxRetries > 1, total wait on one model can reach MaxRetries * MaxRetryWait.
	MaxRetryWait time.Duration
}

// Client calls a model and its fallbacks.
type Client struct {
	members      []member
	http         *http.Client
	maxRetries   int
	backoff      time.Duration
	maxRetryWait time.Duration
	now          func() time.Time
	jitter       func(time.Duration) time.Duration
	retryJitter  func(time.Duration) time.Duration
}

type member struct {
	settings resolve.Settings
	wire     wire
}

// wire is one API's request and stream format. onStart is called once the
// response produces anything the caller observes (text, reasoning, or tool call).
type wire interface {
	call(ctx context.Context, c *http.Client, s resolve.Settings, req Request, on func(Delta), onStart func(), now func() time.Time) (Response, error)
}

// defaultJitter applies +/- 20% jitter to a retry delay.
func defaultJitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	factor := 0.8 + 0.4*rand.Float64()
	return time.Duration(float64(d) * factor)
}

// defaultRetryAfterJitter adds positive-only jitter in [0, min(10%, 250ms)]
// so retries never fire before the provider's Retry-After while spreading
// concurrent rate-limited requests off the same boundary.
func defaultRetryAfterJitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	spread := min(d/10, 250*time.Millisecond)
	if spread <= 0 {
		return d
	}
	return d + rand.N(spread+1)
}

// New is a Client of the models, the first the primary.
func New(models []resolve.Settings, opts Options) (*Client, error) {
	if len(models) == 0 {
		return nil, errors.New("model client: no model")
	}
	c := &Client{
		http:         opts.HTTPClient,
		maxRetries:   opts.MaxRetries,
		backoff:      opts.Backoff,
		maxRetryWait: opts.MaxRetryWait,
		now:          time.Now,
		jitter:       defaultJitter,
		retryJitter:  defaultRetryAfterJitter,
	}
	if c.http == nil {
		c.http = &http.Client{}
	}
	switch {
	case c.maxRetries == 0:
		c.maxRetries = 2
	case c.maxRetries < 0:
		c.maxRetries = 0
	}
	if c.backoff <= 0 {
		c.backoff = 200 * time.Millisecond
	}
	if c.maxRetryWait <= 0 {
		c.maxRetryWait = 15 * time.Second
	}
	for _, s := range models {
		if s.Type.Harness() {
			return nil, fmt.Errorf("model %q is a %s credential, which is run by a harness and not called", s.Model, s.Type)
		}
		if s.BaseURL == "" {
			return nil, fmt.Errorf("model %q has no base URL", s.Model)
		}
		m := member{settings: s}
		switch s.Wire {
		case aiv1alpha1.ModelWireResponses:
			m.wire = responsesWire{}
		case aiv1alpha1.ModelWireMessages:
			m.wire = messagesWire{}
		case aiv1alpha1.ModelWireChat, "":
			m.wire = chatWire{}
		default:
			return nil, fmt.Errorf("model %q: unknown wire %q", s.Model, s.Wire)
		}
		c.members = append(c.members, m)
	}
	return c, nil
}

// ContextWindow is the primary model's context window in tokens, 0 unknown.
func (c *Client) ContextWindow() int64 { return c.members[0].settings.ContextWindow }

// MaxOutputTokens is the primary model's output cap in tokens, 0 unknown.
func (c *Client) MaxOutputTokens() int64 { return c.members[0].settings.MaxOutputTokens }

// Stream sends req to the first model that starts answering and returns its
// complete response; on sees the response as it streams.
func (c *Client) Stream(ctx context.Context, req Request, on func(Delta)) (Response, error) {
	if on == nil {
		on = func(Delta) {}
	}
	var failures []error
	for _, m := range c.members {
		for attempt := 0; ; attempt++ {
			started := false
			ttftRecorded := false
			startTime := c.now()
			onStart := func() {
				started = true
				if !ttftRecorded {
					ttftRecorded = true
					recordModelTTFT(m.settings, c.now().Sub(startTime))
				}
			}
			wrappedOn := func(d Delta) {
				onStart()
				on(d)
			}
			resp, err := m.wire.call(ctx, c.http, m.settings, withCap(req, m.settings), wrappedOn, onStart, c.now)
			duration := c.now().Sub(startTime)
			if err == nil {
				resp.Model = m.settings.Model
				resp.Usage = price(resp.Usage, resp.cache, m.settings)
				stopReason := string(resp.StopReason)
				if stopReason == "" {
					stopReason = "unknown"
				}
				recordModelRequest(m.settings, "ok", stopReason, duration)
				recordModelTokens(m.settings, resp.Usage)
				return resp, nil
			}
			recordModelRequest(m.settings, classifyOutcome(ctx, err, started), "", duration)
			if ctx.Err() != nil {
				return Response{}, ctx.Err()
			}
			if started {
				return Response{}, fmt.Errorf("model %s failed mid-response: %w", m.settings.Model, err)
			}
			if IsContextOverflow(err) {
				return Response{}, &OverflowError{Model: m.settings.Model, Err: err}
			}
			if Retryable(err) && attempt < c.maxRetries {
				wait, retry, reason := c.retryDelay(ctx, err, attempt)
				recordModelRetry(m.settings, reason)
				if !retry {
					failures = append(failures, fmt.Errorf("%s: %w", m.settings.Model, err))
					break
				}
				if err := sleep(ctx, wait); err != nil {
					return Response{}, err
				}
				continue
			}
			failures = append(failures, fmt.Errorf("%s: %w", m.settings.Model, err))
			break
		}
	}
	if len(failures) == 1 {
		return Response{}, failures[0]
	}
	return Response{}, fmt.Errorf("all %d models failed: %w", len(c.members), errors.Join(failures...))
}

func classifyOutcome(ctx context.Context, err error, started bool) string {
	switch {
	case err == nil:
		return "ok"
	case ctx.Err() != nil:
		return "canceled"
	case started:
		return "mid_stream_error"
	case IsContextOverflow(err):
		return "overflow"
	default:
		var api *APIError
		if errors.As(err, &api) && (api.Status == http.StatusTooManyRequests || api.Code == "rate_limit_exceeded") {
			return "rate_limit"
		}
		return "error"
	}
}

func (c *Client) retryDelay(ctx context.Context, err error, attempt int) (wait time.Duration, retry bool, reason string) {
	now := c.now()
	var at time.Time
	var ra *retryAfterError
	var api *APIError
	switch {
	case errors.As(err, &ra) && !ra.at.IsZero():
		at = ra.at
	case errors.As(err, &api) && !api.RetryAt.IsZero():
		at = api.RetryAt
	}
	if !at.IsZero() {
		d := at.Sub(now)
		if d > c.maxRetryWait {
			return 0, false, "retry_after_exceeded"
		}
		if d > 0 {
			base := min(max(d, c.delay(attempt)), c.maxRetryWait)
			deadline, hasDeadline := ctx.Deadline()
			if hasDeadline && !now.Add(base).Before(deadline) {
				return 0, false, "retry_after_exceeded"
			}
			wait = min(max(c.retryJitter(base), base), c.maxRetryWait)
			if hasDeadline && !now.Add(wait).Before(deadline) {
				wait = base
			}
			return wait, true, "retry_after"
		}
	}
	wait = min(max(c.jitter(c.delay(attempt)), 0), 10*time.Second)
	if deadline, ok := ctx.Deadline(); ok && !now.Add(wait).Before(deadline) {
		return 0, false, "backoff_exceeded"
	}
	return wait, true, "backoff"
}

func (c *Client) delay(attempt int) time.Duration {
	return min(c.backoff*time.Duration(1<<min(attempt, 6)), 10*time.Second)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// withCap applies the model's own output cap to a request that sets none, or
// a larger one.
func withCap(req Request, s resolve.Settings) Request {
	if s.MaxOutputTokens > 0 && (req.MaxOutputTokens <= 0 || req.MaxOutputTokens > s.MaxOutputTokens) {
		req.MaxOutputTokens = s.MaxOutputTokens
	}
	return req
}

func hasModelFamily(id, fam string) bool {
	return id == fam || strings.HasPrefix(id, fam+"-") || strings.HasPrefix(id, fam+".")
}

// cacheReadRate returns the prompt-cache read price multiplier (num/den) for s.
func cacheReadRate(s resolve.Settings) (num, den int64) {
	id := strings.ToLower(strings.TrimSpace(s.ModelID))
	if i := strings.LastIndex(id, "/"); i >= 0 {
		id = id[i+1:]
	}
	switch {
	case s.Wire == aiv1alpha1.ModelWireMessages || s.Type == aiv1alpha1.ModelProviderAnthropic:
		return 1, 10
	case hasModelFamily(id, "gpt-5"), hasModelFamily(id, "gpt-6"):
		return 1, 10
	case hasModelFamily(id, "gemini-2.5"), hasModelFamily(id, "gemini-3"), hasModelFamily(id, "gemini-4"):
		return 1, 10
	case hasModelFamily(id, "gpt-4.1"),
		hasModelFamily(id, "o3") && !hasModelFamily(id, "o3-mini"),
		hasModelFamily(id, "o4-mini"),
		s.Type == aiv1alpha1.ModelProviderGoogle:
		return 1, 4
	default:
		return 1, 2
	}
}

// price fills the cost of u at the model's price. Tokens times dollars per
// million tokens is exactly micro-dollars, computed in rationals so a price
// string never passes through a float. Cache read and write counts are clamped
// at zero and always recorded on u. Of the input, uncached tokens are clamped
// at zero. Cache write surcharges apply to Anthropic (5/4); other providers
// charge writes at 1. Cache read multipliers follow cacheReadRate: Anthropic,
// gpt-5, gpt-6, and gemini-2.5/3/4 bill reads at 1/10; gpt-4.1, o3 (except o3-mini),
// o4-mini, and older Google models bill reads at 1/4; everything else (such as
// gpt-4o and o3-mini) bills reads at 1/2.
func price(u assistant.Usage, cache cacheTokens, s resolve.Settings) assistant.Usage {
	cache.read = max(cache.read, 0)
	cache.write = max(cache.write, 0)
	u.CacheReadTokens = cache.read
	u.CacheWriteTokens = cache.write
	in, inOK := new(big.Rat).SetString(strings.TrimSpace(s.InputPerMillion))
	out, outOK := new(big.Rat).SetString(strings.TrimSpace(s.OutputPerMillion))
	if u.Completeness == assistant.UsageUnavailable || !inOK || !outOK {
		u.CostBasis = assistant.CostUnavailable
		return u
	}
	uncached := max(u.InputTokens-cache.read-cache.write, 0)
	billed := new(big.Rat).SetInt64(uncached)
	readNum, readDen := cacheReadRate(s)
	billed.Add(billed, big.NewRat(cache.read*readNum, readDen))
	if s.Wire == aiv1alpha1.ModelWireMessages || s.Type == aiv1alpha1.ModelProviderAnthropic {
		billed.Add(billed, big.NewRat(cache.write*5, 4))
	} else {
		billed.Add(billed, new(big.Rat).SetInt64(cache.write))
	}
	total := new(big.Rat).Mul(in, billed)
	total.Add(total, new(big.Rat).Mul(out, new(big.Rat).SetInt64(u.OutputTokens)))
	micros := new(big.Int).Quo(total.Num(), total.Denom())
	u.USDMicros, u.CostBasis = micros.Int64(), assistant.CostCatalogEstimate
	return u
}

// systemText is the system prompt as one text.
func systemText(parts []string) string {
	var kept []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, "\n\n")
}

// turnContextText wraps volatile per-turn instructions so they can be
// appended after the cacheable conversation prefix on every wire protocol.
func turnContextText(parts []string) string {
	text := systemText(parts)
	if text == "" {
		return ""
	}
	return "<turn_context>\n" + text + "\n</turn_context>"
}

// bearer authenticates a request the way every supported provider's
// OpenAI-shaped API takes it.
func bearer(s resolve.Settings) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+s.APIKey) }
}

// apiBase is where the OpenAI-shaped API of the provider is served.
func apiBase(s resolve.Settings) string {
	base := strings.TrimRight(s.BaseURL, "/")
	if s.Type == aiv1alpha1.ModelProviderGoogle && !strings.Contains(base, "/openai") {
		base += "/v1beta/openai"
	}
	return base
}
