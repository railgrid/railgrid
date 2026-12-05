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

// Package memory is the apps store in process memory: for tests, and for a
// single replica that keeps nothing across restarts.
package memory

import (
	"context"
	"sync"

	"github.com/railgrid/railgrid/pkg/addons/apps/store"
)

// Store is the in-memory store.
type Store struct {
	mu         sync.RWMutex
	thumbnails map[store.Scope]store.ProjectThumbnail
}

var _ store.Store = &Store{}

// New is an empty store.
func New() *Store {
	return &Store{thumbnails: map[store.Scope]store.ProjectThumbnail{}}
}

// GetProjectThumbnailMetadata implements store.Store.
func (s *Store) GetProjectThumbnailMetadata(ctx context.Context, scope store.Scope) (store.ProjectThumbnailMetadata, error) {
	thumbnail, err := s.GetProjectThumbnail(ctx, scope)
	if err != nil {
		return store.ProjectThumbnailMetadata{}, err
	}
	return thumbnail.Metadata(), nil
}

// GetProjectThumbnail implements store.Store.
func (s *Store) GetProjectThumbnail(_ context.Context, scope store.Scope) (store.ProjectThumbnail, error) {
	if err := scope.Validate(); err != nil {
		return store.ProjectThumbnail{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	thumbnail, ok := s.thumbnails[scope]
	if !ok {
		return store.ProjectThumbnail{}, store.ErrNotFound
	}
	thumbnail.Data = append([]byte(nil), thumbnail.Data...)
	return thumbnail, nil
}

// PutProjectThumbnail implements store.Store.
func (s *Store) PutProjectThumbnail(_ context.Context, scope store.Scope, thumbnail store.ProjectThumbnail) error {
	if err := store.ValidateThumbnail(scope, thumbnail); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if current, ok := s.thumbnails[scope]; ok && current.PreviewRevision > thumbnail.PreviewRevision {
		return nil
	}
	thumbnail.Data = append([]byte(nil), thumbnail.Data...)
	thumbnail.CapturedAt = thumbnail.CapturedAt.UTC()
	s.thumbnails[scope] = thumbnail
	return nil
}

// DeleteProject implements store.Store.
func (s *Store) DeleteProject(_ context.Context, scope store.Scope) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.thumbnails, scope)
	return nil
}

// Close implements store.Store.
func (s *Store) Close() error { return nil }
