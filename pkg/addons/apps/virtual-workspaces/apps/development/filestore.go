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
	"time"

	utilcache "k8s.io/apimachinery/pkg/util/cache"

	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// FileStoreTree is the SourceTree of the working copies a workspace store
// keeps.
func FileStoreTree(store *workspace.FileStore) SourceTree { return fileStoreTree{store: store} }

const (
	syncedCommitsCacheSize = 4096
	syncedCommitsCacheTTL  = 24 * time.Hour
)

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
		syncedCommits: utilcache.NewLRUExpireCache(syncedCommitsCacheSize),
	}
}

type syncedCommitKey struct {
	cluster  string
	swName   string
	swUID    string
	revision uint64
}

type fileStoreAndGitTree struct {
	fileStoreTree
	git           workspace.SnapshotReader
	syncedCommits *utilcache.LRUExpireCache
}

func sourceWorkspaceScopeOf(scope Scope) (workspace.SourceWorkspaceScope, bool) {
	name := strings.TrimSpace(scope.SourceWorkspaceName)
	uid := strings.TrimSpace(scope.SourceWorkspaceUID)
	if name == "" || uid == "" {
		return workspace.SourceWorkspaceScope{}, false
	}
	return workspace.SourceWorkspaceScope{
		Cluster: scope.Cluster,
		Name:    name,
		UID:     uid,
	}, true
}

func (t *fileStoreAndGitTree) Read(ctx context.Context, scope Scope, maxTextBytes int64) (Tree, error) {
	return t.ReadFiltered(ctx, scope, maxTextBytes, nil)
}

func (t *fileStoreAndGitTree) ReadFiltered(ctx context.Context, scope Scope, maxTextBytes int64, filter func(relPath string) bool) (Tree, error) {
	var out Tree
	err := t.store.WithReadSnapshot(ctx, storeScope(scope), workspace.ListOptions{Limit: workspace.MaxListLimit, Filter: filter}, func(snap workspace.ReadSnapshot) error {
		out = Tree{SourceRevision: snap.SourceRevision, Truncated: snap.Files.Truncated}
		for _, info := range snap.Files.Files {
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
	if err != nil {
		return out, treeError(err)
	}
	// Resolve HEAD outside WithReadSnapshot because FileStore and GitFileStore
	// share the non-reentrant lockSourceWorkspaceScope mutex.
	if sw, hasSW := sourceWorkspaceScopeOf(scope); hasSW && out.SourceRevision > 0 {
		if hr, hasHR := t.git.(workspace.HistoryReader); hasHR {
			if headSHA, headErr := hr.HeadCommit(ctx, sw); headErr == nil && headSHA != "" {
				if currentRev, revErr := t.store.SourceRevision(ctx, storeScope(scope)); revErr == nil && currentRev == out.SourceRevision {
					t.rememberCommit(sw, out.SourceRevision, headSHA)
				}
			}
		}
	}
	return out, nil
}

func (t *fileStoreAndGitTree) ReadClosureDelta(ctx context.Context, scope Scope, sw workspace.SourceWorkspaceScope, sinceRevision uint64, sinceCommitSHA string, closure workspace.ClosureSpec) (workspace.ClosureDelta, error) {
	if sw.Name == "" || sw.UID == "" {
		if derived, ok := sourceWorkspaceScopeOf(scope); ok {
			sw = derived
		}
	}
	if strings.TrimSpace(sinceCommitSHA) == "" && sinceRevision > 0 {
		sinceCommitSHA = t.lookupCommit(sw, sinceRevision)
	}
	ctx = workspace.ContextWithLedgerScope(ctx, storeScope(scope))
	delta, err := t.git.ReadClosureDelta(ctx, sw, sinceRevision, sinceCommitSHA, closure)
	if err != nil {
		return workspace.ClosureDelta{}, treeError(err)
	}
	if delta.HeadCommitSHA != "" {
		rev := delta.Revision
		if rev == 0 {
			if current, revErr := t.store.SourceRevision(ctx, storeScope(scope)); revErr == nil {
				rev = current
			}
		}
		if rev > 0 {
			t.rememberCommit(sw, rev, delta.HeadCommitSHA)
		}
	}
	return delta, nil
}

func (t *fileStoreAndGitTree) rememberCommit(sw workspace.SourceWorkspaceScope, revision uint64, commitSHA string) {
	if sw.Name == "" || sw.UID == "" || revision == 0 || commitSHA == "" {
		return
	}
	t.syncedCommits.Add(syncedCommitKey{cluster: sw.Cluster, swName: sw.Name, swUID: sw.UID, revision: revision}, commitSHA, syncedCommitsCacheTTL)
}

func (t *fileStoreAndGitTree) lookupCommit(sw workspace.SourceWorkspaceScope, revision uint64) string {
	if sw.Name == "" || sw.UID == "" || revision == 0 {
		return ""
	}
	v, ok := t.syncedCommits.Get(syncedCommitKey{cluster: sw.Cluster, swName: sw.Name, swUID: sw.UID, revision: revision})
	if !ok {
		return ""
	}
	sha, _ := v.(string)
	return sha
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
	sc := storeScope(scope)
	current, err := t.store.SourceRevision(ctx, sc)
	if err != nil {
		return nil, treeError(err)
	}
	if current != revision {
		return nil, ErrRevisionChanged
	}
	out := make(map[string][]byte, len(paths))
	for _, filePath := range paths {
		data, err := t.store.ReadFileBytes(ctx, sc, filePath, maxBytes)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrRevisionChanged
		}
		if err != nil {
			return nil, treeError(err)
		}
		out[filePath] = data
	}
	after, err := t.store.SourceRevision(ctx, sc)
	if err != nil {
		return nil, treeError(err)
	}
	if after != revision {
		return nil, ErrRevisionChanged
	}
	return out, nil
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
