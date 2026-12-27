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

package acp

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const (
	// MaxInlinePromptImages caps images sent natively in one session/prompt frame.
	MaxInlinePromptImages = 4
	// MaxInlinePromptImageBytes caps one raw image before base64 encoding.
	MaxInlinePromptImageBytes = 768 << 10
	// MaxInlinePromptTotalBytes caps combined raw bytes of inline prompt images
	// so the JSON-RPC frame stays safely beneath MaxWireLine (16 MiB).
	MaxInlinePromptTotalBytes = 1100 << 10

	// MaxOutputImages caps native ACP image content blocks captured per turn.
	MaxOutputImages = 8
	// MaxOutputImageBytes caps one decoded native ACP output image.
	MaxOutputImageBytes = 8 << 20
	// MaxOutputImageTotalBytes caps total decoded native ACP output images per turn.
	MaxOutputImageTotalBytes = 20 << 20
)

func detectRasterMIME(data []byte) (mime string, ext string, ok bool) {
	switch {
	case bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return "image/png", ".png", true
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return "image/jpeg", ".jpg", true
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp", ".webp", true
	default:
		return "", "", false
	}
}

func isSupportedRasterMIME(mimeType string) (ext string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "image/png":
		return ".png", true
	case "image/jpeg", "image/jpg":
		return ".jpg", true
	case "image/webp":
		return ".webp", true
	default:
		return "", false
	}
}

func normalizeRasterMIME(mimeType string) (string, string, bool) {
	norm := strings.ToLower(strings.TrimSpace(mimeType))
	if norm == "image/jpg" {
		norm = "image/jpeg"
	}
	ext, ok := isSupportedRasterMIME(norm)
	return norm, ext, ok
}

func decodeImageBase64(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(s), "data:") {
		if idx := strings.Index(s, ";base64,"); idx >= 0 {
			s = s[idx+len(";base64,"):]
		}
	}
	// Strip ASCII whitespace wrapped inside base64 payloads.
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
			continue
		default:
			b.WriteByte(s[i])
		}
	}
	clean := b.String()
	if data, err := base64.StdEncoding.DecodeString(clean); err == nil {
		return data, nil
	}
	return base64.RawStdEncoding.DecodeString(clean)
}

// BuildPromptBlocks constructs the ACP session/prompt content array. When
// supportsImages is true, eligible raster InputFiles are inlined as native ACP
// {"type":"image","data":"...","mimeType":"..."} blocks and annotated in the
// text block with their filename and staged path so multi-image prompts keep
// identity and tool access. All other files stay disk-staged.
func BuildPromptBlocks(userPrompt string, inputFiles []harness.InputFile, supportsImages bool) []map[string]any {
	var (
		imageBlocks []map[string]any
		imageNotes  []string
		diskFiles   []harness.InputFile
		totalRaw    int64
	)
	for _, f := range inputFiles {
		mime, _, isRaster := normalizeRasterMIME(f.MediaType)
		canInline := supportsImages &&
			isRaster &&
			f.RelativePath == "" &&
			f.Path != "" &&
			f.Size > 0 &&
			f.Size <= MaxInlinePromptImageBytes &&
			len(imageBlocks) < MaxInlinePromptImages &&
			totalRaw+f.Size <= MaxInlinePromptTotalBytes
		if !canInline {
			diskFiles = append(diskFiles, f)
			continue
		}
		data, err := os.ReadFile(f.Path) //nolint:gosec // verified runner-staged input path
		if err != nil || len(data) == 0 || int64(len(data)) > MaxInlinePromptImageBytes || totalRaw+int64(len(data)) > MaxInlinePromptTotalBytes {
			diskFiles = append(diskFiles, f)
			continue
		}
		sniffedMIME, _, ok := detectRasterMIME(data)
		if !ok {
			diskFiles = append(diskFiles, f)
			continue
		}
		_ = mime
		totalRaw += int64(len(data))
		imageBlocks = append(imageBlocks, map[string]any{
			"type":     "image",
			"data":     base64.StdEncoding.EncodeToString(data),
			"mimeType": sniffedMIME,
		})
		name := filepath.Base(strings.TrimSpace(f.Name))
		if name == "" || name == "." || name == ".." {
			name = filepath.Base(f.Path)
		}
		imageNotes = append(imageNotes, fmt.Sprintf("[Attached image: %q (%q)]", name, f.Path))
	}
	finalText := userPrompt
	if len(imageNotes) > 0 {
		notesBlock := strings.Join(imageNotes, "\n")
		if strings.TrimSpace(finalText) == "" {
			finalText = notesBlock
		} else {
			finalText = finalText + "\n\n" + notesBlock
		}
	}
	finalText = harness.AppendInputFiles(finalText, diskFiles)
	blocks := make([]map[string]any, 0, 1+len(imageBlocks))
	blocks = append(blocks, map[string]any{
		"type": "text",
		"text": finalText,
	})
	blocks = append(blocks, imageBlocks...)
	return blocks
}

