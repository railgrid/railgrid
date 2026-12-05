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

// Package thumbnail serves a project's thumbnail, the picture of its preview
// a project list shows, and keeps it current.
//
//	projects/{project}  thumbnail
//
// The thumbnail is the add-on's store's (store.ProjectThumbnail), outside the
// Project so screenshot churn never changes what anyone decided. A project's
// view reports it (View) and, when the preview has synced a later revision of
// the working copy than the stored picture shows, schedules a new capture: in
// the background, two at a time, of the revision the preview serves, retried
// after a minute when it fails. The screenshot itself is taken by the
// Capturer: the shared browser, driven through the assistant's preview
// inspection.
package thumbnail

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg" // a screenshot may be a JPEG
	"image/png"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/klog/v2"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/store"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/projectledger"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

const (
	captureTimeout = 40 * time.Second
	retryDelay     = 2 * time.Second
	retryCooldown  = time.Minute
	// inputMaxBytes bounds a screenshot, outputMaxBytes the thumbnail made
	// of it.
	inputMaxBytes  = 4 << 20
	outputMaxBytes = 1 << 20
	width          = 640
	height         = 360
	maxPixels      = 16 << 20
	workerCount    = 2
	queueSize      = 32
	// Variant names the rendering: a picture of another variant is taken
	// again at the same revision.
	Variant = "card-640x360-v1"
)

// Capturer takes a screenshot of p's development preview, which serves the
// working copy at revision, as PNG or JPEG.
type Capturer func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, revision uint64) ([]byte, error)

// Options configures the thumbnails.
type Options struct {
	// Store keeps the pictures. Nil answers the verb 404 and reports no
	// thumbnail.
	Store store.Store
	// Files is the projects' working copies: a picture is only taken of the
	// revision the preview was last synced to.
	Files *workspace.FileStore
	// Capture takes the screenshot. Nil never takes one: the stored pictures
	// are served, and none is refreshed.
	Capture Capturer
	// Serves reports whether the preview serves revision of the working copy
	// (development.Server.PreviewServes). Nil takes the preview checkpoint's
	// word for it.
	Serves func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, revision uint64) error
	// Context bounds the captures: they stop when it ends. Nil is
	// context.Background().
	Context context.Context
}

// View is a project's thumbnail, as its view reports it.
type View struct {
	// Available is a picture there is to fetch.
	Available bool `json:"available"`
	// Refreshing is a newer picture being taken: fetch again later.
	Refreshing bool `json:"refreshing,omitempty"`
	// Revision is the picture's digest, to fetch it by.
	Revision        string `json:"revision,omitempty"`
	PreviewRevision uint64 `json:"previewRevision,omitempty"`
}

// Server serves the thumbnails and takes them.
type Server struct {
	opts Options

	mu       sync.Mutex
	captures map[string]*request
	failures map[string]failure
	queue    chan string
	started  bool
	// workers counts the running workers, for tests.
	workers sync.WaitGroup
}

// request is one picture to take: the project, in its workspace, at the
// revision its preview serves.
type request struct {
	call     verbs.Call
	project  *appsv1alpha1.Project
	revision uint64
}

type failure struct {
	revision   uint64
	retryAfter time.Time
}

// New builds the thumbnails.
func New(opts Options) *Server {
	if opts.Context == nil {
		opts.Context = context.Background()
	}
	return &Server{opts: opts, captures: map[string]*request{}, failures: map[string]failure{}, queue: make(chan string, queueSize)}
}

// Table is the thumbnail verb on projects.
func (s *Server) Table() verbs.Table {
	return verbs.Table{verbs.ProjectsResource: {"thumbnail": verbs.Get(s.thumbnail)}}
}

func scopeOf(cluster string, p *appsv1alpha1.Project) store.Scope {
	return store.Scope{Cluster: cluster, ProjectName: p.Name, ProjectUID: string(p.UID)}
}

func keyOf(scope store.Scope) string {
	return strings.Join([]string{scope.Cluster, scope.ProjectName, scope.ProjectUID}, "/")
}

// covers reports a picture that is of revision, or of a later one.
func covers(t store.ProjectThumbnailMetadata, revision uint64) bool {
	return t.PreviewRevision > revision || (t.PreviewRevision == revision && t.Variant == Variant)
}

// View is p's thumbnail. The stored picture is reported while a picture of
// checkpoint, the revision the preview last synced, is taken.
func (s *Server) View(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, checkpoint *workspace.SourceChange) *View {
	if s == nil || s.opts.Store == nil || p == nil {
		return nil
	}
	var view *View
	stored, err := s.opts.Store.GetProjectThumbnailMetadata(ctx, scopeOf(call.Cluster, p))
	switch {
	case err == nil:
		view = &View{Available: true, Revision: stored.SHA256, PreviewRevision: stored.PreviewRevision}
	case !errors.Is(err, store.ErrNotFound):
		klog.FromContext(ctx).V(1).Info("Reading a project thumbnail failed", "project", p.Name, "err", err.Error())
		return nil
	}
	if checkpoint == nil || checkpoint.SourceRevision == 0 || covers(stored, checkpoint.SourceRevision) || s.opts.Capture == nil {
		return view
	}
	if view == nil {
		view = &View{}
	}
	view.Refreshing = s.schedule(call, p, checkpoint.SourceRevision)
	return view
}

