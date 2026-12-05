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

package verbs

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// The v2 verb wire: a POST whose body is exactly {"input": …}, answered with
// an envelope carrying result or error. It is the wire of every add-on's
// verbs (see the code add-on's actions), repeated here because the assistant
// verbs are mounted by whichever add-on owns the session's object.

// ContractVersion is the wire contract every envelope names.
const ContractVersion = "v1"

const (
	verbTimeout    = 30 * time.Second
	maxInputBytes  = 256 << 10
	maxOutputBytes = 4 << 20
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

func newEnvelope(r *http.Request, addon, verb string, ref ResourceRef) Envelope {
	id := strings.TrimSpace(r.Header.Get("X-Request-ID"))
	if id == "" || len(id) > 160 {
		id = rand.Text()
	}
	return Envelope{RequestID: id, Provider: addon, Action: verb, ActionVersion: ContractVersion, ResourceRef: ref}
}

func (e Envelope) write(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Request-ID", e.RequestID)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(e)
}

func (e Envelope) fail(w http.ResponseWriter, status int, code, message string) {
	e.Result, e.Error = nil, &Error{Code: code, Message: message, Retryable: status >= 500}
	e.write(w, status)
}

// verbFunc runs one verb on its decoded input; a *failure is the caller's
// to see, any other error is reported without its text.
type verbFunc func(ctx context.Context, call *request, input json.RawMessage) (any, error)

// serve runs fn on the request's {"input": …} and writes the envelope.
func serve(w http.ResponseWriter, r *http.Request, env Envelope, call *request, fn verbFunc) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		env.fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "a verb is invoked with POST")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), verbTimeout)
	defer cancel()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxInputBytes))
	decoder.DisallowUnknownFields()
	var body struct {
		RequestID string          `json:"requestId,omitempty"`
		Input     json.RawMessage `json:"input"`
	}
	if err := decoder.Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			env.fail(w, http.StatusRequestEntityTooLarge, "input_too_large", "the input exceeds the verb's limit")
			return
		}
		env.fail(w, http.StatusBadRequest, "invalid_input", "the body is not a valid {\"input\": …}")
		return
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		env.fail(w, http.StatusBadRequest, "invalid_input", "the body has trailing content")
		return
	}
	if body.Input == nil {
		body.Input = json.RawMessage("null")
	}
	result, err := fn(ctx, call, body.Input)
	if err != nil {
		status, code, message := classify(err)
		env.fail(w, status, code, message)
		return
	}
	data, err := json.Marshal(result)
	if err != nil || len(data) > maxOutputBytes {
		env.fail(w, http.StatusInternalServerError, "result_limit", "the result exceeds the verb's limit")
		return
	}
	env.Result = data
	env.write(w, http.StatusOK)
}

// decode reads a verb's input strictly into v.
func decode(input json.RawMessage, v any) error {
	decoder := json.NewDecoder(strings.NewReader(string(input)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		return invalid("the input does not fit the verb: " + err.Error())
	}
	return nil
}
