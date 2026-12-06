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

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"slices"
	"strings"
	"testing"

	"k8s.io/client-go/rest"
)

// An annotated element is captured on the page it was seen on, at the size
// it was seen at, and cut to its rectangle.
func TestCaptureRegion(t *testing.T) {
	browser, config := newFakeBrowser(t)
	o := Options{
		Config:  func(context.Context) (*rest.Config, error) { return config, nil },
		Preview: func(context.Context) (Target, error) { return Target{Ready: true, PreviewURL: previewOrigin}, nil },
	}
	// The fake's screenshot is 32 pixels wide for a 200-pixel viewport.
	shot, err := CaptureRegion(context.Background(), o, Region{
		Path: "/next", ViewportWidth: 120, ViewportHeight: 90,
		Locator: "#add", LocatorStrategy: "css", Rect: Rect{X: 50, Y: 20, Width: 50, Height: 20},
	})
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(shot))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() <= 0 || b.Dx() >= 32 || b.Dy() <= 0 {
		t.Errorf("crop %v", b)
	}
	calls := browser.called()
	if !slices.ContainsFunc(calls, func(c string) bool {
		return strings.HasPrefix(c, "browser_navigate") && strings.Contains(c, previewOrigin+"/next")
	}) {
		t.Errorf("calls %v", calls)
	}
	if !slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "browser_evaluate") && strings.Contains(c, `#add`) }) {
		t.Errorf("the element was not looked up: %v", calls)
	}

	// A preview that is not ready is not captured.
	o.Preview = func(context.Context) (Target, error) { return Target{Message: "starting"}, nil }
	if _, err := CaptureRegion(context.Background(), o, Region{Path: "/"}); err == nil || err.Error() != "starting" {
		t.Errorf("err %v", err)
	}
	// Nor is a path off the preview's origin.
	o.Preview = func(context.Context) (Target, error) { return Target{Ready: true, PreviewURL: previewOrigin}, nil }
	if _, err := CaptureRegion(context.Background(), o, Region{Path: "//evil.example/"}); err == nil {
		t.Error("a path off the origin was captured")
	}
}

func TestCropPNG(t *testing.T) {
	var src bytes.Buffer
	// A 2x screenshot of a 400x300 viewport.
	if err := png.Encode(&src, image.NewRGBA(image.Rect(0, 0, 800, 600))); err != nil {
		t.Fatal(err)
	}
	out, err := cropPNG(src.Bytes(), 400, Rect{X: 100, Y: 100, Width: 50, Height: 10})
	if err != nil {
		t.Fatal(err)
	}
	img, _ := png.Decode(bytes.NewReader(out))
	if b := img.Bounds(); b.Dx() != (50+2*regionPadding)*2 || b.Dy() != (10+2*regionPadding)*2 {
		t.Errorf("crop %v", b)
	}
	if _, err := cropPNG(src.Bytes(), 400, Rect{X: 5000, Y: 5000, Width: 1, Height: 1}); err == nil {
		t.Error("a rectangle off the page was cropped")
	}
}

func TestParseRect(t *testing.T) {
	for in, ok := range map[string]bool{
		"### Result\n\"{\\\"x\\\":1,\\\"y\\\":2,\\\"width\\\":3,\\\"height\\\":4}\"": true,
		`{"x":1,"y":2,"width":3,"height":4}`:                                         true,
		`{"x":1,"y":2,"width":0,"height":4}`:                                         false,
		"### Result\nnull":                                                           false,
	} {
		if _, got := parseRect(in); got != ok {
			t.Errorf("parseRect(%q) = %v", in, got)
		}
	}
}
