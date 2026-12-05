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

package thumbnail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
	"github.com/railgrid/railgrid/pkg/addons/apps/store"
	storememory "github.com/railgrid/railgrid/pkg/addons/apps/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const testCluster = "ws1"

type workspaces struct{ ws verbs.Workspace }

func (w workspaces) For(_ context.Context, cluster string) (verbs.Workspace, error) {
	if cluster != testCluster {
		return verbs.Workspace{}, errors.New("not bound")
	}
	return w.ws, nil
}

func project() *appsv1alpha1.Project {
	return &appsv1alpha1.Project{ObjectMeta: metav1.ObjectMeta{Name: "shop", UID: "uid-1"}}
}

func call(ws verbs.Workspace) verbs.Call {
	return verbs.Call{Request: virtualworkspace.Request{Cluster: testCluster, Resource: verbs.ProjectsResource, Name: "shop"}, Workspace: ws}
}

func screenshot(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 200, A: 255})
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func get(t *testing.T, s *Server, ws verbs.Workspace, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/apis/apps.ai.railgrid.ai/v1alpha1/projects/shop/thumbnail?revision=x", nil)
	r.Header = header
	ctx := virtualworkspace.WithRequest(r.Context(), virtualworkspace.Request{
		Cluster: testCluster, Group: appsv1alpha1.GroupName, Version: appsv1alpha1.Version,
		Resource: verbs.ProjectsResource, Name: "shop", Verb: "thumbnail",
	})
	w := httptest.NewRecorder()
	s.Table().Serve(w, r.WithContext(genericapirequest.WithUser(ctx, &user.DefaultInfo{Name: "alice"})), workspaces{ws: ws})
	return w
}

// The verb is the stored picture, with its digest as the ETag; none stored is
// a 404.
func TestThumbnailVerb(t *testing.T) {
	ws := verbs.Workspace{Client: fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithObjects(project()).Build()}
	st := storememory.New()
	s := New(Options{Store: st})

	w := get(t, s, ws, http.Header{})
	var env verbs.Envelope
	if w.Code != http.StatusNotFound || json.Unmarshal(w.Body.Bytes(), &env) != nil || env.Error == nil {
		t.Fatalf("no thumbnail: %d %s", w.Code, w.Body.String())
	}

	data := screenshot(t, 4, 4)
	if err := st.PutProjectThumbnail(t.Context(), scopeOf(testCluster, project()), store.ProjectThumbnail{
		PreviewRevision: 2, Variant: Variant, ContentType: store.ContentTypePNG, SHA256: "abc", Data: data, CapturedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	w = get(t, s, ws, http.Header{})
	if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), data) || w.Header().Get("ETag") != `"abc"` || w.Header().Get("Content-Type") != store.ContentTypePNG {
		t.Fatalf("thumbnail: %d %v", w.Code, w.Header())
	}
	if w = get(t, s, ws, http.Header{"If-None-Match": {`"abc"`}}); w.Code != http.StatusNotModified {
		t.Errorf("If-None-Match: %d", w.Code)
	}
}

// A view whose preview synced a later revision than the stored picture
// reports it refreshing and has it taken, scaled down to the card.
func TestViewSchedulesACapture(t *testing.T) {
	st := storememory.New()
	var captured atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := New(Options{Store: st, Context: ctx, Capture: func(_ context.Context, _ verbs.Call, p *appsv1alpha1.Project, revision uint64) ([]byte, error) {
		captured.Add(1)
		if p.Name != "shop" || revision != 3 {
			t.Errorf("captured %s at %d", p.Name, revision)
		}
		return screenshot(t, 1280, 720), nil
	}})
	c := call(verbs.Workspace{})

	if view := s.View(t.Context(), c, project(), nil); view != nil {
		t.Errorf("no picture and no checkpoint: %+v", view)
	}
	view := s.View(t.Context(), c, project(), &workspace.SourceChange{SourceRevision: 3})
	if view == nil || view.Available || !view.Refreshing {
		t.Fatalf("view %+v, want refreshing", view)
	}
	var stored store.ProjectThumbnail
	for deadline := time.Now().Add(10 * time.Second); ; {
		var err error
		if stored, err = st.GetProjectThumbnail(t.Context(), scopeOf(testCluster, project())); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no thumbnail was stored")
		}
		time.Sleep(10 * time.Millisecond)
	}
	config, err := png.DecodeConfig(bytes.NewReader(stored.Data))
	if err != nil || config.Width != width || config.Height != height || stored.PreviewRevision != 3 || stored.Variant != Variant {
		t.Errorf("stored %dx%d at %d (%s): %v", config.Width, config.Height, stored.PreviewRevision, stored.Variant, err)
	}
	view = s.View(t.Context(), c, project(), &workspace.SourceChange{SourceRevision: 3})
	if view == nil || !view.Available || view.Refreshing || view.PreviewRevision != 3 || view.Revision != stored.SHA256 {
		t.Errorf("view %+v after the capture", view)
	}
	if n := captured.Load(); n != 1 {
		t.Errorf("%d captures, want one", n)
	}
}

// A failed capture is not retried for its revision until the cooldown
// passes, and the view keeps reporting it refreshing; a new revision is.
func TestFailedCaptureCoolsDown(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var captured atomic.Int32
	s := New(Options{Store: storememory.New(), Context: ctx, Capture: func(context.Context, verbs.Call, *appsv1alpha1.Project, uint64) ([]byte, error) {
		captured.Add(1)
		return []byte("not an image"), nil
	}})
	c := call(verbs.Workspace{})
	s.View(t.Context(), c, project(), &workspace.SourceChange{SourceRevision: 1})
	key := keyOf(scopeOf(testCluster, project()))
	for deadline := time.Now().Add(10 * time.Second); ; {
		s.mu.Lock()
		_, failed := s.failures[key]
		s.mu.Unlock()
		if failed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the failure was not recorded")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if view := s.View(t.Context(), c, project(), &workspace.SourceChange{SourceRevision: 1}); view == nil || !view.Refreshing {
		t.Errorf("view %+v while cooling down", view)
	}
	s.mu.Lock()
	pending := s.captures[key]
	s.mu.Unlock()
	if pending != nil || captured.Load() != 1 {
		t.Errorf("retried during the cooldown: pending %+v, %d captures", pending, captured.Load())
	}
	s.View(t.Context(), c, project(), &workspace.SourceChange{SourceRevision: 2})
	for deadline := time.Now().Add(10 * time.Second); captured.Load() < 2; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a new revision was not captured")
		}
	}
}

// A JPEG is taken as it is when it fits, and re-encoded as PNG; something
// that is not an image is refused.
func TestNormalize(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 320, 200))
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, img, nil); err != nil {
		t.Fatal(err)
	}
	out, err := normalize(jpg.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if config, format, err := image.DecodeConfig(bytes.NewReader(out)); err != nil || format != "png" || config.Width != 320 || config.Height != 200 {
		t.Errorf("normalized %s %dx%d: %v", format, config.Width, config.Height, err)
	}
	if _, err := normalize([]byte("GIF89a")); err == nil {
		t.Error("not an image was normalized")
	}
}
