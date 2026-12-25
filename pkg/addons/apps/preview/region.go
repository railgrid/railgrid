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

package preview

// The picture of an annotated element: a person pointed at an element of the
// running preview (the preview bridge in their browser), and the crop around
// it goes to the agent with their note. The preview runs on another origin
// than the console, so the console cannot take the picture; the Studio's
// browser opens the same page at the same viewport, finds the element by the
// locator the bridge recorded, and crops the screenshot to it.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"math"
	"net/url"
	"slices"
	"strings"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/backend"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
	"github.com/railgrid/railgrid/pkg/virtual-workspaces/authentication/appauth"
)

const (
	// regionPadding is the context kept around the element, in CSS pixels.
	regionPadding = 24
	// regionMinViewport and regionMaxViewport bound the viewport the page
	// is opened at.
	regionMinViewport = 200
	regionMaxViewport = 4096

	toolResize   = "browser_resize"
	toolEvaluate = "browser_evaluate"
)

// Rect is a rectangle in CSS pixels of the viewport.
type Rect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// Region is what to capture: the page, the viewport it was seen at, and the
// element, by the locator the bridge recorded and where it was.
type Region struct {
	// Path is the project-relative page path.
	Path string
	// ViewportWidth and ViewportHeight are the person's preview size.
	ViewportWidth, ViewportHeight int
	// Locator and LocatorStrategy find the element again ("css" or
	// "testID"); without them, or when they do not find exactly one, Rect
	// is used as it was seen.
	Locator, LocatorStrategy string
	Rect                     Rect
}

// RegionOptions configures CaptureRegion.
type RegionOptions struct {
	// Browser is where the browser that takes the picture is.
	Browser backend.Backend
	Preview func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) (Target, error)
	Handoff func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, previewURL string) (string, error)
}

// NewRegionOptions builds RegionOptions backed by sandbox, for the given
// browser.
func NewRegionOptions(sandbox PreviewResolver, browser backend.Backend) RegionOptions {
	return RegionOptions{
		Browser: browser,
		Preview: func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project) (Target, error) {
			return PreviewTarget(ctx, sandbox, call, p)
		},
		Handoff: func(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, _ string) (string, error) {
			return PreviewHandoff(ctx, sandbox, call, p)
		},
	}
}

// CaptureRegion opens p's development preview at r in the Studio's browser
// and returns a cropped PNG of the annotated element and what is around it.
func CaptureRegion(ctx context.Context, call verbs.Call, p *appsv1alpha1.Project, o RegionOptions, r Region) ([]byte, error) {
	if o.Preview == nil {
		return nil, errors.New("capturing the preview needs the preview resolver")
	}
	target, err := o.Preview(ctx, call, p)
	if err != nil {
		return nil, err
	}
	if !target.Ready || strings.TrimSpace(target.PreviewURL) == "" {
		msg := strings.TrimSpace(target.Message)
		if msg == "" {
			msg = "development preview is not ready"
		}
		return nil, errors.New(msg)
	}
	targetURL, err := regionTargetURL(target.PreviewURL, r.Path)
	if err != nil {
		return nil, err
	}
	if call.Workspace.Config == nil {
		return nil, errors.New("preview browser: no client config")
	}
	unlock, err := lock(ctx, call.Workspace.Config)
	if err != nil {
		return nil, err
	}
	defer unlock()
	s, err := connect(ctx, o.Browser, call.Workspace.Config)
	if err != nil {
		return nil, err
	}
	defer s.close()
	if target.Private {
		if o.Handoff == nil {
			return nil, errors.New("private preview capture is unavailable: no handoff configured")
		}
		handoff, err := o.Handoff(ctx, call, p, target.PreviewURL)
		if err != nil {
			return nil, fmt.Errorf("prepare private preview browser session: %w", err)
		}
		res, err := s.call(ctx, toolNavigate, map[string]any{"url": handoff})
		if err != nil {
			return nil, err
		}
		if res.isError {
			return nil, fmt.Errorf("preview browser session handoff: %s", navigationSummary(appauth.RedactURLs(res.text), "the hub handoff did not load"))
		}
	}
	width, height := clampViewport(r.ViewportWidth), clampViewport(r.ViewportHeight)
	// A browser that cannot resize still captures, at its own size.
	_, _ = s.call(ctx, toolResize, map[string]any{"width": width, "height": height})
	nav, err := s.call(ctx, toolNavigate, map[string]any{"url": targetURL})
	if err != nil {
		return nil, err
	}
	if nav.isError {
		return nil, errors.New(navigationSummary(appauth.RedactURLs(nav.text), "the preview did not load"))
	}
	rect := r.Rect
	if located, ok := locate(ctx, s, r.Locator, r.LocatorStrategy); ok {
		rect = located
	}
	shot, err := s.call(ctx, toolScreenshot, map[string]any{"type": "png"})
	if err != nil {
		return nil, err
	}
	if shot.isError || len(shot.image) == 0 {
		return nil, errors.New("the preview screenshot was not captured")
	}
	return cropPNG(shot.image, width, rect)
}

