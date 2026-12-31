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
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/resolve"
)

func TestRetryAt(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	at := func(d time.Duration) time.Time { return now.Add(d) }
	for _, tc := range []struct {
		name   string
		status int
		header map[string]string
		want   time.Time
	}{
		{name: "nothing said", status: 429},
		{name: "Retry-After in seconds", status: 429, header: map[string]string{"Retry-After": "30"}, want: at(30 * time.Second)},
		{name: "Retry-After as a date", status: 503, header: map[string]string{"Retry-After": "Fri, 18 Dec 2026 10:05:00 GMT"}, want: time.Date(2026, 12, 18, 10, 5, 0, 0, time.UTC)},
		{name: "a Switchboard's allowance", status: 429, header: map[string]string{"X-Ratelimit-Reset-Tokens": "13h59m12.5s"}, want: at(13*time.Hour + 59*time.Minute + 13*time.Second)},
		{name: "a moment is a second", status: 429, header: map[string]string{"X-Ratelimit-Reset-Tokens": "120ms"}, want: at(time.Second)},
		{name: "OpenAI's short form", status: 429, header: map[string]string{"x-ratelimit-reset-tokens": "6m0s"}, want: at(6 * time.Minute)},
		{name: "Retry-After before the allowance", status: 429, header: map[string]string{"Retry-After": "1", "X-Ratelimit-Reset-Tokens": "2h0m0s"}, want: at(time.Second)},
		{name: "a Switchboard's bucket admits long before it is full", status: 429, header: map[string]string{
			"Retry-After": "3", "X-Ratelimit-Remaining-Tokens": "0", "X-Ratelimit-Reset-Tokens": "23h58m0s",
		}, want: at(3 * time.Second)},
		{name: "OpenAI's request limit is not the token allowance", status: 429, header: map[string]string{
			"x-ratelimit-remaining-tokens": "149000", "x-ratelimit-reset-tokens": "6ms", "x-ratelimit-reset-requests": "20s",
		}},
		{name: "a spent allowance that says so", status: 429, header: map[string]string{"X-Ratelimit-Remaining-Tokens": "0", "X-Ratelimit-Reset-Tokens": "6m0s"}, want: at(6 * time.Minute)},
		{name: "a spent allowance refused with 402", status: 402, header: map[string]string{"X-Ratelimit-Reset-Tokens": "90s"}, want: at(90 * time.Second)},
		{name: "a bare number of seconds", status: 429, header: map[string]string{"X-Ratelimit-Reset-Tokens": "45"}, want: at(45 * time.Second)},
		{name: "a Retry-After that has passed falls to the allowance", status: 429, header: map[string]string{"Retry-After": "Fri, 18 Dec 2026 09:00:00 GMT", "X-Ratelimit-Reset-Tokens": "90s"}, want: at(90 * time.Second)},
		{name: "a reset that is no refusal's", status: 400, header: map[string]string{"X-Ratelimit-Reset-Tokens": "6m0s"}},
		{name: "Anthropic's spent limit", status: 429, header: map[string]string{
			"anthropic-ratelimit-requests-remaining":     "40",
			"anthropic-ratelimit-requests-reset":         "2026-12-18T10:30:00Z",
			"anthropic-ratelimit-input-tokens-remaining": "0",
			"anthropic-ratelimit-input-tokens-reset":     "2026-12-18T10:00:45Z",
			"anthropic-ratelimit-tokens-remaining":       "0",
			"anthropic-ratelimit-tokens-reset":           "2026-12-18T12:01:00+02:00",
		}, want: time.Date(2026, 12, 18, 10, 1, 0, 0, time.UTC)},
		{name: "Anthropic's Retry-After before its resets", status: 429, header: map[string]string{
			"anthropic-ratelimit-tokens-remaining": "0", "anthropic-ratelimit-tokens-reset": "2026-12-18T10:01:00Z", "Retry-After": "5",
		}, want: at(5 * time.Second)},
		{name: "Anthropic without what remains", status: 429, header: map[string]string{"anthropic-ratelimit-tokens-reset": "2026-12-18T10:02:00Z"}, want: time.Date(2026, 12, 18, 10, 2, 0, 0, time.UTC)},
		{name: "Anthropic with nothing spent falls to Retry-After", status: 429, header: map[string]string{
			"anthropic-ratelimit-tokens-remaining": "100", "anthropic-ratelimit-tokens-reset": "2026-12-18T10:02:00Z", "Retry-After": "7",
		}, want: at(7 * time.Second)},
		{name: "in the past", status: 429, header: map[string]string{"Retry-After": "Fri, 18 Dec 2026 09:00:00 GMT", "anthropic-ratelimit-tokens-reset": "2026-12-18T09:00:00Z"}},
		{name: "too far away", status: 429, header: map[string]string{"Retry-After": "2764800", "X-Ratelimit-Reset-Tokens": "800h"}},
		{name: "a month away is believed", status: 429, header: map[string]string{"X-Ratelimit-Reset-Tokens": "720h"}, want: at(720 * time.Hour)},
		{name: "not times", status: 429, header: map[string]string{"Retry-After": "soon", "X-Ratelimit-Reset-Tokens": "later", "anthropic-ratelimit-tokens-reset": "tomorrow"}},
		{name: "negative", status: 429, header: map[string]string{"Retry-After": "-5", "X-Ratelimit-Reset-Tokens": "-1m"}},
		{name: "a success says nothing", status: 200, header: map[string]string{"Retry-After": "30"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header := http.Header{}
			for name, value := range tc.header {
				header.Set(name, value)
			}
			if got := RetryAt(tc.status, header, now); !got.Equal(tc.want) {
				t.Fatalf("RetryAt = %v, want %v", got, tc.want)
			}
		})
	}
}

