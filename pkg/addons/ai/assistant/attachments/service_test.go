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

func TestStoreSessionImageAndOpen(t *testing.T) {
	ctx := context.Background()
	s, turns := newService(t)
	privSess, err := turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	sharedSess, err := turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}
	turnPriv, _, err := turns.CreateTurn(ctx, assistant.Turn{Cluster: scope.Cluster, SessionID: privSess.ID, Actor: "alice", Status: assistant.TurnQueued})
	if err != nil {
		t.Fatal(err)
	}
	turnShared, _, err := turns.CreateTurn(ctx, assistant.Turn{Cluster: scope.Cluster, SessionID: sharedSess.ID, Actor: "alice", Status: assistant.TurnQueued})
	if err != nil {
		t.Fatal(err)
	}

	// Forged user uploads claiming assistant output creator or prefix are rejected.
	if _, _, err := s.Upload(ctx, scope, AssistantCreator, Upload{Filename: "cat.png", ContentType: "image/png", Data: png}); !errors.Is(err, assistantstore.ErrInvalid) {
		t.Errorf("expected reserved creator refusal, got %v", err)
	}
	if _, _, err := s.Upload(ctx, scope, "alice", Upload{ID: OutputIDPrefix + "forged", Filename: "cat.png", ContentType: "image/png", Data: png}); !errors.Is(err, assistantstore.ErrInvalid) {
		t.Errorf("expected reserved prefix refusal, got %v", err)
	}

	// Non-image rejected.
	if _, err := s.StoreSessionImage(ctx, scope, privSess.ID, turnPriv.ID, Upload{Filename: "notes.txt", ContentType: "text/plain", Data: []byte("hi")}); !errors.Is(err, assistantstore.ErrInvalid) {
		t.Errorf("expected non-image refusal, got %v", err)
	}

	privImg, err := s.StoreSessionImage(ctx, scope, privSess.ID, turnPriv.ID, Upload{Filename: "../../dir/cat.jpeg", ContentType: "image/png", Data: png})
	if err != nil {
		t.Fatal(err)
	}
	if privImg.CreatedBy != AssistantCreator || !strings.HasPrefix(privImg.ID, OutputIDPrefix) || privImg.Filename != "cat.png" || privImg.SessionID != privSess.ID {
		t.Fatalf("unexpected privImg: %+v", privImg)
	}
	// Idempotent retry returns the same record.
	retryImg, err := s.StoreSessionImage(ctx, scope, privSess.ID, turnPriv.ID, Upload{Filename: "cat.png", ContentType: "image/png", Data: png})
	if err != nil || retryImg.ID != privImg.ID {
		t.Fatalf("retry mismatch: got %+v err=%v", retryImg, err)
	}

	// Private session output image is readable by creator only, and only under its bound sessionID.
	if _, data, err := s.Open(ctx, scope, "alice", privSess.ID, privImg.ID); err != nil || string(data) != string(png) {
		t.Fatalf("alice open private output: err=%v len=%d", err, len(data))
	}
	if _, _, err := s.Open(ctx, scope, "bob", privSess.ID, privImg.ID); !errors.Is(err, assistantstore.ErrNotFound) {
		t.Fatalf("bob should not read private session output: %v", err)
	}
	if _, _, err := s.Open(ctx, scope, "alice", sharedSess.ID, privImg.ID); !errors.Is(err, assistantstore.ErrNotFound) {
		t.Fatalf("wrong sessionID should fail: %v", err)
	}

	// Shared session output image is readable by another authorized viewer.
	sharedImg, err := s.StoreSessionImage(ctx, scope, sharedSess.ID, turnShared.ID, Upload{Filename: "shared.png", ContentType: "image/png", Data: png})
	if err != nil {
		t.Fatal(err)
	}
	if _, data, err := s.Open(ctx, scope, "bob", sharedSess.ID, sharedImg.ID); err != nil || string(data) != string(png) {
		t.Fatalf("bob open shared output: err=%v len=%d", err, len(data))
	}
	// User-uploaded attachment remains creator-only even in shared sessions.
	userUpload, _, err := s.Upload(ctx, scope, "alice", Upload{Filename: "mine.png", ContentType: "image/png", Data: png})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turns.BindAttachment(ctx, scope, userUpload.ID, sharedSess.ID, turnShared.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Open(ctx, scope, "bob", sharedSess.ID, userUpload.ID); !errors.Is(err, assistantstore.ErrNotFound) {
		t.Fatalf("bob must not read alice's user upload in shared session: %v", err)
	}
	// List for alice excludes assistant outputs.
	listed, err := s.List(ctx, scope, "alice", sharedSess.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range listed {
		if item.CreatedBy == AssistantCreator && strings.HasPrefix(item.ID, OutputIDPrefix) {
			t.Fatalf("List must not expose assistant output in user drafts: %+v", item)
		}
	}
	// Delete rejects assistant outputs.
	if err := s.Delete(ctx, scope, "alice", sharedImg.ID); !errors.Is(err, assistantstore.ErrNotFound) {
		t.Fatalf("Delete should reject assistant output: %v", err)
	}
}

func TestSaveToolOutputAndReadTool(t *testing.T) {
	ctx := context.Background()
	s, turns := newService(t)
	sess1, err := turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}
	sess2, err := turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}
	turn1, _, err := turns.CreateTurn(ctx, assistant.Turn{Cluster: scope.Cluster, SessionID: sess1.ID, Actor: "alice", Status: assistant.TurnQueued})
	if err != nil {
		t.Fatal(err)
	}
	turn2, _, err := turns.CreateTurn(ctx, assistant.Turn{Cluster: scope.Cluster, SessionID: sess2.ID, Actor: "alice", Status: assistant.TurnQueued})
	if err != nil {
		t.Fatal(err)
	}

	// Forged user uploads claiming the reserved tool-output prefix are rejected.
	if _, _, err := s.Upload(ctx, scope, "alice", Upload{ID: ToolOutputIDPrefix + "forged", Filename: "out.txt", Data: []byte("hi")}); !errors.Is(err, assistantstore.ErrInvalid) {
		t.Fatalf("expected reserved prefix refusal, got %v", err)
	}

	// Invalid UTF-8 bytes are sanitized so read_chat_attachment stays readable.
	raw := append([]byte("head "), 0xff, 0xfe)
	raw = append(raw, []byte(" tail\n"+strings.Repeat("line\n", 100))...)
	if got := SanitizeToolOutputFilename("apps", "exec/development"); got != "apps-development.txt" {
		t.Fatalf("SanitizeToolOutputFilename(apps, exec/development) = %q, want %q", got, "apps-development.txt")
	}
	if got := SanitizeToolOutputFilename("apps", "exec_development"); got != "apps-exec_development.txt" {
		t.Fatalf("SanitizeToolOutputFilename(apps, exec_development) = %q, want %q", got, "apps-exec_development.txt")
	}
	saved, storedBytes, err := s.SaveToolOutput(ctx, scope, sess1.ID, turn1.ID, "../../secret.txt", raw)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Filename != "secret.txt" {
		t.Fatalf("SaveToolOutput filename = %q, want %q", saved.Filename, "secret.txt")
	}
	if !strings.HasPrefix(saved.ID, ToolOutputIDPrefix) || saved.CreatedBy != AssistantCreator || saved.SessionID != sess1.ID {
		t.Fatalf("unexpected saved tool output: %+v", saved)
	}
	if storedBytes != int(saved.Size) || storedBytes == 0 {
		t.Fatalf("unexpected storedBytes=%d size=%d", storedBytes, saved.Size)
	}

	// Same-session turn (even another actor in the shared session) can read slices.
	info := tools.TurnInfo{Scope: scope, SessionID: sess1.ID, TurnID: turn1.ID, Actor: "bob"}
	set, _ := s.ReadTool().Open(ctx, info)
	read := set.Tools[0]
	out, err := read.Exec(ctx, json.RawMessage(`{"attachmentID":"`+saved.ID+`","offset":0,"limit":32}`))
	if err != nil {
		t.Fatalf("reading spilled tool output failed: %v", err)
	}
	var got struct {
		Content   string `json:"content"`
		Truncated bool   `json:"truncated"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.Content, "head \uFFFD tail") || !got.Truncated {
		t.Fatalf("unexpected slice result: %+v", got)
	}

	// Different session cannot read the tool output.
	otherSess := tools.TurnInfo{Scope: scope, SessionID: sess2.ID, TurnID: turn2.ID, Actor: "alice"}
	set2, _ := s.ReadTool().Open(ctx, otherSess)
	if _, err := set2.Tools[0].Exec(ctx, json.RawMessage(`{"attachmentID":"`+saved.ID+`"}`)); err == nil {
		t.Fatal("other session must not read tool output")
	}

	// Assistant image outputs (out-...) remain unreadable via read_chat_attachment.
	img, err := s.StoreSessionImage(ctx, scope, sess1.ID, turn1.ID, Upload{Filename: "shot.png", ContentType: "image/png", Data: png})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := read.Exec(ctx, json.RawMessage(`{"attachmentID":"`+img.ID+`"}`)); err == nil {
		t.Fatal("out- image must not be readable via read_chat_attachment by another actor")
	}

	// List for alice excludes assistant tool outputs.
	listed, err := s.List(ctx, scope, "alice", sess1.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range listed {
		if item.ID == saved.ID {
			t.Fatalf("List must not expose tool output in user drafts: %+v", item)
		}
	}

	// Oversized output > MaxTextBytes is capped cleanly on a UTF-8 rune boundary.
	oversized := strings.Repeat("é", (MaxTextBytes/2)+50)
	capped, cappedBytes, err := s.SaveToolOutput(ctx, scope, sess1.ID, turn1.ID, "big.txt", []byte(oversized))
	if err != nil {
		t.Fatal(err)
	}
	if cappedBytes > MaxTextBytes || int(capped.Size) != cappedBytes {
		t.Fatalf("expected cappedBytes <= %d, got %d (size=%d)", MaxTextBytes, cappedBytes, capped.Size)
	}
	data, err := s.Read(ctx, capped)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(data), "é") {
		t.Fatalf("capped output did not end on a clean UTF-8 rune boundary")
	}

	// PurgeScope removes the bound tool output once its session is gone.
	if err := turns.DeleteSession(ctx, scope, sess1.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.PurgeScope(ctx, scope); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Blobs.Get(ctx, saved.BlobRef); err == nil {
		t.Fatal("expected PurgeScope to delete swept tool output blob")
	}
}
