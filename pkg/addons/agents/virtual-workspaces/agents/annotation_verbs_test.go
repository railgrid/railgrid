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
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"strings"
	"testing"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	policy "github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	"github.com/railgrid/railgrid/pkg/addons/apps/preview"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/objectstore"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

type stubReviews struct {
	allow bool
	err   error
	got   authorizationv1.ResourceAttributes
}

func (r *stubReviews) TokenReview(context.Context, string, *authenticationv1.TokenReview) error {
	return nil
}

func (r *stubReviews) SubjectAccessReview(_ context.Context, _ string, rev *authorizationv1.SubjectAccessReview) error {
	if rev.Spec.ResourceAttributes != nil {
		r.got = *rev.Spec.ResourceAttributes
	}
	if r.err != nil {
		return r.err
	}
	rev.Status.Allowed = r.allow
	return nil
}

func testPNGBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 16, 16))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestAnnotationCaptureVerb(t *testing.T) {
	pngData := testPNGBytes(t)
	builder := &agentsv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "builder", UID: "uid-builder"},
	}

	makeBody := func(v any) *bytes.Buffer {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return bytes.NewBuffer(raw)
	}
	validReq := map[string]any{
		"projectName":  "demo-app",
		"annotationID": "ann-AbC1",
		"pagePath":     "/todos",
		"viewport":     map[string]int{"width": 1280, "height": 800},
		"target": map[string]any{
			"tag":             "button",
			"locator":         "#add",
			"locatorStrategy": "css",
			"rect":            map[string]float64{"x": 10, "y": 20, "width": 80, "height": 32},
		},
	}

	t.Run("captures and stores draft attachment", func(t *testing.T) {
		f := newFixture(builder)
		rev := &stubReviews{allow: true}
		var capturedProject string
		var capturedRegion preview.Region
		f.server = New(Options{
			Clusters:    fakes.Manager{C: f.client},
			Reviewer:    virtualworkspace.NewReviewer(rev),
			Attachments: &policy.Service{Turns: f.turns, Blobs: objectstore.NewMemory()},
			AnnotationCapture: func(_ context.Context, _, projectName string, region preview.Region) ([]byte, error) {
				capturedProject = projectName
				capturedRegion = region
				return pngData, nil
			},
		})
		w := f.as(t, "alice", http.MethodPost, "agents", "builder", "annotation-capture", "", "", makeBody(validReq), "application/json")
		if w.Code != http.StatusCreated {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		var receipt policy.Receipt
		if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil {
			t.Fatal(err)
		}
		if receipt.ID == "" || receipt.Filename != "annotation-ann-abc1.png" || receipt.ContentType != "image/png" {
			t.Errorf("unexpected receipt: %+v", receipt)
		}
		if rev.got.Group != "apps.ai.railgrid.ai" || rev.got.Resource != "projects" || rev.got.Subresource != "preview" || rev.got.Name != "demo-app" || rev.got.Verb != "get" {
			t.Errorf("unexpected SAR check: %+v", rev.got)
		}
		if capturedProject != "demo-app" || capturedRegion.Path != "/todos" || capturedRegion.Locator != "#add" {
			t.Errorf("unexpected capture args: project=%q region=%+v", capturedProject, capturedRegion)
		}

		// Structural names/paths containing "sk-" are accepted.
		taskReq := map[string]any{
			"projectName": "task-board",
			"pagePath":    "/task-board",
			"viewport":    map[string]int{"width": 1280, "height": 800},
			"target": map[string]any{
				"tag":             "div",
				"locator":         "#task-list",
				"locatorStrategy": "css",
			},
		}
		w = f.as(t, "alice", http.MethodPost, "agents", "builder", "annotation-capture", "", "", makeBody(taskReq), "application/json")
		if w.Code != http.StatusCreated {
			t.Fatalf("task-board status %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("fails closed when reviewer is nil", func(t *testing.T) {
		f := newFixture(builder)
		var called bool
		f.server = New(Options{
			Clusters:    fakes.Manager{C: f.client},
			Attachments: &policy.Service{Turns: f.turns, Blobs: objectstore.NewMemory()},
			AnnotationCapture: func(context.Context, string, string, preview.Region) ([]byte, error) {
				called = true
				return pngData, nil
			},
		})
		w := f.as(t, "alice", http.MethodPost, "agents", "builder", "annotation-capture", "", "", makeBody(validReq), "application/json")
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		if called {
			t.Error("capture must not run when reviewer is nil")
		}
	})

	t.Run("denies unauthorized project", func(t *testing.T) {
		f := newFixture(builder)
		var called bool
		f.server = New(Options{
			Clusters:    fakes.Manager{C: f.client},
			Reviewer:    virtualworkspace.NewReviewer(&stubReviews{allow: false}),
			Attachments: &policy.Service{Turns: f.turns, Blobs: objectstore.NewMemory()},
			AnnotationCapture: func(context.Context, string, string, preview.Region) ([]byte, error) {
				called = true
				return pngData, nil
			},
		})
		w := f.as(t, "bob", http.MethodPost, "agents", "builder", "annotation-capture", "", "", makeBody(validReq), "application/json")
		if w.Code != http.StatusForbidden {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		if called {
			t.Error("capture must not run when project get is forbidden")
		}
	})

	t.Run("rejects invalid path and unconfigured backend", func(t *testing.T) {
		f := newFixture(builder)
		f.server = New(Options{
			Clusters:    fakes.Manager{C: f.client},
			Reviewer:    virtualworkspace.NewReviewer(&stubReviews{allow: true}),
			Attachments: &policy.Service{Turns: f.turns, Blobs: objectstore.NewMemory()},
			AnnotationCapture: func(context.Context, string, string, preview.Region) ([]byte, error) {
				return nil, errors.New("browser down")
			},
		})
		bad := map[string]any{
			"projectName": "demo-app",
			"pagePath":    "//evil.example/",
			"viewport":    map[string]int{"width": 100, "height": 100},
			"target":      map[string]any{"tag": "div"},
		}
		if w := f.as(t, "alice", http.MethodPost, "agents", "builder", "annotation-capture", "", "", makeBody(bad), "application/json"); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid path status %d: %s", w.Code, w.Body.String())
		}
		if w := f.as(t, "alice", http.MethodPost, "agents", "builder", "annotation-capture", "", "", makeBody(validReq), "application/json"); w.Code != http.StatusBadGateway {
			t.Fatalf("browser failure status %d: %s", w.Code, w.Body.String())
		}

		f.server = New(Options{
			Clusters:    fakes.Manager{C: f.client},
			Attachments: &policy.Service{Turns: f.turns, Blobs: objectstore.NewMemory()},
		})
		if w := f.as(t, "alice", http.MethodPost, "agents", "builder", "annotation-capture", "", "", makeBody(validReq), "application/json"); w.Code != http.StatusNotImplemented {
			t.Fatalf("unconfigured status %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("rejects oversized body, trailing JSON, and maps not found", func(t *testing.T) {
		f := newFixture(builder)
		f.server = New(Options{
			Clusters:    fakes.Manager{C: f.client},
			Reviewer:    virtualworkspace.NewReviewer(&stubReviews{allow: true}),
			Attachments: &policy.Service{Turns: f.turns, Blobs: objectstore.NewMemory()},
			AnnotationCapture: func(context.Context, string, string, preview.Region) ([]byte, error) {
				return nil, apierrors.NewNotFound(schema.GroupResource{Group: "apps.ai.railgrid.ai", Resource: "projects"}, "demo-app")
			},
		})
		oversized := bytes.NewBufferString(`{"projectName":"` + strings.Repeat("a", annotationCaptureMaxBody) + `"}`)
		if w := f.as(t, "alice", http.MethodPost, "agents", "builder", "annotation-capture", "", "", oversized, "application/json"); w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversized body status %d: %s", w.Code, w.Body.String())
		}
		trailing := bytes.NewBuffer(append(makeBody(validReq).Bytes(), []byte(` {"extra":true}`)...))
		if w := f.as(t, "alice", http.MethodPost, "agents", "builder", "annotation-capture", "", "", trailing, "application/json"); w.Code != http.StatusBadRequest {
			t.Fatalf("trailing JSON status %d: %s", w.Code, w.Body.String())
		}
		if w := f.as(t, "alice", http.MethodPost, "agents", "builder", "annotation-capture", "", "", makeBody(validReq), "application/json"); w.Code != http.StatusNotFound {
			t.Fatalf("not found status %d: %s", w.Code, w.Body.String())
		}
	})
}
