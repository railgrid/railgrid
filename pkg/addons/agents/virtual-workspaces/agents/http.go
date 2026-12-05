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

package agents

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// maxBody bounds a verb's body: a webhook sample and its headers.
const maxBody = 192 << 10

// status is an error, as a Kubernetes Status.
type status struct {
	Kind    string `json:"kind"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
	Code    int    `json:"code"`
}

func writeStatus(w http.ResponseWriter, code int, reason, message string) {
	writeJSON(w, code, status{Kind: "Status", Reason: reason, Message: message, Code: code})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// writeList answers a collection; a nil slice is an empty one.
func writeList[T any](w http.ResponseWriter, items []T, extra map[string]any) {
	if items == nil {
		items = []T{}
	}
	body := map[string]any{"items": items}
	for k, v := range extra {
		body[k] = v
	}
	writeJSON(w, http.StatusOK, body)
}

// writeError answers a kube error as its status, anything else as 500.
func writeError(w http.ResponseWriter, err error) {
	var apiErr apierrors.APIStatus
	if errors.As(err, &apiErr) {
		s := apiErr.Status()
		writeStatus(w, int(s.Code), string(s.Reason), s.Message)
		return
	}
	writeStatus(w, http.StatusInternalServerError, "InternalError", err.Error())
}

// decode reads a JSON body into v. An empty body is an empty object; an
// unknown member is the caller's mistake and is refused.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeStatus(w, http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", "the body could not be read, or is too large")
		return false
	}
	if len(raw) == 0 {
		return true
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", fmt.Sprintf("the body must be JSON of this verb's shape: %v", err))
		return false
	}
	return true
}
