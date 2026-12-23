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
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

func TestTextPolicyConstantsAndClassification(t *testing.T) {
	if MaxTextBytes != 10<<20 {
		t.Fatalf("MaxTextBytes = %d, want %d", MaxTextBytes, 10<<20)
	}
	if InlineTextMaxBytes != 32<<10 {
		t.Fatalf("InlineTextMaxBytes = %d, want %d", InlineTextMaxBytes, 32<<10)
	}
	if ReadTextMaxBytes != 64<<10 {
		t.Fatalf("ReadTextMaxBytes = %d, want %d", ReadTextMaxBytes, 64<<10)
	}

	if got := KindFor("application/json", 10<<20); got != KindText {
		t.Errorf("10 MiB JSON KindFor = %q, want %q", got, KindText)
	}
	if got := KindFor("application/json", (10<<20)+1); got != KindFile {
		t.Errorf(">10 MiB JSON KindFor = %q, want %q", got, KindFile)
	}
	for _, ct := range []string{"text/plain", "text/markdown", "text/csv", "application/json", "application/yaml", "application/toml", "application/sql", "application/x-sh", "application/typescript"} {
		if got := Kind(ct); got != KindText {
			t.Errorf("Kind(%q) = %q, want %q", ct, got, KindText)
		}
	}
	for _, ct := range []string{"application/pdf", "application/zip", "application/octet-stream"} {
		if got := Kind(ct); got != KindFile {
			t.Errorf("Kind(%q) = %q, want %q", ct, got, KindFile)
		}
	}
}

func TestDetectContentTypeExpandedText(t *testing.T) {
	cases := []struct {
		name     string
		filename string
		declared string
		data     []byte
		want     string
	}{
		{"json", "config.json", "", []byte(`{"ok":true}`), "application/json"},
		{"yaml", "deploy.yaml", "", []byte("kind: Pod\n"), "application/yaml"},
		{"go", "main.go", "", []byte("package main\nfunc main() {}\n"), "text/plain"},
		{"python", "script.py", "", []byte("print('hi')\n"), "text/plain"},
		{"log", "server.log", "", []byte("INFO started\n"), "text/plain"},
		{"csv", "rows.csv", "", []byte("a,b\n1,2\n"), "text/csv"},
		{"diff", "fix.diff", "", []byte("--- a\n+++ b\n"), "text/plain"},
		{"shell", "run.sh", "", []byte("#!/bin/sh\necho ok\n"), "text/plain"},
		{"dockerfile", "Dockerfile", "", []byte("FROM alpine:3.20\n"), "text/plain"},
		{"makefile", "Makefile", "", []byte("all:\n\techo hi\n"), "text/plain"},
		{"gitignore", ".gitignore", "", []byte("node_modules/\n"), "text/plain"},
		{"ts-mp2t-utf8", "app.ts", "video/mp2t", []byte("export const x: number = 1\n"), "text/typescript"},
		{"ts-mp2t-binary", "stream.ts", "video/mp2t", []byte{0x47, 0xff, 0x00, 0xfe}, "video/mp2t"},
		{"unsupported-text-ext", "report.bin", "text/plain", []byte("plain"), "application/octet-stream"},
		{"zip-stays-opaque", "archive.zip", "application/zip", []byte("PK\x03\x04"), "application/zip"},
		{"latin1-csv-declared", "export.csv", "text/csv", []byte("name,city\nCaf\xe9,Z\xfcrich\n"), "application/octet-stream"},
		{"latin1-csv-undeclared", "export.csv", "", []byte("name,city\nCaf\xe9,Z\xfcrich\n"), "application/octet-stream"},
		{"latin1-log-declared", "server.log", "text/plain", []byte("err=\xff\xfe\n"), "application/octet-stream"},
		{"latin1-html-declared", "legacy.html", "text/html", []byte("<p>Caf\xe9</p>"), "application/octet-stream"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DetectContentType(tc.filename, tc.declared, tc.data); got != tc.want {
				t.Errorf("DetectContentType(%q, %q) = %q, want %q", tc.filename, tc.declared, got, tc.want)
			}
		})
	}
}

