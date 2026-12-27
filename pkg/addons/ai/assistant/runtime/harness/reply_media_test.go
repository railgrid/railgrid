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

package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner/dispatch"
)

type mediaFakeRunner struct {
	*fakeRunner
	artifacts map[string][]byte
	corruptID string
}

func (m *mediaFakeRunner) Artifact(_ context.Context, _, artifactID string, w io.Writer) (runner.Artifact, error) {
	data, ok := m.artifacts[artifactID]
	if !ok {
		return runner.Artifact{}, errors.New("artifact not found")
	}
	if artifactID == m.corruptID {
		data = append([]byte("bad"), data...)
	}
	if _, err := w.Write(data); err != nil {
		return runner.Artifact{}, err
	}
	sum := sha256.Sum256(data)
	return runner.Artifact{
		ID:     artifactID,
		Digest: "sha256:" + hex.EncodeToString(sum[:]),
		Length: int64(len(data)),
	}, nil
}

func makeArt(id, name, mediaType string, data []byte) runner.Artifact {
	sum := sha256.Sum256(data)
	return runner.Artifact{
		ID:        id,
		Name:      name,
		Digest:    "sha256:" + hex.EncodeToString(sum[:]),
		Length:    int64(len(data)),
		MediaType: mediaType,
	}
}

