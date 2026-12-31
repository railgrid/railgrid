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

// Package attachments is what an upload to an assistant may be: its bounds,
// its kinds, the checks its bytes pass, and the receipt a caller is given
// for it. The receipt (assistant.Attachment) lives in the assistant store;
// the bytes in whatever blob store the add-on keeps (blobs). Service keeps
// both for every add-on with an assistant.
package attachments

import (
	"bytes"
	"fmt"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

const (
	MaxBytes         = 25 << 20
	MaxImageBytes    = 8 << 20
	MaxTextBytes     = 10 << 20
	MaxFilenameBytes = 255
	MaxIDBytes       = 128
	// MaxPerTurn and MaxBytesPerTurn bound what one message carries.
	MaxPerTurn      = 8
	MaxBytesPerTurn = 50 << 20
	// InlineTextMaxBytes is the largest text file a message carries whole;
	// a larger one is read in ranges of at most ReadTextMaxBytes.
	InlineTextMaxBytes = 32 << 10
	ReadTextMaxBytes   = 64 << 10
	// ImageMaxBytesPerTurn bounds the images one model request shows.
	ImageMaxBytesPerTurn = 20 << 20
	// DraftOwnerMaxBytes and DraftOwnerMaxCount bound one uploader's drafts
	// on one owner.
	DraftOwnerMaxBytes = 128 << 20
	DraftOwnerMaxCount = 64
	// DraftRetention is how long a draft no turn took is kept.
	DraftRetention = 24 * time.Hour
)

// Kinds. Images and text are what a model is shown; any other file is
// stored as opaque bytes and reaches the model as metadata only.
const (
	KindImage = "image"
	KindText  = "text"
	KindFile  = "file"
)

// MaxContentTypeBytes bounds a stored media type.
const MaxContentTypeBytes = 127

// OutputIDPrefix marks attachment IDs reserved for assistant-generated images.
const OutputIDPrefix = "out-"

// ToolOutputIDPrefix marks attachment IDs reserved for spilled MCP tool outputs.
const ToolOutputIDPrefix = "toolout-"

// SanitizeToolOutputFilename returns a single-segment, control-character-free
// .txt filename derived from prefix and toolName, falling back to "tool-output.txt".
func SanitizeToolOutputFilename(prefix, toolName string) string {
	cleanPart := func(s string) string {
		s = strings.TrimSpace(strings.ReplaceAll(s, "\\", "/"))
		if s != "" {
			s = path.Base(s)
		}
		var b strings.Builder
		for _, r := range s {
			switch {
			case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-':
				b.WriteRune(r)
			case r == '.':
				b.WriteByte('-')
			}
		}
		return strings.Trim(b.String(), "-_")
	}
	p, t := cleanPart(prefix), cleanPart(toolName)
	stem := ""
	switch {
	case p != "" && t != "":
		stem = p + "-" + t
	case p != "":
		stem = p
	case t != "":
		stem = t
	default:
		return "tool-output.txt"
	}
	const ext = ".txt"
	const maxStem = 96
	if len(stem) > maxStem {
		stem = strings.TrimRight(stem[:maxStem], "-_")
	}
	if stem == "" {
		return "tool-output.txt"
	}
	return stem + ext
}

// SanitizeOutputFilename returns a single-segment, control-free filename with
// a raster image extension matching mediaType.
func SanitizeOutputFilename(filename, mediaType string) string {
	ext := ".png"
	switch strings.ToLower(strings.TrimSpace(mediaType)) {
	case "image/jpeg":
		ext = ".jpg"
	case "image/webp":
		ext = ".webp"
	}
	base := strings.TrimSpace(strings.ReplaceAll(filename, "\\", "/"))
	if base != "" {
		base = path.Base(base)
	}
	base = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' {
			return -1
		}
		return r
	}, base)
	base = strings.TrimSpace(base)
	if base == "" || base == "." || base == ".." {
		base = "image" + ext
	}
	curExt := strings.ToLower(path.Ext(base))
	wantExt := curExt == ext || (ext == ".jpg" && curExt == ".jpeg")
	if !wantExt {
		stem := strings.TrimSuffix(base, path.Ext(base))
		if stem == "" || stem == "." || stem == ".." {
			stem = "image"
		}
		base = stem + ext
	}
	if len(base) > MaxFilenameBytes {
		stem := strings.TrimSuffix(base, path.Ext(base))
		finalExt := path.Ext(base)
		maxStem := MaxFilenameBytes - len(finalExt)
		if maxStem < 1 {
			base = "image" + ext
		} else {
			cut := maxStem
			for cut > 0 && !utf8.RuneStart(stem[cut]) {
				cut--
			}
			if cut == 0 {
				stem = "image"
			} else {
				stem = stem[:cut]
			}
			base = stem + finalExt
		}
	}
	return base
}

