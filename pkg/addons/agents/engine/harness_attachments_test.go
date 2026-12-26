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

package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/repository"
	storememory "github.com/railgrid/railgrid/pkg/addons/agents/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	harnessruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	modelruntime "github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/model"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	assistantmemory "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store/memory"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/code/utils/objectstore"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

var testLowerInputIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

type countingBlobStore struct {
	objectstore.Backend
	gets atomic.Int64
}

func (c *countingBlobStore) Get(ctx context.Context, key string) ([]byte, error) {
	c.gets.Add(1)
	return c.Backend.Get(ctx, key)
}

type countingAttachmentStore struct {
	assistantstore.Store
	getAttachments atomic.Int64
}

func (c *countingAttachmentStore) GetAttachment(ctx context.Context, scope assistant.Scope, id string) (assistant.Attachment, error) {
	c.getAttachments.Add(1)
	return c.Store.GetAttachment(ctx, scope, id)
}

func TestHarnessInputID(t *testing.T) {
	if got := harnessruntime.InputFileID("att-abc123_0.1"); got != "att-abc123_0.1" {
		t.Fatalf("clean ID changed: %q", got)
	}
	idColon := harnessruntime.InputFileID("attachment:1:abc")
	idDash := harnessruntime.InputFileID("attachment-1-abc")
	if !testLowerInputIDPattern.MatchString(idColon) {
		t.Fatalf("sanitized ID invalid: %q", idColon)
	}
	if idColon == idDash {
		t.Fatalf("distinct IDs collided: %q == %q", idColon, idDash)
	}
	idLong := harnessruntime.InputFileID(strings.Repeat("x", 200))
	if len(idLong) > 128 || !testLowerInputIDPattern.MatchString(idLong) {
		t.Fatalf("long ID invalid: len=%d id=%q", len(idLong), idLong)
	}
	idLead := harnessruntime.InputFileID(":leading")
	if !testLowerInputIDPattern.MatchString(idLead) {
		t.Fatalf("leading non-alnum ID invalid: %q", idLead)
	}
	idUpper := harnessruntime.InputFileID("File1")
	idLower := harnessruntime.InputFileID("file1")
	if idUpper == idLower || !testLowerInputIDPattern.MatchString(idUpper) || !testLowerInputIDPattern.MatchString(idLower) {
		t.Fatalf("case-insensitive ID collision or invalid case: upper=%q lower=%q", idUpper, idLower)
	}
	sum := sha256.Sum256([]byte("x"))
	digest := "sha256:" + hex.EncodeToString(sum[:])
	if err := runner.ValidateInputFiles([]runner.InputFile{
		{ID: idUpper, Name: "a.txt", MediaType: "text/plain", Size: 1, Digest: digest},
		{ID: idLower, Name: "a.txt", MediaType: "text/plain", Size: 1, Digest: digest},
	}); err != nil {
		t.Fatalf("case-differing IDs failed ValidateInputFiles: %v", err)
	}
}

func TestSanitizeInputFilename(t *testing.T) {
	if got := sanitizeInputFilename("diagram.png"); got != "diagram.png" {
		t.Fatalf("clean filename changed: %q", got)
	}
	for in, want := range map[string]string{
		"a:b/c\\d\ne.txt": "a_b_c_d_e.txt",
		"trailing...":     "trailing",
		"notes\u00a0.":    "notes",
		"bad\xffname.txt": "bad_name.txt",
		"   ":             "attachment",
		"..":              "attachment",
		".":               "attachment",
	} {
		if got := sanitizeInputFilename(in); got != want {
			t.Errorf("sanitizeInputFilename(%q) = %q, want %q", in, got, want)
		}
	}
	longUTF8 := strings.Repeat("é", 150) + ".png"
	got := sanitizeInputFilename(longUTF8)
	if len(got) > 255 || !utf8.ValidString(got) || !strings.HasSuffix(got, ".png") {
		t.Fatalf("truncated UTF-8 filename invalid: len=%d valid=%v got=%q", len(got), utf8.ValidString(got), got)
	}
}