func regionTargetURL(baseURL, pagePath string) (string, error) {
	base, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || (!strings.EqualFold(base.Scheme, "http") && !strings.EqualFold(base.Scheme, "https")) || base.Host == "" {
		return "", errors.New("development preview URL is invalid")
	}
	clean := strings.TrimSpace(pagePath)
	if clean == "" {
		clean = "/"
	}
	if !strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "//") || strings.Contains(clean, "://") || strings.ContainsAny(clean, `?#\`) {
		return "", errors.New("preview path must be a same-origin path")
	}
	if slices.Contains(strings.Split(clean, "/"), "..") {
		return "", errors.New("preview path cannot contain parent traversal")
	}
	ref := &url.URL{Path: clean}
	target := base.ResolveReference(ref)
	if !strings.EqualFold(target.Scheme, base.Scheme) || !strings.EqualFold(target.Host, base.Host) {
		return "", errors.New("preview path cannot change the preview origin")
	}
	return target.String(), nil
}

func clampViewport(v int) int {
	return min(max(v, regionMinViewport), regionMaxViewport)
}

// locate scrolls the one element the locator finds into view and returns
// where it is then.
func locate(ctx context.Context, s *session, locator, strategy string) (Rect, bool) {
	locator = strings.TrimSpace(locator)
	switch strings.ToLower(strategy) {
	case "css":
	case "testid":
		if !strings.ContainsAny(locator, "[]") {
			quoted, _ := json.Marshal(locator)
			locator = "[data-testid=" + string(quoted) + "]"
		}
	default:
		return Rect{}, false
	}
	if locator == "" {
		return Rect{}, false
	}
	selector, err := json.Marshal(locator)
	if err != nil {
		return Rect{}, false
	}
	// The selector is a JSON string literal, which is a JavaScript one.
	fn := `() => { try { const m = document.querySelectorAll(` + string(selector) + `); if (m.length !== 1) return null; m[0].scrollIntoView({block: "center", inline: "center"}); const r = m[0].getBoundingClientRect(); return JSON.stringify({x: r.x, y: r.y, width: r.width, height: r.height}); } catch (e) { return null; } }`
	out, err := s.call(ctx, toolEvaluate, map[string]any{"function": fn})
	if err != nil || out.isError {
		return Rect{}, false
	}
	return parseRect(out.text)
}

// parseRect reads the rectangle out of an evaluation's text, which reports
// the returned string in a markdown section, quoted or not.
func parseRect(text string) (Rect, bool) {
	text = strings.ReplaceAll(text, `\"`, `"`)
	start := strings.Index(text, `{"x"`)
	if start < 0 {
		return Rect{}, false
	}
	end := strings.Index(text[start:], "}")
	if end < 0 {
		return Rect{}, false
	}
	var rect Rect
	if err := json.Unmarshal([]byte(text[start:start+end+1]), &rect); err != nil {
		return Rect{}, false
	}
	for _, v := range []float64{rect.X, rect.Y, rect.Width, rect.Height} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return Rect{}, false
		}
	}
	if rect.Width <= 0 || rect.Height <= 0 {
		return Rect{}, false
	}
	return rect, true
}

// cropPNG cuts the screenshot to rect, padded, in the screenshot's pixels:
// a screenshot of a viewport viewportWidth CSS pixels wide may have more
// device pixels.
func cropPNG(data []byte, viewportWidth int, rect Rect) ([]byte, error) {
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("the preview screenshot is not a PNG: %w", err)
	}
	bounds := img.Bounds()
	scale := 1.0
	if viewportWidth > 0 && bounds.Dx() > 0 {
		scale = float64(bounds.Dx()) / float64(viewportWidth)
	}
	for _, v := range []float64{rect.X, rect.Y, rect.Width, rect.Height} {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, errors.New("the element's rectangle is not finite")
		}
	}
	if rect.Width <= 0 || rect.Height <= 0 {
		return nil, errors.New("the element's rectangle is empty")
	}
	crop := image.Rect(
		int(math.Floor((rect.X-regionPadding)*scale)), int(math.Floor((rect.Y-regionPadding)*scale)),
		int(math.Ceil((rect.X+rect.Width+regionPadding)*scale)), int(math.Ceil((rect.Y+rect.Height+regionPadding)*scale)),
	).Add(bounds.Min).Intersect(bounds)
	if crop.Empty() {
		return nil, errors.New("the element is outside the captured page")
	}
	out := image.NewRGBA(image.Rect(0, 0, crop.Dx(), crop.Dy()))
	draw.Draw(out, out.Bounds(), img, crop.Min, draw.Src)
	var buf bytes.Buffer
	if err := png.Encode(&buf, out); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