// schedule asks for a picture of p at revision. True is a picture being
// taken, or one cooling down after a failure, or a full queue the next view
// asks again; the view reports it refreshing.
func (s *Server) schedule(call verbs.Call, p *appsv1alpha1.Project, revision uint64) bool {
	key := keyOf(scopeOf(call.Cluster, p))
	req := &request{call: call, project: p.DeepCopy(), revision: revision}
	s.mu.Lock()
	defer s.mu.Unlock()
	if f, failed := s.failures[key]; failed {
		if f.revision > revision || (f.revision == revision && f.retryAfter.After(time.Now())) {
			return true
		}
		// A new revision is a new attempt; an older failure does not hold
		// it back.
		delete(s.failures, key)
	}
	pending := s.captures[key]
	if pending != nil && pending.revision > revision {
		return true
	}
	s.captures[key] = req
	if pending != nil {
		return true
	}
	select {
	case s.queue <- key:
	default:
		delete(s.captures, key)
		return true
	}
	if !s.started {
		s.started = true
		for range workerCount {
			s.workers.Add(1)
			go s.worker()
		}
	}
	return true
}

func (s *Server) worker() {
	defer s.workers.Done()
	ctx := s.opts.Context
	for {
		select {
		case <-ctx.Done():
			return
		case key := <-s.queue:
			s.run(ctx, key)
		}
	}
}

// run takes the picture key asks for, and again for as long as a later
// revision is asked for while it does.
func (s *Server) run(ctx context.Context, key string) {
	for {
		s.mu.Lock()
		req := s.captures[key]
		s.mu.Unlock()
		if req == nil {
			return
		}
		err := s.capture(ctx, key, req)
		if err != nil && !errors.Is(err, context.Canceled) {
			klog.FromContext(ctx).Info("Capturing a project thumbnail failed", "cluster", req.call.Cluster, "project", req.project.Name, "revision", req.revision, "err", err.Error())
		}
		s.mu.Lock()
		current := s.captures[key]
		if current != nil && current.revision == req.revision {
			delete(s.captures, key)
			if err == nil {
				delete(s.failures, key)
			} else if !errors.Is(err, context.Canceled) {
				s.failures[key] = failure{revision: req.revision, retryAfter: time.Now().Add(retryCooldown)}
			}
			current = nil
		}
		s.mu.Unlock()
		if current == nil {
			return
		}
	}
}

func (s *Server) capture(parent context.Context, key string, req *request) error {
	ctx, cancel := context.WithTimeout(parent, captureTimeout)
	defer cancel()
	scope := scopeOf(req.call.Cluster, req.project)
	// Another view may have stored this revision since this one was asked
	// for.
	stored, err := s.opts.Store.GetProjectThumbnailMetadata(ctx, scope)
	if err == nil && covers(stored, req.revision) {
		return nil
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("recheck the project thumbnail: %w", err)
	}
	// The view that asked is over: the working copy's ledger is carried
	// again.
	ctx = workspace.ContextWithLedger(ctx, projectledger.FromControllerClient(req.call.Workspace.Client))
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(retryDelay):
			}
		}
		if last = s.current(ctx, req); last != nil {
			continue
		}
		shot, err := s.opts.Capture(ctx, req.call, req.project, req.revision)
		if err != nil {
			last = err
			continue
		}
		// The preview may have moved on while the picture was taken.
		if last = s.current(ctx, req); last != nil {
			continue
		}
		if len(shot) == 0 || len(shot) > inputMaxBytes {
			return fmt.Errorf("preview screenshot size %d is outside the supported range", len(shot))
		}
		data, err := normalize(shot)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		s.mu.Lock()
		current := s.captures[key]
		s.mu.Unlock()
		if current == nil || current.revision != req.revision {
			return nil
		}
		return s.opts.Store.PutProjectThumbnail(ctx, scope, store.ProjectThumbnail{
			PreviewRevision: req.revision, Variant: Variant, ContentType: store.ContentTypePNG,
			SHA256: hex.EncodeToString(sum[:]), Data: data, CapturedAt: time.Now().UTC(),
		})
	}
	return last
}

// current reports whether the preview still serves the revision asked for.
func (s *Server) current(ctx context.Context, req *request) error {
	if s.opts.Files != nil {
		checkpoint, err := s.opts.Files.LastPreviewCheckpoint(ctx, workspace.Scope{Cluster: req.call.Cluster, ProjectName: req.project.Name, ProjectUID: string(req.project.UID)})
		if err != nil {
			return fmt.Errorf("read the preview checkpoint: %w", err)
		}
		if checkpoint == nil || checkpoint.SourceRevision != req.revision {
			return fmt.Errorf("the preview checkpoint moved from revision %d", req.revision)
		}
	}
	if s.opts.Serves != nil {
		return s.opts.Serves(ctx, req.call, req.project, req.revision)
	}
	return nil
}

