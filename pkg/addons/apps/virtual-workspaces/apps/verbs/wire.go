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
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
)

// DefaultMaxInputBytes bounds a body when a verb names no bound of its own.
const DefaultMaxInputBytes = 1 << 20

// ResourceRef names the object a verb was invoked on.
type ResourceRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Resource   string `json:"resource"`
	Name       string `json:"name"`
}

// Error is a verb's failure, as the caller sees it: the status it is
// answered with, and a code and message (reason and message).
type Error struct {
	Status    int    `json:"-"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
	// Details is what a client acts on beyond the code, when the verb has
	// it.
	Details *Details `json:"details,omitempty"`
}

// Details are an Error's typed particulars.
type Details struct {
	// Conflict is a refused write of a working copy:
	// conflict {code, changedFiles}, which tells a stale editor tab from a
	// file that already exists.
	Conflict *Conflict `json:"conflict,omitempty"`
}

// Conflict is a working-copy write refused for what the files are now.
// Code is the workspace's MutationErrorCode (target_exists, stale_source,
// target_not_found, workspace_conflict) or a monorepo boundary error
// (OwnedBySiblingProject, OutsideProjectClosure); ChangedFiles are the paths
// that are not as the caller last read them.
type Conflict struct {
	Code         string   `json:"code"`
	Path         string   `json:"path,omitempty"`
	OwnerProject string   `json:"ownerProject,omitempty"`
	Message      string   `json:"message,omitempty"`
	ChangedFiles []string `json:"changedFiles,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// WithConflict is e carrying conflict.
func (e *Error) WithConflict(conflict *Conflict) *Error {
	e.Details = &Details{Conflict: conflict}
	return e
}

// Errorf is an Error with status and code.
func Errorf(status int, code, format string, args ...any) *Error {
	return &Error{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

// BadRequest is the caller's request that cannot be served as it is.
func BadRequest(format string, args ...any) *Error {
	return Errorf(http.StatusBadRequest, "BadRequest", format, args...)
}

// Envelope is the body of every answer that is not a stream.
type Envelope struct {
	RequestID   string          `json:"requestID"`
	Addon       string          `json:"addon"`
	Verb        string          `json:"verb"`
	ResourceRef ResourceRef     `json:"resourceRef"`
	Result      json.RawMessage `json:"result,omitempty"`
	Error       *Error          `json:"error,omitempty"`
}

func newEnvelope(r *http.Request, call Call) Envelope {
	id := strings.TrimSpace(r.Header.Get("X-Request-ID"))
	if id == "" || len(id) > 160 {
		id = rand.Text()
	}
	return Envelope{
		RequestID: id, Addon: appsv1alpha1.Owner, Verb: call.Verb,
		ResourceRef: ResourceRef{
			APIVersion: appsv1alpha1.SchemeGroupVersion.String(), Kind: kinds[call.Resource],
			Resource: call.Resource, Name: call.Name,
		},
	}
}

// WriteResult answers with result, status 200.
func WriteResult(w http.ResponseWriter, r *http.Request, call Call, result any) {
	WriteResultStatus(w, r, call, http.StatusOK, result)
}

// WriteResultStatus answers with result and a success status of the verb's
// choosing: 201 for what it created.
func WriteResultStatus(w http.ResponseWriter, r *http.Request, call Call, status int, result any) {
	env := newEnvelope(r, call)
	data, err := json.Marshal(result)
	if err != nil {
		WriteError(w, r, call, Errorf(http.StatusInternalServerError, "InternalError", "the result could not be encoded"))
		return
	}
	env.Result = data
	writeEnvelope(w, status, env)
}

// WriteError answers with err: an *Error as it is, a Kubernetes API error with
// its own status and reason, anything else as an internal error.
func WriteError(w http.ResponseWriter, r *http.Request, call Call, err error) {
	env := newEnvelope(r, call)
	env.Error = AsError(err)
	writeEnvelope(w, env.Error.Status, env)
}

// AsError is err as a verb's Error.
func AsError(err error) *Error {
	var verr *Error
	if errors.As(err, &verr) {
		if verr.Status == 0 {
			verr.Status = http.StatusInternalServerError
		}
		return verr
	}
	switch {
	case apierrors.IsNotFound(err):
		return &Error{Status: http.StatusNotFound, Code: "NotFound", Message: err.Error()}
	case apierrors.IsAlreadyExists(err), apierrors.IsConflict(err):
		return &Error{Status: http.StatusConflict, Code: "Conflict", Message: err.Error(), Retryable: true}
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return &Error{Status: http.StatusBadRequest, Code: "BadRequest", Message: err.Error()}
	case apierrors.IsForbidden(err):
		return &Error{Status: http.StatusForbidden, Code: "Forbidden", Message: err.Error()}
	}
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		s := status.Status()
		code := int(s.Code)
		if code == 0 {
			code = http.StatusInternalServerError
		}
		reason := string(s.Reason)
		if reason == "" {
			reason = http.StatusText(code)
		}
		return &Error{Status: code, Code: reason, Message: s.Message, Retryable: code == http.StatusConflict || code >= 500}
	}
	if err == nil {
		err = errors.New("unknown error")
	}
	return &Error{Status: http.StatusInternalServerError, Code: "InternalError", Message: err.Error()}
}

func writeEnvelope(w http.ResponseWriter, status int, env Envelope) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Request-ID", env.RequestID)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(env)
}

// DecodeInput reads a body of {"input": …} of at most maxBytes (0 is
// DefaultMaxInputBytes) into into. An empty body, or a null input, leaves
// into as it is: a verb whose request is optional takes none.
func DecodeInput(w http.ResponseWriter, r *http.Request, maxBytes int64, into any) *Error {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxInputBytes
	}
	if r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return Errorf(http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", "the input exceeds %d bytes", maxBytes)
		}
		return BadRequest("the body could not be read")
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var body struct {
		Input json.RawMessage `json:"input"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || decoder.More() {
		return BadRequest(`the body must be {"input": ...}`)
	}
	if len(body.Input) == 0 || string(body.Input) == "null" {
		return nil
	}
	if err := json.Unmarshal(body.Input, into); err != nil {
		return BadRequest("invalid input: %v", err)
	}
	return nil
}
