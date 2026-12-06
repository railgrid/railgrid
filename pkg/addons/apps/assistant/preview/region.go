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
// it goes to the assistant with their note. The preview is another origin
// than the console, so the console cannot take the picture; the Studio's
// browser opens the same page at the same viewport, finds the element by the
// locator the bridge recorded, and the screenshot is cut to it.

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
	"strings"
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

// CaptureRegion opens the preview at r and answers a PNG of the element and
// what is around it.
func CaptureRegion(ctx context.Context, o Options, r Region) ([]byte, error) {
	if o.Config == nil || o.Preview == nil {
		return nil, errors.New("capturing the preview needs the workspace config and the preview")
	}
	target, err := o.Preview(ctx)
	if err != nil {
		return nil, err
	}
	if !target.Ready || strings.TrimSpace(target.PreviewURL) == "" {
		message := strings.TrimSpace(target.Message)
		if message == "" {
			message = "development preview is not ready"
		}
		return nil, errors.New(message)
	}
	url, err := targetURL(target.PreviewURL, r.Path)
	if err != nil {
		return nil, err
	}
	config, err := o.Config(ctx)
	if err != nil {
		return nil, err
	}
	unlock, err := lock(ctx, config)
	if err != nil {
		return nil, err
	}
	defer unlock()
	s, err := connect(ctx, config)
	if err != nil {
		return nil, err
	}
	defer s.close()
	if target.Private {
		if err := o.signIn(ctx, s, target.PreviewURL); err != nil {
			return nil, err
		}
	}
	width, height := clampViewport(r.ViewportWidth), clampViewport(r.ViewportHeight)
	// A browser that cannot resize still captures, at its own size.
	_, _ = s.call(ctx, toolResize, map[string]any{"width": width, "height": height})
	nav, err := s.call(ctx, toolNavigate, map[string]any{"url": url})
	if err != nil {
		return nil, err
	}
	if nav.isError {
		return nil, errors.New(navigationSummary(nav.text, "the preview did not load"))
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

func clampViewport(v int) int {
	return min(max(v, regionMinViewport), regionMaxViewport)
}

// locate scrolls the one element the locator finds into view and answers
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
