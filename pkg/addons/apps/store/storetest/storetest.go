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

// Package storetest is the conformance suite every apps store passes. It is
// the specification of the store.Store contract: where the interface comment
// and this suite disagree, the suite wins.
package storetest

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/apps/store"
)

// Factory returns a store for one test. The suite closes it.
type Factory func(t *testing.T) store.Store

// Run runs the whole suite, its tests in parallel.
func Run(t *testing.T, newStore Factory) {
	tests := []struct {
		name string
		fn   func(t *testing.T, s store.Store)
	}{
		{"ThumbnailLifecycle", testThumbnailLifecycle},
		{"ThumbnailKeepsTheLaterRevision", testThumbnailKeepsTheLaterRevision},
		{"ThumbnailConcurrentWriters", testThumbnailConcurrentWriters},
		{"ScopeIsolation", testScopeIsolation},
		{"Validation", testValidation},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newStore(t)
			t.Cleanup(func() { _ = s.Close() })
			tc.fn(t, s)
		})
	}
}

var scope = store.Scope{Cluster: "c1", ProjectName: "demo", ProjectUID: "uid-1"}

func thumbnail(revision uint64, data string) store.ProjectThumbnail {
	return store.ProjectThumbnail{
		PreviewRevision: revision, Variant: "desktop", ContentType: store.ContentTypePNG,
		SHA256: "digest-" + data, Data: []byte(data),
		CapturedAt: time.Date(2026, 12, 1, 10, 0, int(revision%60), 0, time.UTC),
	}
}

func testThumbnailLifecycle(t *testing.T, s store.Store) {
	ctx := context.Background()
	if _, err := s.GetProjectThumbnail(ctx, scope); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("empty store: %v, want ErrNotFound", err)
	}
	if _, err := s.GetProjectThumbnailMetadata(ctx, scope); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("empty store metadata: %v, want ErrNotFound", err)
	}
	put := thumbnail(3, "image-3")
	if err := s.PutProjectThumbnail(ctx, scope, put); err != nil {
		t.Fatal(err)
	}
	// The store owns its copy: the caller's buffer changing afterwards
	// changes nothing stored.
	put.Data[0] = 'X'
	got, err := s.GetProjectThumbnail(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Data, []byte("image-3")) || got.PreviewRevision != 3 || got.Variant != "desktop" ||
		got.ContentType != store.ContentTypePNG || got.SHA256 != "digest-image-3" || !got.CapturedAt.Equal(thumbnail(3, "").CapturedAt) {
		t.Fatalf("stored thumbnail = %+v", got)
	}
	got.Data[0] = 'Y'
	again, _ := s.GetProjectThumbnail(ctx, scope)
	if !bytes.Equal(again.Data, []byte("image-3")) {
		t.Fatalf("a read handed out the store's own bytes: %q", again.Data)
	}
	meta, err := s.GetProjectThumbnailMetadata(ctx, scope)
	if err != nil || meta != again.Metadata() {
		t.Fatalf("metadata = %+v, %v; want %+v", meta, err, again.Metadata())
	}
	if err := s.DeleteProject(ctx, scope); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetProjectThumbnail(ctx, scope); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("after delete: %v, want ErrNotFound", err)
	}
	if err := s.DeleteProject(ctx, scope); err != nil {
		t.Fatalf("deleting nothing: %v", err)
	}
}

func testThumbnailKeepsTheLaterRevision(t *testing.T, s store.Store) {
	ctx := context.Background()
	if err := s.PutProjectThumbnail(ctx, scope, thumbnail(5, "five")); err != nil {
		t.Fatal(err)
	}
	if err := s.PutProjectThumbnail(ctx, scope, thumbnail(4, "four")); err != nil {
		t.Fatalf("an older capture is ignored, not refused: %v", err)
	}
	if got, _ := s.GetProjectThumbnail(ctx, scope); got.PreviewRevision != 5 || string(got.Data) != "five" {
		t.Fatalf("an older capture replaced a newer one: %+v", got)
	}
	// The same revision captured again replaces it: a re-render.
	if err := s.PutProjectThumbnail(ctx, scope, thumbnail(5, "five-again")); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetProjectThumbnail(ctx, scope); string(got.Data) != "five-again" {
		t.Fatalf("a re-render of the same revision was dropped: %q", got.Data)
	}
	if err := s.PutProjectThumbnail(ctx, scope, thumbnail(6, "six")); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetProjectThumbnail(ctx, scope); got.PreviewRevision != 6 {
		t.Fatalf("a newer capture was dropped: %+v", got)
	}
}

