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
	"sync"
)

// Image is a picture a model is shown: one a person attached to a message,
// or one a tool's call returned (Show).
type Image struct {
	// MediaType is image/png, image/jpeg, image/gif or image/webp.
	MediaType string
	Data      []byte
}

// What one call may show a model: a few pictures, none of them large. A
// picture is paid for in the model's context each time the turn goes on, so
// more than this is the tool's to narrow, as with a result that is too long.
const (
	MaxShownImages     = 4
	MaxShownImageBytes = 2 << 20
)

// Shown collects the images one call shows the model beside its text. A
// runtime that can pass a picture on gives each call one (WithShown) and
// takes what it holds when the call returns; where a call has none, Show
// does nothing and the call's text is all the model gets.
//
// The images are for the model's eyes during the turn. They are no part of
// the call's result as the transcript keeps it, and a turn that is resumed
// or replayed has the text only.
type Shown struct {
	mu     sync.Mutex
	images []Image
}

type shownKey struct{}

// WithShown gives the call run under ctx a place to put images.
func WithShown(ctx context.Context) (context.Context, *Shown) {
	s := &Shown{}
	return context.WithValue(ctx, shownKey{}, s), s
}

// CanShow reports whether an image shown under ctx reaches a model.
func CanShow(ctx context.Context) bool {
	s, _ := ctx.Value(shownKey{}).(*Shown)
	return s != nil
}

// Show hands the model an image with the result of the call on ctx. It
// reports whether the image was taken: not without a collector, not past
// MaxShownImages, and not an image that is empty, too large or of a type a
// model does not read.
func Show(ctx context.Context, image Image) bool {
	s, _ := ctx.Value(shownKey{}).(*Shown)
	if s == nil || len(image.Data) == 0 || len(image.Data) > MaxShownImageBytes {
		return false
	}
	switch image.MediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.images) >= MaxShownImages {
		return false
	}
	s.images = append(s.images, image)
	return true
}

// Take returns and forgets what the call showed.
func (s *Shown) Take() []Image {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	images := s.images
	s.images = nil
	return images
}
