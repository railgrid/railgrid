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
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// RetryAfterPhrase is how a failure says when the provider will take the
// request again: the phrase, then the time in RFC 3339 (UTC, to the second),
// closing the provider's failure. A Run's status.message carries the text as
// it is, so this is what a reader of one finds the time by.
const RetryAfterPhrase = "; retry after "

// retryMessageLimit bounds a provider's words in a failure that also says
// when to retry: what a Run keeps of a failure is cut at 2048 bytes, and the
// time comes after the words.
const retryMessageLimit = 1500

// WithRetryAfter is message closed with RetryAfterPhrase and at, or message
// as it is when at is zero. The time is rounded up to a whole UTC second so
// RFC 3339 output is never before the provider's requested time.
func WithRetryAfter(message string, at time.Time) string {
	if at.IsZero() {
		return message
	}
	if len(message) > retryMessageLimit {
		cut := retryMessageLimit
		for cut > 0 && !utf8.RuneStart(message[cut]) {
			cut--
		}
		message = message[:cut] + "..."
	}
	return message + RetryAfterPhrase + wholeSecond(at).Format(time.RFC3339)
}

// retryAfterError preserves the provider's unrounded retry time alongside an
// *APIError whose RetryAt field remains rounded up to a whole UTC second for
// RFC 3339 formatting.
type retryAfterError struct {
	err *APIError
	at  time.Time
}

func (e *retryAfterError) Error() string { return e.err.Error() }
func (e *retryAfterError) Unwrap() error { return e.err }

// maxRetryWait bounds how far ahead a provider's reset is believed.
const maxRetryWait = 31 * 24 * time.Hour

// RetryAt is when the headers of a refusal say a retry can succeed, or zero.
// Retry-After is the provider's own answer to that and is believed first: a
// Switchboard's token bucket admits calls again long before it is full, and
// a refusal for another limit has nothing to do with the token allowance.
// Without it, a refusal for a spent allowance (429, 402) says when the
// allowance is back: X-Ratelimit-Reset-Tokens, a duration, as a Switchboard
// and OpenAI send it, unless X-Ratelimit-Remaining-Tokens says tokens are
// left, and then Anthropic's anthropic-ratelimit-*-reset times. A time that
// has passed, or is more than a month away, is not one. The time is to the
// second, rounded up: it is never before the provider's.
func RetryAt(status int, header http.Header, now time.Time) time.Time {
	at := retryAt(status, header, now)
	if at.IsZero() {
		return time.Time{}
	}
	return wholeSecond(at)
}

func retryAt(status int, header http.Header, now time.Time) time.Time {
	if status < 400 {
		return time.Time{}
	}
	sane := func(at time.Time) bool { return at.After(now) && !at.After(now.Add(maxRetryWait)) }
	value := strings.TrimSpace(header.Get("Retry-After"))
	if wait, err := strconv.ParseFloat(value, 64); err == nil && wait >= 0 && wait <= maxRetryWait.Seconds() {
		if at := now.Add(time.Duration(wait * float64(time.Second))); sane(at) {
			return at
		}
	} else if at, err := http.ParseTime(value); err == nil && sane(at) {
		return at
	}
	if status == http.StatusTooManyRequests || status == http.StatusPaymentRequired {
		if wait, ok := resetDuration(header.Get("X-Ratelimit-Reset-Tokens")); ok && spent(header.Get("X-Ratelimit-Remaining-Tokens")) {
			if at := now.Add(wait); sane(at) {
				return at
			}
		}
		if at := anthropicReset(header); sane(at) {
			return at
		}
	}
	return time.Time{}
}

// spent reports a limit with nothing remaining. One that does not say what
// remains counts as spent.
func spent(remaining string) bool {
	left, err := strconv.ParseFloat(strings.TrimSpace(remaining), 64)
	return err != nil || left <= 0
}

func wholeSecond(at time.Time) time.Time {
	whole := at.UTC().Truncate(time.Second)
	if whole.Before(at) {
		whole = whole.Add(time.Second)
	}
	return whole
}

// resetDuration reads how long until an allowance is back: a Go duration
// ("6m0s", "1s", "120ms"), or a bare number of seconds.
func resetDuration(value string) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if wait, err := time.ParseDuration(value); err == nil {
		return wait, wait > 0
	}
	if wait, err := strconv.ParseFloat(value, 64); err == nil && wait > 0 && wait <= maxRetryWait.Seconds() {
		return time.Duration(wait * float64(time.Second)), true
	}
	return 0, false
}

// anthropicReset is the latest of Anthropic's reset times
// (anthropic-ratelimit-<what>-reset, RFC 3339) among the limits that are
// spent. Anthropic sends every limit's reset with every answer; the one that
// refused this request is one with nothing remaining. A limit that does not
// say what remains counts as spent.
func anthropicReset(header http.Header) time.Time {
	const prefix, suffix = "Anthropic-Ratelimit-", "-Reset"
	var latest time.Time
	for name, values := range header {
		if len(values) == 0 || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
			continue
		}
		what := strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix)
		if !spent(header.Get(prefix + what + "-Remaining")) {
			continue
		}
		at, err := time.Parse(time.RFC3339, strings.TrimSpace(values[0]))
		if err == nil && at.After(latest) {
			latest = at
		}
	}
	return latest
}
