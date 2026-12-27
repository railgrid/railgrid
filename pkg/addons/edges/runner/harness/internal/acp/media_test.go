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
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

func TestBuildPromptBlocksNativeImagesAndFallback(t *testing.T) {
	dir := t.TempDir()
	pngSmall := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4}
	smallPath := filepath.Join(dir, "small.png")
	if err := os.WriteFile(smallPath, pngSmall, 0o600); err != nil {
		t.Fatal(err)
	}
	largeData := bytes.Repeat([]byte{0xab}, MaxInlinePromptImageBytes+1)
	largePath := filepath.Join(dir, "large.png")
	if err := os.WriteFile(largePath, largeData, 0o600); err != nil {
		t.Fatal(err)
	}
	txtPath := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(txtPath, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	relImgPath := filepath.Join(dir, "skill.png")
	if err := os.WriteFile(relImgPath, pngSmall, 0o600); err != nil {
		t.Fatal(err)
	}
	files := []harness.InputFile{
		{Path: smallPath, MediaType: "image/png", Size: int64(len(pngSmall)), Name: "small.png"},
		{Path: largePath, MediaType: "image/png", Size: int64(len(largeData)), Name: "large.png"},
		{Path: txtPath, MediaType: "text/plain", Size: 5, Name: "notes.txt"},
		{Path: relImgPath, MediaType: "image/png", Size: int64(len(pngSmall)), RelativePath: "assets/skill.png", Name: "skill.png"},
	}

	// When supportsImages is true, only the small top-level raster image is inlined.
	blocks := BuildPromptBlocks("Inspect attachments", files, true)
	if len(blocks) != 2 {
		t.Fatalf("got %d blocks, want 2 (text + 1 inline image): %+v", len(blocks), blocks)
	}
	if blocks[1]["type"] != "image" || blocks[1]["mimeType"] != "image/png" {
		t.Fatalf("unexpected image block: %+v", blocks[1])
	}
	if blocks[1]["data"] != base64.StdEncoding.EncodeToString(pngSmall) {
		t.Fatalf("image block base64 mismatch")
	}
	text, _ := blocks[0]["text"].(string)
	if !strings.Contains(text, `[Attached image: "small.png" (`) {
		t.Fatalf("expected quoted attached image note for inlined image: %q", text)
	}
	if strings.Contains(text, `- "small.png" at `) {
		t.Fatalf("inlined image must not be duplicated in disk-staged file list: %q", text)
	}
	for _, wantPath := range []string{largePath, txtPath, relImgPath} {
		if !strings.Contains(text, wantPath) {
			t.Fatalf("expected disk-staged file %q in text: %q", wantPath, text)
		}
	}

	// When supportsImages is false, all files stay disk-staged.
	noImgBlocks := BuildPromptBlocks("Inspect attachments", files, false)
	if len(noImgBlocks) != 1 {
		t.Fatalf("supportsImages=false produced %d blocks, want 1", len(noImgBlocks))
	}
	if !strings.Contains(noImgBlocks[0]["text"].(string), smallPath) {
		t.Fatalf("supportsImages=false must keep small.png disk-staged")
	}

	// Respects MaxInlinePromptImages and MaxInlinePromptTotalBytes caps (valid PNG bytes).
	capData := append([]byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}, bytes.Repeat([]byte{0x42}, (300<<10)-8)...)
	var many []harness.InputFile
	for i := 0; i < MaxInlinePromptImages+2; i++ {
		p := filepath.Join(dir, "cap-"+string(rune('a'+i))+".png")
		if err := os.WriteFile(p, capData, 0o600); err != nil {
			t.Fatal(err)
		}
		many = append(many, harness.InputFile{Path: p, MediaType: "image/png", Size: int64(len(capData))})
	}
	capped := BuildPromptBlocks("cap", many, true)
	// 3 * 300 KiB = 900 KiB <= 1100 KiB, 4th would be 1200 KiB > 1100 KiB.
	if len(capped) != 4 {
		t.Fatalf("got %d blocks (1 text + %d images), want 4 (byte cap)", len(capped), len(capped)-1)
	}

	// Spoofed PNG (non-raster bytes) must fall back to disk-staged text.
	spoofPath := filepath.Join(dir, "spoof.png")
	if err := os.WriteFile(spoofPath, []byte("<svg>not png</svg>"), 0o600); err != nil {
		t.Fatal(err)
	}
	spoofed := BuildPromptBlocks("spoof", []harness.InputFile{{Path: spoofPath, MediaType: "image/png", Size: 18, Name: "evil]\nfake.png"}}, true)
	if len(spoofed) != 1 || !strings.Contains(spoofed[0]["text"].(string), spoofPath) {
		t.Fatalf("spoofed PNG must fall back to disk: %+v", spoofed)
	}
	// Real PNG with newline/bracket in Name must be safely quoted.
	quoted := BuildPromptBlocks("q", []harness.InputFile{{Path: smallPath, MediaType: "image/png", Size: int64(len(pngSmall)), Name: "a]\nb.png"}}, true)
	qText := quoted[0]["text"].(string)
	if strings.Contains(qText, "]\nb.png") || !strings.Contains(qText, `\n`) {
		t.Fatalf("filename newline/bracket not escaped in image note: %q", qText)
	}
}

