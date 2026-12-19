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

package engine_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/blobs"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

func TestHarnessInputFilesFromChatAttachments(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.Runtime = agentsv1alpha1.AgentRuntime{Type: agentsv1alpha1.RuntimeHarness, Harness: &agentsv1alpha1.AgentHarnessRuntime{
			EdgeRef:  agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
			ModelRef: agentsv1alpha1.LocalObjectReference{Name: "sonnet"},
		}}
	}))
	blobDir, err := blobs.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	attSvc := &attachments.Service{Turns: f.turns, Blobs: blobDir}
	f.hooks.Attachments = attSvc

	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: "Agent", Owner: "helper", OwnerUID: "agent-uid"}
	alice := assistant.Viewer{User: "alice", System: true}
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}

	own, _, err := attSvc.Upload(context.Background(), scope, "alice", attachments.Upload{
		Filename:    "shot.png",
		ContentType: "image/png",
		Data:        pngBytes,
	})
	if err != nil {
		t.Fatalf("upload own: %v", err)
	}
	colonID := "attachment:1797704281163:phzul51bbvg"
	trailing, _, err := attSvc.Upload(context.Background(), scope, "alice", attachments.Upload{
		ID:          colonID,
		Filename:    "report .",
		ContentType: "text/plain",
		Data:        []byte("hello"),
	})
	if err != nil {
		t.Fatalf("upload trailing: %v", err)
	}
	foreign, _, err := attSvc.Upload(context.Background(), scope, "bob", attachments.Upload{
		Filename:    "secret.png",
		ContentType: "image/png",
		Data:        pngBytes,
	})
	if err != nil {
		t.Fatalf("upload foreign: %v", err)
	}

	sess, err := f.adapter.Engine().CreateSession(context.Background(), scope, alice, assistantengine.SessionSpec{
		ID:         "chat-att-1",
		Visibility: assistant.VisibilityShared,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	rawData, _ := json.Marshal(map[string]any{"attachments": []string{own.ID, trailing.ID, foreign.ID, "missing-id", own.ID}})
	if _, err := f.adapter.Engine().StartTurn(context.Background(), scope, alice, sess.ID, assistantengine.TurnRequest{
		Trigger: "chat",
		Content: "What is in this screenshot?",
		Data:    rawData,
	}); err != nil {
		t.Fatalf("StartTurn: %v", err)
	}

	var cfg harness.Config
	select {
	case cfg = <-f.harnessConfigs:
	default:
		waitFor(t, func() bool { return len(f.harnessConfigs) > 0 })
		cfg = <-f.harnessConfigs
	}
	if len(cfg.InputFiles) != 0 || cfg.LoadInputFiles == nil {
		t.Fatalf("expected lazy LoadInputFiles only, got InputFiles=%d LoadInputFiles=%v", len(cfg.InputFiles), cfg.LoadInputFiles != nil)
	}
	inputFiles, err := cfg.LoadInputFiles(context.Background())
	if err != nil {
		t.Fatalf("LoadInputFiles: %v", err)
	}
	if len(inputFiles) != 2 {
		t.Fatalf("InputFiles = %d (%+v), want 2 (own attachments only, deduplicated)", len(inputFiles), inputFiles)
	}
	got := inputFiles[0]
	if got.Reference.ID != own.ID || got.Reference.Name != "shot.png" || got.Reference.MediaType != "image/png" ||
		!strings.HasPrefix(got.Reference.Digest, "sha256:") || !bytes.Equal(got.Data, pngBytes) {
		t.Fatalf("unexpected InputFile[0]: %+v", got.Reference)
	}
	gotTrailing := inputFiles[1]
	if !strings.HasPrefix(gotTrailing.Reference.ID, "att-") || strings.Contains(gotTrailing.Reference.ID, ":") ||
		gotTrailing.Reference.Name != "report" || strings.Contains(gotTrailing.Reference.Name, ":") {
		t.Fatalf("unexpected InputFile[1] for colon ID + trailing space-dot filename: %+v", gotTrailing.Reference)
	}
	if err := runner.ValidateInputFiles([]runner.InputFile{got.Reference, gotTrailing.Reference}); err != nil {
		t.Fatalf("ValidateInputFiles rejected generated InputFiles: %v", err)
	}
}

func TestHarnessInputFilesUnicodeSpaceAndCaseCollision(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.Runtime = agentsv1alpha1.AgentRuntime{Type: agentsv1alpha1.RuntimeHarness, Harness: &agentsv1alpha1.AgentHarnessRuntime{
			EdgeRef:  agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
			ModelRef: agentsv1alpha1.LocalObjectReference{Name: "sonnet"},
		}}
	}))
	blobDir, err := blobs.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	attSvc := &attachments.Service{Turns: f.turns, Blobs: blobDir}
	f.hooks.Attachments = attSvc

	scope := assistant.Scope{Cluster: fakes.Cluster, OwnerKind: "Agent", Owner: "helper", OwnerUID: "agent-uid"}
	alice := assistant.Viewer{User: "alice", System: true}
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}

	a1, _, err := attSvc.Upload(context.Background(), scope, "alice", attachments.Upload{
		ID:          "Img-1",
		Filename:    "Screenshot\u202f.",
		ContentType: "image/png",
		Data:        pngBytes,
	})
	if err != nil {
		t.Fatal(err)
	}
	a2, _, err := attSvc.Upload(context.Background(), scope, "alice", attachments.Upload{
		ID:          "img-1",
		Filename:    "Screenshot\u202f.",
		ContentType: "image/png",
		Data:        pngBytes,
	})
	if err != nil {
		t.Fatal(err)
	}
	a3, _, err := attSvc.Upload(context.Background(), scope, "alice", attachments.Upload{
		ID:          "att-1.",
		Filename:    "...",
		ContentType: "application/octet-stream",
		Data:        []byte("opaque"),
	})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := f.adapter.Engine().CreateSession(context.Background(), scope, alice, assistantengine.SessionSpec{
		ID:         "chat-att-2",
		Visibility: assistant.VisibilityShared,
	})
	if err != nil {
		t.Fatal(err)
	}
	rawData, _ := json.Marshal(map[string]any{"attachments": []string{a1.ID, a2.ID, a3.ID}})
	if _, err := f.adapter.Engine().StartTurn(context.Background(), scope, alice, sess.ID, assistantengine.TurnRequest{
		Trigger: "chat",
		Content: "Check both screenshots",
		Data:    rawData,
	}); err != nil {
		t.Fatal(err)
	}
	var cfg harness.Config
	select {
	case cfg = <-f.harnessConfigs:
	default:
		waitFor(t, func() bool { return len(f.harnessConfigs) > 0 })
		cfg = <-f.harnessConfigs
	}
	if len(cfg.InputFiles) != 0 || cfg.LoadInputFiles == nil {
		t.Fatalf("expected lazy LoadInputFiles only, got InputFiles=%d LoadInputFiles=%v", len(cfg.InputFiles), cfg.LoadInputFiles != nil)
	}
	inputFiles, err := cfg.LoadInputFiles(context.Background())
	if err != nil {
		t.Fatalf("LoadInputFiles: %v", err)
	}
	if len(inputFiles) != 3 {
		t.Fatalf("InputFiles = %d, want 3", len(inputFiles))
	}
	if strings.EqualFold(inputFiles[0].Reference.ID, inputFiles[1].Reference.ID) {
		t.Fatalf("case-only ID collision was not disambiguated: %+v vs %+v", inputFiles[0].Reference, inputFiles[1].Reference)
	}
	if inputFiles[0].Reference.Name != "Screenshot" {
		t.Fatalf("Unicode space+dot filename not trimmed: %q", inputFiles[0].Reference.Name)
	}
	if strings.HasSuffix(inputFiles[2].Reference.Name, ".") || inputFiles[2].Reference.Name != "attachment-att-1" {
		t.Fatalf("trailing-dot ID fallback = %q, want %q", inputFiles[2].Reference.Name, "attachment-att-1")
	}
	if err := runner.ValidateInputFiles([]runner.InputFile{inputFiles[0].Reference, inputFiles[1].Reference, inputFiles[2].Reference}); err != nil {
		t.Fatalf("ValidateInputFiles rejected disambiguated files: %v", err)
	}
}