// Receipt is an upload as a caller sees it: no bytes, no blob ref.
type Receipt struct {
	ID          string    `json:"id"`
	Filename    string    `json:"filename"`
	ContentType string    `json:"contentType"`
	SizeBytes   int64     `json:"sizeBytes"`
	SHA256      string    `json:"sha256"`
	CreatedAt   time.Time `json:"createdAt"`
}

// ReceiptOf is the receipt of a stored attachment.
func ReceiptOf(a assistant.Attachment) Receipt {
	return Receipt{ID: a.ID, Filename: a.Filename, ContentType: a.MediaType, SizeBytes: a.Size, SHA256: a.SHA256, CreatedAt: a.CreatedAt}
}

var supportedTextExtensions = map[string]bool{
	// Docs/plain
	".txt": true, ".md": true, ".markdown": true, ".rst": true, ".adoc": true, ".tex": true, ".org": true,
	// Config/data/logs
	".json": true, ".jsonc": true, ".jsonl": true, ".ndjson": true, ".yaml": true, ".yml": true,
	".toml": true, ".ini": true, ".cfg": true, ".conf": true, ".env": true, ".properties": true,
	".csv": true, ".tsv": true, ".log": true, ".xml": true, ".graphql": true, ".gql": true,
	".proto": true, ".tf": true, ".tfvars": true, ".hcl": true,
	// Diff/shell
	".diff": true, ".patch": true, ".sh": true, ".bash": true, ".zsh": true, ".fish": true,
	".ps1": true, ".bat": true, ".cmd": true,
	// Web/markup
	".html": true, ".htm": true, ".css": true, ".scss": true, ".sass": true, ".less": true,
	".vue": true, ".svelte": true,
	// Source code
	".go": true, ".mod": true, ".sum": true,
	".ts": true, ".tsx": true, ".mts": true, ".cts": true,
	".js": true, ".jsx": true, ".mjs": true, ".cjs": true,
	".py": true, ".pyi": true, ".rb": true, ".rs": true, ".java": true, ".kt": true, ".kts": true,
	".scala": true, ".c": true, ".h": true, ".cc": true, ".cpp": true, ".cxx": true, ".hpp": true, ".hh": true,
	".cs": true, ".swift": true, ".m": true, ".php": true, ".lua": true, ".pl": true, ".r": true,
	".sql": true, ".dockerfile": true, ".makefile": true, ".mk": true, ".cmake": true, ".gradle": true,
	".nix": true, ".zig": true, ".ex": true, ".exs": true, ".erl": true, ".hs": true, ".clj": true, ".dart": true,
	// Dotfiles with no secondary extension
	".gitignore": true, ".dockerignore": true, ".editorconfig": true,
}

var supportedTextBasenames = map[string]bool{
	"dockerfile": true, "makefile": true, "procfile": true, "justfile": true,
	"jenkinsfile": true, "vagrantfile": true, "gemfile": true, "rakefile": true,
	"readme": true, "license": true, "changelog": true,
}