// recordOutputImages extracts any validated inline ACP {"type":"image"} blocks
// from raw content payloads into s.OutputImages, deduplicated by SHA-256.
func (s *RunState) recordOutputImages(raw json.RawMessage) {
	if s == nil || len(raw) == 0 || len(s.OutputImages) >= MaxOutputImages {
		return
	}
	if !bytes.Contains(raw, []byte("image")) {
		return
	}
	var totalBytes int64
	for _, img := range s.OutputImages {
		totalBytes += int64(len(img.Data))
	}
	var seen map[string]struct{}
	ensureSeen := func() {
		if seen == nil {
			seen = make(map[string]struct{}, len(s.OutputImages))
			for _, img := range s.OutputImages {
				if img.Digest != "" {
					seen[img.Digest] = struct{}{}
				}
			}
		}
	}
	var visit func(json.RawMessage, int)
	visit = func(node json.RawMessage, depth int) {
		if depth > 4 || len(node) == 0 || len(s.OutputImages) >= MaxOutputImages {
			return
		}
		var arr []json.RawMessage
		if json.Unmarshal(node, &arr) == nil {
			for _, elem := range arr {
				visit(elem, depth+1)
			}
			return
		}
		var obj struct {
			Type     string          `json:"type"`
			Data     string          `json:"data"`
			MimeType string          `json:"mimeType"`
			MIMEType string          `json:"mime_type"`
			Content  json.RawMessage `json:"content"`
		}
		if json.Unmarshal(node, &obj) != nil {
			return
		}
		if strings.EqualFold(strings.TrimSpace(obj.Type), "image") && obj.Data != "" {
			if _, _, ok := normalizeRasterMIME(FirstNonEmpty(obj.MimeType, obj.MIMEType)); !ok {
				return
			}
			decoded, err := decodeImageBase64(obj.Data)
			if err != nil || len(decoded) == 0 || int64(len(decoded)) > MaxOutputImageBytes || totalBytes+int64(len(decoded)) > MaxOutputImageTotalBytes {
				return
			}
			detectedMIME, ext, ok := detectRasterMIME(decoded)
			if !ok {
				return
			}
			sum := sha256.Sum256(decoded)
			digest := "sha256:" + hex.EncodeToString(sum[:])
			ensureSeen()
			if _, dup := seen[digest]; dup {
				return
			}
			seen[digest] = struct{}{}
			totalBytes += int64(len(decoded))
			s.OutputImages = append(s.OutputImages, harness.OutputImage{
				Filename:  fmt.Sprintf("acp-image-%d%s", len(s.OutputImages)+1, ext),
				MediaType: detectedMIME,
				Digest:    digest,
				Data:      decoded,
			})
			return
		}
		if len(obj.Content) > 0 {
			visit(obj.Content, depth+1)
		}
	}
	visit(raw, 0)
}