// The time closes the failure where a Run's 2048 bytes still hold it,
// however much the provider said.
func TestWithRetryAfter(t *testing.T) {
	at := time.Date(2026, 12, 18, 12, 0, 0, 0, time.FixedZone("EET", 2*60*60))
	if got := WithRetryAfter("slow down", at); got != "slow down; retry after 2026-12-18T10:00:00Z" {
		t.Fatalf("WithRetryAfter = %q", got)
	}
	if got := WithRetryAfter("slow down", time.Time{}); got != "slow down" {
		t.Fatalf("with no time: %q", got)
	}
	long := WithRetryAfter(strings.Repeat("ž", 4000), at)
	if len(long) > 1600 || !strings.HasSuffix(long, "...; retry after 2026-12-18T10:00:00Z") || !strings.HasPrefix(long, "žž") || strings.ContainsRune(long, '�') {
		t.Fatalf("a long failure is %d bytes ending %q", len(long), long[len(long)-48:])
	}
	subsec := time.Date(2026, 12, 18, 10, 0, 0, 400_000_000, time.UTC)
	if got := WithRetryAfter("slow down", subsec); got != "slow down; retry after 2026-12-18T10:00:01Z" {
		t.Fatalf("WithRetryAfter sub-second = %q, want rounded up to :01Z", got)
	}
}

// A provider's refusal keeps the time its headers gave, whatever its body.
func TestPostKeepsWhenToRetry(t *testing.T) {
	for _, body := range []string{`{"error":{"message":"quota exhausted","code":"insufficient_quota"}}`, `quota exhausted`} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Ratelimit-Reset-Tokens", "2h0m0s")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(body))
		}))
		before := time.Now()
		_, err := post(context.Background(), server.Client(), server.URL, func(*http.Request) {}, map[string]string{})
		server.Close()
		var api *APIError
		if !errors.As(err, &api) || api.Status != http.StatusTooManyRequests || api.Message != "quota exhausted" {
			t.Fatalf("post = %v", err)
		}
		if wait := api.RetryAt.Sub(before); wait < 2*time.Hour || wait > 2*time.Hour+2*time.Second {
			t.Fatalf("RetryAt is %v away, want the allowance's two hours", wait)
		}
		if want := RetryAfterPhrase + api.RetryAt.Format(time.RFC3339); !strings.HasSuffix(err.Error(), "quota exhausted"+want) {
			t.Fatalf("error %q does not end with %q", err, want)
		}
		if !Retryable(err) {
			t.Fatalf("a 429 is no longer retryable: %v", err)
		}
	}
}

