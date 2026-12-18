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