func TestImportReplyMediaRewritesMarkdownAndDegradesGracefully(t *testing.T) {
	catPath := "/home/tarkin/.railgrid/edges/brain/1e95b02d/cat.jpg"
	badPath := "/home/tarkin/.railgrid/edges/brain/1e95b02d/bad.png"
	jpg := append([]byte{0xff, 0xd8, 0xff, 0xe0}, []byte("cat-jpeg")...)
	png := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte("bad-png")...)

	imgArt := makeArt("art-cat", "reply-media-1", "image/jpeg", jpg)
	badArt := makeArt("art-bad", "reply-media-2", "image/png", png)
	manifestBytes, err := json.Marshal(runner.ReplyMediaManifest{
		Version: runner.ReplyMediaManifestVersion,
		Items: []runner.ReplyMediaItem{
			{ArtifactID: imgArt.ID, Filename: "cat.jpg", MediaType: "image/jpeg", Digest: imgArt.Digest, Size: imgArt.Length, Sources: []string{catPath}},
			{ArtifactID: badArt.ID, Filename: "bad.png", MediaType: "image/png", Digest: badArt.Digest, Size: badArt.Length, Sources: []string{badPath}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	manifestArt := makeArt("art-manifest", runner.ReplyMediaManifestName, "application/json", manifestBytes)
	finalReply := "Here it is:\n\n![Generated cat](" + catPath + ")\n\n![Corrupt](" + badPath + ")"
	resJSON, _ := json.Marshal(map[string]any{"type": "result", "result": finalReply})

	f := &mediaFakeRunner{
		fakeRunner: &fakeRunner{
			receipt: runner.Receipt{
				AttemptID: "t1", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1",
				Artifacts: []runner.Artifact{imgArt, badArt, manifestArt},
			},
			events: []runner.Event{
				event(1, runner.EventProgress, finalReply, string(resJSON)),
				event(2, runner.EventCompleted, "", ""),
			},
		},
		artifacts: map[string][]byte{
			imgArt.ID:      jpg,
			badArt.ID:      png,
			manifestArt.ID: manifestBytes,
		},
		corruptID: badArt.ID,
	}

	var stored []OutputImage
	in := input("draw a cat", nil)
	cfg := in.Config.(Config)
	cfg.StoreOutputImage = func(_ context.Context, img OutputImage) (string, error) {
		stored = append(stored, img)
		return "out-cat123", nil
	}
	in.Config = cfg

	rt := New(Options{NewRunner: func(Config) (dispatch.Runner, error) { return f, nil }})
	s := &sink{}
	out, err := rt.Start(context.Background(), turnOf("t1"), in, s)
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("Start = %+v, %v", out, err)
	}
	if len(stored) != 1 || stored[0].Filename != "cat.jpg" || stored[0].MediaType != "image/jpeg" {
		t.Fatalf("stored = %+v", stored)
	}
	want := "Here it is:\n\n![Generated cat](railgrid-attachment://out-cat123)\n\n![Corrupt](" + badPath + ")"
	if out.Final != want {
		t.Fatalf("out.Final = %q, want %q", out.Final, want)
	}
	if len(s.messages) == 0 || s.messages[len(s.messages)-1].Content != want {
		t.Fatalf("sink message = %+v, want %q", s.messages, want)
	}

	// Store failure must not fail the turn.
	inFail := input("draw a cat", nil)
	cfgFail := inFail.Config.(Config)
	cfgFail.StoreOutputImage = func(context.Context, OutputImage) (string, error) {
		return "", errors.New("blob store down")
	}
	inFail.Config = cfgFail
	sFail := &sink{}
	outFail, err := rt.Start(context.Background(), turnOf("t1"), inFail, sFail)
	if err != nil || outFail.Status != runtime.StatusCompleted || outFail.Final != finalReply {
		t.Fatalf("store failure should degrade gracefully: out=%+v err=%v", outFail, err)
	}

	// Repository run must never invoke StoreOutputImage.
	calledRepo := false
	inRepo := input("draw a cat", nil)
	cfgRepo := inRepo.Config.(Config)
	cfgRepo.Repository = &Repository{RepositoryID: "repo-1", BaseCommit: "0123456789012345678901234567890123456789", Source: &runner.RepositorySource{RemoteURL: "https://example.com/r.git"}}
	cfgRepo.StoreOutputImage = func(context.Context, OutputImage) (string, error) {
		calledRepo = true
		return "out-nope", nil
	}
	inRepo.Config = cfgRepo
	sRepo := &sink{}
	if _, err := rt.Start(context.Background(), turnOf("t1"), inRepo, sRepo); err != nil {
		t.Fatalf("repo run: %v", err)
	}
	if calledRepo {
		t.Fatal("repository run must not invoke StoreOutputImage")
	}
}

func TestImportReplyMediaAppendsLinkOnlyImageOnce(t *testing.T) {
	workCat := "file:///work/cat.jpg"
	brainCat := "file:///home/user/.gemini/antigravity-cli/brain/sess-1/cozy_tabby.jpg"
	jpg := append([]byte{0xff, 0xd8, 0xff, 0xe0}, []byte("cat-jpeg-link")...)

	imgArt := makeArt("art-cat", "reply-media-1", "image/jpeg", jpg)
	manifestBytes, err := json.Marshal(runner.ReplyMediaManifest{
		Version: runner.ReplyMediaManifestVersion,
		Items: []runner.ReplyMediaItem{
			{
				ArtifactID: imgArt.ID,
				Filename:   "cat.jpg",
				MediaType:  "image/jpeg",
				Digest:     imgArt.Digest,
				Size:       imgArt.Length,
				Sources:    []string{workCat, brainCat},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	manifestArt := makeArt("art-manifest", runner.ReplyMediaManifestName, "application/json", manifestBytes)
	finalReply := "Here's your cat picture:\n\n- Workspace copy: [cat.jpg](" + workCat + ")\n- Artifact original: [cozy_tabby.jpg](" + brainCat + ")"
	resJSON, _ := json.Marshal(map[string]any{"type": "result", "result": finalReply})

	f := &mediaFakeRunner{
		fakeRunner: &fakeRunner{
			receipt: runner.Receipt{
				AttemptID: "t-link", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1",
				Artifacts: []runner.Artifact{imgArt, manifestArt},
			},
			events: []runner.Event{
				event(1, runner.EventProgress, finalReply, string(resJSON)),
				event(2, runner.EventCompleted, "", ""),
			},
		},
		artifacts: map[string][]byte{
			imgArt.ID:      jpg,
			manifestArt.ID: manifestBytes,
		},
	}

	in := input("draw a cat", nil)
	cfg := in.Config.(Config)
	cfg.StoreOutputImage = func(context.Context, OutputImage) (string, error) {
		return "out-cat-link", nil
	}
	in.Config = cfg

	rt := New(Options{NewRunner: func(Config) (dispatch.Runner, error) { return f, nil }})
	s := &sink{}
	out, err := rt.Start(context.Background(), turnOf("t-link"), in, s)
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("Start = %+v, %v", out, err)
	}
	want := finalReply + "\n\n![cat.jpg](railgrid-attachment://out-cat-link)"
	if out.Final != want {
		t.Fatalf("out.Final = %q, want %q", out.Final, want)
	}

	// Manifest items containing only empty sources must be skipped without calling StoreOutputImage.
	emptySrcBytes, err := json.Marshal(runner.ReplyMediaManifest{
		Version: runner.ReplyMediaManifestVersion,
		Items: []runner.ReplyMediaItem{
			{
				ArtifactID: imgArt.ID,
				Filename:   "cat.jpg",
				MediaType:  "image/jpeg",
				Digest:     imgArt.Digest,
				Size:       imgArt.Length,
				Sources:    []string{""},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	emptyManifestArt := makeArt("art-manifest-empty", runner.ReplyMediaManifestName, "application/json", emptySrcBytes)
	fEmpty := &mediaFakeRunner{
		fakeRunner: &fakeRunner{
			receipt: runner.Receipt{
				AttemptID: "t-empty", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1",
				Artifacts: []runner.Artifact{imgArt, emptyManifestArt},
			},
			events: []runner.Event{
				event(1, runner.EventProgress, finalReply, string(resJSON)),
				event(2, runner.EventCompleted, "", ""),
			},
		},
		artifacts: map[string][]byte{
			imgArt.ID:           jpg,
			emptyManifestArt.ID: emptySrcBytes,
		},
	}
	calledEmpty := false
	inEmpty := input("draw a cat", nil)
	cfgEmpty := inEmpty.Config.(Config)
	cfgEmpty.StoreOutputImage = func(context.Context, OutputImage) (string, error) {
		calledEmpty = true
		return "out-should-not-store", nil
	}
	inEmpty.Config = cfgEmpty
	rtEmpty := New(Options{NewRunner: func(Config) (dispatch.Runner, error) { return fEmpty, nil }})
	outEmpty, err := rtEmpty.Start(context.Background(), turnOf("t-empty"), inEmpty, &sink{})
	if err != nil || outEmpty.Status != runtime.StatusCompleted || outEmpty.Final != finalReply {
		t.Fatalf("empty sources run: out=%+v err=%v", outEmpty, err)
	}
	if calledEmpty {
		t.Fatal("must not call StoreOutputImage when item.Sources contains only empty strings")
	}
}

func TestImportReplyMediaInlineNativeWithAndWithoutProse(t *testing.T) {
	png := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte("inline-native")...)
	imgArt := makeArt("art-inline", "reply-media-1", "image/png", png)
	manifestBytes, err := json.Marshal(runner.ReplyMediaManifest{
		Version: runner.ReplyMediaManifestVersion,
		Items: []runner.ReplyMediaItem{
			{
				ArtifactID: imgArt.ID,
				Filename:   "diagram.png",
				MediaType:  "image/png",
				Digest:     imgArt.Digest,
				Size:       imgArt.Length,
				Inline:     true,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	manifestArt := makeArt("art-manifest-inline", runner.ReplyMediaManifestName, "application/json", manifestBytes)

	for _, tc := range []struct {
		name  string
		final string
		want  string
	}{
		{name: "with prose", final: "Generated diagram:", want: "Generated diagram:\n\n![diagram.png](railgrid-attachment://out-inline)"},
		{name: "image only empty final", final: "", want: "![diagram.png](railgrid-attachment://out-inline)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resJSON, _ := json.Marshal(map[string]any{"type": "result", "result": tc.final})
			f := &mediaFakeRunner{
				fakeRunner: &fakeRunner{
					receipt: runner.Receipt{
						AttemptID: "t-inline", AttemptEpoch: 1, Phase: runner.PhaseCompleted, SessionID: "sess-1",
						Artifacts: []runner.Artifact{imgArt, manifestArt},
					},
					events: []runner.Event{
						event(1, runner.EventProgress, tc.final, string(resJSON)),
						event(2, runner.EventCompleted, "", ""),
					},
				},
				artifacts: map[string][]byte{
					imgArt.ID:      png,
					manifestArt.ID: manifestBytes,
				},
			}
			in := input("draw a diagram", nil)
			cfg := in.Config.(Config)
			cfg.StoreOutputImage = func(context.Context, OutputImage) (string, error) {
				return "out-inline", nil
			}
			in.Config = cfg
			rt := New(Options{NewRunner: func(Config) (dispatch.Runner, error) { return f, nil }})
			out, err := rt.Start(context.Background(), turnOf("t-inline"), in, &sink{})
			if err != nil || out.Status != runtime.StatusCompleted {
				t.Fatalf("Start = %+v, %v", out, err)
			}
			if out.Final != tc.want {
				t.Fatalf("out.Final = %q, want %q", out.Final, tc.want)
			}
		})
	}
}
