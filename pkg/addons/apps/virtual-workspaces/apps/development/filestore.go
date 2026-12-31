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
	"strings"
	"sync"

	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// FileStoreTree is the SourceTree of the working copies a workspace store
// keeps.
func FileStoreTree(store *workspace.FileStore) SourceTree { return fileStoreTree{store: store} }

// FileStoreAndGitTree wraps a FileStore together with a git-backed
// SnapshotReader so development syncs can read scoped closures and incremental
// deltas from shared SourceWorkspaces while keeping FileStore compatibility.
func FileStoreAndGitTree(store *workspace.FileStore, git workspace.SnapshotReader) SourceTree {
	if git == nil {
		return FileStoreTree(store)
	}
	return &fileStoreAndGitTree{
		fileStoreTree: fileStoreTree{store: store},
		git:           git,
		syncedCommits: map[syncedCommitKey]string{},
		lastSWScope:   map[projectKey]workspace.SourceWorkspaceScope{},
	}
}

type projectKey struct {
	cluster string
	project string
}

type syncedCommitKey struct {
	cluster  string
	project  string
	swName   string
	revision uint64
}

type fileStoreAndGitTree struct {
	fileStoreTree
	git workspace.SnapshotReader

	mu            sync.Mutex
	syncedCommits map[syncedCommitKey]string
	lastSWScope   map[projectKey]workspace.SourceWorkspaceScope
}

func (t *fileStoreAndGitTree) ReadClosureSnapshot(ctx context.Context, scope Scope, sw workspace.SourceWorkspaceScope, closure workspace.ClosureSpec) (workspace.ClosureSnapshot, error) {
	snap, err := t.git.ReadClosureSnapshot(ctx, sw, closure)
	if err != nil {
		return workspace.ClosureSnapshot{}, treeError(err)
	}
	t.rememberSWScope(scope, sw)
	if rev, revErr := t.store.SourceRevision(ctx, storeScope(scope)); revErr == nil && rev > 0 && snap.HeadCommitSHA != "" {
		t.rememberCommit(scope, sw.Name, rev, snap.HeadCommitSHA)
	}
	return snap, nil
}

func (t *fileStoreAndGitTree) ReadClosureDelta(ctx context.Context, scope Scope, sw workspace.SourceWorkspaceScope, sinceRevision uint64, sinceCommitSHA string, closure workspace.ClosureSpec) (workspace.ClosureDelta, error) {
	t.rememberSWScope(scope, sw)
	if strings.TrimSpace(sinceCommitSHA) == "" && sinceRevision > 0 {
		sinceCommitSHA = t.lookupCommit(scope, sw.Name, sinceRevision)
	}
	delta, err := t.git.ReadClosureDelta(ctx, sw, sinceRevision, sinceCommitSHA, closure)
	if err != nil {
		return workspace.ClosureDelta{}, treeError(err)
	}
	if delta.HeadCommitSHA != "" {
		if rev, revErr := t.store.SourceRevision(ctx, storeScope(scope)); revErr == nil && rev > 0 {
			t.rememberCommit(scope, sw.Name, rev, delta.HeadCommitSHA)
		}
	}
	return delta, nil
}

func (t *fileStoreAndGitTree) RecordPreviewCheckpoint(ctx context.Context, scope Scope, change SourceChange) error {
	if err := t.fileStoreTree.RecordPreviewCheckpoint(ctx, scope, change); err != nil {
		return err
	}
	if change.SourceRevision > 0 {
		if hr, ok := t.git.(workspace.HistoryReader); ok {
			t.mu.Lock()
			sw, hasSW := t.lastSWScope[projectKey{cluster: scope.Cluster, project: scope.Project}]
			t.mu.Unlock()
			if !hasSW && scope.SourceWorkspaceName != "" {
				sw = workspace.SourceWorkspaceScope{
					Cluster: scope.Cluster,
					Name:    scope.SourceWorkspaceName,
					UID:     scope.SourceWorkspaceUID,
				}
				hasSW = true
				t.rememberSWScope(scope, sw)
			}
			if hasSW {
				if head, err := hr.HeadCommit(ctx, sw); err == nil && head != "" {
					t.rememberCommit(scope, sw.Name, change.SourceRevision, head)
				}
			}
		}
	}
	return nil
}

func (t *fileStoreAndGitTree) rememberSWScope(scope Scope, sw workspace.SourceWorkspaceScope) {
	if sw.Name == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lastSWScope[projectKey{cluster: scope.Cluster, project: scope.Project}] = sw
}

func (t *fileStoreAndGitTree) rememberCommit(scope Scope, swName string, revision uint64, commitSHA string) {
	if swName == "" || revision == 0 || commitSHA == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.syncedCommits) > 4096 {
		clear(t.syncedCommits)
	}
	t.syncedCommits[syncedCommitKey{cluster: scope.Cluster, project: scope.Project, swName: swName, revision: revision}] = commitSHA
}

func (t *fileStoreAndGitTree) lookupCommit(scope Scope, swName string, revision uint64) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.syncedCommits[syncedCommitKey{cluster: scope.Cluster, project: scope.Project, swName: swName, revision: revision}]
}

type fileStoreTree struct{ store *workspace.FileStore }

func storeScope(scope Scope) workspace.Scope {
	return workspace.Scope{
		Cluster:             scope.Cluster,
		ProjectName:         scope.Project,
		ProjectUID:          string(scope.ProjectUID),
		SourceWorkspaceName: scope.SourceWorkspaceName,
		SourceWorkspaceUID:  scope.SourceWorkspaceUID,
	}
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

// FilteredSourceTree is optionally implemented by a SourceTree so monorepo
// syncs filter out unrelated sibling-app files before counting toward the
// 5,000-file snapshot limit.
type FilteredSourceTree interface {
	ReadFiltered(ctx context.Context, scope Scope, maxTextBytes int64, filter func(relPath string) bool) (Tree, error)
}

func (t fileStoreTree) Read(ctx context.Context, scope Scope, maxTextBytes int64) (Tree, error) {
	return t.ReadFiltered(ctx, scope, maxTextBytes, nil)
}

func (t fileStoreTree) ReadFiltered(ctx context.Context, scope Scope, maxTextBytes int64, filter func(relPath string) bool) (Tree, error) {
	var out Tree
	err := t.store.WithReadSnapshot(ctx, storeScope(scope), workspace.ListOptions{Limit: workspace.MaxListLimit, Filter: filter}, func(snap workspace.ReadSnapshot) error {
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