func TestValidateContentExpandedText(t *testing.T) {
	if err := ValidateContent("config.json", "application/json", []byte(`{"a":1}`)); err != nil {
		t.Errorf("valid json rejected: %v", err)
	}
	if err := ValidateContent("main.go", "text/plain", []byte("package main\n")); err != nil {
		t.Errorf("valid go rejected: %v", err)
	}
	if err := ValidateContent("Dockerfile", "text/plain", []byte("FROM scratch\n")); err != nil {
		t.Errorf("valid Dockerfile rejected: %v", err)
	}
	// Invalid UTF-8 rejected for text attachments.
	if err := ValidateContent("bad.json", "application/json", []byte{0xff, 0xfe, 0xfd}); err == nil {
		t.Error("invalid UTF-8 json was accepted")
	}
	// Unsupported filename labelled text/plain rejected.
	if err := ValidateContent("program.exe", "text/plain", []byte("MZ")); err == nil {
		t.Error("unsupported filename labelled text/plain was accepted")
	}
	// Path traversal remains rejected.
	if err := ValidateContent("../secret.env", "text/plain", []byte("A=1")); err == nil {
		t.Error("path traversal filename was accepted")
	}
	// Up to 10 MiB valid UTF-8 text passes as KindText.
	twoMiB := bytes.Repeat([]byte("a"), 2<<20)
	if err := ValidateContent("big.log", "text/plain", twoMiB); err != nil {
		t.Errorf("2 MiB log rejected: %v", err)
	}
}

func TestLargeSourceAndConfigTextUseReadTool(t *testing.T) {
	ctx := context.Background()
	s, turns := newService(t)
	twoMiB := []byte(strings.Repeat("line=ok\n", 262144)) // 2 MiB
	a, _, err := s.Upload(ctx, scope, "alice", Upload{Filename: "server.log", Data: twoMiB})
	if err != nil {
		t.Fatalf("upload 2 MiB log: %v", err)
	}
	if a.MediaType != "text/plain" {
		t.Fatalf("mediaType = %q, want text/plain", a.MediaType)
	}
	cfg, _, err := s.Upload(ctx, scope, "alice", Upload{Filename: "config.json", Data: []byte(`{"env":"prod"}`)})
	if err != nil {
		t.Fatalf("upload config.json: %v", err)
	}
	if cfg.MediaType != "application/json" {
		t.Fatalf("config mediaType = %q, want application/json", cfg.MediaType)
	}

	h, err := s.Hydrate(scope, "alice")(ctx, []string{a.ID, cfg.ID})
	if err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	if !strings.Contains(h.Text, `{"env":"prod"}`) {
		t.Errorf("small json was not inlined:\n%s", h.Text)
	}
	if !strings.Contains(h.Text, ReadToolName) || !strings.Contains(h.Text, "server.log") {
		t.Errorf("2 MiB log did not instruct lazy read via %s:\n%s", ReadToolName, h.Text)
	}

	session, _ := turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	turn, _, _ := turns.CreateTurn(ctx, assistant.Turn{Cluster: scope.Cluster, SessionID: session.ID, Actor: "alice", Status: assistant.TurnQueued})
	if _, err := turns.BindAttachment(ctx, scope, a.ID, session.ID, turn.ID); err != nil {
		t.Fatal(err)
	}
	info := tools.TurnInfo{Scope: scope, SessionID: session.ID, TurnID: turn.ID, Actor: "alice"}
	set, _ := s.ReadTool().Open(ctx, info)
	out, err := set.Tools[0].Exec(ctx, json.RawMessage(`{"attachmentID":"`+a.ID+`","offset":0,"limit":16}`))
	if err != nil {
		t.Fatalf("read tool: %v", err)
	}
	var got struct {
		Content   string `json:"content"`
		Truncated bool   `json:"truncated"`
	}
	_ = json.Unmarshal([]byte(out), &got)
	if got.Content != "line=ok\nline=ok\n" || !got.Truncated {
		t.Errorf("unexpected read tool result: %+v", got)
	}
}

