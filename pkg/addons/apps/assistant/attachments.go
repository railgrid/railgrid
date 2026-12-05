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

package assistant

// The files a person attaches to a conversation with a project's
// assistant, App Studio's attachments verb:
//
//	GET    projects/{name}/attachments       the caller's uploads to the project
//	POST   projects/{name}/attachments       upload one (multipart: file, clientAttachmentID?, draft?=true)
//	GET    projects/{name}/attachments/{id}  its bytes
//	DELETE projects/{name}/attachments/{id}  a draft no message took
//
// A message carries one by its id (turn's "attachments"). The receipts and
// bytes are the shared assistant's (pkg/addons/ai/assistant/attachments):
// kept in the assistant store and the blob store, a draft for a day, then
// with the session that took it. A preview screenshot a turn takes is one
// too, bound to that turn, which is what an action row's capture names.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// AttachmentsVerb is the attachments verb on projects.
const AttachmentsVerb = "attachments"

// attachmentMultipartOverhead is what a multipart body carries besides the
// file.
const attachmentMultipartOverhead = 256 << 10

// attachmentReceipt is an upload as App Studio answered it: the shared
// receipt, with the kind a model sees it as and whether it is still a
// draft.
type attachmentReceipt struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
	// Kind is "image" or "text" (shown to the model) or "file" (opaque
	// bytes the model is told of and can import into the working copy).
	Kind      string     `json:"kind"`
	SizeBytes int64      `json:"sizeBytes"`
	SHA256    string     `json:"sha256"`
	CreatedAt time.Time  `json:"createdAt"`
	Draft     bool       `json:"draft,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
}

func receiptOf(a assistant.Attachment) attachmentReceipt {
	out := attachmentReceipt{
		ID: a.ID, Filename: a.Filename, ContentType: a.MediaType, Kind: attachments.KindFor(a.MediaType, a.Size),
		SizeBytes: a.Size, SHA256: a.SHA256, CreatedAt: a.CreatedAt.UTC(), Draft: a.SessionID == "",
	}
	if out.Draft && !a.ExpiresAt.IsZero() {
		expires := a.ExpiresAt.UTC()
		out.ExpiresAt = &expires
	}
	return out
}

// attachmentsRoute is the attachments verb.
func (a *Assistant) attachmentsRoute() verbs.Route {
	return verbs.Route{
		http.MethodGet:    a.getAttachments,
		http.MethodPost:   a.uploadAttachment,
		http.MethodDelete: a.deleteAttachment,
	}
}

// attachmentCall resolves an attachments call: the service, the Project's
// scope and the caller, or the verb answered.
func (a *Assistant) attachmentCall(w http.ResponseWriter, r *http.Request, call verbs.Call) (*attachments.Service, assistant.Scope, *appsv1alpha1.Project, bool) {
	if a.opts.Attachments == nil {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusNotImplemented, "NotImplemented", "attachment storage is not configured"))
		return nil, assistant.Scope{}, nil, false
	}
	if call.Caller == nil || call.Caller.GetName() == "" {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusUnauthorized, "Unauthorized", "an authenticated caller is required for attachments"))
		return nil, assistant.Scope{}, nil, false
	}
	if strings.Contains(call.Tail, "/") {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusNotFound, "NotFound", "attachment not found"))
		return nil, assistant.Scope{}, nil, false
	}
	if call.Tail != "" {
		if err := attachments.ValidateID(call.Tail); err != nil {
			verbs.WriteError(w, r, call, verbs.BadRequest("the attachment id is invalid"))
			return nil, assistant.Scope{}, nil, false
		}
	}
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return nil, assistant.Scope{}, nil, false
	}
	return a.opts.Attachments, scopeOf(call.Cluster, p), p, true
}

// getAttachments lists the caller's uploads to the project, or answers the
// bytes of one.
func (a *Assistant) getAttachments(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	svc, scope, _, ok := a.attachmentCall(w, r, call)
	if !ok {
		return
	}
	caller := call.Caller.GetName()
	if call.Tail == "" {
		list, err := svc.Turns.ListAttachments(r.Context(), scope, assistantstore.AttachmentFilter{CreatedBy: caller})
		if err != nil {
			verbs.WriteError(w, r, call, attachmentError(err))
			return
		}
		items := make([]attachmentReceipt, 0, len(list))
		for _, att := range list {
			items = append(items, receiptOf(att))
		}
		verbs.WriteResult(w, r, call, map[string]any{"items": items})
		return
	}
	att, data, err := svc.Open(r.Context(), scope, caller, call.Tail)
	if err != nil {
		verbs.WriteError(w, r, call, attachmentError(err))
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", att.MediaType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("ETag", `"`+att.SHA256+`"`)
	if value := mime.FormatMediaType("attachment", map[string]string{"filename": att.Filename}); value != "" {
		w.Header().Set("Content-Disposition", value)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// uploadAttachment keeps one file as the caller's draft: 201 with its
// receipt, 200 for a retried clientAttachmentID.
func (a *Assistant) uploadAttachment(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	if call.Tail != "" {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusMethodNotAllowed, "MethodNotAllowed", "an attachment answers GET and DELETE"))
		return
	}
	svc, scope, p, ok := a.attachmentCall(w, r, call)
	if !ok {
		return
	}
	if p.DeletionTimestamp != nil {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusConflict, "Conflict", "project is being deleted"))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, attachments.MaxBytes+attachmentMultipartOverhead)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			verbs.WriteError(w, r, call, verbs.Errorf(http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", "attachment request exceeds the upload limit"))
			return
		}
		verbs.WriteError(w, r, call, verbs.BadRequest("invalid multipart attachment request"))
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	if raw, supplied := r.MultipartForm.Value["draft"]; supplied && (len(raw) != 1 || strings.TrimSpace(raw[0]) != "true") {
		verbs.WriteError(w, r, call, verbs.BadRequest("permanent attachment upload is not supported; attachments are retained only by an admitted assistant turn"))
		return
	}
	id := ""
	if values, supplied := r.MultipartForm.Value["clientAttachmentID"]; supplied {
		if len(values) != 1 {
			verbs.WriteError(w, r, call, verbs.BadRequest("clientAttachmentID must be supplied at most once"))
			return
		}
		id = strings.TrimSpace(values[0])
		if err := attachments.ValidateID(id); err != nil {
			verbs.WriteError(w, r, call, verbs.BadRequest("clientAttachmentID: %v", err))
			return
		}
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		verbs.WriteError(w, r, call, verbs.BadRequest("multipart field file is required"))
		return
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, attachments.MaxBytes+1))
	if err != nil {
		verbs.WriteError(w, r, call, verbs.BadRequest("could not read the attachment"))
		return
	}
	if len(data) > attachments.MaxBytes {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", "attachment exceeds the %d-byte limit", attachments.MaxBytes))
		return
	}
	att, created, err := svc.Upload(r.Context(), scope, call.Caller.GetName(), attachments.Upload{
		ID: id, Filename: header.Filename, ContentType: header.Header.Get("Content-Type"), Data: data,
	})
	if err != nil {
		verbs.WriteError(w, r, call, attachmentError(err))
		return
	}
	// Location is the verb that reads it back, on the path the caller used.
	w.Header().Set("Location", fmt.Sprintf("/clusters/%s/apis/%s/%s/%s/%s/%s/%s",
		url.PathEscape(call.Cluster), appsv1alpha1.GroupName, appsv1alpha1.Version, verbs.ProjectsResource,
		url.PathEscape(call.Name), AttachmentsVerb, url.PathEscape(att.ID)))
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	verbs.WriteResultStatus(w, r, call, status, receiptOf(att))
}

// deleteAttachment deletes one of the caller's drafts: 204.
func (a *Assistant) deleteAttachment(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	if call.Tail == "" {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusMethodNotAllowed, "MethodNotAllowed", "the attachment collection answers GET and POST"))
		return
	}
	svc, scope, _, ok := a.attachmentCall(w, r, call)
	if !ok {
		return
	}
	if err := svc.Delete(r.Context(), scope, call.Caller.GetName(), call.Tail); err != nil {
		verbs.WriteError(w, r, call, attachmentError(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// attachmentError is an attachment failure as the verb answers it.
func attachmentError(err error) error {
	switch {
	case errors.Is(err, assistantstore.ErrNotFound):
		return verbs.Errorf(http.StatusNotFound, "NotFound", "attachment not found")
	case errors.Is(err, assistantstore.ErrConflict):
		return verbs.Errorf(http.StatusConflict, "Conflict", "attachment cannot be deleted: a message already carries it")
	case errors.Is(err, attachments.ErrQuota), errors.Is(err, attachments.ErrIdentityConflict):
		return verbs.Errorf(http.StatusConflict, "Conflict", "%v", err)
	case errors.Is(err, assistantstore.ErrInvalid):
		message := strings.TrimPrefix(err.Error(), assistantstore.ErrInvalid.Error()+": ")
		if strings.Contains(message, "maximum") {
			return verbs.Errorf(http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", "%s", message)
		}
		return verbs.BadRequest("%s", message)
	}
	return verbs.Errorf(http.StatusInternalServerError, "InternalError", "the attachment operation failed")
}

// turnAttachments is what a turn's parts do with attachments: store a
// preview screenshot bound to the turn, and read the caller's uploads for
// import_attachment.
type turnAttachments struct {
	svc     *attachments.Service
	scope   assistant.Scope
	actor   string
	session string
	turn    string
}

// saveScreenshot keeps a preview capture as an attachment of the turn's
// actor, bound to the turn, so the action row's capture resolves through the
// attachments verb and stays with the session.
func (t turnAttachments) saveScreenshot(ctx context.Context, mediaType string, data []byte) (string, error) {
	ext := ".png"
	switch mediaType {
	case "image/jpeg":
		ext = ".jpg"
	case "image/webp":
		ext = ".webp"
	}
	att, _, err := t.svc.Upload(ctx, t.scope, t.actor, attachments.Upload{
		Filename: "preview-" + time.Now().UTC().Format("20060102-150405") + ext, ContentType: mediaType, Data: data,
	})
	if err != nil {
		return "", err
	}
	if _, err := t.svc.Turns.BindAttachment(ctx, t.scope, att.ID, t.session, t.turn); err != nil {
		_ = t.svc.Delete(context.WithoutCancel(ctx), t.scope, t.actor, att.ID)
		return "", err
	}
	return att.ID, nil
}

// open is one of the actor's uploads to the project, with its bytes.
func (t turnAttachments) open(ctx context.Context, id string) (assistant.Attachment, []byte, error) {
	return t.svc.Open(ctx, t.scope, t.actor, id)
}
