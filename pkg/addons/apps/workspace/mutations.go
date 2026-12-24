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

package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

func validateExpectedVersion(path, expected string) error {
	expected = strings.TrimSpace(expected)
	if expected == "" {
		return newMutationError(MutationErrorVersionRequired, path, "expectedVersion is required; read the complete current file first")
	}
	if len([]byte(expected)) > MaxFileVersionBytes || !validTextContent(expected) {
		return newMutationError(MutationErrorInvalid, path, "expectedVersion is invalid or too large")
	}
	return nil
}

func requireExpectedVersion(path string, content []byte, expected string) error {
	if fileVersion(content) != strings.TrimSpace(expected) {
		return newMutationError(MutationErrorStale, path, "expectedVersion does not match the current file")
	}
	return nil
}

// MutationErrorCode classifies a rejected ordinary file operation. The codes
// are deliberately independent of any model command syntax so callers can
// render stable diagnostics and retry guidance.
type MutationErrorCode string

const (
	MutationErrorInvalid         MutationErrorCode = "invalid_mutation"
	MutationErrorTargetExists    MutationErrorCode = "target_exists"
	MutationErrorTargetNotFound  MutationErrorCode = "target_not_found"
	MutationErrorVersionRequired MutationErrorCode = "expected_version_required"
	MutationErrorStale           MutationErrorCode = "stale_source"
	MutationErrorTextNotFound    MutationErrorCode = "edit_text_not_found"
	MutationErrorInvalidEditText MutationErrorCode = "invalid_edit_text"
	MutationErrorAmbiguous       MutationErrorCode = "ambiguous_source"
	MutationErrorNoChanges       MutationErrorCode = "no_changes"
	MutationErrorConflict        MutationErrorCode = "workspace_conflict"
)

// MutationError is a bounded, safe error returned by ordinary file
// operations. Details never include file contents.
type MutationError struct {
	Code         MutationErrorCode `json:"code"`
	Path         string            `json:"path,omitempty"`
	Occurrences  int               `json:"occurrences,omitempty"`
	Message      string            `json:"message"`
	ChangedFiles []string          `json:"changedFiles,omitempty"`
}

func (e *MutationError) Error() string {
	if e == nil {
		return "workspace mutation failed"
	}
	if e.Path == "" {
		return e.Message
	}
	return fmt.Sprintf("%s: %s (path %q)", e.Code, e.Message, e.Path)
}

func newMutationError(code MutationErrorCode, path, message string) *MutationError {
	e := &MutationError{Code: code, Path: path, Message: message}
	switch code {
	case MutationErrorStale, MutationErrorConflict, MutationErrorTargetExists, MutationErrorTargetNotFound:
		if path != "" {
			e.ChangedFiles = []string{path}
		}
	}
	return e
}

