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

// The files a caller attaches to a chat with an Agent:
//
//	GET    agents/{name}/attachments?sessionID=       the caller's, of the session and not yet sent
//	POST   agents/{name}/attachments                  upload one (multipart: sessionID, file, clientAttachmentID?)
//	GET    agents/{name}/attachments/{id}?sessionID=  its bytes
//	DELETE agents/{name}/attachments/{id}?sessionID=  a draft no message took
//
// A message carries one by its id: the turn verb's "attachments".

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	policy "github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

// multipartOverhead is what a multipart body carries besides the file.
const multipartOverhead = 256 << 10

// inputCapabilities says what a message to the agent may carry.
type inputCapabilities struct {
	Attachments bool   `json:"attachments"`
	Skills      bool   `json:"skills"`
	Resources   bool   `json:"resources"`
	Steer       bool   `json:"steer"`
	Reason      string `json:"reason,omitempty"`
}

// attachmentList is what the collection answers.
type attachmentList struct {
	Items             []policy.Receipt   `json:"items"`
	InputCapabilities *inputCapabilities `json:"inputCapabilities,omitempty"`
}

func (s *Server) attachments(w http.ResponseWriter, r *http.Request, c *call) {
	if s.opts.Attachments == nil {
		writeStatus(w, http.StatusNotImplemented, "NotImplemented", "attachment storage is not configured")
		return
	}
	if c.caller == "" {
		writeStatus(w, http.StatusUnauthorized, "Unauthorized", "an authenticated caller is required for attachments")
		return
	}
	if strings.Contains(c.Tail, "/") {
		http.NotFound(w, r)
		return
	}
	var agent agentsv1alpha1.Agent
	if !read(r.Context(), w, c, &agent) {
		return
	}
	scope := assistant.Scope{Cluster: c.Cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	svc := s.opts.Attachments
	if c.Tail == "" {
		switch r.Method {
		case http.MethodGet:
			sessionID, ok := oneQueryValue(r, "sessionID")
			if !ok || !validSessionID(sessionID) {
				writeStatus(w, http.StatusBadRequest, "BadRequest", "one valid sessionID query value is required")
				return
			}
			list, err := svc.List(r.Context(), scope, c.caller, sessionID)
			if err != nil {
				writeAttachmentError(w, err)
				return
			}
			out := attachmentList{Items: make([]policy.Receipt, 0, len(list)), InputCapabilities: capabilitiesOf(r.Context(), c.client, &agent)}
			for _, a := range list {
				out.Items = append(out.Items, policy.ReceiptOf(a))
			}
			writeJSON(w, http.StatusOK, out)
		case http.MethodPost:
			s.uploadAttachment(w, r, scope, c.caller)
		default:
			w.Header().Set("Allow", "GET, POST")
			writeStatus(w, http.StatusMethodNotAllowed, "MethodNotAllowed", "the attachment collection answers GET and POST")
		}
		return
	}
	if err := policy.ValidateID(c.Tail); err != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "the attachment id is invalid")
		return
	}
	if sessionID, ok := oneQueryValue(r, "sessionID"); !ok || !validSessionID(sessionID) {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "one valid sessionID query value is required")
		return
	}
	switch r.Method {
	case http.MethodGet:
		a, data, err := svc.Open(r.Context(), scope, c.caller, c.Tail)
		if err != nil {
			writeAttachmentError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Type", a.MediaType)
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Header().Set("ETag", `"`+a.SHA256+`"`)
		if value := mime.FormatMediaType("attachment", map[string]string{"filename": a.Filename}); value != "" {
			w.Header().Set("Content-Disposition", value)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case http.MethodDelete:
		if err := svc.Delete(r.Context(), scope, c.caller, c.Tail); err != nil {
			writeAttachmentError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "GET, DELETE")
		writeStatus(w, http.StatusMethodNotAllowed, "MethodNotAllowed", "an attachment answers GET and DELETE")
	}
}

func (s *Server) uploadAttachment(w http.ResponseWriter, r *http.Request, scope assistant.Scope, caller string) {
	r.Body = http.MaxBytesReader(w, r.Body, policy.MaxBytes+multipartOverhead)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeStatus(w, http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", "the upload exceeds the 25 MiB limit")
		} else {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "invalid multipart attachment request")
		}
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	if sessionID, ok := oneFormValue(r, "sessionID"); !ok || !validSessionID(sessionID) {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "one valid sessionID multipart field is required")
		return
	}
	if raw, supplied := r.MultipartForm.Value["draft"]; supplied && (len(raw) != 1 || strings.TrimSpace(raw[0]) != "true") {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "draft must be true; an attachment is kept only by a message that carries it")
		return
	}
	id := ""
	if values, supplied := r.MultipartForm.Value["clientAttachmentID"]; supplied {
		if len(values) != 1 {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "clientAttachmentID must be supplied at most once")
			return
		}
		id = strings.TrimSpace(values[0])
		if err := policy.ValidateID(id); err != nil {
			writeStatus(w, http.StatusBadRequest, "BadRequest", "clientAttachmentID is invalid")
			return
		}
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "multipart field file is required")
		return
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, policy.MaxBytes+1))
	if err != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "could not read the attachment")
		return
	}
	if len(data) > policy.MaxBytes {
		writeStatus(w, http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", "the attachment exceeds the 25 MiB limit")
		return
	}
	a, created, err := s.opts.Attachments.Upload(r.Context(), scope, caller, policy.Upload{
		ID: id, Filename: header.Filename, ContentType: header.Header.Get("Content-Type"), Data: data,
	})
	if err != nil {
		writeAttachmentError(w, err)
		return
	}
	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, code, policy.ReceiptOf(a))
}

