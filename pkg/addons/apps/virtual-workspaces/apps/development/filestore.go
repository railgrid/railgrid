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

package development

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// FileStoreTree is the SourceTree of the working copies a workspace store
// keeps.
func FileStoreTree(store *workspace.FileStore) SourceTree { return fileStoreTree{store: store} }

type fileStoreTree struct{ store *workspace.FileStore }

func storeScope(scope Scope) workspace.Scope {
	return workspace.Scope{Cluster: scope.Cluster, ProjectName: scope.Project, ProjectUID: string(scope.ProjectUID)}
}

// treeError is the store's error in the terms of SourceTree.
func treeError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, workspace.ErrSourceRevisionConflict):
		return fmt.Errorf("%w: %w", ErrRevisionChanged, err)
	case errors.Is(err, workspace.ErrSourceTreeUnavailable):
		return fmt.Errorf("%w: %w", ErrSourceUnavailable, err)
	}
	return err
}

func (t fileStoreTree) SourceRevision(ctx context.Context, scope Scope) (uint64, error) {
	revision, err := t.store.SourceRevision(ctx, storeScope(scope))
	return revision, treeError(err)
}

func (t fileStoreTree) Read(ctx context.Context, scope Scope, maxTextBytes int64) (Tree, error) {
	var out Tree
	err := t.store.WithReadSnapshot(ctx, storeScope(scope), workspace.ListOptions{Limit: workspace.MaxListLimit}, func(snap workspace.ReadSnapshot) error {
		out = Tree{SourceRevision: snap.SourceRevision, Truncated: snap.Files.Truncated}
		for _, info := range snap.Files.Files {
			// ReadFileWithoutVersion clamps MaxBytes to workspace.MaxReadMaxBytes
			// (256 KiB). Read files between that read cap and maxTextBytes in full
			// so 256 KiB–2 MiB text files still sync to development sandboxes.
			if maxTextBytes > workspace.MaxReadMaxBytes && info.Size > workspace.MaxReadMaxBytes && info.Size <= maxTextBytes {
				data, err := snap.ReadFileBytes(info.Path, maxTextBytes)
				if err != nil {
					return err
				}
				if workspace.IsBinaryContent(data) {
					out.Files = append(out.Files, TreeFile{Path: info.Path, Binary: true, Size: int64(len(data))})
				} else {
					out.Files = append(out.Files, TreeFile{Path: info.Path, Size: int64(len(data)), Content: string(data)})
				}
				continue
			}
			read, err := snap.ReadFileWithoutVersion(info.Path, int(maxTextBytes))
			if err != nil {
				return err
			}
			out.Files = append(out.Files, TreeFile{Path: read.Path, Binary: read.Binary, Size: read.Size, Content: read.Content, Truncated: read.Truncated})
		}
		return nil
	})
	return out, treeError(err)
}

func (t fileStoreTree) ReadBinary(ctx context.Context, scope Scope, revision uint64, paths []string, maxBytes int64) (map[string][]byte, error) {
	out := make(map[string][]byte, len(paths))
	err := t.store.WithReadSnapshot(ctx, storeScope(scope), workspace.ListOptions{Limit: workspace.MaxListLimit}, func(snap workspace.ReadSnapshot) error {
		if snap.SourceRevision != revision {
			return ErrRevisionChanged
		}
		for _, filePath := range paths {
			data, err := snap.ReadFileBytes(filePath, maxBytes)
			if errors.Is(err, fs.ErrNotExist) {
				return ErrRevisionChanged
			}
			if err != nil {
				return err
			}
			out[filePath] = data
		}
		return nil
	})
	return out, treeError(err)
}

func (t fileStoreTree) SourceDeletions(ctx context.Context, scope Scope, revision uint64) ([]string, error) {
	deletions, err := t.store.SourceDeletions(ctx, storeScope(scope), revision)
	if err != nil {
		return nil, treeError(err)
	}
	out := make([]string, 0, len(deletions))
	for deleted := range deletions {
		out = append(out, deleted)
	}
	return out, nil
}

func (t fileStoreTree) LastSourceChange(ctx context.Context, scope Scope) (*SourceChange, error) {
	change, err := t.store.LastSourceChange(ctx, storeScope(scope))
	if err != nil || change == nil {
		return nil, treeError(err)
	}
	return &SourceChange{ThreadID: change.ThreadID, RunID: change.RunID, SourceRevision: change.SourceRevision}, nil
}

func (t fileStoreTree) RecordPreviewCheckpoint(ctx context.Context, scope Scope, change SourceChange) error {
	return treeError(t.store.RecordPreviewCheckpoint(ctx, storeScope(scope), workspace.SourceChange{
		ThreadID: change.ThreadID, RunID: change.RunID, SourceRevision: change.SourceRevision,
	}))
}