// EditTextNotFoundError classifies an exact-match failure against the source
// actually read by the mutation. It exposes no source contents and never
// guesses a replacement for malformed text. Both workspace backends use it.
func EditTextNotFoundError(path, source, oldString string) *MutationError {
	checked := make(map[rune]bool)
	for _, char := range oldString {
		if char == '\n' || char == '\r' || char == '\t' || !unicode.IsControl(char) || checked[char] {
			continue
		}
		checked[char] = true
		if !strings.ContainsRune(source, char) {
			return newMutationError(MutationErrorInvalidEditText, path,
				fmt.Sprintf("oldString contains control character U+%04X absent from the current file; copy the literal source characters exactly. No files were changed", char))
		}
	}
	// Arguments escaped twice carry the two characters \n (or \t) where the
	// file has a line break (or tab): say so, since copying "exactly" again
	// repeats the same mistake.
	if strings.Contains(oldString, `\n`) || strings.Contains(oldString, `\t`) {
		unescaped := strings.NewReplacer(`\n`, "\n", `\t`, "\t", `\"`, `"`, `\\`, `\`).Replace(oldString)
		if unescaped != oldString && strings.Contains(source, unescaped) {
			return newMutationError(MutationErrorInvalidEditText, path,
				`oldString has the characters \n or \t where the file has a line break or tab: the edit was escaped twice. Send the text with real line breaks and tabs. No files were changed`)
		}
	}
	return newMutationError(MutationErrorTextNotFound, path, "oldString does not match the current file exactly; copy its text, whitespace, and punctuation exactly. No files were changed")
}

// EditOptions follows Eino's ordinary edit contract. oldString must identify
// exactly one occurrence unless ReplaceAll is explicitly true.
type EditOptions struct {
	Path            string
	OldString       string
	NewString       string
	ReplaceAll      bool
	ExpectedVersion string
}

// DeleteOptions configures removal of one existing regular file.
type DeleteOptions struct {
	Path            string
	ExpectedVersion string
}

// MoveOptions configures a no-replace move within one project workspace.
type MoveOptions struct {
	SourcePath      string
	DestinationPath string
	ExpectedVersion string
}

// CreateFile creates one new bounded UTF-8 text file. It is deliberately
// create-only and never uses an initial-build or turn-phase flag.
func (s *FileStore) CreateFile(ctx context.Context, scope Scope, opts CreateOptions) (MutationResult, error) {
	if s == nil {
		return MutationResult{}, errors.New("project workspace store is not configured")
	}
	if err := validateMutationContent(opts.Path, opts.Content); err != nil {
		return MutationResult{}, err
	}
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()

	clean, _ := cleanProjectPath(opts.Path)
	_, existed, err := s.readMutationTarget(ctx, scope, clean)
	if err != nil {
		return MutationResult{}, err
	}
	if existed {
		return MutationResult{}, newMutationError(MutationErrorTargetExists, clean, "target already exists")
	}
	if err := s.writeMutationLocked(ctx, scope, clean, []byte(opts.Content), true); err != nil {
		return MutationResult{}, err
	}
	return mutationResult("create_file", clean, nil, opts.Content, 0), nil
}

// ReplaceFile atomically replaces one existing file only when its complete
// current content still has opts.ExpectedVersion.
func (s *FileStore) ReplaceFile(ctx context.Context, scope Scope, opts ReplaceOptions) (MutationResult, error) {
	if s == nil {
		return MutationResult{}, errors.New("project workspace store is not configured")
	}
	clean, err := cleanProjectPath(opts.Path)
	if err != nil {
		return MutationResult{}, err
	}
	if err := validateMutationContent(clean, opts.Content); err != nil {
		return MutationResult{}, err
	}
	if err := validateExpectedVersion(clean, opts.ExpectedVersion); err != nil {
		return MutationResult{}, err
	}
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()

	before, existed, err := s.readMutationTargetLimited(ctx, scope, clean, MaxWriteBytes)
	if err != nil {
		var tooLarge *workspaceFileTooLargeError
		if errors.As(err, &tooLarge) {
			return MutationResult{}, newMutationError(MutationErrorInvalid, clean, tooLarge.Error())
		}
		return MutationResult{}, err
	}
	if !existed {
		return MutationResult{}, newMutationError(MutationErrorTargetNotFound, clean, "target file does not exist")
	}
	if err := requireExpectedVersion(clean, before, opts.ExpectedVersion); err != nil {
		return MutationResult{}, err
	}
	if !validTextContent(string(before)) {
		return MutationResult{}, newMutationError(MutationErrorInvalid, clean, "source file is not UTF-8 text")
	}
	if bytes.Equal(before, []byte(opts.Content)) {
		result := mutationResult("replace_file", clean, before, opts.Content, 0)
		result.Changed = false
		return result, nil
	}
	if err := s.writeMutationLocked(ctx, scope, clean, []byte(opts.Content), false); err != nil {
		return MutationResult{}, err
	}
	return mutationResult("replace_file", clean, before, opts.Content, 0), nil
}

// FileExists reports whether one regular workspace file exists without
// returning its contents. It is used by the assistant boundary to enforce a
// same-turn read before editing, deleting, or moving an existing file.
func (s *FileStore) FileExists(ctx context.Context, scope Scope, rawPath string) (bool, error) {
	if s == nil {
		return false, errors.New("project workspace store is not configured")
	}
	clean, err := cleanProjectPath(rawPath)
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	dir, err := s.scopeDir(scope)
	if err != nil {
		return false, err
	}
	target := filepath.Join(dir, filepath.FromSlash(clean))
	if err := ensureWithin(dir, target); err != nil {
		return false, err
	}
	if err := rejectSymlinkComponents(dir, clean, true); err != nil {
		return false, err
	}
	info, err := os.Lstat(target)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat %q: %w", clean, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("path %q is a symlink", clean)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("path %q is not a regular file", clean)
	}
	return true, nil
}

// EditFile replaces one exact source fragment after validating the caller's
// complete-read version. It reads and validates the complete source under the
// mutation lock, then performs one atomic rename.
func (s *FileStore) EditFile(ctx context.Context, scope Scope, opts EditOptions) (MutationResult, error) {
	return s.editFile(ctx, scope, opts, true)
}

// EditFileCurrent replaces one exact source fragment against the current file.
// The complete file read and exact-match check happen under the mutation lock,
// so callers do not need to perform a separate read before every edit. This is
// the safe, self-contained edit path used by agent-facing tools; callers still
// get stale/ambiguous errors when their oldString no longer describes the
// current file.
func (s *FileStore) EditFileCurrent(ctx context.Context, scope Scope, opts EditOptions) (MutationResult, error) {
	return s.editFile(ctx, scope, opts, false)
}

func (s *FileStore) editFile(ctx context.Context, scope Scope, opts EditOptions, requireVersion bool) (MutationResult, error) {
	if s == nil {
		return MutationResult{}, errors.New("project workspace store is not configured")
	}
	clean, err := cleanProjectPath(opts.Path)
	if err != nil {
		return MutationResult{}, err
	}
	if opts.OldString == "" {
		return MutationResult{}, newMutationError(MutationErrorInvalid, clean, "oldString cannot be empty")
	}
	if err := validateMutationContent(clean, opts.NewString); err != nil {
		return MutationResult{}, err
	}
	if !validTextContent(opts.OldString) {
		return MutationResult{}, newMutationError(MutationErrorInvalid, clean, "oldString must be UTF-8 text without NUL bytes")
	}
	if len([]byte(opts.OldString)) > MaxWriteBytes {
		return MutationResult{}, newMutationError(MutationErrorInvalid, clean, "oldString is too large")
	}
	if requireVersion {
		if err := validateExpectedVersion(clean, opts.ExpectedVersion); err != nil {
			return MutationResult{}, err
		}
	}
	if !requireVersion {
		opts.ExpectedVersion = ""
	}
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()
	before, existed, err := s.readMutationTargetLimited(ctx, scope, clean, MaxWriteBytes)
	if err != nil {
		var tooLarge *workspaceFileTooLargeError
		if errors.As(err, &tooLarge) {
			return MutationResult{}, newMutationError(MutationErrorInvalid, clean, tooLarge.Error())
		}
		return MutationResult{}, err
	}
	if !existed {
		return MutationResult{}, newMutationError(MutationErrorTargetNotFound, clean, "source file does not exist")
	}
	if requireVersion {
		if err := requireExpectedVersion(clean, before, opts.ExpectedVersion); err != nil {
			return MutationResult{}, err
		}
	}
	if !validTextContent(string(before)) {
		return MutationResult{}, newMutationError(MutationErrorInvalid, clean, "source file is not UTF-8 text")
	}
	occurrences := strings.Count(string(before), opts.OldString)
	if occurrences == 0 {
		return MutationResult{}, EditTextNotFoundError(clean, string(before), opts.OldString)
	}
	if !opts.ReplaceAll && occurrences != 1 {
		return MutationResult{}, &MutationError{Code: MutationErrorAmbiguous, Path: clean, Occurrences: occurrences, Message: "oldString matched more than one location; provide more context or set replaceAll"}
	}
	next := string(before)
	if opts.ReplaceAll {
		next = strings.ReplaceAll(next, opts.OldString, opts.NewString)
	} else {
		next = strings.Replace(next, opts.OldString, opts.NewString, 1)
	}
	if next == string(before) {
		return MutationResult{}, newMutationError(MutationErrorNoChanges, clean, "edit does not change the file")
	}
	if err := validateMutationContent(clean, next); err != nil {
		return MutationResult{}, newMutationError(MutationErrorInvalid, clean, "edited file is invalid or too large")
	}
	if err := s.writeMutationLocked(ctx, scope, clean, []byte(next), false); err != nil {
		return MutationResult{}, err
	}
	return mutationResult("edit_file", clean, before, next, occurrences), nil
}

// PutOptions configures a whole-file write of arbitrary bytes (text or
// binary). With neither CreateOnly nor ExpectedVersion the write is an upsert.
type PutOptions struct {
	Path string
	Data []byte
	// CreateOnly fails with target_exists when the path already exists.
	CreateOnly bool
	// ExpectedVersion, when set, replaces only an existing file whose current
	// version still matches (stale_source otherwise; target_not_found when
	// the file is missing).
	ExpectedVersion string
}

// PutFile writes one whole file of text or binary bytes atomically. Text is
// bounded by MaxTextFileBytes and binary content by MaxBinaryWriteBytes; an
// over-bound write returns *FileTooLargeError. An unchanged write does not
// advance the source revision. The result reports Created and Binary.
func (s *FileStore) PutFile(ctx context.Context, scope Scope, opts PutOptions) (MutationResult, error) {
	if s == nil {
		return MutationResult{}, errors.New("project workspace store is not configured")
	}
	clean, err := cleanProjectPath(opts.Path)
	if err != nil {
		return MutationResult{}, err
	}
	if err := validateFileBytes(clean, opts.Data); err != nil {
		return MutationResult{}, err
	}
	expected := strings.TrimSpace(opts.ExpectedVersion)
	if expected != "" {
		if err := validateExpectedVersion(clean, expected); err != nil {
			return MutationResult{}, err
		}
	}
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()

	current, err := s.inspectMutationTarget(ctx, scope, clean)
	if err != nil {
		return MutationResult{}, err
	}
	if opts.CreateOnly && current.existed {
		return MutationResult{}, newMutationError(MutationErrorTargetExists, clean, "target already exists")
	}
	if expected != "" {
		if !current.existed {
			return MutationResult{}, newMutationError(MutationErrorTargetNotFound, clean, "target file does not exist")
		}
		if current.version != expected {
			return MutationResult{}, newMutationError(MutationErrorStale, clean, "expectedVersion does not match the current file")
		}
	}
	result := putMutationResult(clean, current, opts.Data)
	if current.existed && current.version == result.Version {
		result.Changed = false
		return result, nil
	}
	if err := s.writeMutationLocked(ctx, scope, clean, opts.Data, !current.existed); err != nil {
		return MutationResult{}, err
	}
	return result, nil
}

// putMutationResult renders a whole-file write: a diffed text result when
// both sides are bounded text, otherwise a binary result without line data.
func putMutationResult(clean string, current mutationTarget, data []byte) MutationResult {
	var result MutationResult
	if !isBinary(data) && len(data) <= MaxWriteBytes && (!current.existed || (current.content != nil && !current.binary)) {
		result = mutationResult("put_file", clean, current.content, string(data), 0)
	} else {
		result = binaryMutationResult("put_file", clean, int64(len(data)), fileVersion(data))
		result.Binary = isBinary(data)
	}
	result.Created = !current.existed
	return result
}

func binaryMutationResult(operation, filePath string, size int64, version string) MutationResult {
	return MutationResult{
		Operation: operation,
		Changed:   true,
		Path:      filePath,
		Size:      size,
		Version:   version,
		Binary:    true,
	}
}

// FileMetadata describes one workspace file without its content.
type FileMetadata struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Version string `json:"version"`
	Binary  bool   `json:"binary"`
}

// InspectFile returns the size, kind, and whole-file version of one regular
// file of any size. A missing file wraps fs.ErrNotExist.
func (s *FileStore) InspectFile(ctx context.Context, scope Scope, rawPath string) (FileMetadata, error) {
	if s == nil {
		return FileMetadata{}, errors.New("project workspace store is not configured")
	}
	clean, err := cleanProjectPath(rawPath)
	if err != nil {
		return FileMetadata{}, err
	}
	current, err := s.inspectMutationTarget(ctx, scope, clean)
	if err != nil {
		return FileMetadata{}, err
	}
	if !current.existed {
		return FileMetadata{}, fmt.Errorf("inspect %q: %w", clean, fs.ErrNotExist)
	}
	return FileMetadata{Path: clean, Size: current.size, Version: current.version, Binary: current.binary}, nil
}

// mutationTarget describes a file before a mutation without assuming it is
// small text. content is retained only for bounded text (≤ MaxWriteBytes).
type mutationTarget struct {
	existed bool
	size    int64
	version string
	binary  bool
	content []byte
}

// inspectMutationTarget streams one regular file to compute its version and
// classify it, retaining the bytes only when they are bounded text. The
// caller must hold mutationMu.
func (s *FileStore) inspectMutationTarget(ctx context.Context, scope Scope, clean string) (mutationTarget, error) {
	_, f, info, err := s.openRegularFile(ctx, scope, clean)
	if errors.Is(err, fs.ErrNotExist) {
		return mutationTarget{}, nil
	}
	if err != nil {
		return mutationTarget{}, err
	}
	defer func() { _ = f.Close() }()
	hash := sha256.New()
	detector := &textDetector{}
	var retained bytes.Buffer
	sinks := []io.Writer{hash, detector}
	if info.Size() <= MaxWriteBytes {
		sinks = append(sinks, &retained)
	}
	if _, err := io.Copy(io.MultiWriter(sinks...), contextReader{ctx: ctx, r: f}); err != nil {
		return mutationTarget{}, fmt.Errorf("read %q: %w", clean, err)
	}
	target := mutationTarget{
		existed: true,
		size:    info.Size(),
		version: "sha256:" + hex.EncodeToString(hash.Sum(nil)),
		binary:  !detector.Text(),
	}
	if retained.Len() <= MaxWriteBytes && int64(retained.Len()) == info.Size() {
		target.content = retained.Bytes()
	}
	return target, nil
}

// DeleteFile removes one existing regular file of any size or kind while
// holding the workspace mutation lock. The remove is preceded by a
// symlink-safe preflight; the version is computed by streaming the file.
func (s *FileStore) DeleteFile(ctx context.Context, scope Scope, opts DeleteOptions) (MutationResult, error) {
	if s == nil {
		return MutationResult{}, errors.New("project workspace store is not configured")
	}
	clean, err := cleanProjectPath(opts.Path)
	if err != nil {
		return MutationResult{}, err
	}
	if err := validateExpectedVersion(clean, opts.ExpectedVersion); err != nil {
		return MutationResult{}, err
	}
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()
	current, err := s.inspectMutationTarget(ctx, scope, clean)
	if err != nil {
		return MutationResult{}, err
	}
	if !current.existed {
		return MutationResult{}, newMutationError(MutationErrorTargetNotFound, clean, "source file does not exist")
	}
	if current.version != strings.TrimSpace(opts.ExpectedVersion) {
		return MutationResult{}, newMutationError(MutationErrorStale, clean, "expectedVersion does not match the current file")
	}
	dir, err := s.scopeDir(scope)
	if err != nil {
		return MutationResult{}, err
	}
	target := filepath.Join(dir, filepath.FromSlash(clean))
	if err := rejectSymlinkComponents(dir, clean, true); err != nil {
		return MutationResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return MutationResult{}, err
	}
	backupDir, err := os.MkdirTemp(filepath.Dir(target), treeBackupPrefix)
	if err != nil {
		return MutationResult{}, fmt.Errorf("prepare backup for %q: %w", clean, err)
	}
	defer func() { _ = os.Remove(backupDir) }()
	mutation, err := s.beginSourceMutation(ctx, scope, []string{clean})
	if err != nil {
		return MutationResult{}, err
	}
	backup := filepath.Join(backupDir, "source")
	if err := os.Rename(target, backup); err != nil {
		return MutationResult{}, errors.Join(fmt.Errorf("delete %q: %w", clean, err), s.failSourceMutation(ctx, scope, mutation, true))
	}
	if err := s.completeSourceMutation(ctx, scope, mutation, clean); err != nil {
		// Capacity rejection happens before any status patch. Restore the exact
		// file, without overwriting a new file that appeared at its old path.
		if errors.Is(err, ErrLedgerCapacity) {
			rollbackErr := linkAndRemoveSource(backup, target)
			return MutationResult{}, errors.Join(err, rollbackErr, s.failSourceMutation(ctx, scope, mutation, rollbackErr == nil))
		}
		return MutationResult{}, errors.Join(err, os.Remove(backup), s.failSourceMutation(ctx, scope, mutation, false))
	}
	if err := os.Remove(backup); err != nil {
		return MutationResult{}, fmt.Errorf("remove backup for %q: %w", clean, err)
	}
	if current.content == nil || current.binary {
		result := binaryMutationResult("delete_file", clean, 0, "")
		result.Binary = current.binary
		return result, nil
	}
	return mutationResult("delete_file", clean, current.content, "", 0), nil
}

// MoveFile moves one regular file to a new project-relative path without
// replacing a destination that appears after preflight. Both endpoints are
// preflighted under the mutation lock before the source revision advances.
func (s *FileStore) MoveFile(ctx context.Context, scope Scope, opts MoveOptions) (MutationResult, error) {
	if s == nil {
		return MutationResult{}, errors.New("project workspace store is not configured")
	}
	source, err := cleanProjectPath(opts.SourcePath)
	if err != nil {
		return MutationResult{}, err
	}
	destination, err := cleanProjectPath(opts.DestinationPath)
	if err != nil {
		return MutationResult{}, err
	}
	if source == destination {
		return MutationResult{}, newMutationError(MutationErrorNoChanges, source, "source and destination are the same")
	}
	if err := validateExpectedVersion(source, opts.ExpectedVersion); err != nil {
		return MutationResult{}, err
	}
	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()
	current, err := s.inspectMutationTarget(ctx, scope, source)
	if err != nil {
		return MutationResult{}, err
	}
	if !current.existed {
		return MutationResult{}, newMutationError(MutationErrorTargetNotFound, source, "source file does not exist")
	}
	if current.version != strings.TrimSpace(opts.ExpectedVersion) {
		return MutationResult{}, newMutationError(MutationErrorStale, source, "expectedVersion does not match the current file")
	}
	destinationExists, err := s.FileExists(ctx, scope, destination)
	if err != nil {
		return MutationResult{}, err
	}
	if destinationExists {
		return MutationResult{}, newMutationError(MutationErrorTargetExists, destination, "destination file already exists")
	}
	dir, err := s.scopeDir(scope)
	if err != nil {
		return MutationResult{}, err
	}
	sourceTarget := filepath.Join(dir, filepath.FromSlash(source))
	destinationTarget := filepath.Join(dir, filepath.FromSlash(destination))
	if err := ensureWithin(dir, sourceTarget); err != nil {
		return MutationResult{}, err
	}
	if err := ensureWithin(dir, destinationTarget); err != nil {
		return MutationResult{}, err
	}
	if err := rejectSymlinkComponents(dir, source, true); err != nil {
		return MutationResult{}, err
	}
	if err := mkdirAllForFile(dir, destination); err != nil {
		return MutationResult{}, fmt.Errorf("create parent directory for %q: %w", destination, err)
	}
	if err := rejectSymlinkComponents(dir, destination, false); err != nil {
		return MutationResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return MutationResult{}, err
	}
	mutation, err := s.beginSourceMutation(ctx, scope, []string{source, destination})
	if err != nil {
		return MutationResult{}, err
	}
	if err := linkAndRemoveSource(sourceTarget, destinationTarget); err != nil {
		var rollbackErr *incompleteMoveRollbackError
		treeRestored := !errors.As(err, &rollbackErr)
		if errors.Is(err, fs.ErrExist) {
			return MutationResult{}, errors.Join(newMutationError(MutationErrorTargetExists, destination, "destination file appeared during move"), s.failSourceMutation(ctx, scope, mutation, treeRestored))
		}
		return MutationResult{}, errors.Join(fmt.Errorf("move %q to %q: %w", source, destination, err), s.failSourceMutation(ctx, scope, mutation, treeRestored))
	}
	if err := s.completeSourceMutationMarking(ctx, scope, mutation, []string{destination}, []string{source}); err != nil {
		if errors.Is(err, ErrLedgerCapacity) {
			rollbackErr := linkAndRemoveSource(destinationTarget, sourceTarget)
			return MutationResult{}, errors.Join(err, rollbackErr, s.failSourceMutation(ctx, scope, mutation, rollbackErr == nil))
		}
		return MutationResult{}, errors.Join(err, s.failSourceMutation(ctx, scope, mutation, false))
	}
	var result MutationResult
	if current.content == nil || current.binary {
		result = binaryMutationResult("move_file", destination, current.size, current.version)
		result.Binary = current.binary
	} else {
		result = mutationResult("move_file", destination, current.content, string(current.content), 0)
	}
	result.PreviousPath = source
	result.Paths = []string{source, destination}
	return result, nil
}

// linkAndRemoveSource implements a no-replace move for regular files. A hard
// link reserves the destination atomically and fails with ErrExist if another
// writer wins the race. If source removal fails after linking, remove the new
// link so callers do not observe a partial move.
func linkAndRemoveSource(source, destination string) error {
	if err := os.Link(source, destination); err != nil {
		return err
	}
	if err := os.Remove(source); err == nil {
		return nil
	} else {
		rollbackErr := os.Remove(destination)
		if rollbackErr != nil {
			return errors.Join(err, &incompleteMoveRollbackError{err: fmt.Errorf("rollback destination: %w", rollbackErr)})
		}
		return err
	}
}

type incompleteMoveRollbackError struct {
	err error
}

func (e *incompleteMoveRollbackError) Error() string {
	return e.err.Error()
}

func (e *incompleteMoveRollbackError) Unwrap() error {
	return e.err
}

func (s *FileStore) writeMutationLocked(ctx context.Context, scope Scope, clean string, content []byte, createOnly bool) error {
	mutation, err := s.beginSourceMutation(ctx, scope, []string{clean})
	if err != nil {
		return err
	}
	if err := s.writeMutationFile(ctx, scope, clean, content, 0, createOnly); err != nil {
		return errors.Join(err, s.failSourceMutation(ctx, scope, mutation, true))
	}
	// The path is marked uncommitted with the revision, in one ledger write.
	if err := s.completeSourceMutationMarking(ctx, scope, mutation, []string{clean}, nil); err != nil {
		return errors.Join(err, s.failSourceMutation(ctx, scope, mutation, false))
	}
	return nil
}

func (s *FileStore) writeMutationFile(ctx context.Context, scope Scope, clean string, content []byte, mode fs.FileMode, createOnly bool) error {
	dir, err := s.scopeDir(scope)
	if err != nil {
		return err
	}
	target := filepath.Join(dir, filepath.FromSlash(clean))
	if err := ensureWithin(dir, target); err != nil {
		return err
	}
	if err := mkdirAllForFile(dir, clean); err != nil {
		return fmt.Errorf("create parent directory for %q: %w", clean, err)
	}
	if err := rejectSymlink(target, clean); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if mode == 0 {
		mode = 0o644
	}
	if err := writeFileAtomically(filepath.Dir(target), target, content, mode, createOnly); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return newMutationError(MutationErrorConflict, clean, "target appeared during mutation")
		}
		return fmt.Errorf("write %q: %w", clean, err)
	}
	return nil
}
