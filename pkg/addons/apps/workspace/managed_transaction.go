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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	// Managed transactions are deliberately bounded. Text content contributes
	// at most 8 MiB to the 16 MiB combined text payload-and-preimage budget for
	// diff paths. A transaction containing Data may also carry up to 48 MiB of
	// total payload, with all payloads and preimages together capped at 73 MiB.
	maxManagedTransactionChanges             = 400
	maxManagedTransactionBytes               = 8 << 20
	maxManagedTransactionRetainedBytes       = 2 * maxManagedTransactionBytes
	maxManagedTransactionBinaryPayloadBytes  = 48 << 20
	maxManagedTransactionBinaryRetainedBytes = maxManagedTransactionBinaryPayloadBytes + MaxBinaryWriteBytes
	maxManagedTransactionTextRetainedBytes   = maxManagedTransactionRetainedBytes
	managedTransactionTempPrefix             = workspaceTempFilePrefix + "txn-"
	managedTransactionBackupPrefix           = workspaceTempFilePrefix + "backup-"
)

// ManagedFileOperation identifies one operation in a bounded managed-file
// transaction. The operation names intentionally mirror the ordinary
// FileStore mutation contract.
type ManagedFileOperation string

const (
	ManagedFileCreate  ManagedFileOperation = "create"
	ManagedFileReplace ManagedFileOperation = "replace"
	ManagedFileDelete  ManagedFileOperation = "delete"
)

// ManagedFileChange is one create, replace, or delete in a managed-file
// transaction. Replace and delete require the complete current content
// version returned by ReadFile. Create is create-only and must omit
// ExpectedVersion.
type ManagedFileChange struct {
	Path      string
	Operation ManagedFileOperation
	Content   string
	// Data admits bounded binary uploads; nil retains the text-only contract.
	Data            []byte
	ExpectedVersion string
}

type managedTransactionEntry struct {
	change     ManagedFileChange
	clean      string
	target     string
	before     []byte
	existed    bool
	mode       fs.FileMode
	changed    bool
	stagePath  string
	backupPath string
	backedUp   bool
	committed  bool
}

// ApplyManagedTransaction applies a bounded set of file mutations while
// holding one workspace mutation lock. All targets are validated and their
// expected versions checked before the first target is changed. Non-delete
// contents are staged in the workspace filesystem, existing targets are
// renamed to same-filesystem backups, and any later failure restores entries
// in reverse order under the same lock. A successful transaction advances the
// durable source revision exactly once, even when it contains many files, and
// marks every path it changed uncommitted in that same ledger write.
func (s *FileStore) ApplyManagedTransaction(ctx context.Context, scope Scope, changes []ManagedFileChange) ([]MutationResult, error) {
	if s == nil {
		return nil, errors.New("project workspace store is not configured")
	}
	if len(changes) == 0 {
		return nil, nil
	}
	if len(changes) > maxManagedTransactionChanges {
		return nil, newMutationError(MutationErrorInvalid, "", "managed transaction contains too many files")
	}

	s.mutationMu.Lock()
	defer s.mutationMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := s.scopeDir(scope)
	if err != nil {
		return nil, err
	}
	entries, err := s.preflightManagedTransaction(ctx, scope, dir, changes)
	if err != nil {
		return nil, err
	}

	results := managedTransactionResults(entries)
	changed := false
	for _, entry := range entries {
		if entry.changed {
			changed = true
			break
		}
	}
	if !changed {
		return results, nil
	}

	// scopeDir intentionally does not create a source directory. Staging is
	// same-filesystem, so create the directory once before creating temporary
	// files. It is harmless if a failed first mutation leaves an empty scope
	// directory; no managed target bytes have been committed in that case.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create workspace transaction directory: %w", err)
	}
	stageDir, err := os.MkdirTemp(dir, managedTransactionTempPrefix)
	if err != nil {
		return nil, fmt.Errorf("stage workspace transaction: %w", err)
	}
	defer func() { _ = os.RemoveAll(stageDir) }()
	backupDir, err := os.MkdirTemp(dir, managedTransactionBackupPrefix)
	if err != nil {
		return nil, fmt.Errorf("prepare workspace transaction backup: %w", err)
	}
	defer func() { _ = os.RemoveAll(backupDir) }()

	if err := stageManagedTransaction(entries, stageDir, ctx); err != nil {
		return nil, err
	}

	var mutation *sourceMutation
	rollback := func(cause error) error {
		rollbackErr, treeRestored := s.rollbackManagedTransaction(entries, cause)
		return errors.Join(rollbackErr, s.failSourceMutation(ctx, scope, mutation, treeRestored))
	}
	changedPaths := make([]string, 0, len(entries))
	var written, deleted []string
	for _, entry := range entries {
		if entry.changed {
			changedPaths = append(changedPaths, entry.clean)
			if entry.change.Operation == ManagedFileDelete {
				deleted = append(deleted, entry.clean)
			} else {
				written = append(written, entry.clean)
			}
		}
	}
	for index, entry := range entries {
		if !entry.changed {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, rollback(err)
		}
		// Re-read immediately before each commit to detect intervening changes.
		// Supported writers use the project owner and FileStore mutation lock;
		// this read alone cannot fence an uncoordinated filesystem writer.
		if err := s.verifyManagedTransactionEntry(ctx, scope, entry); err != nil {
			return nil, rollback(err)
		}
		if s.managedTransactionHook != nil {
			if err := s.managedTransactionHook(entry.change); err != nil {
				return nil, rollback(err)
			}
		}
		if mutation == nil {
			var err error
			mutation, err = s.beginSourceMutation(ctx, scope, changedPaths)
			if err != nil {
				return nil, rollback(err)
			}
		}
		if err := commitManagedTransactionEntry(entry, dir, backupDir, index); err != nil {
			return nil, rollback(err)
		}
	}
	// The written paths are marked uncommitted with the revision, in one
	// ledger write.
	if err := s.completeSourceMutationMarking(ctx, scope, mutation, written, deleted); err != nil {
		return nil, rollback(err)
	}

	return results, nil
}