func TestRecordOutputImagesDedupAndFilter(t *testing.T) {
	img1 := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 9, 9, 9}
	img1B64 := base64.StdEncoding.EncodeToString(img1)
	raw := json.RawMessage(`{
		"content": [
			{"type":"image","data":"` + img1B64 + `","mimeType":"image/png"},
			{"type":"image","data":"` + img1B64 + `","mimeType":"image/png"},
			{"type":"image","data":"` + img1B64 + `","mimeType":"image/svg+xml"},
			{"type":"image","data":"not-base64!!!","mimeType":"image/png"}
		]
	}`)
	var s RunState
	s.recordOutputImages(raw)
	if len(s.OutputImages) != 1 {
		t.Fatalf("got %d output images, want 1 deduplicated valid raster image: %+v", len(s.OutputImages), s.OutputImages)
	}
	if s.OutputImages[0].MediaType != "image/png" || !bytes.Equal(s.OutputImages[0].Data, img1) {
		t.Fatalf("unexpected output image: %+v", s.OutputImages[0])
	}
}

func TestMapElicitationContent(t *testing.T) {
	schema := json.RawMessage(`{
		"type": "object",
		"properties": {
			"region": {
				"type": "string",
				"oneOf": [
					{"const": "us-east-1", "title": "US East"},
					{"const": "eu-west-1", "title": "EU West"},
					{"const": "other", "title": "None of the above", "description": "Use the note field"}
				]
			},
			"region_note": {"type": "string", "title": "Custom region"},
			"confirm": {"type": "boolean"}
		}
	}`)
	got := MapElicitationContent(schema, nil, `{"region":"US East","confirm":"yes"}`)
	if got["region"] != "us-east-1" {
		t.Fatalf("region = %v, want us-east-1", got["region"])
	}
	if got["confirm"] != true {
		t.Fatalf("confirm = %v, want true", got["confirm"])
	}
	custom := MapElicitationContent(schema, nil, `{"region":"ap-south-1"}`)
	if custom["region"] != "other" || custom["region_note"] != "ap-south-1" {
		t.Fatalf("custom override = %+v, want region=other, region_note=ap-south-1", custom)
	}

	// Array items, integer/number coercion, Title=="Other" companion binding,
	// explicit companion preservation, and multi-question plain text fallback.
	richSchema := json.RawMessage(`{
		"type": "object",
		"properties": {
			"env": {
				"type": "string",
				"oneOf": [
					{"const": "prod", "title": "Production"},
					{"const": "other", "title": "Other"}
				]
			},
			"env_other": {"type": "string", "title": "Other details"},
			"tags": {
				"type": "array",
				"items": {"type": "string", "enum": ["alpha", "beta"]}
			},
			"retries": {"type": "integer"},
			"ratio": {"type": "number"}
		}
	}`)
	rich := MapElicitationContent(richSchema, nil, `{"env":"staging","env_other":"custom staging","tags":"alpha, beta","retries":"3","ratio":"1.5"}`)
	if rich["env"] != "other" || rich["env_other"] != "custom staging" {
		t.Fatalf("explicit companion not preserved: %+v", rich)
	}
	if rich["retries"] != int64(3) {
		t.Fatalf("retries = %#v, want int64(3)", rich["retries"])
	}
	if rich["ratio"] != float64(1.5) {
		t.Fatalf("ratio = %#v, want float64(1.5)", rich["ratio"])
	}
	tags, _ := rich["tags"].([]any)
	if len(tags) != 2 || tags[0] != "alpha" || tags[1] != "beta" {
		t.Fatalf("tags = %#v, want [alpha beta]", rich["tags"])
	}

	// Plain-text answer across multi-question schema falls back cleanly.
	plain := MapElicitationContent(schema, []harness.Question{
		{ID: "region", Prompt: "Region"},
		{ID: "confirm", Prompt: "Confirm"},
	}, "Option B")
	if len(plain) == 0 {
		t.Fatalf("expected non-empty fallback map for multi-question plain text answer")
	}

	// Single-question schema with title still accepts mismatched single-key JSON.
	singleWithTitle := json.RawMessage(`{
		"type": "object",
		"properties": {
			"choice": {"type": "string", "title": "Property Title"}
		}
	}`)
	singleRes := MapElicitationContent(singleWithTitle, nil, `{"Top-level message":"Option B"}`)
	if singleRes["choice"] != "Option B" {
		t.Fatalf("single-question fallback with title = %+v, want choice=Option B", singleRes)
	}

	// Non-enum array string splits on commas cleanly.
	freeArray := json.RawMessage(`{
		"type": "object",
		"properties": {
			"labels": {"type": "array", "items": {"type": "string"}}
		}
	}`)
	arrRes := MapElicitationContent(freeArray, nil, `{"labels":"foo, bar"}`)
	labels, _ := arrRes["labels"].([]any)
	if len(labels) != 2 || labels[0] != "foo" || labels[1] != "bar" {
		t.Fatalf("free array split = %#v, want [foo bar]", arrRes["labels"])
	}

	// Numeric enum array preserves matched non-string scalar items.
	numEnumArray := json.RawMessage(`{
		"type": "object",
		"properties": {
			"ports": {"type": "array", "items": {"type": "integer", "enum": [80, 443]}}
		}
	}`)
	numRes := MapElicitationContent(numEnumArray, nil, `{"ports":[80,443]}`)
	ports, _ := numRes["ports"].([]any)
	if len(ports) != 2 || ports[0] != float64(80) || ports[1] != float64(443) {
		t.Fatalf("numeric enum array = %#v, want [80 443]", numRes["ports"])
	}
}