func TestDefaultJitterBounds(t *testing.T) {
	if got := defaultJitter(0); got != 0 {
		t.Fatalf("defaultJitter(0) = %v, want 0", got)
	}
	if got := defaultJitter(-time.Second); got != 0 {
		t.Fatalf("defaultJitter(-1s) = %v, want 0", got)
	}
	const d = time.Second
	lo, hi := 800*time.Millisecond, 1200*time.Millisecond
	for range 1000 {
		got := defaultJitter(d)
		if got < lo || got > hi {
			t.Fatalf("defaultJitter(%v) = %v, outside [%v, %v]", d, got, lo, hi)
		}
	}
}

func TestDefaultRetryAfterJitterBounds(t *testing.T) {
	if got := defaultRetryAfterJitter(0); got != 0 {
		t.Fatalf("defaultRetryAfterJitter(0) = %v, want 0", got)
	}
	if got := defaultRetryAfterJitter(-time.Second); got != 0 {
		t.Fatalf("defaultRetryAfterJitter(-1s) = %v, want 0", got)
	}
	for _, tc := range []struct {
		d      time.Duration
		spread time.Duration
	}{
		{d: 200 * time.Millisecond, spread: 20 * time.Millisecond},
		{d: 2 * time.Second, spread: 200 * time.Millisecond},
		{d: 10 * time.Second, spread: 250 * time.Millisecond},
	} {
		sawPositive := false
		for range 1000 {
			got := defaultRetryAfterJitter(tc.d)
			if got < tc.d || got > tc.d+tc.spread {
				t.Fatalf("defaultRetryAfterJitter(%v) = %v, outside [%v, %v]", tc.d, got, tc.d, tc.d+tc.spread)
			}
			if got > tc.d {
				sawPositive = true
			}
		}
		if !sawPositive {
			t.Fatalf("defaultRetryAfterJitter(%v) never produced positive jitter", tc.d)
		}
	}
}