func (s *FileStore) preflightManagedTransaction(ctx context.Context, scope Scope, dir string, changes []ManagedFileChange) ([]*managedTransactionEntry, error) {
	payloadLimit, retainedLimit := managedTransactionLimits(changes)
	return s.preflightManagedTransactionWithLimits(ctx, scope, dir, changes, payloadLimit, retainedLimit)
}

func managedTransactionLimits(changes []ManagedFileChange) (payload, retained int) {
	for _, change := range changes {
		if change.Data != nil {
			return maxManagedTransactionBinaryPayloadBytes, maxManagedTransactionBinaryRetainedBytes
		}
	}
	return maxManagedTransactionBytes, maxManagedTransactionRetainedBytes
}

func (s *FileStore) preflightManagedTransactionWithLimits(ctx context.Context, scope Scope, dir string, changes []ManagedFileChange, payloadLimit, retainedLimit int) ([]*managedTransactionEntry, error) {
	entries := make([]*managedTransactionEntry, 0, len(changes))
	seen := make(map[string]struct{}, len(changes))
	var payloadBytes, textPayloadBytes, preimageBytes, textPreimageBytes int
	for _, change := range changes {
		if change.Data != nil && change.Content != "" {
			return nil, newMutationError(MutationErrorInvalid, change.Path, "content and data cannot be combined")
		}
		payloadSize := managedTransactionPayloadSize(change)
		if payloadSize > payloadLimit || payloadBytes > payloadLimit-payloadSize {
			return nil, newMutationError(MutationErrorInvalid, change.Path, "managed transaction content is too large")
		}
		payloadBytes += payloadSize
		if change.Data == nil {
			if payloadSize > maxManagedTransactionBytes || textPayloadBytes > maxManagedTransactionBytes-payloadSize {
				return nil, newMutationError(MutationErrorInvalid, change.Path, "managed transaction text content is too large")
			}
			textPayloadBytes += payloadSize
		}
	}
	if payloadBytes > retainedLimit {
		return nil, newMutationError(MutationErrorInvalid, "", "managed transaction content is too large")
	}
	var conflict *MutationError
	for _, change := range changes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		clean, err := cleanProjectPath(change.Path)
		if err != nil {
			return nil, newMutationError(MutationErrorInvalid, change.Path, "managed transaction path is invalid")
		}
		if _, exists := seen[clean]; exists {
			return nil, newMutationError(MutationErrorInvalid, clean, "managed transaction paths must be unique")
		}
		seen[clean] = struct{}{}
		if err := rejectSymlinkComponents(dir, clean, false); err != nil {
			return nil, err
		}

		if change.Data != nil {
			if err := ValidateFileBytes(clean, change.Data); err != nil {
				return nil, err
			}
		}
		entry := &managedTransactionEntry{change: change, clean: clean, target: filepath.Join(dir, filepath.FromSlash(clean)), mode: 0o644, changed: true}
		switch change.Operation {
		case ManagedFileCreate:
			if strings.TrimSpace(change.ExpectedVersion) != "" {
				return nil, newMutationError(MutationErrorInvalid, clean, "create must not include expectedVersion")
			}
			if err := validateManagedContent(clean, change); err != nil {
				return nil, newMutationError(MutationErrorInvalid, clean, "managed transaction content is invalid")
			}
		case ManagedFileReplace:
			if err := validateExpectedVersion(clean, change.ExpectedVersion); err != nil {
				return nil, err
			}
			if err := validateManagedContent(clean, change); err != nil {
				return nil, newMutationError(MutationErrorInvalid, clean, "managed transaction content is invalid")
			}
		case ManagedFileDelete:
			if err := validateExpectedVersion(clean, change.ExpectedVersion); err != nil {
				return nil, err
			}
		default:
			return nil, newMutationError(MutationErrorInvalid, clean, "managed transaction operation is unsupported")
		}
		readLimit := MaxWriteBytes
		if change.Data != nil {
			readLimit = MaxBinaryWriteBytes
		}
		remaining := retainedLimit - payloadBytes - preimageBytes
		textRemaining := maxManagedTransactionTextRetainedBytes - textPayloadBytes - textPreimageBytes
		before, existed, err := s.readManagedTransactionPreimage(ctx, dir, clean, readLimit, remaining, textRemaining, change.Data == nil)
		if err != nil {
			var tooLarge *workspaceFileTooLargeError
			if errors.As(err, &tooLarge) {
				return nil, newMutationError(MutationErrorInvalid, clean, tooLarge.Error())
			}
			return nil, err
		}
		if len(before) > remaining {
			return nil, newMutationError(MutationErrorInvalid, clean, "managed transaction content is too large")
		}
		preimageBytes += len(before)
		if change.Data == nil {
			textPreimageBytes += len(before)
			if textPreimageBytes > maxManagedTransactionTextRetainedBytes-textPayloadBytes {
				return nil, newMutationError(MutationErrorInvalid, clean, "managed transaction text content is too large")
			}
		}
		entry.before, entry.existed = before, existed
		switch change.Operation {
		case ManagedFileCreate:
			if existed {
				conflict = appendManagedConflict(conflict, newMutationError(MutationErrorTargetExists, clean, "target already exists"))
				continue
			}
		case ManagedFileReplace, ManagedFileDelete:
			if !existed {
				conflict = appendManagedConflict(conflict, newMutationError(MutationErrorTargetNotFound, clean, "target file does not exist"))
				continue
			}
			if err := requireExpectedVersion(clean, before, change.ExpectedVersion); err != nil {
				var stale *MutationError
				if !errors.As(err, &stale) {
					return nil, err
				}
				conflict = appendManagedConflict(conflict, stale)
				continue
			}
			if change.Data == nil && isBinary(before) {
				return nil, newMutationError(MutationErrorInvalid, clean, "source file is not UTF-8 text")
			}
		}
		if existed {
			info, statErr := os.Lstat(entry.target)
			if statErr != nil {
				return nil, fmt.Errorf("stat %q: %w", clean, statErr)
			}
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return nil, fmt.Errorf("path %q is not a regular file", clean)
			}
			entry.mode = info.Mode().Perm()
		}
		if change.Operation == ManagedFileReplace && managedTransactionBytesEqual(before, change) {
			entry.changed = false
		}
		entries = append(entries, entry)
	}
	if conflict != nil {
		return nil, conflict
	}
	return entries, nil
}

