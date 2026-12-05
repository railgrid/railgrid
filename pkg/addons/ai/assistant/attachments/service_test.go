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

package attachments

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/blobs"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

var scope = assistant.Scope{Cluster: "c1", OwnerKind: "Agent", Owner: "helper", OwnerUID: "uid-1"}

var png = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}

func newService(t *testing.T) (*Service, *memory.Store) {
	t.Helper()
	turns := memory.New()
	dir, err := blobs.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &Service{Turns: turns, Blobs: dir}, turns
}

func TestHydrate(t *testing.T) {
	ctx := context.Background()
	s, turns := newService(t)
	image, _, err := s.Upload(ctx, scope, "alice", Upload{Filename: "cat.png", ContentType: "image/png", Data: png})
	if err != nil {
		t.Fatal(err)
	}
	small, _, _ := s.Upload(ctx, scope, "alice", Upload{Filename: "notes.md", Data: []byte("remember the milk")})
	large, _, _ := s.Upload(ctx, scope, "alice", Upload{Filename: "log.txt", ContentType: "text/plain", Data: []byte(strings.Repeat("line\n", 10_000))})
	file, _, _ := s.Upload(ctx, scope, "alice", Upload{Filename: "data.zip", ContentType: "application/zip", Data: []byte("PK..")})
	bobs, _, _ := s.Upload(ctx, scope, "bob", Upload{Filename: "secret.md", Data: []byte("bob's notes")})

	h, err := s.Hydrate(scope, "alice")(ctx, []string{image.ID, small.ID, large.ID, file.ID, bobs.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Images) != 1 || h.Images[0].MediaType != "image/png" || string(h.Images[0].Data) != string(png) {
		t.Errorf("images %+v", h.Images)
	}
	for _, want := range []string{"remember the milk", ReadToolName, "data.zip", "metadata only"} {
		if !strings.Contains(h.Text, want) {
			t.Errorf("hydrated text lacks %q:\n%s", want, h.Text)
		}
	}
	if strings.Contains(h.Text, "bob's notes") {
		t.Error("alice's turn read bob's upload")
	}

	// Bytes that no longer match their receipt fail the turn.
	if err := s.Blobs.Put(ctx, small.BlobRef, []byte("tampered!!!!!!!!!")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Hydrate(scope, "alice")(ctx, []string{small.ID}); !errors.Is(err, ErrCorrupt) {
		t.Errorf("a tampered blob: %v", err)
	}
	_ = turns
}

func TestReadTool(t *testing.T) {
	ctx := context.Background()
	s, turns := newService(t)
	text := strings.Repeat("ab", 100) + "é" + strings.Repeat("cd", 100)
	a, _, err := s.Upload(ctx, scope, "alice", Upload{Filename: "long.md", Data: []byte(text)})
	if err != nil {
		t.Fatal(err)
	}
	session, _ := turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	turn, _, _ := turns.CreateTurn(ctx, assistant.Turn{Cluster: scope.Cluster, SessionID: session.ID, Actor: "alice", Status: assistant.TurnQueued})
	info := tools.TurnInfo{Scope: scope, SessionID: session.ID, TurnID: turn.ID, Actor: "alice"}
	set, _ := s.ReadTool().Open(ctx, info)
	read := set.Tools[0]
	if err := read.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := read.Exec(ctx, json.RawMessage(`{"attachmentID":"`+a.ID+`"}`)); err == nil {
		t.Error("a draft no message took was read")
	}
	if _, err := turns.BindAttachment(ctx, scope, a.ID, session.ID, turn.ID); err != nil {
		t.Fatal(err)
	}
	out, err := read.Exec(ctx, json.RawMessage(`{"attachmentID":"`+a.ID+`","offset":0,"limit":201}`))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Content    string `json:"content"`
		NextOffset int64  `json:"nextOffset"`
		Truncated  bool   `json:"truncated"`
	}
	_ = json.Unmarshal([]byte(out), &got)
	if !strings.HasSuffix(got.Content, "é") || got.NextOffset != 202 || !got.Truncated {
		t.Errorf("a range ending inside a rune: %+v", got)
	}
	if _, err := read.Exec(ctx, json.RawMessage(`{"attachmentID":"`+a.ID+`","offset":201}`)); err == nil {
		t.Error("an offset inside a rune was read")
	}
	bob := info
	bob.Actor = "bob"
	set, _ = s.ReadTool().Open(ctx, bob)
	if _, err := set.Tools[0].Exec(ctx, json.RawMessage(`{"attachmentID":"`+a.ID+`"}`)); err == nil {
		t.Error("bob's turn read alice's upload")
	}
}

func TestUploadAndSweep(t *testing.T) {
	ctx := context.Background()
	s, turns := newService(t)
	now := time.Now()
	s.Now = func() time.Time { return now }
	a, created, err := s.Upload(ctx, scope, "alice", Upload{ID: "att-1", Filename: "notes.md", Data: []byte("x")})
	if err != nil || !created {
		t.Fatalf("upload: %v, %v", created, err)
	}
	if _, created, err := s.Upload(ctx, scope, "alice", Upload{ID: "att-1", Filename: "notes.md", Data: []byte("x")}); err != nil || created {
		t.Errorf("a retried upload: %v, %v", created, err)
	}
	if _, _, err := s.Upload(ctx, scope, "alice", Upload{ID: "att-1", Filename: "notes.md", Data: []byte("y")}); !errors.Is(err, ErrIdentityConflict) {
		t.Errorf("another file under the id: %v", err)
	}
	if _, _, err := s.Upload(ctx, scope, "alice", Upload{Filename: "run.sh", ContentType: "image/png", Data: []byte("#!/bin/sh")}); !errors.Is(err, assistantstore.ErrInvalid) {
		t.Errorf("a script labelled an image: %v", err)
	}

	// The draft expires; the sweep takes receipt and bytes.
	s.Now = func() time.Time { return now.Add(-48 * time.Hour) }
	old, _, err := s.Upload(ctx, scope, "alice", Upload{Filename: "old.md", Data: []byte("old")})
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.SweepOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("sweep: %d, %v", n, err)
	}
	if _, err := s.Blobs.Get(ctx, old.BlobRef); err == nil {
		t.Error("the expired draft's bytes are still there")
	}
	if _, err := turns.GetAttachment(ctx, scope, a.ID); err != nil {
		t.Errorf("a live draft was swept: %v", err)
	}
}