func testThumbnailConcurrentWriters(t *testing.T, s store.Store) {
	ctx := context.Background()
	var wg sync.WaitGroup
	for revision := uint64(1); revision <= 20; revision++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.PutProjectThumbnail(ctx, scope, thumbnail(revision, "r")); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got, err := s.GetProjectThumbnail(ctx, scope); err != nil || got.PreviewRevision != 20 {
		t.Fatalf("after concurrent writers: %+v, %v; want revision 20", got.Metadata(), err)
	}
}

func testScopeIsolation(t *testing.T, s store.Store) {
	ctx := context.Background()
	if err := s.PutProjectThumbnail(ctx, scope, thumbnail(1, "mine")); err != nil {
		t.Fatal(err)
	}
	for _, other := range []store.Scope{
		{Cluster: "c2", ProjectName: scope.ProjectName, ProjectUID: scope.ProjectUID},
		{Cluster: scope.Cluster, ProjectName: "other", ProjectUID: scope.ProjectUID},
		// The same name, recreated: a new incarnation sees nothing of the old.
		{Cluster: scope.Cluster, ProjectName: scope.ProjectName, ProjectUID: "uid-2"},
	} {
		if _, err := s.GetProjectThumbnail(ctx, other); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%+v reads another project's thumbnail: %v", other, err)
		}
		if err := s.DeleteProject(ctx, other); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.GetProjectThumbnail(ctx, scope); err != nil {
		t.Fatalf("deleting other projects deleted this one's: %v", err)
	}
}

func testValidation(t *testing.T, s store.Store) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		scope     store.Scope
		thumbnail store.ProjectThumbnail
	}{
		"no cluster":     {store.Scope{ProjectName: "p", ProjectUID: "u"}, thumbnail(1, "x")},
		"no project":     {store.Scope{Cluster: "c", ProjectUID: "u"}, thumbnail(1, "x")},
		"no incarnation": {store.Scope{Cluster: "c", ProjectName: "p"}, thumbnail(1, "x")},
		"no revision":    {scope, func() store.ProjectThumbnail { th := thumbnail(1, "x"); th.PreviewRevision = 0; return th }()},
		"no image":       {scope, func() store.ProjectThumbnail { th := thumbnail(1, "x"); th.Data = nil; return th }()},
		"no digest":      {scope, func() store.ProjectThumbnail { th := thumbnail(1, "x"); th.SHA256 = ""; return th }()},
		"no capture":     {scope, func() store.ProjectThumbnail { th := thumbnail(1, "x"); th.CapturedAt = time.Time{}; return th }()},
		"a gif":          {scope, func() store.ProjectThumbnail { th := thumbnail(1, "x"); th.ContentType = "image/gif"; return th }()},
		"too large": {scope, func() store.ProjectThumbnail {
			th := thumbnail(1, "x")
			th.Data = make([]byte, store.MaxThumbnailBytes+1)
			return th
		}()},
	} {
		if err := s.PutProjectThumbnail(ctx, tc.scope, tc.thumbnail); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	if _, err := s.GetProjectThumbnail(ctx, store.Scope{}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("an empty scope reads: %v", err)
	}
	if err := s.DeleteProject(ctx, store.Scope{Cluster: "c"}); !errors.Is(err, store.ErrInvalid) {
		t.Errorf("an incomplete scope deletes: %v", err)
	}
}