func managedTransactionPayloadSize(change ManagedFileChange) int {
	if change.Data != nil {
		return len(change.Data)
	}
	return len(change.Content)
}

func (s *FileStore) readManagedTransactionPreimage(ctx context.Context, dir, clean string, fileLimit, aggregateRemaining, textAggregateRemaining int, countText bool) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if aggregateRemaining < 0 {
		return nil, false, newMutationError(MutationErrorInvalid, clean, "managed transaction content is too large")
	}
	target := filepath.Join(dir, filepath.FromSlash(clean))
	if err := ensureWithin(dir, target); err != nil {
		return nil, false, err
	}
	if err := rejectSymlinkComponents(dir, clean, true); err != nil {
		return nil, false, err
	}
	info, err := os.Lstat(target)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("stat %q: %w", clean, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, false, fmt.Errorf("path %q is a symlink", clean)
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("path %q is not a regular file", clean)
	}
	if info.Size() > int64(fileLimit) {
		return nil, true, &workspaceFileTooLargeError{path: clean, size: info.Size(), limit: fileLimit}
	}
	if info.Size() > int64(aggregateRemaining) {
		return nil, true, newMutationError(MutationErrorInvalid, clean, "managed transaction content is too large")
	}
	if countText && info.Size() > int64(textAggregateRemaining) {
		return nil, true, newMutationError(MutationErrorInvalid, clean, "managed transaction text content is too large")
	}
	f, err := os.Open(target)
	if err != nil {
		return nil, false, fmt.Errorf("open %q: %w", clean, err)
	}
	defer func() { _ = f.Close() }()
	// Allocate only the size already checked against the total and, on text
	// diff paths, text retained-byte budgets. Reading into this exact buffer
	// avoids io.ReadAll growing capacity past either remaining budget.
	before := make([]byte, int(info.Size()))
	n, readErr := f.ReadAt(before, 0)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return nil, false, fmt.Errorf("read %q: %w", clean, readErr)
	}
	if n != len(before) {
		return nil, false, newMutationError(MutationErrorConflict, clean, "target changed during transaction")
	}
	return before, true, nil
}