// capabilitiesOf is what a message to agent may carry: both Model and Harness
// agents accept file attachments; inline skill packages remain Model-only.
// Mid-turn steering is enabled for Model agents and Antigravity harness agents.
func capabilitiesOf(ctx context.Context, cli client.Client, agent *agentsv1alpha1.Agent) *inputCapabilities {
	if agent.Spec.Runtime.Type == agentsv1alpha1.RuntimeHarness {
		return &inputCapabilities{
			Attachments: true,
			Resources:   true,
			Steer:       harnessSupportsSteer(ctx, cli, agent),
			Reason:      "A harness agent cannot receive skill packages yet.",
		}
	}
	return &inputCapabilities{Attachments: true, Skills: true, Resources: true, Steer: true}
}

func harnessSupportsSteer(ctx context.Context, cli client.Client, agent *agentsv1alpha1.Agent) bool {
	if cli == nil || agent == nil || agent.Spec.Runtime.Harness == nil {
		return false
	}
	modelName := strings.TrimSpace(agent.Spec.Runtime.Harness.ModelRef.Name)
	if modelName == "" {
		return false
	}
	var model aiv1alpha1.Model
	if err := cli.Get(ctx, types.NamespacedName{Name: modelName}, &model); err != nil {
		return false
	}
	providerName := strings.TrimSpace(model.Spec.ProviderRef.Name)
	if providerName == "" {
		return false
	}
	var provider aiv1alpha1.ModelProvider
	if err := cli.Get(ctx, types.NamespacedName{Name: providerName}, &provider); err != nil {
		return false
	}
	return provider.Spec.Type == aiv1alpha1.ModelProviderAntigravity
}

func writeAttachmentError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, assistantstore.ErrNotFound):
		writeStatus(w, http.StatusNotFound, "NotFound", "attachment not found")
	case errors.Is(err, assistantstore.ErrConflict):
		writeStatus(w, http.StatusConflict, "Conflict", "the attachment belongs to a message already sent")
	case errors.Is(err, policy.ErrQuota), errors.Is(err, policy.ErrIdentityConflict):
		writeStatus(w, http.StatusConflict, "Conflict", err.Error())
	case errors.Is(err, assistantstore.ErrInvalid):
		message := err.Error()
		if strings.Contains(message, "maximum") {
			writeStatus(w, http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", message)
			return
		}
		writeStatus(w, http.StatusBadRequest, "BadRequest", message)
	default:
		writeStatus(w, http.StatusInternalServerError, "InternalError", "the attachment operation failed")
	}
}

func oneQueryValue(r *http.Request, key string) (string, bool) {
	values, ok := r.URL.Query()[key]
	if !ok || len(values) != 1 {
		return "", false
	}
	return strings.TrimSpace(values[0]), true
}

func oneFormValue(r *http.Request, key string) (string, bool) {
	values, ok := r.MultipartForm.Value[key]
	if !ok || len(values) != 1 {
		return "", false
	}
	return strings.TrimSpace(values[0]), true
}

func validSessionID(id string) bool {
	return id != "" && len(id) <= 128 && strings.TrimSpace(id) == id && !strings.ContainsAny(id, "/\\\x00\r\n")
}
