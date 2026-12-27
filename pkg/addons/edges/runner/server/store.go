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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

const (
	legacyStateVersion = 1
	stateVersion       = 2
)

type persistedState struct {
	Environments map[string]*warmEnvironment  `json:"environments,omitempty"`
	Version      int                          `json:"version"`
	Attempts     map[string]*attemptRecord    `json:"attempts"`
	Operations   map[string]operationRecord   `json:"operations"`
	Events       map[string][]runner.Event    `json:"events"`
	Artifacts    map[string]artifactRecord    `json:"artifacts"`
	Reservations map[string]reservationRecord `json:"reservations"`
	Sessions     map[string]*sessionRecord    `json:"sessions,omitempty"`

	// migratedLegacyShutdown holds one-shot in-memory markers. They let the
	// runner append a truthful needs_input event after the narrowly-scoped
	// v1 receipt migration without persisting migration bookkeeping.
	migratedLegacyShutdown map[string]struct{} `json:"-"`
}

type attemptRecord struct {
	// EventJournalBytes commits the durable replay prefix alongside the receipt.
	EventJournalBytes         int64  `json:"eventJournalBytes,omitempty"`
	CleanupDelegated          bool   `json:"cleanupDelegated,omitempty"`
	CleanupEligible           bool   `json:"cleanupEligible,omitempty"`
	CleanupAttempts           int    `json:"cleanupAttempts,omitempty"`
	CleanupError              string `json:"cleanupError,omitempty"`
	CleanupDone               bool   `json:"cleanupDone,omitempty"`
	ProcessCleanupUnconfirmed bool   `json:"processCleanupUnconfirmed,omitempty"`
	ProcessCleanupReference   string `json:"processCleanupReference,omitempty"`
	cleanupRunning            bool

	Receipt       runner.Receipt        `json:"receipt"`
	Start         runner.StartRequest   `json:"start"`
	Fingerprint   string                `json:"fingerprint"`
	Resources     []string              `json:"resources,omitempty"`
	ArtifactSpecs []runner.ArtifactSpec `json:"artifactSpecs,omitempty"`
	CancelPending bool                  `json:"cancelPending,omitempty"`
	OutputBytes   int64                 `json:"outputBytes,omitempty"`
	LimitExceeded bool                  `json:"limitExceeded,omitempty"`
}

type operationRecord struct {
	Fingerprint string `json:"fingerprint"`
	AttemptID   string `json:"attemptID"`
}

type artifactRecord struct {
	Artifact runner.Artifact `json:"artifact"`
	Path     string          `json:"path"`
}

type reservationRecord struct {
	AttemptID string `json:"attemptID"`
}

// sessionRecord persists the non-secret logical state of one runner-managed
// ACP session so hibernated sessions can be inspected and resumed cleanly.
type sessionRecord struct {
	Info                 runner.SessionInfo `json:"info"`
	FolderID             string             `json:"folderId,omitempty"`
	SystemPromptHash     string             `json:"systemPromptHash,omitempty"`
	PermissionMode       string             `json:"permissionMode,omitempty"`
	MCPServerNames       string             `json:"mcpServerNames,omitempty"`
	DesiredConfigOptions map[string]string  `json:"desiredConfigOptions,omitempty"`
	ProxyKey             string             `json:"proxyKey,omitempty"`
	HasTurn              bool               `json:"hasTurn,omitempty"`
}

type stateStore struct {
	dir               string
	path              string
	journals          map[string]*journalWriter
	eventIndex        map[string][]journalPosition
	indexMu           sync.Mutex
	journalSizes      map[string]int64
	totalJournalBytes int64
}

func newStateStore(dir string) (*stateStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create runner state directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("protect runner state directory: %w", err)
	}
	s := &stateStore{dir: dir, path: filepath.Join(dir, "state.json"), journals: map[string]*journalWriter{}, eventIndex: map[string][]journalPosition{}, journalSizes: map[string]int64{}}
	return s, nil
}

// Call after acquiring the state-directory lock, before accepting new writes.
func (s *stateStore) loadJournalUsage() error {
	s.journalSizes = map[string]int64{}
	s.totalJournalBytes = 0
	paths, err := filepath.Glob(filepath.Join(s.dir, "events-*.jsonl"))
	if err != nil {
		return err
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			s.accountJournal(path, info.Size())
		}
	}
	return nil
}

func (s *stateStore) load() (persistedState, error) {
	state := emptyPersistedState()
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, fmt.Errorf("open runner state: %w", err)
	}
	defer func() { _ = f.Close() }()
	// The file is read whole. It is the runner's own atomic write in a 0700
	// directory, and a cap here is a trap, not a guard: the loader once read at
	// most 32 MiB while save wrote without limit, so a state that grew past
	// the cap failed to decode with "unexpected EOF" on every start and the
	// runner could never come up again. Retention (retention.go) is what keeps
	// the file small; the loader's job is to read what save wrote.
	decoder := json.NewDecoder(f)
	if err := decoder.Decode(&state); err != nil {
		return state, fmt.Errorf("decode runner state: %w", err)
	}
	switch state.Version {
	case stateVersion:
	case legacyStateVersion:
		state.Version = stateVersion
		state.migratedLegacyShutdown = migrateLegacyShutdownReceipts(state)
	default:
		return state, fmt.Errorf("unsupported runner state version %d", state.Version)
	}
	if state.Attempts == nil {
		state.Attempts = map[string]*attemptRecord{}
	}
	if state.Operations == nil {
		state.Operations = map[string]operationRecord{}
	}
	if state.Events == nil {
		state.Events = map[string][]runner.Event{}
	}
	if state.Artifacts == nil {
		state.Artifacts = map[string]artifactRecord{}
	}
	if state.Reservations == nil {
		state.Reservations = map[string]reservationRecord{}
	}
	if state.Sessions == nil {
		state.Sessions = map[string]*sessionRecord{}
	}
	return state, nil
}