func managedTransactionBytesEqual(before []byte, change ManagedFileChange) bool {
	if change.Data != nil {
		return bytes.Equal(before, change.Data)
	}
	if len(before) != len(change.Content) {
		return false
	}
	for i := range before {
		if before[i] != change.Content[i] {
			return false
		}
	}
	return true
}

func managedTransactionContentBytes(change ManagedFileChange) []byte {
	if change.Data != nil {
		return change.Data
	}
	return []byte(change.Content)
}

func validateManagedContent(path string, change ManagedFileChange) error {
	if change.Data != nil {
		return ValidateFileBytes(path, change.Data)
	}
	if _, err := cleanProjectPath(path); err != nil {
		return err
	}
	if len(change.Content) > MaxWriteBytes {
		return fmt.Errorf("file %q is too large: %d > %d bytes", path, len(change.Content), MaxWriteBytes)
	}
	if !validTextContent(change.Content) {
		return fmt.Errorf("file %q must be UTF-8 text without NUL bytes", path)
	}
	return nil
}

func appendManagedConflict(existing, next *MutationError) *MutationError {
	if existing == nil {
		return next
	}
	existing.ChangedFiles = append(existing.ChangedFiles, next.ChangedFiles...)
	return existing
}

func stageManagedTransaction(entries []*managedTransactionEntry, stageDir string, ctx context.Context) error {
	for index, entry := range entries {
		if !entry.changed || entry.change.Operation == ManagedFileDelete {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		stagePath := filepath.Join(stageDir, fmt.Sprintf("%08d", index))
		if err := writeFileAtomically(stageDir, stagePath, managedTransactionContentBytes(entry.change), entry.mode, false); err != nil {
			return fmt.Errorf("stage %q: %w", entry.clean, err)
		}
		entry.stagePath = stagePath
	}
	return nil
}

func (s *FileStore) verifyManagedTransactionEntry(ctx context.Context, scope Scope, entry *managedTransactionEntry) error {
	readLimit := MaxWriteBytes
	if entry.change.Data != nil {
		readLimit = MaxBinaryWriteBytes
	}
	current, existed, err := s.readMutationTargetLimited(ctx, scope, entry.clean, readLimit)
	if err != nil {
		var tooLarge *workspaceFileTooLargeError
		if errors.As(err, &tooLarge) {
			return newMutationError(MutationErrorInvalid, entry.clean, tooLarge.Error())
		}
		return err
	}
	switch entry.change.Operation {
	case ManagedFileCreate:
		if existed {
			return newMutationError(MutationErrorConflict, entry.clean, "target appeared during transaction")
		}
	case ManagedFileReplace, ManagedFileDelete:
		if !existed {
			return newMutationError(MutationErrorTargetNotFound, entry.clean, "target file disappeared during transaction")
		}
		if err := requireExpectedVersion(entry.clean, current, entry.change.ExpectedVersion); err != nil {
			return err
		}
	}
	return nil
}

func commitManagedTransactionEntry(entry *managedTransactionEntry, dir, backupDir string, index int) error {
	if err := ensureWithin(dir, entry.target); err != nil {
		return err
	}
	if err := mkdirAllForFile(dir, entry.clean); err != nil {
		return fmt.Errorf("create parent directory for %q: %w", entry.clean, err)
	}
	if err := rejectSymlinkComponents(dir, entry.clean, true); err != nil {
		return err
	}
	if entry.existed {
		entry.backupPath = filepath.Join(backupDir, fmt.Sprintf("%08d", index))
		if err := os.Rename(entry.target, entry.backupPath); err != nil {
			return fmt.Errorf("backup %q: %w", entry.clean, err)
		}
		entry.backedUp = true
	}

	switch entry.change.Operation {
	case ManagedFileCreate:
		if err := os.Link(entry.stagePath, entry.target); err != nil {
			if errors.Is(err, fs.ErrExist) {
				return newMutationError(MutationErrorConflict, entry.clean, "target appeared during transaction")
			}
			return fmt.Errorf("create %q: %w", entry.clean, err)
		}
		entry.committed = true
		if err := os.Remove(entry.stagePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove staged create %q: %w", entry.clean, err)
		}
	case ManagedFileReplace:
		if err := os.Rename(entry.stagePath, entry.target); err != nil {
			return fmt.Errorf("replace %q: %w", entry.clean, err)
		}
		entry.committed = true
	case ManagedFileDelete:
		// Existing delete targets were already renamed into the backup above;
		// the rename is the delete commit and leaves no live target to remove.
		entry.committed = true
	default:
		return newMutationError(MutationErrorInvalid, entry.clean, "managed transaction operation is unsupported")
	}
	return nil
}

func (s *FileStore) rollbackManagedTransaction(entries []*managedTransactionEntry, cause error) (error, bool) {
	var rollbackErrs []error
	for index := len(entries) - 1; index >= 0; index-- {
		entry := entries[index]
		if !entry.committed && !entry.backedUp {
			continue
		}
		if entry.committed {
			if err := os.Remove(entry.target); err != nil && !errors.Is(err, fs.ErrNotExist) {
				rollbackErrs = append(rollbackErrs, fmt.Errorf("rollback target %q: %w", entry.clean, err))
			}
		}
		if entry.backedUp {
			if err := mkdirAllForFile(filepath.Dir(entry.target), filepath.Base(entry.target)); err != nil {
				rollbackErrs = append(rollbackErrs, fmt.Errorf("rollback parent %q: %w", entry.clean, err))
				continue
			}
			if err := os.Rename(entry.backupPath, entry.target); err != nil {
				rollbackErrs = append(rollbackErrs, fmt.Errorf("rollback backup %q: %w", entry.clean, err))
			}
		}
	}
	if len(rollbackErrs) == 0 {
		return cause, true
	}
	return errors.Join(cause, errors.Join(rollbackErrs...)), false
}

func managedTransactionResults(entries []*managedTransactionEntry) []MutationResult {
	results := make([]MutationResult, 0, len(entries))
	for _, entry := range entries {
		afterBytes := managedTransactionContentBytes(entry.change)
		operation := "replace_file"
		switch entry.change.Operation {
		case ManagedFileCreate:
			operation = "create_file"
		case ManagedFileDelete:
			operation = "delete_file"
			afterBytes = nil
		}
		var result MutationResult
		// Data avoids stringifying the payload or building a diff here: even
		// bounded printable uploads would otherwise allocate another copy plus
		// line/diff buffers outside the retained-byte budget. Binary still
		// describes the bytes, not which input field carried them.
		if entry.change.Data != nil {
			version := fileVersion(afterBytes)
			if entry.change.Operation == ManagedFileDelete {
				version = ""
			}
			result = MutationResult{Operation: operation, Path: entry.clean, Size: int64(len(afterBytes)), Version: version, Binary: isBinary(afterBytes)}
		} else {
			result = mutationResult(operation, entry.clean, entry.before, string(afterBytes), 0)
		}
		result.Created = entry.change.Operation == ManagedFileCreate
		result.Changed = entry.changed
		results = append(results, result)
	}
	return results
}
