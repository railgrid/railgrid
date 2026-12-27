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
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

type boundedMediaWriter struct {
	buf       bytes.Buffer
	remaining int64
}

func (w *boundedMediaWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, errors.New("artifact exceeds byte limit")
	}
	w.remaining -= int64(len(p))
	return w.buf.Write(p)
}

func allowedReplyImageMIME(mediaType string) bool {
	switch mediaType {
	case "image/png", "image/jpeg", "image/webp":
		return true
	default:
		return false
	}
}

func readVerifiedArtifact(ctx context.Context, reader ArtifactReader, attemptID string, ref runner.Artifact, maxBytes int64) ([]byte, error) {
	if ref.ID == "" || ref.Length <= 0 || ref.Length > maxBytes {
		return nil, errors.New("artifact length out of bounds")
	}
	w := boundedMediaWriter{remaining: maxBytes}
	served, err := reader.Artifact(ctx, attemptID, ref.ID, &w)
	if err != nil {
		return nil, err
	}
	data := w.buf.Bytes()
	if int64(len(data)) != ref.Length {
		return nil, errors.New("artifact length mismatch")
	}
	sum := sha256.Sum256(data)
	gotDigest := "sha256:" + hex.EncodeToString(sum[:])
	if gotDigest != ref.Digest || (served.Digest != "" && served.Digest != ref.Digest) {
		return nil, errors.New("artifact digest mismatch")
	}
	return data, nil
}

// importReplyMedia fetches reply-media.json and each verified raster image
// from the runner, persists it via cfg.StoreOutputImage, and rewrites matching
// Markdown image destinations to railgrid-attachment://<id>. Any failure on an
// individual image or manifest leaves the affected link unrewritten without
// failing the turn.
func (t *run) importReplyMedia(ctx context.Context, attemptID string, artifacts []runner.Artifact, final string) string {
	if attemptID == "" || len(artifacts) == 0 {
		return final
	}
	reader, ok := t.runner.(ArtifactReader)
	if !ok {
		return final
	}
	var manifestRef *runner.Artifact
	byID := make(map[string]runner.Artifact, len(artifacts))
	for i := range artifacts {
		a := artifacts[i]
		byID[a.ID] = a
		if a.Name == runner.ReplyMediaManifestName {
			manifestRef = &artifacts[i]
		}
	}
	if manifestRef == nil {
		return final
	}
	manifestBytes, err := readVerifiedArtifact(ctx, reader, attemptID, *manifestRef, runner.MaxReplyMediaManifestBytes)
	if err != nil {
		return final
	}
	var manifest runner.ReplyMediaManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil || manifest.Version != runner.ReplyMediaManifestVersion || len(manifest.Items) == 0 {
		return final
	}

	replacements := map[string]string{}
	embeds := make([]runner.ReplyMediaEmbed, 0, min(len(manifest.Items), runner.MaxReplyMediaItems))
	var totalBytes int64
	limit := min(len(manifest.Items), runner.MaxReplyMediaItems)
	for _, item := range manifest.Items[:limit] {
		if ctx.Err() != nil {
			break
		}
		if !allowedReplyImageMIME(item.MediaType) {
			continue
		}
		hasSource := false
		for _, src := range item.Sources {
			if src != "" {
				hasSource = true
				break
			}
		}
		if !hasSource && !item.Inline {
			continue
		}
		ref, exists := byID[item.ArtifactID]
		if !exists || ref.Name == runner.ReplyMediaManifestName {
			continue
		}
		if item.Digest == "" || ref.Digest != item.Digest || item.Size <= 0 || item.Size > runner.MaxReplyMediaItemBytes || item.Size != ref.Length {
			continue
		}
		if totalBytes+item.Size > runner.MaxReplyMediaTotalBytes {
			continue
		}
		data, err := readVerifiedArtifact(ctx, reader, attemptID, ref, runner.MaxReplyMediaItemBytes)
		if err != nil {
			continue
		}
		id, err := t.cfg.StoreOutputImage(ctx, OutputImage{
			Filename:  item.Filename,
			MediaType: item.MediaType,
			Digest:    item.Digest,
			Data:      data,
		})
		if err != nil || id == "" {
			continue
		}
		totalBytes += int64(len(data))
		attachURL := "railgrid-attachment://" + id
		for _, src := range item.Sources {
			if src != "" {
				replacements[src] = attachURL
			}
		}
		embeds = append(embeds, runner.ReplyMediaEmbed{
			Alt: item.Filename,
			URL: attachURL,
		})
	}
	if len(replacements) == 0 && len(embeds) == 0 {
		return final
	}
	return runner.RewriteMarkdownReplyMedia(final, replacements, embeds)
}
