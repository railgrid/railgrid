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

package snapshotstore

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/code/utils/objectstore"
)

// P2 #16: FileStore.Stage refreshes mtime instead of reusing near-expiry files.
func TestFileStoreStageRefreshesNearExpiryFile(t *testing.T) {
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("snapshot-payload")
	ref, err := store.Stage(t.Context(), "c1", "s1", data)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(store.scopeDir("c1", "s1"), ref+".json")
	nearExpiry := time.Now().Add(-(TTL - ttlSkew/2))
	if err := os.Chtimes(p, nearExpiry, nearExpiry); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Stage(t.Context(), "c1", "s1", data); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(info.ModTime()) > time.Minute {
		t.Fatalf("expected near-expiry snapshot mtime refreshed, got age %v", time.Since(info.ModTime()))
	}
}

type disappearingDeleteBackend struct {
	objectstore.Backend
	notFoundOnDelete bool
}

func (b *disappearingDeleteBackend) Delete(ctx context.Context, key string) error {
	if b.notFoundOnDelete {
		return objectstore.ErrNotFound
	}
	return b.Backend.Delete(ctx, key)
}

// P2 #16: ObjectStore.Sweep and tenantUsage tolerate concurrent IsNotFound on delete.
func TestObjectStoreToleratesConcurrentDeleteNotFound(t *testing.T) {
	now := time.Now()
	mem := objectstore.NewMemory()
	mem.Now = func() time.Time { return now.Add(-2 * TTL) }
	if err := mem.Put(t.Context(), snapshotKey("c1", "s1", Ref([]byte("old"))), []byte("old")); err != nil {
		t.Fatal(err)
	}
	mem.Now = func() time.Time { return now }
	store, err := NewObjectStore(&disappearingDeleteBackend{Backend: mem, notFoundOnDelete: true})
	if err != nil {
		t.Fatal(err)
	}
	if removed, err := store.Sweep(t.Context(), now); err != nil || removed != 0 {
		t.Fatalf("expected Sweep to tolerate IsNotFound, got removed=%d err=%v", removed, err)
	}
	if _, err := store.Stage(t.Context(), "c1", "s1", []byte("new")); err != nil {
		t.Fatalf("expected Stage tenantUsage to tolerate IsNotFound, got %v", err)
	}
}
