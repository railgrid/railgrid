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
	MaxTextBytes     = 1 << 20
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

// Kind classifies a normalized content type.
func Kind(contentType string) string {
	switch strings.ToLower(strings.TrimSpace(contentType)) {
	case "image/png", "image/jpeg", "image/webp":
		return KindImage
	case "text/plain", "text/markdown":
		return KindText
	default:
		return KindFile
	}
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
// becomes a downloadable image, and text is UTF-8 with a .txt or .md name.
// Any other type is opaque: only its name and size are checked.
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
	case "text/plain", "text/markdown":
		if ext := strings.ToLower(path.Ext(filename)); ext != ".txt" && ext != ".md" {
			return fmt.Errorf("text attachments must use a .txt or .md filename")
		}
		if !utf8.Valid(data) {
			return fmt.Errorf("text attachment must be valid UTF-8")
		}
	}
	return nil
}

// DetectContentType is the type an upload is stored as: what the client
// declared unless it is the generic octet-stream, else what the bytes or
// the name say. Text that does not carry a .txt or .md name is stored as
// the file type its name says, else as opaque bytes.
func DetectContentType(filename, declared string, data []byte) string {
	candidate := ""
	if declared = strings.TrimSpace(declared); declared != "" {
		if parsed, _, err := mime.ParseMediaType(declared); err == nil && parsed != "application/octet-stream" && parsed != "binary/octet-stream" {
			candidate = declared
		}
	}
	if candidate == "" {
		switch detected := http.DetectContentType(data); {
		case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
			candidate = "image/webp"
		case detected != "application/octet-stream":
			candidate = detected
		default:
			candidate = mime.TypeByExtension(path.Ext(strings.TrimSpace(filename)))
		}
	}
	normalized, err := NormalizeContentType(candidate)
	if err != nil {
		return "application/octet-stream"
	}
	ext := strings.ToLower(path.Ext(strings.TrimSpace(filename)))
	if Kind(normalized) == KindText && ext != ".txt" && ext != ".md" {
		if byExt, err := NormalizeContentType(mime.TypeByExtension(ext)); err == nil && Kind(byExt) == KindFile {
			return byExt
		}
		return "application/octet-stream"
	}
	return normalized
}