func emptyPersistedState() persistedState {
	return persistedState{
		Version:                stateVersion,
		Attempts:               map[string]*attemptRecord{},
		Operations:             map[string]operationRecord{},
		Events:                 map[string][]runner.Event{},
		Artifacts:              map[string]artifactRecord{},
		Reservations:           map[string]reservationRecord{},
		Sessions:               map[string]*sessionRecord{},
		migratedLegacyShutdown: map[string]struct{}{},
	}
}

// migrateLegacyShutdownReceipts repairs only the runner/v1 receipt produced by
// the old Close path. That path used the same blocker as explicit cancellation,
// so reopening is safe only when the durable record proves all of the
// following: the receipt is cancelled, CancelPending is false, no cancel
// operation references the attempt, the blocker is exact, and a session ID is
// present. Newer state versions intentionally do not apply this migration.
func migrateLegacyShutdownReceipts(state persistedState) map[string]struct{} {
	recovered := make(map[string]struct{})
	for attemptID, attempt := range state.Attempts {
		if attempt == nil || attempt.Receipt.Phase != runner.PhaseCancelled || attempt.CancelPending || attempt.LimitExceeded || attempt.Receipt.Blocker != legacyShutdownCancellationBlocker || attempt.Receipt.LastError != nil || !validSessionID(attempt.Receipt.SessionID) {
			continue
		}
		if hasCancelOperation(state.Operations, attemptID) {
			continue
		}
		attempt.Receipt.Phase = runner.PhaseNeedsInput
		attempt.Receipt.Blocker = shutdownBlocker
		attempt.Receipt.UpdatedAt = eventNow()
		recovered[attemptID] = struct{}{}
	}
	return recovered
}

func hasCancelOperation(operations map[string]operationRecord, attemptID string) bool {
	for key, operation := range operations {
		if !strings.HasPrefix(key, "cancel\x00") {
			continue
		}
		if operation.AttemptID == attemptID {
			return true
		}
		// The operation value is authoritative in normal state, but parsing the
		// stable key as a defensive fallback prevents a malformed cancel record
		// from being mistaken for proof that no operator cancellation exists.
		parts := strings.Split(key, "\x00")
		if len(parts) >= 3 && parts[2] == attemptID {
			return true
		}
	}
	return false
}

func validSessionID(sessionID string) bool {
	if sessionID == "" || sessionID == "." || sessionID == ".." || sessionID != strings.TrimSpace(sessionID) || len(sessionID) > maxIdentifierBytes {
		return false
	}
	if strings.ContainsAny(sessionID, "/\\") || strings.Contains(sessionID, "..") {
		return false
	}
	for _, r := range sessionID {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return false
		}
	}
	return true
}

func (s *stateStore) save(state persistedState) error {
	if err := s.syncJournals(); err != nil {
		return err
	}
	state.Version = stateVersion
	// Journals own the replay history. Persist only the last cached event once
	// a durable journal exists: it preserves the append cursor after restart
	// without rewriting the entire hot cache for every progress delta. Legacy
	// attempts without a journal still need all retained events for migration.
	// After restart, cursors older than this tail intentionally replay from the
	// journal; an unavailable journal reports a replay error instead of serving
	// an incomplete snapshot history.
	events := make(map[string][]runner.Event, len(state.Events))
	for id, retained := range state.Events {
		if attempt := state.Attempts[id]; attempt != nil && attempt.EventJournalBytes > 0 && len(retained) > 1 {
			events[id] = retained[len(retained)-1:]
		} else {
			events[id] = retained
		}
	}
	state.Events = events
	b, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode runner state: %w", err)
	}
	tmp, err := os.CreateTemp(s.dir, ".state-*.tmp")
	if err != nil {
		return fmt.Errorf("create runner state temporary file: %w", err)
	}
	tmpName := tmp.Name()
	removeTemp := true
	defer func() {
		_ = tmp.Close()
		if removeTemp {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return fmt.Errorf("protect runner state temporary file: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		return fmt.Errorf("write runner state temporary file: %w", err)
	}
	if _, err := tmp.Write([]byte("\n")); err != nil {
		return fmt.Errorf("write runner state terminator: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("sync runner state temporary file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close runner state temporary file: %w", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return fmt.Errorf("replace runner state: %w", err)
	}
	removeTemp = false
	// Windows rejects FlushFileBuffers/Sync on a directory handle opened with
	// os.Open with ERROR_ACCESS_DENIED; the temporary file itself is synced
	// before rename.
	if runtime.GOOS != "windows" {
		if dir, err := os.Open(s.dir); err == nil {
			syncErr := dir.Sync()
			closeErr := dir.Close()
			if syncErr != nil {
				return fmt.Errorf("sync runner state directory: %w", syncErr)
			}
			if closeErr != nil {
				return fmt.Errorf("close runner state directory: %w", closeErr)
			}
		}
	}
	return nil
}

func eventNow() time.Time { return time.Now().UTC() }
