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
	"errors"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/apps/workspace"
)

// The store's working copy reads as a SourceTree: text with content, binary
// with a size, the revision fencing a binary read.
func TestFileStoreTree(t *testing.T) {
	store := workspace.NewFileStore(t.TempDir())
	store.SetLedger(workspace.NewMemoryLedger())
	scope := Scope{Cluster: "ws1", Project: "shop", ProjectUID: "uid-1"}
	if err := store.ApplyFiles(t.Context(), storeScope(scope), []workspace.File{
		{Path: "web/package.json", Content: "{}"},
		{Path: "web/logo.png", Content: string([]byte{0x89, 'P', 'N', 'G', 0, 0, 1})},
	}); err != nil {
		t.Fatal(err)
	}
	tree := FileStoreTree(store)
	revision, err := tree.SourceRevision(t.Context(), scope)
	if err != nil {
		t.Fatal(err)
	}
	read, err := tree.Read(t.Context(), scope, maxTextBytes)
	if err != nil {
		t.Fatal(err)
	}
	if read.SourceRevision != revision || len(read.Files) != 2 {
		t.Fatalf("read %+v at revision %d", read, revision)
	}
	files := map[string]TreeFile{}
	for _, f := range read.Files {
		files[f.Path] = f
	}
	if f := files["web/package.json"]; f.Binary || f.Content != "{}" {
		t.Errorf("text file %+v", f)
	}
	if f := files["web/logo.png"]; !f.Binary || f.Size != 7 {
		t.Errorf("binary file %+v", f)
	}
	binaries, err := tree.ReadBinary(t.Context(), scope, revision, []string{"web/logo.png"}, binaryFileMaxBytes)
	if err != nil || len(binaries["web/logo.png"]) != 7 {
		t.Errorf("binary %v %v", binaries, err)
	}
	if _, err := tree.ReadBinary(t.Context(), scope, revision+1, []string{"web/logo.png"}, binaryFileMaxBytes); !errors.Is(err, ErrRevisionChanged) {
		t.Errorf("a read at another revision: %v", err)
	}
	if err := tree.RecordPreviewCheckpoint(t.Context(), scope, SourceChange{SourceRevision: revision}); err != nil {
		t.Fatal(err)
	}
}
