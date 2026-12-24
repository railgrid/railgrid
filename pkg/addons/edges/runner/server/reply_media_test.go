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

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

var (
	testPNGBytes  = append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte("png-data")...)
	testJPEGBytes = append([]byte{0xff, 0xd8, 0xff, 0xe0}, []byte("jpeg-data")...)
	testWebPBytes = append([]byte("RIFF\x10\x00\x00\x00WEBP"), []byte("webp-data")...)
)

func TestExportReplyMediaRootsAndSafety(t *testing.T) {
	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	workdir := filepath.Join(base, "workdir")
	extraDir := filepath.Join(base, "extra")
	brainDir := filepath.Join(base, "home", ".gemini", "antigravity-cli", "brain")
	sessBrain := filepath.Join(brainDir, "sess-1")
	freshSubBrain := filepath.Join(brainDir, "sub-fresh")
	staleSubBrain := filepath.Join(brainDir, "sub-stale")
	outsideDir := filepath.Join(base, "outside")
	for _, d := range []string{workdir, filepath.Join(workdir, ".git"), extraDir, sessBrain, freshSubBrain, staleSubBrain, outsideDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	writeFile := func(p string, data []byte) {
		t.Helper()
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	launchStart := time.Now().Add(-5 * time.Second)
	writeFile(filepath.Join(workdir, "rel.png"), testPNGBytes)
	writeFile(filepath.Join(workdir, "abs space.webp"), testWebPBytes)
	writeFile(filepath.Join(workdir, ".git", "hidden.png"), testPNGBytes)
	writeFile(filepath.Join(workdir, "fake.png"), []byte("not really a png"))
	writeFile(filepath.Join(workdir, "vector.svg"), []byte("<svg></svg>"))
	writeFile(filepath.Join(extraDir, "extra.jpg"), testJPEGBytes)
	writeFile(filepath.Join(sessBrain, "cat.jpg"), testJPEGBytes)
	writeFile(filepath.Join(freshSubBrain, "fresh.png"), testPNGBytes)
	stalePath := filepath.Join(staleSubBrain, "stale.png")
	writeFile(stalePath, testPNGBytes)
	oldTime := launchStart.Add(-1 * time.Hour)
	if err := os.Chtimes(stalePath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	outsidePath := filepath.Join(outsideDir, "secret.png")
	writeFile(outsidePath, testPNGBytes)
	if err := os.Symlink(outsidePath, filepath.Join(workdir, "link.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(workdir, "linkdir")); err != nil {
		t.Fatal(err)
	}
	oversizePath := filepath.Join(workdir, "huge.png")
	oversize := make([]byte, runner.MaxReplyMediaItemBytes+1)
	copy(oversize, testPNGBytes)
	writeFile(oversizePath, oversize)

	fileURI := (&url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(workdir, "abs space.webp"))}).String()
	reply := fmt.Sprintf(
		"![rel](rel.png)\n"+
			"![dup](%s)\n"+
			"![uri](%s)\n"+
			"![extra](%s)\n"+
			"![cat](%s)\n"+
			"![fresh](%s)\n"+
			"![stale](%s)\n"+
			"![outside](%s)\n"+
			"![trav](../outside/secret.png)\n"+
			"![git](.git/hidden.png)\n"+
			"![symlink](link.png)\n"+
			"![dirlink](linkdir/secret.png)\n"+
			"![fake](fake.png)\n"+
			"![svg](vector.svg)\n"+
			"![huge](huge.png)\n"+
			"![remote](https://example.com/ok.png)\n",
		filepath.Join(workdir, "rel.png"),
		fileURI,
		filepath.Join(extraDir, "extra.jpg"),
		filepath.Join(sessBrain, "cat.jpg"),
		filepath.Join(freshSubBrain, "fresh.png"),
		stalePath,
		outsidePath,
	)

	items := exportReplyMedia(Config{StateDir: stateDir}, "att-1", reply, replyMediaRoots{
		Workdir:         workdir,
		AdditionalDirs:  []string{extraDir},
		MediaRoots:      []string{sessBrain},
		MediaFreshRoots: []harness.MediaFreshRoot{{Dir: brainDir, NotBefore: launchStart}},
	})
	if len(items) != 6 {
		t.Fatalf("got %d artifacts (want 5 images + 1 manifest): %+v", len(items), items)
	}
	manifestArt := items[len(items)-1]
	if manifestArt.artifact.Name != runner.ReplyMediaManifestName {
		t.Fatalf("last artifact = %q, want %q", manifestArt.artifact.Name, runner.ReplyMediaManifestName)
	}
	manifestBytes, err := readImmutableArtifact(manifestArt.path, manifestArt.artifact)
	if err != nil {
		t.Fatal(err)
	}
	var manifest runner.ReplyMediaManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Version != runner.ReplyMediaManifestVersion || len(manifest.Items) != 5 {
		t.Fatalf("manifest = %+v", manifest)
	}
	if len(manifest.Items[0].Sources) != 2 || manifest.Items[0].MediaType != "image/png" {
		t.Fatalf("expected deduplicated rel.png with 2 sources, got %+v", manifest.Items[0])
	}
	if manifest.Items[1].MediaType != "image/webp" || manifest.Items[1].Filename != "abs space.webp" {
		t.Fatalf("expected file:// webp item, got %+v", manifest.Items[1])
	}
	if manifest.Items[2].Filename != "extra.jpg" || manifest.Items[2].MediaType != "image/jpeg" {
		t.Fatalf("expected extra.jpg, got %+v", manifest.Items[2])
	}
	if manifest.Items[3].Filename != "cat.jpg" || manifest.Items[4].Filename != "fresh.png" {
		t.Fatalf("expected cat.jpg and fresh.png, got %+v", manifest.Items[3:])
	}
}

func TestExportReplyMediaItemCap(t *testing.T) {
	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	workdir := filepath.Join(base, "workdir")
	if err := os.MkdirAll(workdir, 0o700); err != nil {
		t.Fatal(err)
	}
	var reply string
	for i := 0; i < runner.MaxReplyMediaItems+3; i++ {
		name := fmt.Sprintf("img-%d.png", i)
		if err := os.WriteFile(filepath.Join(workdir, name), append(append([]byte(nil), testPNGBytes...), byte(i)), 0o600); err != nil {
			t.Fatal(err)
		}
		reply += fmt.Sprintf("![%d](%s)\n", i, name)
	}
	items := exportReplyMedia(Config{StateDir: stateDir}, "att-cap", reply, replyMediaRoots{Workdir: workdir})
	if len(items) != runner.MaxReplyMediaItems+1 {
		t.Fatalf("got %d artifacts, want %d images + 1 manifest", len(items), runner.MaxReplyMediaItems)
	}
}

func TestRunnerConversationalReplyMediaEndToEnd(t *testing.T) {
	brainDir := filepath.Join(t.TempDir(), "brain", "sess-e2e")
	if err := os.MkdirAll(brainDir, 0o700); err != nil {
		t.Fatal(err)
	}
	catPath := filepath.Join(brainDir, "cat.jpg")
	if err := os.WriteFile(catPath, testJPEGBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	adapter := &fakeAdapter{
		run: func(_ context.Context, _ harness.Launch, _ harness.Emit) (harness.Result, error) {
			return harness.Result{
				Phase:      string(runner.PhaseCompleted),
				SessionID:  "sess-e2e",
				Final:      fmt.Sprintf("Here is your cat:\n\n![Generated cat](%s)", catPath),
				MediaRoots: []string{brainDir},
			}, nil
		},
	}
	r := newTestRunner(t, adapter, "", "")
	req := runner.StartRequest{
		ProtocolVersion:   runner.ProtocolVersion,
		RequestID:         "req-media-1",
		TaskID:            "task-media-1",
		AttemptID:         "att-media-1",
		AttemptEpoch:      1,
		WorkspaceID:       "ws-media-1",
		HarnessCredential: &runner.HarnessCredential{Kind: string(harness.CredentialCodexAuth), Value: "tok"},
		Instructions:      "Generate a cat",
		ApprovedInput:     json.RawMessage(`{"provenance":{"cluster":"c1","owner":"helper","turnID":"t1"}}`),
	}
	receipt, err := r.Start(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	waitForPhase(t, r, receipt.AttemptID, runner.PhaseCompleted)
	got, err := r.Inspect(t.Context(), receipt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Artifacts) != 2 {
		t.Fatalf("got %d artifacts, want 1 image + 1 manifest: %+v", len(got.Artifacts), got.Artifacts)
	}
	var manifestArt, imgArt runner.Artifact
	for _, a := range got.Artifacts {
		if a.Name == runner.ReplyMediaManifestName {
			manifestArt = a
		} else {
			imgArt = a
		}
	}
	if manifestArt.ID == "" || imgArt.ID == "" {
		t.Fatalf("missing manifest or image artifact: %+v", got.Artifacts)
	}

	// Serve image via HTTP artifact endpoint.
	rr := httptest.NewRecorder()
	httpReq := httptest.NewRequest(http.MethodGet, "/runner/v1/attempts/"+got.AttemptID+"/artifacts/"+imgArt.ID, nil)
	httpReq.Header.Set("Authorization", "Bearer "+r.cfg.Token)
	r.serveHTTP(rr, httpReq)
	if rr.Code != http.StatusOK || !bytes.Equal(rr.Body.Bytes(), testJPEGBytes) {
		t.Fatalf("serveArtifact: code=%d body=%q", rr.Code, rr.Body.Bytes())
	}

	// Verify retention drops reply-media artifacts too.
	r.mu.Lock()
	dropped := r.dropAttemptLocked(got.AttemptID)
	r.mu.Unlock()
	if len(dropped) == 0 || len(r.state.Artifacts) != 0 {
		t.Fatalf("expected dropAttemptLocked to clear reply-media artifacts, dropped=%v remaining=%+v", dropped, r.state.Artifacts)
	}
}

func TestRunnerRepositoryRunSkipsReplyMedia(t *testing.T) {
	source, commit := testGitSource(t)
	adapter := &fakeAdapter{
		run: func(_ context.Context, l harness.Launch, _ harness.Emit) (harness.Result, error) {
			imgPath := filepath.Join(l.Workdir, "cat.png")
			if err := os.WriteFile(imgPath, testPNGBytes, 0o600); err != nil {
				return harness.Result{}, err
			}
			return harness.Result{
				Phase: string(runner.PhaseCompleted),
				Final: "![cat](cat.png)",
			}, nil
		},
	}
	r := newTestRunner(t, adapter, source, commit)
	req := testStartRequest(commit)
	req.ExportGitResult = true
	receipt, err := r.Start(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	waitForPhase(t, r, receipt.AttemptID, runner.PhaseCompleted)
	got, err := r.Inspect(t.Context(), receipt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range got.Artifacts {
		if a.Name == runner.ReplyMediaManifestName {
			t.Fatalf("repository run must not emit %s: %+v", runner.ReplyMediaManifestName, got.Artifacts)
		}
	}
}
