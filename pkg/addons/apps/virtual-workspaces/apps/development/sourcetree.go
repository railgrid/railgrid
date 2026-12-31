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

	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// ClosureSourceTree is optionally implemented by a SourceTree backed by a
// shared git SourceWorkspace so development syncs can read scoped closures and
// incremental deltas directly.
type ClosureSourceTree interface {
	ReadClosureSnapshot(ctx context.Context, scope Scope, sw workspace.SourceWorkspaceScope, closure workspace.ClosureSpec) (workspace.ClosureSnapshot, error)
	ReadClosureDelta(ctx context.Context, scope Scope, sw workspace.SourceWorkspaceScope, sinceRevision uint64, sinceCommitSHA string, closure workspace.ClosureSpec) (workspace.ClosureDelta, error)
}

// SourceTree is a project's working copy, as the development sync reads it:
// its files at one source revision, the paths removed from it, and the
// project's preview checkpoint. The working copy is not this package's; a
// store of it implements this.
type SourceTree interface {
	// SourceRevision is the working copy's current source revision.
	SourceRevision(ctx context.Context, scope Scope) (uint64, error)
	// Read is the working copy at its current revision: every file, a text
	// file with its content when it fits maxTextBytes, a binary one with its
	// size only. Truncated is set when the tree holds more files than a read
	// returns.
	Read(ctx context.Context, scope Scope, maxTextBytes int64) (Tree, error)
	// ReadBinary reads the named binary files at revision, each of at most
	// maxBytes. ErrRevisionChanged when the working copy is no longer at
	// revision, or a file is gone.
	ReadBinary(ctx context.Context, scope Scope, revision uint64, paths []string, maxBytes int64) (map[string][]byte, error)
	// SourceDeletions are the paths removed from the working copy that no
	// sync has accounted for, at revision. ErrRevisionChanged when the
	// working copy is no longer at revision.
	SourceDeletions(ctx context.Context, scope Scope, revision uint64) ([]string, error)
	// LastSourceChange is the change that wrote the current revision, or nil
	// when the working copy records none.
	LastSourceChange(ctx context.Context, scope Scope) (*SourceChange, error)
	// RecordPreviewCheckpoint records that every development component runs
	// change (the Project's status.workspace.lastPreviewCheckpoint).
	RecordPreviewCheckpoint(ctx context.Context, scope Scope, change SourceChange) error
}

// ErrRevisionChanged is a working copy that moved while it was read.
var ErrRevisionChanged = errors.New("workspace changed while preparing development synchronization")

// ErrSourceUnavailable is a working copy that cannot be read now (it is being
// restored, say); a sync is answered 503 and may be retried.
var ErrSourceUnavailable = errors.New("the project's working copy is unavailable")

// Tree is the working copy at one revision.
type Tree struct {
	SourceRevision uint64
	Files          []TreeFile
	Truncated      bool
}

// TreeFile is one file of a Tree.
type TreeFile struct {
	Path string
	// Binary is a file that does not travel as UTF-8 text; it has a Size and
	// no Content.
	Binary bool
	Size   int64
	// Content is a text file's content; Truncated when it exceeds the read's
	// bound, and then it is not sent.
	Content   string
	Truncated bool
}

// SourceChange is the change that wrote one source revision.
type SourceChange struct {
	ThreadID       string
	RunID          string
	SourceRevision uint64
}
