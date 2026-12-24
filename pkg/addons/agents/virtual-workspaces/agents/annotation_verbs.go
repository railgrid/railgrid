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

// Preview annotation screenshot capture:
//
//	POST agents/{name}/annotation-capture
//	  {"projectName","annotationID"?,"sessionID"?,"pagePath","viewport":{"width","height"},"target":{...}}
//	→ attachment receipt of the cropped PNG stored as a caller draft on the Agent.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/klog/v2"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	policy "github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/preview"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/authentication/appauth"
)

const (
	annotationCaptureMaxBody = 64 << 10
	annotationCaptureTimeout = 45 * time.Second
)

type annotationCaptureRequest struct {
	ProjectName  string `json:"projectName"`
	AnnotationID string `json:"annotationID,omitempty"`
	// SessionID is validated for forward-compatible request hygiene even
	// though captures are stored in the Agent caller-draft scope.
	SessionID string                    `json:"sessionID,omitempty"`
	PagePath  string                    `json:"pagePath"`
	Viewport  engine.AnnotationViewport `json:"viewport"`
	Target    engine.AnnotationTarget   `json:"target"`
}

func (s *Server) annotationCapture(w http.ResponseWriter, r *http.Request, c *call) {
	if s.opts.Attachments == nil || s.opts.AnnotationCapture == nil {
		writeStatus(w, http.StatusNotImplemented, "NotImplemented", "annotation capture is not configured")
		return
	}
	if c.caller == "" {
		writeStatus(w, http.StatusUnauthorized, "Unauthorized", "an authenticated caller is required for annotation capture")
		return
	}
	var in annotationCaptureRequest
	r.Body = http.MaxBytesReader(w, r.Body, annotationCaptureMaxBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeStatus(w, http.StatusRequestEntityTooLarge, "RequestEntityTooLarge", "annotation-capture request body is too large")
			return
		}
		writeStatus(w, http.StatusBadRequest, "BadRequest", "invalid annotation-capture request body")
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "invalid annotation-capture request body")
		return
	}
	in.ProjectName = strings.TrimSpace(in.ProjectName)
	if in.ProjectName == "" || len(validation.IsDNS1123Subdomain(in.ProjectName)) > 0 {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "a valid projectName is required")
		return
	}
	if in.SessionID = strings.TrimSpace(in.SessionID); in.SessionID != "" && !validSessionID(in.SessionID) {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "sessionID is invalid")
		return
	}
	pagePath, viewport, target, err := engine.ValidateAnnotationCapture(in.PagePath, in.Viewport, in.Target)
	if err != nil {
		writeStatus(w, http.StatusBadRequest, "BadRequest", "annotation: "+err.Error())
		return
	}
	var agent agentsv1alpha1.Agent
	if !read(r.Context(), w, c, &agent) {
		return
	}
	// Verify the caller may view the target project's preview before capturing it.
	if s.opts.Reviewer == nil {
		writeStatus(w, http.StatusServiceUnavailable, "Unavailable", "project preview authorization is not configured")
		return
	}
	who, ok := virtualworkspace.CallerFrom(r.Context())
	if !ok {
		writeStatus(w, http.StatusUnauthorized, "Unauthorized", "an authenticated caller is required for annotation capture")
		return
	}
	allowed, err := s.opts.Reviewer.Allowed(r.Context(), c.Cluster, who, authorizationv1.ResourceAttributes{
		Verb:        "get",
		Group:       appsv1alpha1.GroupName,
		Version:     appsv1alpha1.Version,
		Resource:    "projects",
		Subresource: "preview",
		Name:        in.ProjectName,
	})
	if err != nil {
		writeStatus(w, http.StatusInternalServerError, "InternalError", "could not verify access to project "+in.ProjectName)
		return
	}
	if !allowed {
		writeStatus(w, http.StatusForbidden, "Forbidden", "you do not have permission to preview project "+in.ProjectName)
		return
	}

	region := preview.Region{
		Path:            pagePath,
		ViewportWidth:   viewport.Width,
		ViewportHeight:  viewport.Height,
		Locator:         target.Locator,
		LocatorStrategy: target.LocatorStrategy,
	}
	if target.Rect != nil {
		region.Rect = preview.Rect{
			X:      target.Rect.X,
			Y:      target.Rect.Y,
			Width:  target.Rect.Width,
			Height: target.Rect.Height,
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), annotationCaptureTimeout)
	defer cancel()
	shot, err := s.opts.AnnotationCapture(ctx, c.Cluster, in.ProjectName, region)
	if err != nil {
		klog.FromContext(ctx).V(2).Info("Annotation picture not taken", "project", in.ProjectName, "agent", agent.Name, "err", err.Error())
		if apierrors.IsNotFound(err) {
			writeStatus(w, http.StatusNotFound, "NotFound", "project "+in.ProjectName+" not found")
			return
		}
		writeStatus(w, http.StatusBadGateway, "BadGateway", "The element's picture could not be taken: "+appauth.RedactURLs(err.Error()))
		return
	}
	scope := assistant.Scope{Cluster: c.Cluster, OwnerKind: engine.OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	saved, _, err := s.opts.Attachments.Upload(r.Context(), scope, c.caller, policy.Upload{
		Filename:    annotationCaptureFilename(in.AnnotationID),
		ContentType: "image/png",
		Data:        shot,
	})
	if err != nil {
		writeAttachmentError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	writeJSON(w, http.StatusCreated, policy.ReceiptOf(saved))
}

// annotationCaptureFilename builds a unique, safe PNG filename so multiple
// annotation captures in the same harness turn never collide.
func annotationCaptureFilename(annotationID string) string {
	cleaned := sanitizeAnnotationSlug(annotationID)
	if cleaned == "" {
		var buf [4]byte
		_, _ = rand.Read(buf[:])
		cleaned = hex.EncodeToString(buf[:])
	}
	return "annotation-" + cleaned + ".png"
}

func sanitizeAnnotationSlug(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r >= 'A' && r <= 'Z':
			b.WriteRune(unicode.ToLower(r))
		}
		if b.Len() >= 32 {
			break
		}
	}
	return strings.Trim(b.String(), "-_")
}
