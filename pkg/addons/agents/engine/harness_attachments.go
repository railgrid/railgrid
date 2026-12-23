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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

var runnerInputIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

func turnAttachmentIDs(data json.RawMessage) []string {
	if len(data) == 0 {
		return nil
	}
	var parsed struct {
		Attachments []string `json:"attachments"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil
	}
	return parsed.Attachments
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

// harnessInputID maps a chat attachment ID to a lowercase valid runner
// input-file identifier (^[a-z0-9][a-z0-9._-]{0,127}$). Already-valid lowercase
// IDs pass through unchanged; others are deterministically sanitized with a
// SHA-256 suffix over the original ID so distinct or differently-cased
// attachment IDs cannot collide case-insensitively on the runner.
func harnessInputID(attachmentID string) string {
	if runnerInputIDPattern.MatchString(attachmentID) {
		return attachmentID
	}
	var b strings.Builder
	b.Grow(len(attachmentID))
	for _, r := range attachmentID {
		switch {
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + ('a' - 'A'))
		case (r >= 'a' && r <= 'z'), (r >= '0' && r <= '9'), r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	prefix := b.String()
	if prefix == "" || !isASCIIAlnum(prefix[0]) {
		prefix = "a" + prefix
	}
	sum := sha256.Sum256([]byte(attachmentID))
	hash16 := hex.EncodeToString(sum[:])[:16]
	const maxPrefix = 128 - 1 - 16
	if len(prefix) > maxPrefix {
		prefix = prefix[:maxPrefix]
	}
	return prefix + "-" + hash16
}

func trimTrailingDotAndSpace(s string) string {
	return strings.TrimRightFunc(strings.TrimSpace(s), func(r rune) bool {
		return r == '.' || unicode.IsSpace(r)
	})
}

// sanitizeInputFilename normalizes an uploaded attachment filename so it
// satisfies runner.ValidateInputFile while remaining human-readable.
func sanitizeInputFilename(filename string) string {
	trimmed := strings.TrimSpace(strings.ToValidUTF8(filename, "_"))
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		switch {
		case r == '/', r == '\\', r == ':', unicode.IsControl(r):
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	name := trimTrailingDotAndSpace(b.String())
	if name == "" || name == "." || name == ".." {
		return "attachment"
	}
	if len(name) <= maxRunnerInputFilenameBytes {
		return name
	}
	return truncateFilenameUTF8(name, maxRunnerInputFilenameBytes)
}

// maxRunnerInputFilenameBytes mirrors runner.ValidateInputFile's 255-byte limit.
const maxRunnerInputFilenameBytes = 255

func truncateFilenameUTF8(name string, limit int) string {
	ext := path.Ext(name)
	if len(ext) > 32 || strings.HasSuffix(ext, ".") || ext == name {
		ext = ""
	}
	stemBudget := limit - len(ext)
	stem := strings.TrimSuffix(name, ext)
	if stemBudget <= 0 {
		stemBudget = limit
		ext = ""
	}
	if len(stem) > stemBudget {
		n := 0
		for i, r := range stem {
			rw := utf8.RuneLen(r)
			if i+rw > stemBudget {
				break
			}
			n = i + rw
		}
		stem = stem[:n]
	}
	out := trimTrailingDotAndSpace(trimTrailingDotAndSpace(stem) + ext)
	if out == "" || out == "." || out == ".." {
		return "attachment"
	}
	return out
}

func (a *Adapter) harnessInputFiles(ctx context.Context, tc assistantengine.TurnContext) ([]harness.InputFile, error) {
	if tc.Resuming {
		return nil, nil
	}
	ids := turnAttachmentIDs(tc.Input.Data)
	if len(ids) == 0 {
		return nil, nil
	}
	if a.hooks.Attachments == nil {
		return nil, errors.New("attachment storage is not configured")
	}
	if len(ids) > attachments.MaxPerTurn {
		return nil, errors.New("the message carries more attachments than a turn takes")
	}
	seen := make(map[string]bool, len(ids))
	uniqueIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		uniqueIDs = append(uniqueIDs, id)
	}
	if a.hooks.Attachments.Turns != nil {
		var precheckBytes int64
		for _, id := range uniqueIDs {
			att, err := a.hooks.Attachments.Turns.GetAttachment(ctx, tc.Session.Scope, id)
			if err != nil {
				return nil, fmt.Errorf("loading attachment %s: %w", id, err)
			}
			if att.CreatedBy != tc.Turn.Actor {
				return nil, fmt.Errorf("loading attachment %s: %w", id, assistantstore.ErrNotFound)
			}
			if att.SessionID != tc.Session.ID {
				return nil, fmt.Errorf("attachment %s is not bound to session %s", id, tc.Session.ID)
			}
			if att.Size < 0 || att.Size > attachments.MaxBytes {
				return nil, fmt.Errorf("attachment %s size %d exceeds limit", id, att.Size)
			}
			precheckBytes += att.Size
			if precheckBytes > attachments.MaxBytesPerTurn {
				return nil, errors.New("the attachments exceed what one turn takes")
			}
		}
	}
	files := make([]harness.InputFile, 0, len(uniqueIDs))
	refs := make([]runner.InputFile, 0, len(uniqueIDs))
	var totalBytes int64
	for _, id := range uniqueIDs {
		att, data, err := a.hooks.Attachments.Open(ctx, tc.Session.Scope, tc.Turn.Actor, id)
		if err != nil {
			return nil, fmt.Errorf("loading attachment %s: %w", id, err)
		}
		if att.SessionID != tc.Session.ID {
			return nil, fmt.Errorf("attachment %s is not bound to session %s", id, tc.Session.ID)
		}
		totalBytes += att.Size
		if totalBytes > attachments.MaxBytesPerTurn {
			return nil, errors.New("the attachments exceed what one turn takes")
		}
		ref := runner.InputFile{
			ID:        harnessInputID(att.ID),
			Name:      sanitizeInputFilename(att.Filename),
			MediaType: att.MediaType,
			Size:      att.Size,
			Digest:    "sha256:" + att.SHA256,
		}
		files = append(files, harness.InputFile{Reference: ref, Data: data})
		refs = append(refs, ref)
	}
	if err := runner.ValidateInputFiles(refs); err != nil {
		return nil, fmt.Errorf("preparing turn attachments for harness: %w", err)
	}
	return files, nil
}