var supportedTextApplicationTypes = map[string]bool{
	"application/json":          true,
	"application/ld+json":       true,
	"application/ndjson":        true,
	"application/x-ndjson":      true,
	"application/xml":           true,
	"application/xhtml+xml":     true,
	"application/yaml":          true,
	"application/x-yaml":        true,
	"application/toml":          true,
	"application/x-toml":        true,
	"application/javascript":    true,
	"application/x-javascript":  true,
	"application/ecmascript":    true,
	"application/typescript":    true,
	"application/x-typescript":  true,
	"application/sql":           true,
	"application/x-sql":         true,
	"application/x-sh":          true,
	"application/x-shellscript": true,
	"application/graphql":       true,
	"application/x-httpd-php":   true,
}

// IsTextFilename reports whether filename names a supported UTF-8 text,
// config, data, log, or source-code file.
func IsTextFilename(filename string) bool {
	name := strings.TrimSpace(filename)
	if name == "" || strings.ContainsAny(name, "/\\\x00\r\n") || name == "." || name == ".." || path.Base(name) != name {
		return false
	}
	ext := strings.ToLower(path.Ext(name))
	if ext != "" && supportedTextExtensions[ext] {
		return true
	}
	if ext == "" {
		return supportedTextBasenames[strings.ToLower(name)]
	}
	return false
}

func textContentTypeForFilename(filename string) string {
	switch strings.ToLower(path.Ext(strings.TrimSpace(filename))) {
	case ".md", ".markdown":
		return "text/markdown"
	case ".json", ".jsonc":
		return "application/json"
	case ".yaml", ".yml":
		return "application/yaml"
	case ".toml":
		return "application/toml"
	case ".csv":
		return "text/csv"
	case ".tsv":
		return "text/tab-separated-values"
	case ".html", ".htm":
		return "text/html"
	case ".css":
		return "text/css"
	case ".xml":
		return "application/xml"
	case ".sql":
		return "application/sql"
	case ".ts", ".tsx", ".mts", ".cts":
		return "text/typescript"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "text/javascript"
	default:
		return "text/plain"
	}
}

// Kind classifies a normalized content type.
func Kind(contentType string) string {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	switch ct {
	case "image/png", "image/jpeg", "image/webp":
		return KindImage
	}
	if strings.HasPrefix(ct, "text/") || supportedTextApplicationTypes[ct] {
		return KindText
	}
	return KindFile
}

// KindFor classifies an attachment by type and size: an image or text file
// beyond what a model is shown of its kind is an opaque file.
func KindFor(contentType string, size int64) string {
	kind := Kind(contentType)
	if kind != KindFile && size > int64(MaxBytesFor(kind)) {
		return KindFile
	}
	return kind
}

// MaxBytesFor is the bound of one attachment of kind.
func MaxBytesFor(kind string) int {
	switch kind {
	case KindImage:
		return MaxImageBytes
	case KindText:
		return MaxTextBytes
	default:
		return MaxBytes
	}
}

// NormalizeContentType strips parameters and checks a type/subtype.
func NormalizeContentType(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("attachment content type is required")
	}
	contentType, _, err := mime.ParseMediaType(raw)
	if err != nil {
		return "", fmt.Errorf("invalid attachment content type: %w", err)
	}
	contentType = strings.ToLower(strings.TrimSpace(contentType))
	major, minor, ok := strings.Cut(contentType, "/")
	if !ok || major == "" || minor == "" || len(contentType) > MaxContentTypeBytes {
		return "", fmt.Errorf("unsupported attachment content type %q", contentType)
	}
	return contentType, nil
}

// ValidateID checks an attachment id is path-safe.
func ValidateID(id string) error {
	if id == "" || strings.TrimSpace(id) != id || !utf8.ValidString(id) || len(id) > MaxIDBytes || id == "." || id == ".." {
		return fmt.Errorf("attachment ID must be a safe non-empty value of at most %d bytes", MaxIDBytes)
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune("/\\?#", r) {
			return fmt.Errorf("attachment ID must be a safe non-empty value of at most %d bytes", MaxIDBytes)
		}
	}
	return nil
}

