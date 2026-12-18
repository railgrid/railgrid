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
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"
	"time"
)

// APIError is a provider's refusal: an HTTP status with the error body, or
// an error event in the stream (Status 0).
type APIError struct {
	Status  int
	Code    string
	Type    string
	Message string
	// RetryAt is when the provider said the request may be tried again
	// (RetryAt). Zero when it did not say. The error's text ends with it
	// (RetryAfterPhrase).
	RetryAt time.Time
}

func (e *APIError) Error() string {
	var b strings.Builder
	b.WriteString("model API")
	if e.Status != 0 {
		fmt.Fprintf(&b, " HTTP %d", e.Status)
	}
	if e.Code != "" {
		fmt.Fprintf(&b, " %s", e.Code)
	}
	if e.Message != "" {
		fmt.Fprintf(&b, ": %s", e.Message)
	}
	return WithRetryAfter(b.String(), e.RetryAt)
}

// OverflowError is a request larger than the model's context window. It is
// never retried as is: the caller compacts and asks again.
type OverflowError struct {
	Model string
	Err   error
}

func (e *OverflowError) Error() string {
	return fmt.Sprintf("model %s: request exceeds the context window: %v", e.Model, e.Err)
}

func (e *OverflowError) Unwrap() error { return e.Err }

// Retryable reports a failure that the same request may not meet again: a
// rate limit, a server error, a dropped or timed-out connection. A canceled
// context never is.
func Retryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var api *APIError
	if errors.As(err, &api) {
		if api.Status == 0 {
			return api.Code == "server_error" || api.Code == "rate_limit_exceeded"
		}
		return retryableStatus(api.Status)
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return true
	}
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
	var api *APIError
	if errors.As(err, &api) {
		if api.Code == "context_length_exceeded" {
			return true
		}
		return overflowMessage(api.Message) && (api.Status == 0 || api.Status == 400 || api.Status == 413)
	}
	return overflowMessage(err.Error())
}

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
