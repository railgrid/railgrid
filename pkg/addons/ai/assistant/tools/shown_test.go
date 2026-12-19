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

package tools

import (
	"context"
	"testing"
)

func TestShown(t *testing.T) {
	png := Image{MediaType: "image/png", Data: []byte("PNG")}
	// Without a collector nothing is taken, and nothing breaks.
	if CanShow(context.Background()) || Show(context.Background(), png) {
		t.Fatal("an image was taken with nowhere to put it")
	}
	ctx, shown := WithShown(context.Background())
	if !CanShow(ctx) {
		t.Fatal("a context with a collector cannot show")
	}
	for name, image := range map[string]Image{
		"empty":     {MediaType: "image/png"},
		"too large": {MediaType: "image/png", Data: make([]byte, MaxShownImageBytes+1)},
		"not read":  {MediaType: "image/svg+xml", Data: []byte("<svg/>")},
		"html":      {MediaType: "text/html", Data: []byte("<b>")},
	} {
		if Show(ctx, image) {
			t.Errorf("%s: taken", name)
		}
	}
	for i := range MaxShownImages + 2 {
		if took := Show(ctx, png); took != (i < MaxShownImages) {
			t.Errorf("image %d: taken=%v", i+1, took)
		}
	}
	if got := shown.Take(); len(got) != MaxShownImages {
		t.Fatalf("%d images, want %d", len(got), MaxShownImages)
	}
	if got := shown.Take(); len(got) != 0 {
		t.Fatalf("taken twice: %d", len(got))
	}
	var none *Shown
	if none.Take() != nil {
		t.Fatal("a nil collector holds images")
	}
}
