// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package actions

// The wire contract of a verb: a POST whose body is exactly {"input": …},
// answered with an Envelope carrying exactly one of result or error. App
// Studio and the railgrid command line speak it.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// ResourceRef names the object a verb was invoked on.
type ResourceRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Resource   string `json:"resource"`
	Name       string `json:"name"`
}

// Error is a verb's failure, as the caller sees it.
type Error struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

// Envelope is the body of every answer to a verb.
type Envelope struct {
	RequestID     string          `json:"requestID"`
	Provider      string          `json:"provider"`
	Action        string          `json:"action"`
	ActionVersion string          `json:"actionVersion"`
	ResourceRef   ResourceRef     `json:"resourceRef"`
	Result        json.RawMessage `json:"result,omitempty"`
	Error         *Error          `json:"error,omitempty"`
}

// newEnvelope is the envelope of one request. Its ID is the caller's
// X-Request-ID when that is sane, else a fresh one.
func newEnvelope(r *http.Request, provider, action string, ref ResourceRef) Envelope {
	id := strings.TrimSpace(r.Header.Get("X-Request-ID"))
	if id == "" || len(id) > 160 {
		id = rand.Text()
	}
	return Envelope{RequestID: id, Provider: provider, Action: action, ActionVersion: ContractVersion, ResourceRef: ref}
}

// success is the envelope carrying result.
func (e Envelope) success(result any) ([]byte, error) {
	data, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	e.Result, e.Error = data, nil
	return json.Marshal(e)
}

// failure writes the envelope carrying an error.
func (e Envelope) failure(w http.ResponseWriter, status int, code, message string, retryable bool) {
	e.Result, e.Error = nil, &Error{Code: code, Message: message, Retryable: retryable}
	w.Header().Set("X-Request-ID", e.RequestID)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(e)
}

// Defaults for a zero field of Limits.
const (
	defaultTimeout        = 30 * time.Second
	defaultMaxInputBytes  = 64 << 10
	defaultMaxOutputBytes = 512 << 10
)

// Limits are the bounds of one verb, enforced around its executor.
//
// MaxResultItems bounds how many elements a list-shaped result may carry: a
// result that is a JSON array, or an object with a top-level "items" array.
// Exceeding it fails the request rather than truncating the result, since a
// silently shortened list is indistinguishable from a complete one. A zero
// MaxResultItems means no item limit.
type Limits struct {
	Timeout        time.Duration
	MaxInputBytes  int64
	MaxOutputBytes int64
	MaxResultItems int64
}

func (l Limits) timeout() time.Duration {
	if l.Timeout <= 0 {
		return defaultTimeout
	}
	return l.Timeout
}

func (l Limits) maxInput() int64 {
	if l.MaxInputBytes <= 0 {
		return defaultMaxInputBytes
	}
	return l.MaxInputBytes
}

func (l Limits) maxOutput() int64 {
	if l.MaxOutputBytes <= 0 {
		return defaultMaxOutputBytes
	}
	return l.MaxOutputBytes
}

// executor runs one verb. input is the raw "input" member of the body, never
// nil: an omitted member is "null". A returned *Error is reported to the
// caller verbatim; any other failure must be turned into one, so no backend
// message escapes by accident.
type executor func(ctx context.Context, input json.RawMessage) (result any, aerr *Error)

// inputBody is the body of a verb: exactly {"input": …}, with the optional
// requestId some clients send. Anything else is a client bug and is refused.
type inputBody struct {
	RequestID string          `json:"requestId,omitempty"`
	Input     json.RawMessage `json:"input"`
}