func TestNonUTF8CSVUploadsAsOpaqueAndLegacyAttachmentsStaySafe(t *testing.T) {
	ctx := context.Background()
	s, turns := newService(t)
	latin1CSV := []byte("name,city\nCaf\xe9,Z\xfcrich\n")

	// Non-UTF-8 CSV uploads cleanly as opaque application/octet-stream instead of failing.
	csvAtt, _, err := s.Upload(ctx, scope, "alice", Upload{Filename: "export.csv", ContentType: "text/csv", Data: latin1CSV})
	if err != nil {
		t.Fatalf("upload latin-1 csv failed: %v", err)
	}
	if csvAtt.MediaType != "application/octet-stream" {
		t.Fatalf("latin-1 csv mediaType = %q, want application/octet-stream", csvAtt.MediaType)
	}

	// Simulate pre-existing stored attachments created before text policy expansion:
	// (a) text/html with unsupported filename, (b) text/csv with invalid UTF-8 bytes.
	putLegacy := func(id, filename, mediaType string, data []byte) assistant.Attachment {
		sum := sha256.Sum256(data)
		blobRef := "legacy/" + id
		if err := s.Blobs.Put(ctx, blobRef, data); err != nil {
			t.Fatal(err)
		}
		att := assistant.Attachment{
			ID:        id,
			Scope:     scope,
			CreatedBy: "alice",
			Filename:  filename,
			MediaType: mediaType,
			Size:      int64(len(data)),
			SHA256:    hex.EncodeToString(sum[:]),
			BlobRef:   blobRef,
		}
		if _, err := turns.PutAttachment(ctx, att); err != nil {
			t.Fatal(err)
		}
		return att
	}
	legacyBadName := putLegacy("leg-name", "legacy.bin", "text/html", []byte("<p>secret legacy html</p>"))
	legacyBadUTF8 := putLegacy("leg-utf8", "legacy.csv", "text/csv", latin1CSV)

	h, err := s.Hydrate(scope, "alice")(ctx, []string{csvAtt.ID, legacyBadName.ID, legacyBadUTF8.ID})
	if err != nil {
		t.Fatalf("hydrate: %v", err)
	}
	for _, secret := range []string{"secret legacy html", "Z\xfcrich", ReadToolName} {
		if strings.Contains(h.Text, secret) {
			t.Errorf("hydrated text leaked %q:\n%s", secret, h.Text)
		}
	}
	for _, name := range []string{"export.csv", "legacy.bin", "legacy.csv"} {
		if !strings.Contains(h.Text, "Stored file \""+name+"\"") {
			t.Errorf("hydrated text missing stored-file metadata for %q:\n%s", name, h.Text)
		}
	}

	session, _ := turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	turn, _, _ := turns.CreateTurn(ctx, assistant.Turn{Cluster: scope.Cluster, SessionID: session.ID, Actor: "alice", Status: assistant.TurnQueued})
	info := tools.TurnInfo{Scope: scope, SessionID: session.ID, TurnID: turn.ID, Actor: "alice"}
	set, _ := s.ReadTool().Open(ctx, info)
	for _, att := range []assistant.Attachment{csvAtt, legacyBadName, legacyBadUTF8} {
		if _, err := turns.BindAttachment(ctx, scope, att.ID, session.ID, turn.ID); err != nil {
			t.Fatal(err)
		}
		out, err := set.Tools[0].Exec(ctx, json.RawMessage(`{"attachmentID":"`+att.ID+`"}`))
		if err != nil {
			t.Fatalf("read tool on %s: %v", att.ID, err)
		}
		var resp struct {
			Kind    string `json:"kind"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal([]byte(out), &resp); err != nil {
			t.Fatalf("unmarshal read response for %s: %v", att.ID, err)
		}
		if resp.Kind != KindFile || resp.Content != "" {
			t.Errorf("read tool on %s = %+v, want kind=%q with empty content", att.ID, resp, KindFile)
		}
	}
}

func TestSaveTurnAttachment(t *testing.T) {
	ctx := context.Background()
	s, turns := newService(t)
	privSession, err := turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	privTurn, _, err := turns.CreateTurn(ctx, assistant.Turn{Cluster: scope.Cluster, SessionID: privSession.ID, Actor: "alice", Status: assistant.TurnRunning})
	if err != nil {
		t.Fatal(err)
	}

	// Fill Alice's draft quota to verify SaveTurnAttachment does not consume it.
	for i := range DraftOwnerMaxCount {
		if _, _, err := s.Upload(ctx, scope, "alice", Upload{Filename: "draft.txt", Data: []byte("d")}); err != nil {
			t.Fatalf("draft %d: %v", i, err)
		}
	}

	saved, err := s.SaveTurnAttachment(ctx, scope, privSession.ID, privTurn.ID, Upload{
		Filename:    "calculator-app.png",
		ContentType: "image/png",
		Data:        png,
	})
	if err != nil {
		t.Fatalf("SaveTurnAttachment: %v", err)
	}
	if saved.SessionID != privSession.ID || saved.TurnID != privTurn.ID {
		t.Fatalf("expected bound to (%s, %s), got (%s, %s)", privSession.ID, privTurn.ID, saved.SessionID, saved.TurnID)
	}
	if saved.CreatedBy != AssistantCreator {
		t.Fatalf("expected CreatedBy=%q, got %q", AssistantCreator, saved.CreatedBy)
	}
	if !saved.ExpiresAt.IsZero() {
		t.Fatalf("expected zero ExpiresAt for bound turn attachment, got %v", saved.ExpiresAt)
	}
	if saved.MediaType != "image/png" || saved.Filename != "calculator-app.png" {
		t.Fatalf("unexpected metadata: %+v", saved)
	}

	// Private session: creator can open with matching sessionID; bob and wrong sessionID get ErrNotFound.
	_, data, err := s.Open(ctx, scope, "alice", privSession.ID, saved.ID)
	if err != nil {
		t.Fatalf("Open private screenshot as creator: %v", err)
	}
	if !bytes.Equal(data, png) {
		t.Fatalf("Open returned unexpected bytes")
	}
	if _, _, err := s.Open(ctx, scope, "bob", privSession.ID, saved.ID); !errors.Is(err, assistantstore.ErrNotFound) {
		t.Fatalf("Open private screenshot as bob = %v, want ErrNotFound", err)
	}
	if _, _, err := s.Open(ctx, scope, "alice", "other-session", saved.ID); !errors.Is(err, assistantstore.ErrNotFound) {
		t.Fatalf("Open private screenshot with wrong sessionID = %v, want ErrNotFound", err)
	}

	// Assistant screenshots do not appear in user attachment listings and cannot be deleted by users.
	listed, err := s.List(ctx, scope, "alice", privSession.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range listed {
		if item.ID == saved.ID {
			t.Fatalf("assistant screenshot %s appeared in alice's user attachment list", saved.ID)
		}
	}
	if err := s.Delete(ctx, scope, "alice", saved.ID); !errors.Is(err, assistantstore.ErrNotFound) {
		t.Fatalf("Delete assistant screenshot as alice = %v, want ErrNotFound", err)
	}

	// Shared session: both alice and bob can open the assistant screenshot, while alice's user upload stays private.
	sharedSession, err := turns.CreateSession(ctx, assistant.Session{Scope: scope, CreatedBy: "alice", Visibility: assistant.VisibilityShared})
	if err != nil {
		t.Fatal(err)
	}
	sharedTurn, _, err := turns.CreateTurn(ctx, assistant.Turn{Cluster: scope.Cluster, SessionID: sharedSession.ID, Actor: "alice", Status: assistant.TurnRunning})
	if err != nil {
		t.Fatal(err)
	}
	sharedShot, err := s.SaveTurnAttachment(ctx, scope, sharedSession.ID, sharedTurn.ID, Upload{
		Filename:    "shared-app.png",
		ContentType: "image/png",
		Data:        png,
	})
	if err != nil {
		t.Fatalf("SaveTurnAttachment shared: %v", err)
	}
	for _, viewer := range []string{"alice", "bob"} {
		if _, got, err := s.Open(ctx, scope, viewer, sharedSession.ID, sharedShot.ID); err != nil || !bytes.Equal(got, png) {
			t.Fatalf("Open shared screenshot as %s: err=%v len=%d", viewer, err, len(got))
		}
	}
	userUpload, _, err := s.Upload(ctx, scope, "bob", Upload{Filename: "user.png", ContentType: "image/png", Data: png})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turns.BindAttachment(ctx, scope, userUpload.ID, sharedSession.ID, sharedTurn.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Open(ctx, scope, "alice", sharedSession.ID, userUpload.ID); !errors.Is(err, assistantstore.ErrNotFound) {
		t.Fatalf("Open bob's upload as alice = %v, want ErrNotFound", err)
	}

	// Reserved AssistantCreator identity is rejected on Upload.
	if _, _, err := s.Upload(ctx, scope, AssistantCreator, Upload{Filename: "spoof.png", ContentType: "image/png", Data: png}); !errors.Is(err, assistantstore.ErrInvalid) {
		t.Fatalf("Upload as AssistantCreator = %v, want ErrInvalid", err)
	}

	// Missing metadata or invalid image bytes fail.
	if _, err := s.SaveTurnAttachment(ctx, scope, "", privTurn.ID, Upload{Filename: "a.png", ContentType: "image/png", Data: png}); !errors.Is(err, assistantstore.ErrInvalid) {
		t.Fatalf("empty sessionID = %v, want ErrInvalid", err)
	}
	if _, err := s.SaveTurnAttachment(ctx, scope, privSession.ID, "", Upload{Filename: "a.png", ContentType: "image/png", Data: png}); !errors.Is(err, assistantstore.ErrInvalid) {
		t.Fatalf("empty turnID = %v, want ErrInvalid", err)
	}
	if _, err := s.SaveTurnAttachment(ctx, scope, privSession.ID, privTurn.ID, Upload{Filename: "a.png", ContentType: "image/png", Data: []byte("not-a-png")}); !errors.Is(err, assistantstore.ErrInvalid) {
		t.Fatalf("invalid png bytes = %v, want ErrInvalid", err)
	}
	if _, err := s.SaveTurnAttachment(ctx, scope, privSession.ID, privTurn.ID, Upload{Filename: "note.txt", ContentType: "text/plain", Data: []byte("hello")}); !errors.Is(err, assistantstore.ErrInvalid) {
		t.Fatalf("non-image turn attachment = %v, want ErrInvalid", err)
	}
}
