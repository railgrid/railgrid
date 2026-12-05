// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package infrastructure

// The body of a verb that takes an input and answers with a result: a POST of
// exactly {"input": …}, answered with an envelope carrying exactly one of
// result or error. The image-pull-credential verb speaks it; the verbs that
// reach the runtime answer with what the runtime answers.

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	infrav1alpha1 "github.com/railgrid/railgrid/pkg/addons/infrastructure/apis/v1alpha1"
)

// verbTimeout bounds one enveloped verb.
const verbTimeout = 30 * time.Second

// resourceRef names the object a verb was invoked on.
type resourceRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Resource   string `json:"resource"`
	Name       string `json:"name"`
}

// verbError is a verb's failure, as the caller sees it.
type verbError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

// envelope is the body of every answer to an enveloped verb.
type envelope struct {
	RequestID   string          `json:"requestID"`
	Addon       string          `json:"addon"`
	Verb        string          `json:"verb"`
	ResourceRef resourceRef     `json:"resourceRef"`
	Result      json.RawMessage `json:"result,omitempty"`
	Error       *verbError      `json:"error,omitempty"`
}

// newEnvelope is the envelope of one request. Its ID is the caller's
// X-Request-ID when that is sane, else a fresh one.
func newEnvelope(r *http.Request, verb string, ref resourceRef) envelope {
	id := strings.TrimSpace(r.Header.Get("X-Request-ID"))
	if id == "" || len(id) > 160 {
		id = rand.Text()
	}
	return envelope{RequestID: id, Addon: infrav1alpha1.Owner, Verb: verb, ResourceRef: ref}
}

// serve reads the input of a POST of at most maxInput bytes, runs execute on
// it and writes the envelope of what it returned.
func (e envelope) serve(w http.ResponseWriter, r *http.Request, maxInput int64, execute func(context.Context, json.RawMessage) (any, *verbError)) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Request-ID", e.RequestID)
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		e.fail(w, http.StatusMethodNotAllowed, &verbError{Code: "method_not_allowed", Message: "a verb is a POST"})
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxInput))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			e.fail(w, http.StatusRequestEntityTooLarge, &verbError{Code: "input_too_large", Message: "the input is too large"})
			return
		}
		e.fail(w, http.StatusBadRequest, &verbError{Code: "invalid_input", Message: "the body could not be read"})
		return
	}
	var body struct {
		Input json.RawMessage `json:"input"`
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		e.fail(w, http.StatusBadRequest, &verbError{Code: "invalid_input", Message: `the body must be {"input": ...}`})
		return
	}
	if body.Input == nil {
		body.Input = json.RawMessage("null")
	}
	ctx, cancel := context.WithTimeout(r.Context(), verbTimeout)
	defer cancel()
	result, verr := execute(ctx, body.Input)
	if verr != nil {
		e.fail(w, statusOf(verr), verr)
		return
	}
	data, err := json.Marshal(result)
	if err != nil {
		e.fail(w, http.StatusInternalServerError, &verbError{Code: "internal", Message: "the result could not be encoded"})
		return
	}
	e.Result = data
	_ = json.NewEncoder(w).Encode(e)
}

func (e envelope) fail(w http.ResponseWriter, status int, verr *verbError) {
	e.Result, e.Error = nil, verr
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(e)
}

// statusOf is the HTTP status a verb error is answered with.
func statusOf(verr *verbError) int {
	switch verr.Code {
	case "invalid_input":
		return http.StatusBadRequest
	case "forbidden":
		return http.StatusForbidden
	case "not_found":
		return http.StatusNotFound
	}
	if verr.Retryable {
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}