// ValidateContent checks a file's name, size and bytes against its type:
// an image has its format's magic bytes, so a mislabeled executable never
// becomes a downloadable image, and text is UTF-8 with a supported text,
// config, data, log, or source-code filename. Any other type is opaque: only
// its name and size are checked.
func ValidateContent(filename, contentType string, data []byte) error {
	contentType, err := NormalizeContentType(contentType)
	if err != nil {
		return err
	}
	filename = strings.TrimSpace(filename)
	if filename == "" {
		return fmt.Errorf("attachment filename is required")
	}
	if !utf8.ValidString(filename) || len(filename) > MaxFilenameBytes {
		return fmt.Errorf("attachment filename must be valid UTF-8 and at most %d bytes", MaxFilenameBytes)
	}
	if strings.ContainsAny(filename, "/\\\x00\r\n") || filename == "." || filename == ".." || path.Base(filename) != filename {
		return fmt.Errorf("attachment filename must be a single safe path segment")
	}
	if len(data) == 0 {
		return fmt.Errorf("attachment data is required")
	}
	kind := KindFor(contentType, int64(len(data)))
	if limit := MaxBytesFor(kind); len(data) > limit {
		return fmt.Errorf("attachment is %d bytes; maximum is %d", len(data), limit)
	}
	if kind == KindFile {
		return nil
	}
	switch contentType {
	case "image/png":
		if !bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
			return fmt.Errorf("attachment data is not a PNG image")
		}
	case "image/jpeg":
		if len(data) < 3 || data[0] != 0xff || data[1] != 0xd8 || data[2] != 0xff {
			return fmt.Errorf("attachment data is not a JPEG image")
		}
	case "image/webp":
		if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
			return fmt.Errorf("attachment data is not a WebP image")
		}
	default:
		if kind == KindText {
			if !IsTextFilename(filename) {
				return fmt.Errorf("text attachment %q does not use a supported text filename", filename)
			}
			if !utf8.Valid(data) {
				return fmt.Errorf("text attachment must be valid UTF-8")
			}
		}
	}
	return nil
}

// DetectContentType is the type an upload is stored as: what the client
// declared unless it is the generic octet-stream, else what the bytes or
// the name say. Text that does not carry a supported text filename is stored
// as the file type its name says, else as opaque bytes.
func DetectContentType(filename, declared string, data []byte) string {
	cleanName := strings.TrimSpace(filename)
	candidate := ""
	if declared = strings.TrimSpace(declared); declared != "" {
		if parsed, _, err := mime.ParseMediaType(declared); err == nil && parsed != "application/octet-stream" && parsed != "binary/octet-stream" {
			// Browsers often label TypeScript source files as MPEG transport stream.
			if strings.EqualFold(parsed, "video/mp2t") && strings.EqualFold(path.Ext(cleanName), ".ts") && utf8.Valid(data) {
				candidate = ""
			} else {
				candidate = declared
			}
		}
	}
	if candidate == "" {
		switch detected := http.DetectContentType(data); {
		case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
			candidate = "image/webp"
		case Kind(detected) == KindImage:
			candidate = detected
		case IsTextFilename(cleanName) && utf8.Valid(data):
			candidate = textContentTypeForFilename(cleanName)
		case detected != "application/octet-stream":
			candidate = detected
		default:
			candidate = mime.TypeByExtension(path.Ext(cleanName))
		}
	}
	normalized, err := NormalizeContentType(candidate)
	if err != nil {
		return "application/octet-stream"
	}
	ext := strings.ToLower(path.Ext(cleanName))
	if Kind(normalized) == KindText {
		if !IsTextFilename(cleanName) {
			if byExt, err := NormalizeContentType(mime.TypeByExtension(ext)); err == nil && Kind(byExt) == KindFile {
				return byExt
			}
			return "application/octet-stream"
		}
		if !utf8.Valid(data) {
			return "application/octet-stream"
		}
	}
	return normalized
}