func TestHarnessPlanAttachments(t *testing.T) {
	ctx := context.Background()
	cluster := "root"
	kcp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	t.Cleanup(kcp.Close)

	agent := harnessAgent("coder")
	agent.Spec.WorkspacePermissions = agentsv1alpha1.WorkspaceAccessNone
	c := fakes.Client(agent)

	turns := &countingAttachmentStore{Store: assistantmemory.New()}
	blobs := &countingBlobStore{Backend: objectstore.NewMemory()}
	attSvc := &attachments.Service{Turns: turns, Blobs: blobs}
	adapter, err := New(Options{
		Hooks: &Hooks{
			Clusters:    fakes.Manager{C: c},
			Identities:  allowAllIdentities{},
			Store:       storememory.New(),
			Attachments: attSvc,
		},
		Store:          turns,
		KCP:            &rest.Config{Host: kcp.URL + "/clusters/" + cluster},
		HubExternalURL: "https://hub.example.test",
		Runtimes:       map[string]runtime.Runtime{harnessruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adapter.Close)

	scope := assistant.Scope{Cluster: cluster, OwnerKind: OwnerKind, Owner: agent.Name, OwnerUID: string(agent.UID)}
	sess, err := turns.CreateSession(ctx, assistant.Session{Scope: scope, ID: "s1", CreatedBy: "alice", Visibility: assistant.VisibilityPrivate})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turns.CreateSession(ctx, assistant.Session{Scope: scope, ID: "s2", CreatedBy: "alice", Visibility: assistant.VisibilityPrivate}); err != nil {
		t.Fatal(err)
	}

	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3}
	goBytes := []byte("package main\nfunc main() {}\n")
	binBytes := []byte{0x25, 'P', 'D', 'F', '-', '1', '.', '4', 0x00, 0xff}

	uploadAndBind := func(actor, sessionID, id, name, ct string, data []byte) assistant.Attachment {
		t.Helper()
		att, _, err := attSvc.Upload(ctx, scope, actor, attachments.Upload{
			ID: id, Filename: name, ContentType: ct, Data: data,
		})
		if err != nil {
			t.Fatalf("upload %s: %v", name, err)
		}
		bound, err := turns.BindAttachment(ctx, scope, att.ID, sessionID, "t1")
		if err != nil {
			t.Fatalf("bind %s: %v", name, err)
		}
		return bound
	}

	img1 := uploadAndBind("alice", "s1", "attachment:1:img1", "screenshot.png", "image/png", pngBytes)
	img2 := uploadAndBind("alice", "s1", "attachment:2:img2", "screenshot.png", "image/png", pngBytes)
	codeFile := uploadAndBind("alice", "s1", "att-go-1", "main:copy.go", "text/plain", goBytes)
	binFile := uploadAndBind("alice", "s1", "att-pdf-1", "report.pdf", "application/pdf", binBytes)
	bobsFile := uploadAndBind("bob", "s1", "att-bob-1", "secret.txt", "text/plain", []byte("bob"))
	otherSessFile := uploadAndBind("alice", "s2", "att-s2-1", "other.txt", "text/plain", []byte("other"))

	tp := &TurnPlan{
		Agent:     agent,
		Runtime:   agentsv1alpha1.RuntimeHarness,
		Harness:   agent.Spec.Runtime.Harness,
		Model:     "claude-sonnet",
		Workspace: c,
		Token:     func(context.Context) (string, time.Time, error) { return "token", time.Now().Add(time.Hour), nil },
	}

	makeTurnData := func(ids ...string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"attachments": ids})
		return raw
	}

	// 1. Fresh conversational turn stages image, text, opaque binary, and duplicate filename.
	turns.getAttachments.Store(0)
	blobs.gets.Store(0)
	tc := assistantengine.TurnContext{
		Session: sess,
		Turn:    assistant.Turn{ID: "t1", Cluster: cluster, SessionID: "s1", Trigger: "chat", Actor: "alice"},
		Input:   assistant.Item{Data: makeTurnData(img1.ID, img2.ID, codeFile.ID, binFile.ID)},
	}
	plan, err := adapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tc)
	if err != nil {
		t.Fatalf("harnessPlan with attachments: %v", err)
	}
	if got := turns.getAttachments.Load(); got != 4 {
		t.Fatalf("GetAttachment called %d times for 4 attachments, want 4 (single lookup per attachment)", got)
	}
	if got := blobs.gets.Load(); got != 4 {
		t.Fatalf("Blobs.Get called %d times for 4 attachments, want 4", got)
	}
	cfg := plan.RuntimeConfig.(harnessruntime.Config)
	if len(cfg.InputFiles) != 4 {
		t.Fatalf("got %d InputFiles, want 4", len(cfg.InputFiles))
	}
	var refs []runner.InputFile
	for i, f := range cfg.InputFiles {
		refs = append(refs, f.Reference)
		sum := sha256.Sum256(f.Data)
		if f.Reference.Digest != "sha256:"+hex.EncodeToString(sum[:]) {
			t.Fatalf("file %d digest mismatch: %q", i, f.Reference.Digest)
		}
	}
	if err := runner.ValidateInputFiles(refs); err != nil {
		t.Fatalf("ValidateInputFiles: %v", err)
	}
	if !bytes.Equal(cfg.InputFiles[0].Data, pngBytes) || !bytes.Equal(cfg.InputFiles[2].Data, goBytes) || !bytes.Equal(cfg.InputFiles[3].Data, binBytes) {
		t.Fatalf("file data mismatch")
	}
	if cfg.InputFiles[0].Reference.ID == cfg.InputFiles[1].Reference.ID {
		t.Fatalf("duplicate filenames shared runner ID: %q", cfg.InputFiles[0].Reference.ID)
	}
	if cfg.InputFiles[2].Reference.Name != "main_copy.go" {
		t.Fatalf("expected sanitized filename main_copy.go, got %q", cfg.InputFiles[2].Reference.Name)
	}
	if strings.Contains(strings.Join(plan.System, "\n"), "untrusted user-provided data") {
		t.Fatalf("untrusted-data notice should live in TurnInstructions, not session-invariant plan.System: %v", plan.System)
	}
	if !strings.Contains(strings.Join(cfg.TurnInstructions, "\n"), "untrusted user-provided data") {
		t.Fatalf("missing untrusted-data prompt instruction in TurnInstructions: %v", cfg.TurnInstructions)
	}

	// 2a. Pre-checkpoint crash retry (Resuming=true, HasCheckpoint=false) still loads attachments.
	turns.getAttachments.Store(0)
	blobs.gets.Store(0)
	tcRetry := tc
	tcRetry.Resuming = true
	tcRetry.HasCheckpoint = false
	planRetry, err := adapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tcRetry)
	if err != nil {
		t.Fatalf("harnessPlan pre-checkpoint retry: %v", err)
	}
	if len(planRetry.RuntimeConfig.(harnessruntime.Config).InputFiles) != 4 {
		t.Fatalf("expected 4 InputFiles on pre-checkpoint retry, got %d", len(planRetry.RuntimeConfig.(harnessruntime.Config).InputFiles))
	}
	if got := turns.getAttachments.Load(); got != 4 {
		t.Fatalf("pre-checkpoint retry GetAttachment called %d times, want 4", got)
	}

	// 2b. Post-checkpoint resume (Resuming=true, HasCheckpoint=true) skips attachment loading.
	turns.getAttachments.Store(0)
	blobs.gets.Store(0)
	tcResume := tc
	tcResume.Resuming = true
	tcResume.HasCheckpoint = true
	planResume, err := adapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tcResume)
	if err != nil {
		t.Fatalf("harnessPlan resume: %v", err)
	}
	if len(planResume.RuntimeConfig.(harnessruntime.Config).InputFiles) != 0 {
		t.Fatalf("expected no InputFiles on post-checkpoint resume")
	}
	if got := blobs.gets.Load(); got != 0 {
		t.Fatalf("post-checkpoint resume read %d blobs, want 0", got)
	}

	// 3. Reject attachment uploaded by someone else.
	tcBob := tc
	tcBob.Input.Data = makeTurnData(bobsFile.ID)
	if _, err := adapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tcBob); err == nil {
		t.Fatal("expected error for another user's attachment")
	}

	// 4. Reject attachment bound to another session.
	tcOtherSess := tc
	tcOtherSess.Input.Data = makeTurnData(otherSessFile.ID)
	if _, err := adapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tcOtherSess); err == nil {
		t.Fatal("expected error for attachment from another session")
	}

	// 5. Missing hooks.Attachments fails explicitly.
	noAttAdapter, err := New(Options{
		Hooks:          &Hooks{Clusters: fakes.Manager{C: c}, Identities: allowAllIdentities{}, Store: storememory.New()},
		Store:          turns,
		KCP:            &rest.Config{Host: kcp.URL + "/clusters/" + cluster},
		HubExternalURL: "https://hub.example.test",
		Runtimes:       map[string]runtime.Runtime{harnessruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(noAttAdapter.Close)
	if _, err := noAttAdapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tc); err == nil {
		t.Fatal("expected error when hooks.Attachments is nil")
	}

	// 6. Repository runs do not load chat attachments.
	repoRun := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{Name: "repo-run-1"},
		Spec: agentsv1alpha1.RunSpec{
			Repository: &agentsv1alpha1.RunRepository{RepositoryRef: "app", BaseCommit: strings.Repeat("a", 40)},
		},
	}
	if err := c.Create(ctx, repoRun); err != nil {
		t.Fatal(err)
	}
	tcRepo := tc
	tcRepo.Turn.ClientRequestID = "run/repo-run-1"
	tcRepo.Turn.Trigger = agentsv1alpha1.RunTriggerAPI
	repoAdapter, err := New(Options{
		Hooks: &Hooks{
			Clusters:     fakes.Manager{C: c},
			Identities:   allowAllIdentities{},
			Store:        storememory.New(),
			Attachments:  attSvc,
			Repositories: &fakeRepoHook{},
		},
		Store:          turns,
		KCP:            &rest.Config{Host: kcp.URL + "/clusters/" + cluster},
		HubExternalURL: "https://hub.example.test",
		Runtimes:       map[string]runtime.Runtime{harnessruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(repoAdapter.Close)
	// Confirm repositoryRun ignores attachments even if input carries one.
	if repoRun.Spec.Repository != nil {
		planRepo, err := repoAdapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tcRepo)
		if err != nil {
			t.Fatalf("harnessPlan repo: %v", err)
		}
		if len(planRepo.RuntimeConfig.(harnessruntime.Config).InputFiles) != 0 {
			t.Fatalf("expected no InputFiles on repository run")
		}
	}

	// 7. Metadata pre-check rejects wrong-session or over-budget turns before any blob read.
	countBlobs := &countingBlobStore{Backend: objectstore.NewMemory()}
	precheckAtt := &attachments.Service{Turns: turns, Blobs: countBlobs}
	precheckAdapter, err := New(Options{
		Hooks: &Hooks{
			Clusters:    fakes.Manager{C: c},
			Identities:  allowAllIdentities{},
			Store:       storememory.New(),
			Attachments: precheckAtt,
		},
		Store:          turns,
		KCP:            &rest.Config{Host: kcp.URL + "/clusters/" + cluster},
		HubExternalURL: "https://hub.example.test",
		Runtimes:       map[string]runtime.Runtime{harnessruntime.Name: modelruntime.New(modelruntime.Options{})},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(precheckAdapter.Close)

	// Cross-session attachment rejected with 0 blob reads.
	if _, err := precheckAdapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tcOtherSess); err == nil {
		t.Fatal("expected pre-check error for cross-session attachment")
	}
	if got := countBlobs.gets.Load(); got != 0 {
		t.Fatalf("cross-session pre-check read %d blobs, want 0", got)
	}

	// Aggregate size over MaxBytesPerTurn rejected with 0 blob reads.
	var bigIDs []string
	for _, suffix := range []string{"1", "2", "3"} {
		id := "att-big-" + suffix
		if _, err := turns.PutAttachment(ctx, assistant.Attachment{
			Scope: scope, ID: id, CreatedBy: "alice", SessionID: "s1",
			Filename: "big-" + suffix + ".bin", MediaType: "application/octet-stream",
			Size: 20 << 20, SHA256: strings.Repeat("a", 64), BlobRef: "unused/" + id,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := turns.BindAttachment(ctx, scope, id, "s1", "t1"); err != nil {
			t.Fatal(err)
		}
		bigIDs = append(bigIDs, id)
	}
	tcBig := tc
	tcBig.Input.Data = makeTurnData(bigIDs...)
	if _, err := precheckAdapter.harnessPlan(ctx, tools.Workspace{Cluster: cluster}, tp, tcBig); err == nil {
		t.Fatal("expected pre-check error for aggregate size over MaxBytesPerTurn")
	}
	if got := countBlobs.gets.Load(); got != 0 {
		t.Fatalf("over-budget pre-check read %d blobs, want 0", got)
	}
}

type fakeRepoHook struct{}

func (*fakeRepoHook) Prepare(context.Context, *rest.Config, *agentsv1alpha1.Run) (*harnessruntime.Repository, error) {
	return &harnessruntime.Repository{RepositoryID: "app", BaseCommit: strings.Repeat("a", 40)}, nil
}

func (*fakeRepoHook) Settle(context.Context, client.Client, string, *agentsv1alpha1.Run, assistant.Turn) (repository.Settlement, error) {
	return repository.Settlement{}, nil
}