// serveVerb runs exec under lim and writes the envelope. It is the whole
// response path of a verb; write nothing to w yourself.
//
// It enforces, in order: POST only (405); a body no larger than
// lim.MaxInputBytes (413); a body that is exactly one {"input": …} object
// with no unknown fields and no trailing content (400); lim.Timeout on the
// executor (504); lim.MaxResultItems and lim.MaxOutputBytes on the encoded
// envelope (500). errorStatus maps an executor's *Error to the HTTP status.
func serveVerb(w http.ResponseWriter, r *http.Request, env Envelope, lim Limits, exec executor, errorStatus func(*Error) int) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Request-ID", env.RequestID)

	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		env.failure(w, http.StatusMethodNotAllowed, "method_not_allowed", "an action is invoked with POST", false)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), lim.timeout())
	defer cancel()

	input, err := readInput(ctx, w, r, lim.maxInput())
	switch {
	case err == nil:
	case errors.Is(err, errInputTooLarge):
		env.failure(w, http.StatusRequestEntityTooLarge, "input_too_large", "action input exceeds the declared limit", false)
		return
	default:
		env.failure(w, http.StatusBadRequest, "invalid_action_input", "action input is not a valid {\"input\": …} body", false)
		return
	}

	result, aerr := exec(ctx, input)
	if ctx.Err() != nil {
		env.failure(w, http.StatusGatewayTimeout, "action_timeout", "action did not finish within its declared timeout", true)
		return
	}
	if aerr != nil {
		env.failure(w, errorStatus(aerr), aerr.Code, aerr.Message, aerr.Retryable)
		return
	}

	encoded, err := encodeResult(env, result, lim)
	if err != nil {
		env.failure(w, http.StatusInternalServerError, "result_limit", "action result exceeds the declared limit", false)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(encoded)
}

var errInputTooLarge = errors.New("action input too large")

// readInput decodes the body strictly and returns the raw "input" member. The
// read is bounded by limit and by ctx: a client that opens a body and stops
// sending must not hold a slot until the server's own idle timeout.
func readInput(ctx context.Context, w http.ResponseWriter, r *http.Request, limit int64) (json.RawMessage, error) {
	body := r.Body
	if deadline, ok := ctx.Deadline(); ok {
		controller := http.NewResponseController(w)
		_ = controller.SetReadDeadline(deadline)
		done := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			defer close(done)
			_ = controller.SetReadDeadline(time.Now())
			_ = body.Close()
		})
		defer func() {
			if !stop() {
				<-done
			}
			_ = controller.SetReadDeadline(time.Time{})
		}()
	}

	decoder := json.NewDecoder(http.MaxBytesReader(w, body, limit))
	decoder.DisallowUnknownFields()
	var request inputBody
	if err := decoder.Decode(&request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, errInputTooLarge
		}
		return nil, err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, errInputTooLarge
		}
		return nil, errors.New("unexpected trailing action input")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if request.Input == nil {
		request.Input = json.RawMessage("null")
	}
	return request.Input, nil
}

// encodeResult marshals result once, checks the item and byte limits, and
// returns the encoded envelope.
func encodeResult(env Envelope, result any, lim Limits) ([]byte, error) {
	data, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if lim.MaxResultItems > 0 {
		if count, ok := countResultItems(data); ok && count > lim.MaxResultItems {
			return nil, errors.New("action result exceeds the declared item limit")
		}
	}
	encoded, err := env.success(json.RawMessage(data))
	if err != nil {
		return nil, err
	}
	if int64(len(encoded)) > lim.maxOutput() {
		return nil, errors.New("action result exceeds the declared byte limit")
	}
	return encoded, nil
}

// countResultItems is the number of elements in a list-shaped result; ok is
// false for any other shape.
func countResultItems(data []byte) (int64, bool) {
	trimmed := bytes.TrimLeft(data, " \t\r\n")
	if len(trimmed) == 0 {
		return 0, false
	}
	switch trimmed[0] {
	case '[':
		var items []json.RawMessage
		if json.Unmarshal(trimmed, &items) != nil {
			return 0, false
		}
		return int64(len(items)), true
	case '{':
		var probe struct {
			Items *[]json.RawMessage `json:"items"`
		}
		if json.Unmarshal(trimmed, &probe) != nil || probe.Items == nil {
			return 0, false
		}
		return int64(len(*probe.Items)), true
	}
	return 0, false
}