func TestRetryDelay(t *testing.T) {
	now := time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC)
	bg := context.Background()
	c, err := New([]resolve.Settings{settings("m", "http://example.com", aiv1alpha1.ModelWireChat)}, Options{
		Backoff:      200 * time.Millisecond,
		MaxRetryWait: 15 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return now }
	c.jitter = func(d time.Duration) time.Duration { return d + 50*time.Millisecond }
	c.retryJitter = func(d time.Duration) time.Duration { return d }

	t.Run("RetryAt within MaxRetryWait honored", func(t *testing.T) {
		wait, retry, reason := c.retryDelay(bg, &APIError{Status: 429, RetryAt: now.Add(2 * time.Second)}, 0)
		if !retry || reason != "retry_after" || wait != 2*time.Second {
			t.Fatalf("got (%v, %v, %q), want (2s, true, retry_after)", wait, retry, reason)
		}
	})
	t.Run("RetryAt equal to MaxRetryWait honored with unrounded retryAfterError", func(t *testing.T) {
		subNow := time.Date(2026, 12, 31, 3, 0, 0, 400_000_000, time.UTC)
		c.now = func() time.Time { return subNow }
		defer func() { c.now = func() time.Time { return now } }()
		exact := subNow.Add(15 * time.Second)
		err := &retryAfterError{err: &APIError{Status: 429, RetryAt: wholeSecond(exact)}, at: exact}
		c.retryJitter = func(d time.Duration) time.Duration { return d + 250*time.Millisecond }
		defer func() { c.retryJitter = func(d time.Duration) time.Duration { return d } }()
		wait, retry, reason := c.retryDelay(bg, err, 0)
		if !retry || reason != "retry_after" || wait != 15*time.Second {
			t.Fatalf("got (%v, %v, %q), want (15s, true, retry_after)", wait, retry, reason)
		}
	})
	t.Run("positive-only jitter on retry_after clamps floor and cap", func(t *testing.T) {
		// Negative jitter from custom func cannot fire early.
		c.retryJitter = func(d time.Duration) time.Duration { return d - 500*time.Millisecond }
		wait, retry, reason := c.retryDelay(bg, &APIError{Status: 429, RetryAt: now.Add(2 * time.Second)}, 0)
		if !retry || reason != "retry_after" || wait != 2*time.Second {
			t.Fatalf("negative jitter got (%v, %v, %q), want (2s, true, retry_after)", wait, retry, reason)
		}
		// Positive jitter adds on top of backoff floor and never exceeds MaxRetryWait.
		c.retryJitter = func(d time.Duration) time.Duration { return d + 40*time.Millisecond }
		wait, retry, reason = c.retryDelay(bg, &APIError{Status: 429, RetryAt: now.Add(50 * time.Millisecond)}, 0)
		if !retry || reason != "retry_after" || wait != 240*time.Millisecond {
			t.Fatalf("floor jitter got (%v, %v, %q), want (240ms, true, retry_after)", wait, retry, reason)
		}
		c.retryJitter = func(d time.Duration) time.Duration { return d + 5*time.Second }
		wait, retry, reason = c.retryDelay(bg, &APIError{Status: 429, RetryAt: now.Add(14 * time.Second)}, 0)
		if !retry || reason != "retry_after" || wait != 15*time.Second {
			t.Fatalf("capped jitter got (%v, %v, %q), want (15s, true, retry_after)", wait, retry, reason)
		}
		c.retryJitter = func(d time.Duration) time.Duration { return d }
	})
	t.Run("RetryAt exceeding ctx deadline fails over fast", func(t *testing.T) {
		ctx, cancel := context.WithDeadline(bg, now.Add(10*time.Second))
		defer cancel()
		wait, retry, reason := c.retryDelay(ctx, &APIError{Status: 429, RetryAt: now.Add(12 * time.Second)}, 0)
		if retry || reason != "retry_after_exceeded" || wait != 0 {
			t.Fatalf("got (%v, %v, %q), want (0, false, retry_after_exceeded)", wait, retry, reason)
		}
		// Exact equality with ctx deadline leaves 0ns for retry and must fail over fast.
		wait, retry, reason = c.retryDelay(ctx, &APIError{Status: 429, RetryAt: now.Add(10 * time.Second)}, 0)
		if retry || reason != "retry_after_exceeded" || wait != 0 {
			t.Fatalf("exact deadline got (%v, %v, %q), want (0, false, retry_after_exceeded)", wait, retry, reason)
		}
		// Positive jitter that would hit or pass ctx deadline is dropped (wait stays at base).
		c.retryJitter = func(d time.Duration) time.Duration { return d + 500*time.Millisecond }
		defer func() { c.retryJitter = func(d time.Duration) time.Duration { return d } }()
		wait, retry, reason = c.retryDelay(ctx, &APIError{Status: 429, RetryAt: now.Add(9800 * time.Millisecond)}, 0)
		if !retry || reason != "retry_after" || wait != 9800*time.Millisecond {
			t.Fatalf("deadline-clamped jitter got (%v, %v, %q), want (9.8s, true, retry_after)", wait, retry, reason)
		}
		// Positive jitter strictly within ctx deadline is preserved.
		wait, retry, reason = c.retryDelay(ctx, &APIError{Status: 429, RetryAt: now.Add(9 * time.Second)}, 0)
		if !retry || reason != "retry_after" || wait != 9500*time.Millisecond {
			t.Fatalf("in-budget jitter got (%v, %v, %q), want (9.5s, true, retry_after)", wait, retry, reason)
		}
	})
	t.Run("backoff meeting or exceeding ctx deadline fails over fast", func(t *testing.T) {
		// c.jitter adds +50ms to 200ms base -> 250ms wait.
		for _, remaining := range []time.Duration{100 * time.Millisecond, 250 * time.Millisecond} {
			ctx, cancel := context.WithDeadline(bg, now.Add(remaining))
			wait, retry, reason := c.retryDelay(ctx, &APIError{Status: 500}, 0)
			cancel()
			if retry || reason != "backoff_exceeded" || wait != 0 {
				t.Fatalf("remaining=%v got (%v, %v, %q), want (0, false, backoff_exceeded)", remaining, wait, retry, reason)
			}
		}
		ctx, cancel := context.WithDeadline(bg, now.Add(251*time.Millisecond))
		defer cancel()
		wait, retry, reason := c.retryDelay(ctx, &APIError{Status: 500}, 0)
		if !retry || reason != "backoff" || wait != 250*time.Millisecond {
			t.Fatalf("remaining=251ms got (%v, %v, %q), want (250ms, true, backoff)", wait, retry, reason)
		}
	})
	t.Run("RetryAt shorter than backoff uses backoff floor", func(t *testing.T) {
		wait, retry, reason := c.retryDelay(bg, &APIError{Status: 429, RetryAt: now.Add(50 * time.Millisecond)}, 0)
		if !retry || reason != "retry_after" || wait != 200*time.Millisecond {
			t.Fatalf("got (%v, %v, %q), want (200ms, true, retry_after)", wait, retry, reason)
		}
	})
	t.Run("RetryAt exceeding MaxRetryWait fails over immediately", func(t *testing.T) {
		wait, retry, reason := c.retryDelay(bg, &APIError{Status: 429, RetryAt: now.Add(30 * time.Second)}, 0)
		if retry || reason != "retry_after_exceeded" || wait != 0 {
			t.Fatalf("got (%v, %v, %q), want (0, false, retry_after_exceeded)", wait, retry, reason)
		}
	})
	t.Run("past RetryAt falls back to jittered backoff", func(t *testing.T) {
		wait, retry, reason := c.retryDelay(bg, &APIError{Status: 429, RetryAt: now.Add(-time.Second)}, 0)
		if !retry || reason != "backoff" || wait != 250*time.Millisecond {
			t.Fatalf("got (%v, %v, %q), want (250ms, true, backoff)", wait, retry, reason)
		}
	})
	t.Run("jittered backoff capped at 10s", func(t *testing.T) {
		c.jitter = func(d time.Duration) time.Duration { return d + 2*time.Second }
		wait, retry, reason := c.retryDelay(bg, &APIError{Status: 500}, 10)
		if !retry || reason != "backoff" || wait != 10*time.Second {
			t.Fatalf("got (%v, %v, %q), want (10s, true, backoff)", wait, retry, reason)
		}
	})
	t.Run("default MaxRetryWait is 15s", func(t *testing.T) {
		d, err := New([]resolve.Settings{settings("m", "http://example.com", aiv1alpha1.ModelWireChat)}, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if d.maxRetryWait != 15*time.Second {
			t.Fatalf("default maxRetryWait = %v, want 15s", d.maxRetryWait)
		}
	})
}

func TestStreamRetryAfterBehavior(t *testing.T) {
	statusRetryAfter := func(code int, retryAfter, body string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", retryAfter)
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
		}
	}

	t.Run("honors RetryAt within MaxRetryWait", func(t *testing.T) {
		const prov = aiv1alpha1.ModelProviderOpenAI
		before := testutil.ToFloat64(modelRetriesTotal.WithLabelValues(string(prov), "chat", "retry_after"))
		f := &fake{replies: []func(http.ResponseWriter){
			statusRetryAfter(429, "1", `{"error":{"message":"slow down"}}`),
			sse(`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`, `[DONE]`),
		}}
		s := settings("primary", serve(t, f), aiv1alpha1.ModelWireChat)
		s.Type = prov
		c, err := New([]resolve.Settings{s}, Options{Backoff: 10 * time.Millisecond, MaxRetryWait: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		resp, err := c.Stream(context.Background(), request(), nil)
		elapsed := time.Since(start)
		if err != nil || resp.Content != "ok" || f.calls.Load() != 2 {
			t.Fatalf("resp %+v err %v calls %d", resp, err, f.calls.Load())
		}
		if elapsed < 900*time.Millisecond || elapsed > 1500*time.Millisecond {
			t.Fatalf("expected wait close to unrounded Retry-After (1s + small jitter), elapsed %v", elapsed)
		}
		if got := testutil.ToFloat64(modelRetriesTotal.WithLabelValues(string(prov), "chat", "retry_after")) - before; got != 1 {
			t.Fatalf("retry_after counter delta = %v, want 1", got)
		}
	})

	t.Run("retries when Retry-After equals MaxRetryWait at sub-second boundary", func(t *testing.T) {
		const prov = aiv1alpha1.ModelProviderOpenAI
		before := testutil.ToFloat64(modelRetriesTotal.WithLabelValues(string(prov), "chat", "retry_after"))
		primary := &fake{replies: []func(http.ResponseWriter){
			statusRetryAfter(429, "0.2", `{"error":{"message":"wait exact"}}`),
			sse(`{"choices":[{"delta":{"content":"retried"},"finish_reason":"stop"}]}`, `[DONE]`),
		}}
		secondary := &fake{replies: []func(http.ResponseWriter){
			sse(`{"choices":[{"delta":{"content":"fallback"},"finish_reason":"stop"}]}`, `[DONE]`),
		}}
		s1 := settings("primary", serve(t, primary), aiv1alpha1.ModelWireChat)
		s1.Type = prov
		s2 := settings("secondary", serve(t, secondary), aiv1alpha1.ModelWireChat)
		s2.Type = prov
		c, err := New([]resolve.Settings{s1, s2}, Options{MaxRetries: 1, Backoff: 10 * time.Millisecond, MaxRetryWait: 200 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		// Anchor clock at .400s so wholeSecond rounding would have pushed +0.2s to +0.6s > MaxRetryWait.
		fixedNow := time.Date(2026, 12, 31, 3, 0, 0, 400_000_000, time.UTC)
		c.now = func() time.Time { return fixedNow }
		resp, err := c.Stream(context.Background(), request(), nil)
		if err != nil || resp.Model != "primary" || resp.Content != "retried" {
			t.Fatalf("resp %+v err %v, want retry on primary", resp, err)
		}
		if primary.calls.Load() != 2 || secondary.calls.Load() != 0 {
			t.Fatalf("calls primary=%d secondary=%d, want 2/0", primary.calls.Load(), secondary.calls.Load())
		}
		if got := testutil.ToFloat64(modelRetriesTotal.WithLabelValues(string(prov), "chat", "retry_after")) - before; got != 1 {
			t.Fatalf("retry_after counter delta = %v, want 1", got)
		}
	})

	t.Run("fast failover when RetryAt exceeds MaxRetryWait", func(t *testing.T) {
		const prov = aiv1alpha1.ModelProviderOpenAICompatible
		before := testutil.ToFloat64(modelRetriesTotal.WithLabelValues(string(prov), "chat", "retry_after_exceeded"))
		primary := &fake{replies: []func(http.ResponseWriter){
			statusRetryAfter(429, "60", `{"error":{"message":"quota window"}}`),
		}}
		secondary := &fake{replies: []func(http.ResponseWriter){
			sse(`{"choices":[{"delta":{"content":"fallback"},"finish_reason":"stop"}]}`, `[DONE]`),
		}}
		s1 := settings("primary", serve(t, primary), aiv1alpha1.ModelWireChat)
		s1.Type = prov
		s2 := settings("secondary", serve(t, secondary), aiv1alpha1.ModelWireChat)
		s2.Type = prov
		c, err := New([]resolve.Settings{s1, s2}, Options{MaxRetries: 2, Backoff: time.Millisecond, MaxRetryWait: 2 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		resp, err := c.Stream(context.Background(), request(), nil)
		elapsed := time.Since(start)
		if err != nil || resp.Model != "secondary" || resp.Content != "fallback" {
			t.Fatalf("resp %+v err %v", resp, err)
		}
		if primary.calls.Load() != 1 || secondary.calls.Load() != 1 {
			t.Fatalf("calls primary=%d secondary=%d, want 1/1", primary.calls.Load(), secondary.calls.Load())
		}
		if elapsed > time.Second {
			t.Fatalf("failover was not immediate: %v", elapsed)
		}
		if got := testutil.ToFloat64(modelRetriesTotal.WithLabelValues(string(prov), "chat", "retry_after_exceeded")) - before; got != 1 {
			t.Fatalf("retry_after_exceeded counter delta = %v, want 1", got)
		}
	})

	t.Run("fast failover when Retry-After exceeds ctx deadline", func(t *testing.T) {
		const prov = aiv1alpha1.ModelProviderOpenAICompatible
		before := testutil.ToFloat64(modelRetriesTotal.WithLabelValues(string(prov), "chat", "retry_after_exceeded"))
		primary := &fake{replies: []func(http.ResponseWriter){
			statusRetryAfter(429, "12", `{"error":{"message":"wait 12s"}}`),
		}}
		secondary := &fake{replies: []func(http.ResponseWriter){
			sse(`{"choices":[{"delta":{"content":"healthy"},"finish_reason":"stop"}]}`, `[DONE]`),
		}}
		s1 := settings("primary", serve(t, primary), aiv1alpha1.ModelWireChat)
		s1.Type = prov
		s2 := settings("secondary", serve(t, secondary), aiv1alpha1.ModelWireChat)
		s2.Type = prov
		c, err := New([]resolve.Settings{s1, s2}, Options{MaxRetries: 2, Backoff: time.Millisecond, MaxRetryWait: 15 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		start := time.Now()
		resp, err := c.Stream(ctx, request(), nil)
		elapsed := time.Since(start)
		if err != nil || resp.Model != "secondary" || resp.Content != "healthy" {
			t.Fatalf("resp %+v err %v", resp, err)
		}
		if elapsed > 500*time.Millisecond {
			t.Fatalf("deadline failover was not immediate: %v", elapsed)
		}
		if got := testutil.ToFloat64(modelRetriesTotal.WithLabelValues(string(prov), "chat", "retry_after_exceeded")) - before; got != 1 {
			t.Fatalf("retry_after_exceeded counter delta = %v, want 1", got)
		}
	})

	t.Run("single model preserves RetryAfterPhrase on RetryAt exceeding MaxRetryWait", func(t *testing.T) {
		f := &fake{replies: []func(http.ResponseWriter){
			statusRetryAfter(429, "120", `{"error":{"message":"quota exhausted"}}`),
		}}
		c, err := New([]resolve.Settings{settings("primary", serve(t, f), aiv1alpha1.ModelWireChat)}, Options{MaxRetries: 2, MaxRetryWait: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Stream(context.Background(), request(), nil)
		if err == nil || !strings.Contains(err.Error(), RetryAfterPhrase) || f.calls.Load() != 1 {
			t.Fatalf("err = %v after %d calls, want RetryAfterPhrase and 1 call", err, f.calls.Load())
		}
	})

	t.Run("fast failover when backoff exceeds ctx deadline", func(t *testing.T) {
		const prov = aiv1alpha1.ModelProviderOpenAICompatible
		before := testutil.ToFloat64(modelRetriesTotal.WithLabelValues(string(prov), "chat", "backoff_exceeded"))
		primary := &fake{replies: []func(http.ResponseWriter){
			status(503, `{"error":{"message":"transient"}}`),
		}}
		secondary := &fake{replies: []func(http.ResponseWriter){
			sse(`{"choices":[{"delta":{"content":"healthy"},"finish_reason":"stop"}]}`, `[DONE]`),
		}}
		s1 := settings("primary", serve(t, primary), aiv1alpha1.ModelWireChat)
		s1.Type = prov
		s2 := settings("secondary", serve(t, secondary), aiv1alpha1.ModelWireChat)
		s2.Type = prov
		c, err := New([]resolve.Settings{s1, s2}, Options{MaxRetries: 2, Backoff: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		start := time.Now()
		resp, err := c.Stream(ctx, request(), nil)
		elapsed := time.Since(start)
		if err != nil || resp.Model != "secondary" || resp.Content != "healthy" {
			t.Fatalf("resp %+v err %v", resp, err)
		}
		if primary.calls.Load() != 1 || secondary.calls.Load() != 1 {
			t.Fatalf("calls primary=%d secondary=%d, want 1/1", primary.calls.Load(), secondary.calls.Load())
		}
		if elapsed > 500*time.Millisecond {
			t.Fatalf("backoff deadline failover was not immediate: %v", elapsed)
		}
		if got := testutil.ToFloat64(modelRetriesTotal.WithLabelValues(string(prov), "chat", "backoff_exceeded")) - before; got != 1 {
			t.Fatalf("backoff_exceeded counter delta = %v, want 1", got)
		}
	})

	t.Run("single model fails fast preserving RetryAfterPhrase when Retry-After exceeds ctx deadline", func(t *testing.T) {
		f := &fake{replies: []func(http.ResponseWriter){
			statusRetryAfter(429, "10", `{"error":{"message":"wait"}}`),
		}}
		c, err := New([]resolve.Settings{settings("primary", serve(t, f), aiv1alpha1.ModelWireChat)}, Options{MaxRetries: 2, Backoff: time.Millisecond, MaxRetryWait: 15 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		start := time.Now()
		_, err = c.Stream(ctx, request(), nil)
		elapsed := time.Since(start)
		if err == nil || !strings.Contains(err.Error(), RetryAfterPhrase) {
			t.Fatalf("err = %v, want fast failure preserving RetryAfterPhrase", err)
		}
		if elapsed > 500*time.Millisecond {
			t.Fatalf("deadline did not fail fast: %v", elapsed)
		}
		if f.calls.Load() != 1 {
			t.Fatalf("calls = %d, want 1", f.calls.Load())
		}
	})

	t.Run("context cancellation during RetryAt sleep", func(t *testing.T) {
		f := &fake{replies: []func(http.ResponseWriter){
			statusRetryAfter(429, "10", `{"error":{"message":"wait"}}`),
		}}
		c, err := New([]resolve.Settings{settings("primary", serve(t, f), aiv1alpha1.ModelWireChat)}, Options{MaxRetries: 2, Backoff: time.Millisecond, MaxRetryWait: 15 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(50 * time.Millisecond)
			cancel()
		}()
		start := time.Now()
		_, err = c.Stream(ctx, request(), nil)
		elapsed := time.Since(start)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if elapsed > time.Second {
			t.Fatalf("cancellation did not abort sleep promptly: %v", elapsed)
		}
		if f.calls.Load() != 1 {
			t.Fatalf("calls = %d, want 1", f.calls.Load())
		}
	})
}