// thumbnail is GET projects/{project}/thumbnail: the picture itself, not an
// envelope. A ?revision= is the caller's cache key and changes nothing.
func (s *Server) thumbnail(w http.ResponseWriter, r *http.Request, call verbs.Call) {
	p, err := call.Project(r.Context())
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	if s.opts.Store == nil {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusNotFound, "NotFound", "project thumbnail is not available"))
		return
	}
	t, err := s.opts.Store.GetProjectThumbnail(r.Context(), scopeOf(call.Cluster, p))
	if errors.Is(err, store.ErrNotFound) {
		verbs.WriteError(w, r, call, verbs.Errorf(http.StatusNotFound, "NotFound", "project thumbnail is not available"))
		return
	}
	if err != nil {
		verbs.WriteError(w, r, call, err)
		return
	}
	etag := `"` + t.SHA256 + `"`
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", t.ContentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(t.Data)))
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("ETag", etag)
	w.Header().Set("Last-Modified", t.CapturedAt.UTC().Format(http.TimeFormat))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(t.Data)
}

// normalize scales a screenshot down to fit width x height and encodes it as
// PNG.
func normalize(data []byte) ([]byte, error) {
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode preview screenshot config: %w", err)
	}
	if format != "png" && format != "jpeg" {
		return nil, fmt.Errorf("unsupported preview screenshot format %q", format)
	}
	if config.Width <= 0 || config.Height <= 0 || int64(config.Width)*int64(config.Height) > maxPixels {
		return nil, fmt.Errorf("preview screenshot dimensions %dx%d are outside the supported range", config.Width, config.Height)
	}
	source, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode preview screenshot: %w", err)
	}
	scale := math.Min(1, math.Min(float64(width)/float64(config.Width), float64(height)/float64(config.Height)))
	w := max(1, int(math.Round(float64(config.Width)*scale)))
	h := max(1, int(math.Round(float64(config.Height)*scale)))
	var out bytes.Buffer
	if err := png.Encode(&out, resize(source, w, h)); err != nil {
		return nil, fmt.Errorf("encode project thumbnail png: %w", err)
	}
	if out.Len() == 0 || out.Len() > outputMaxBytes {
		return nil, fmt.Errorf("normalized project thumbnail size %d is outside the supported range", out.Len())
	}
	return out.Bytes(), nil
}

// resize scales source to w x h, bilinearly.
func resize(source image.Image, w, h int) *image.RGBA {
	bounds := source.Bounds()
	destination := image.NewRGBA(image.Rect(0, 0, w, h))
	if bounds.Dx() == w && bounds.Dy() == h && bounds.Min.X == 0 && bounds.Min.Y == 0 {
		for y := range h {
			for x := range w {
				destination.Set(x, y, source.At(x, y))
			}
		}
		return destination
	}
	for y := range h {
		sy := (float64(y)+0.5)*float64(bounds.Dy())/float64(h) + float64(bounds.Min.Y) - 0.5
		sy = math.Max(float64(bounds.Min.Y), math.Min(float64(bounds.Max.Y-1), sy))
		y0 := int(math.Floor(sy))
		y1 := min(bounds.Max.Y-1, y0+1)
		fy := sy - float64(y0)
		for x := range w {
			sx := (float64(x)+0.5)*float64(bounds.Dx())/float64(w) + float64(bounds.Min.X) - 0.5
			sx = math.Max(float64(bounds.Min.X), math.Min(float64(bounds.Max.X-1), sx))
			x0 := int(math.Floor(sx))
			x1 := min(bounds.Max.X-1, x0+1)
			fx := sx - float64(x0)
			destination.SetRGBA(x, y, bilinear(source, x0, y0, x1, y1, fx, fy))
		}
	}
	return destination
}

func bilinear(source image.Image, x0, y0, x1, y1 int, fx, fy float64) color.RGBA {
	r00, g00, b00, a00 := source.At(x0, y0).RGBA()
	r10, g10, b10, a10 := source.At(x1, y0).RGBA()
	r01, g01, b01, a01 := source.At(x0, y1).RGBA()
	r11, g11, b11, a11 := source.At(x1, y1).RGBA()
	interpolate := func(v00, v10, v01, v11 uint32) uint8 {
		top := float64(v00)*(1-fx) + float64(v10)*fx
		bottom := float64(v01)*(1-fx) + float64(v11)*fx
		return uint8(math.Round((top*(1-fy) + bottom*fy) / 257))
	}
	return color.RGBA{
		R: interpolate(r00, r10, r01, r11), G: interpolate(g00, g10, g01, g11),
		B: interpolate(b00, b10, b01, b11), A: interpolate(a00, a10, a01, a11),
	}
}
