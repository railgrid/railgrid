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
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

func (r *Runner) serveHTTP(w http.ResponseWriter, request *http.Request) {
	if !r.authorized(request) {
		writeHTTPError(w, http.StatusUnauthorized, protocolError(runner.ErrorUnauthorized, false, "runner bearer authentication required", nil))
		return
	}
	path := strings.TrimSuffix(request.URL.Path, "/")
	switch {
	case request.Method == http.MethodGet && path == "/runner/v1/capabilities":
		writeJSON(w, http.StatusOK, r.Capabilities())
	case request.Method == http.MethodGet && path == "/runner/v1/session-meta":
		r.serveSessionMeta(w, request)
	case request.Method == http.MethodPut && strings.HasPrefix(path, "/runner/v1/attempts/"):
		r.serveAttemptInputPut(w, request, path)
	case request.Method == http.MethodPost && path == "/runner/v1/attempts":
		var body runner.StartRequest
		if err := decodeJSONBody(request, &body, r.cfg.MaxBodyBytes); err != nil {
			writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil))
			return
		}
		receipt, err := r.Start(request.Context(), body)
		if err != nil {
			writeRunnerError(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, receipt)
	case request.Method == http.MethodGet && strings.HasPrefix(path, "/runner/v1/attempts/"):
		r.serveAttemptGet(w, request, path)
	case request.Method == http.MethodPost && strings.HasPrefix(path, "/runner/v1/attempts/"):
		r.serveAttemptMutation(w, request, path)
	case request.Method == http.MethodGet && path == "/runner/v1/folders/browse":
		r.serveFolderBrowse(w, request)
	case request.Method == http.MethodGet && strings.HasPrefix(path, "/runner/v1/folders/") && strings.HasSuffix(path, "/branches"):
		r.serveFolderBranches(w, request, path)
	case request.Method == http.MethodGet && path == "/runner/v1/folder-workspaces":
		r.serveListFolderWorkspaces(w, request)
	case strings.HasPrefix(path, "/runner/v1/folder-workspaces/"):
		r.serveFolderWorkspace(w, request, path)
	case request.Method == http.MethodPost && path == "/runner/v1/sessions":
		var body runner.OpenSessionRequest
		if err := decodeJSONBody(request, &body, r.cfg.MaxBodyBytes); err != nil {
			writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil))
			return
		}
		info, err := r.OpenSession(request.Context(), body)
		if err != nil {
			writeRunnerError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, info)
	case strings.HasPrefix(path, "/runner/v1/sessions/"):
		r.serveSession(w, request, path)
	default:
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorUnavailable, false, "runner route not found", nil))
	}
}

func (r *Runner) serveSessionMeta(w http.ResponseWriter, request *http.Request) {
	q := request.URL.Query()
	for key := range q {
		if key != "folderId" {
			writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, fmt.Sprintf("unsupported query parameter %q", key), nil))
			return
		}
	}
	folderID := strings.TrimSpace(q.Get("folderId"))
	resp, err := r.SessionMeta(request.Context(), folderID)
	if err != nil {
		writeRunnerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (r *Runner) serveSession(w http.ResponseWriter, request *http.Request, path string) {
	parts := strings.Split(strings.TrimPrefix(path, "/runner/v1/sessions/"), "/")
	if len(parts) == 1 && parts[0] != "" && request.Method == http.MethodGet {
		info, err := r.GetSession(request.Context(), parts[0])
		if err != nil {
			writeRunnerError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, info)
		return
	}
	if len(parts) == 2 && parts[0] != "" && parts[1] == "config" && request.Method == http.MethodPost {
		var body runner.SessionConfigRequest
		if err := decodeJSONBody(request, &body, r.cfg.MaxBodyBytes); err != nil {
			writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil))
			return
		}
		resp, err := r.SetSessionConfig(request.Context(), parts[0], body)
		if err != nil {
			writeRunnerError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if len(parts) == 2 && parts[0] != "" && parts[1] == "mcp-tokens" && request.Method == http.MethodPost {
		var body runner.RefreshSessionMCPTokensRequest
		if err := decodeJSONBody(request, &body, r.cfg.MaxBodyBytes); err != nil {
			writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil))
			return
		}
		info, err := r.RefreshSessionMCPTokens(request.Context(), parts[0], body)
		if err != nil {
			writeRunnerError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, info)
		return
	}
	if len(parts) == 1 && parts[0] != "" && request.Method == http.MethodDelete {
		if err := r.CloseSession(request.Context(), parts[0]); err != nil {
			writeRunnerError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorUnavailable, false, "runner route not found", nil))
}

func (r *Runner) serveAttemptInputPut(w http.ResponseWriter, request *http.Request, path string) {
	parts := strings.Split(strings.TrimPrefix(path, "/runner/v1/attempts/"), "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] != "inputs" || parts[2] == "" {
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorUnavailable, false, "runner route not found", nil))
		return
	}
	ref, err := decodeInputFileHeader(request.Header.Get(runner.InputMetadataHeader))
	if err != nil {
		writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil))
		return
	}
	if ref.ID != parts[2] {
		writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "input file ID must match the URL", nil))
		return
	}
	if request.ContentLength >= 0 && request.ContentLength != ref.Size {
		writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "input content length does not match its metadata", nil))
		return
	}
	if err := r.StageInput(request.Context(), parts[0], ref, request.Body); err != nil {
		writeRunnerError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (r *Runner) authorized(request *http.Request) bool {
	value := request.Header.Get("Authorization")
	parts := strings.Fields(value)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return false
	}
	return tokenEqual(r.cfg.Token, parts[1])
}

func (r *Runner) serveAttemptGet(w http.ResponseWriter, request *http.Request, path string) {
	parts := strings.Split(strings.TrimPrefix(path, "/runner/v1/attempts/"), "/")
	if len(parts) == 1 && parts[0] != "" {
		receipt, err := r.Inspect(request.Context(), parts[0])
		if err != nil {
			writeRunnerError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, receipt)
		return
	}
	if len(parts) == 2 && parts[0] != "" && parts[1] == "events" {
		r.serveEvents(w, request, parts[0])
		return
	}
	if len(parts) == 3 && parts[0] != "" && parts[1] == "artifacts" && parts[2] != "" {
		r.serveArtifact(w, request, parts[0], parts[2])
		return
	}
	writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorUnavailable, false, "runner route not found", nil))
}

func (r *Runner) serveAttemptMutation(w http.ResponseWriter, request *http.Request, path string) {
	parts := strings.Split(strings.TrimPrefix(path, "/runner/v1/attempts/"), "/")
	if len(parts) != 2 || parts[0] == "" {
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorUnavailable, false, "runner route not found", nil))
		return
	}
	var (
		receipt runner.Receipt
		err     error
	)
	switch parts[1] {
	case "cancel":
		var body runner.CancelRequest
		if decodeErr := decodeJSONBody(request, &body, r.cfg.MaxBodyBytes); decodeErr != nil {
			writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, decodeErr.Error(), nil))
			return
		}
		if body.AttemptID != parts[0] {
			writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "attemptID must match the URL", nil))
			return
		}
		receipt, err = r.Cancel(request.Context(), body)
	case "resume":
		var body runner.ResumeRequest
		if decodeErr := decodeJSONBody(request, &body, r.cfg.MaxBodyBytes); decodeErr != nil {
			writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, decodeErr.Error(), nil))
			return
		}
		if body.AttemptID != parts[0] {
			writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "attemptID must match the URL", nil))
			return
		}
		receipt, err = r.Resume(request.Context(), body)
	case "steer":
		var body runner.SteerRequest
		if decodeErr := decodeJSONBody(request, &body, r.cfg.MaxBodyBytes); decodeErr != nil {
			writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, decodeErr.Error(), nil))
			return
		}
		if body.AttemptID != parts[0] {
			writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "attemptID must match the URL", nil))
			return
		}
		receipt, err = r.Steer(request.Context(), body)
	case "mcp-tokens":
		var body runner.RefreshMCPTokensRequest
		if decodeErr := decodeJSONBody(request, &body, r.cfg.MaxBodyBytes); decodeErr != nil {
			writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, decodeErr.Error(), nil))
			return
		}
		if body.AttemptID != parts[0] {
			writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, "attemptID must match the URL", nil))
			return
		}
		receipt, err = r.RefreshMCPTokens(request.Context(), body)
	default:
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorUnavailable, false, "runner route not found", nil))
		return
	}
	if err != nil {
		writeRunnerError(w, err)
		return
	}
	status := http.StatusAccepted
	if receipt.Phase.IsTerminal() {
		status = http.StatusOK
	}
	writeJSON(w, status, receipt)
}

func (r *Runner) serveEvents(w http.ResponseWriter, request *http.Request, attemptID string) {
	after, err := parseCursor(request.URL.Query().Get("after"))
	if err != nil {
		writeHTTPError(w, http.StatusBadRequest, protocolError(runner.ErrorInvalidRequest, false, err.Error(), nil))
		return
	}
	r.mu.Lock()
	attempt, ok := r.state.Attempts[attemptID]
	if !ok {
		r.mu.Unlock()
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorUnavailable, false, "attempt not found", nil))
		return
	}
	events := append([]runner.Event(nil), r.state.Events[attemptID]...)
	receipt := receiptForResponse(attempt.Receipt)
	journalBytes := attempt.EventJournalBytes
	gap := cursorGap(events, after)
	updates := make(chan runner.Event, 64)
	if r.subscribers[attemptID] == nil {
		r.subscribers[attemptID] = map[chan runner.Event]struct{}{}
	}
	r.subscribers[attemptID][updates] = struct{}{}
	terminal := attempt.Receipt.Phase.IsTerminal()
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.subscribers[attemptID], updates)
		r.mu.Unlock()
	}()

	// Subscribe before unlocking so events produced during a cold scan are
	// either buffered or recovered by the existing contiguous-cursor reconnect.
	var replay *eventReplay
	if gap != nil && gap.Code == runner.ErrorCursorExpired && journalBytes > 0 {
		var replayErr error
		replay, replayErr = r.store.replayEvents(request.Context(), attemptID, journalBytes, after, receipt.Cursor)
		if replayErr != nil {
			if request.Context().Err() != nil {
				return
			}
			log.Printf("event journal replay for %s after %d failed: %v", attemptID, after, replayErr)
			writeHTTPError(w, http.StatusServiceUnavailable, protocolError(runner.ErrorUnavailable, false, "event journal replay failed: "+replayErr.Error(), &receipt))
			return
		}
		gap = nil
		defer func() { _ = replay.file.Close() }()
	}
	if gap != nil {
		gap.Receipt = &receipt
		if gap.Code == runner.ErrorCursorExpired {
			gap.SnapshotRequired = true
		}
		writeHTTPError(w, statusForCode(gap.Code), gap)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher, _ := w.(http.Flusher)
	last := after
	remaining := eventPageBytes
	if replay != nil {
		for {
			if request.Context().Err() != nil {
				return
			}
			event, err := replay.next()
			if err == io.EOF {
				break
			}
			if err != nil {
				log.Printf("event journal replay for %s aborted after cursor %d: %v", attemptID, last, err)
				return
			}
			if err := writeSSE(w, event, &remaining); err != nil {
				return
			}
			last = event.Cursor
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
	for _, event := range events {
		if event.Cursor <= last {
			continue
		}
		if err := writeSSE(w, event, &remaining); err != nil {
			return
		}
		last = event.Cursor
		if flusher != nil {
			flusher.Flush()
		}
	}
	if terminal {
		return
	}
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-request.Context().Done():
			return
		case <-timer.C:
			return
		case event := <-updates:
			if event.Cursor <= last {
				continue
			}
			// A slow subscriber can overflow its live buffer. End at the last
			// contiguous cursor; reconnect replays the missing events from disk.
			if event.Cursor != last+1 {
				return
			}
			if err := writeSSE(w, event, &remaining); err != nil {
				return
			}
			last = event.Cursor
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
}

func (r *Runner) serveArtifact(w http.ResponseWriter, request *http.Request, attemptID, artifactID string) {
	r.mu.Lock()
	attempt, attemptOK := r.state.Attempts[attemptID]
	artifact, ok := r.state.Artifacts[artifactID]
	if !attemptOK || !ok || artifact.Artifact.ID != artifactID || !artifactBelongs(attempt, artifact.Artifact) {
		r.mu.Unlock()
		writeHTTPError(w, http.StatusNotFound, protocolError(runner.ErrorUnavailable, false, "artifact not found", nil))
		return
	}
	path := artifact.Path
	metadata := artifact.Artifact
	stateDir := r.cfg.StateDir
	r.mu.Unlock()
	if !pathWithin(stateDir, path) {
		writeHTTPError(w, http.StatusGone, protocolError(runner.ErrorUnavailable, true, "artifact path is outside runner state", nil))
		return
	}
	contents, err := readImmutableArtifact(path, metadata)
	if err != nil {
		writeHTTPError(w, http.StatusGone, protocolError(runner.ErrorUnavailable, true, "artifact is unavailable", nil))
		return
	}
	w.Header().Set("Content-Type", metadata.MediaType)
	w.Header().Set("Content-Length", strconv.FormatInt(metadata.Length, 10))
	w.Header().Set("Digest", metadata.Digest)
	w.Header().Set("ETag", fmt.Sprintf("%q", metadata.Digest))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(contents)
}

func readImmutableArtifact(path string, metadata runner.Artifact) ([]byte, error) {
	file, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	contents, err := io.ReadAll(io.LimitReader(file, metadata.Length+1))
	if err != nil {
		return nil, err
	}
	if int64(len(contents)) != metadata.Length {
		return nil, errors.New("artifact length changed")
	}
	digest := sha256.Sum256(contents)
	if got := "sha256:" + hex.EncodeToString(digest[:]); got != metadata.Digest {
		return nil, errors.New("artifact digest changed")
	}
	return contents, nil
}

func artifactBelongs(attempt *attemptRecord, artifact runner.Artifact) bool {
	for _, item := range attempt.Receipt.Artifacts {
		if item.ID == artifact.ID && item.Digest == artifact.Digest && item.Length == artifact.Length {
			return true
		}
	}
	return false
}

// Leave ample room below the client's 64 MiB per-stream limit. A response
// ends only between complete events, so the next request can resume exactly.
const eventPageBytes = 8 << 20

func writeSSE(w http.ResponseWriter, event runner.Event, remaining *int) error {
	b, err := json.Marshal(event)
	if err != nil {
		return err
	}
	frame := fmt.Appendf(nil, "id: %d\nevent: %s\ndata: %s\n\n", event.Cursor, event.Type, b)
	// Permit one oversized event on an otherwise empty page, preserving support
	// for configured event limits above the page target without a zero-progress
	// reconnect loop. Individual events must still fit the client's stream limit.
	if len(frame) > *remaining && *remaining != eventPageBytes {
		return io.EOF
	}
	if _, err := w.Write(frame); err != nil {
		return err
	}
	*remaining -= len(frame)
	return nil
}

func parseCursor(value string) (uint64, error) {
	if value == "" {
		return 0, nil
	}
	cursor, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, errors.New("after must be a nonnegative event cursor")
	}
	return cursor, nil
}

func cursorGap(events []runner.Event, after uint64) *runner.Error {
	if len(events) == 0 {
		return nil
	}
	first := events[0].Cursor
	last := events[len(events)-1].Cursor
	if after > last {
		return &runner.Error{Code: runner.ErrorInvalidRequest, Retryable: false, Message: "after cursor is ahead of the attempt"}
	}
	if after+1 < first {
		return &runner.Error{Code: runner.ErrorCursorExpired, Retryable: true, Message: "event cursor expired; inspect the attempt before replaying"}
	}
	return nil
}

func decodeJSONBody(request *http.Request, target any, maxBytes int) error {
	if request.Body == nil {
		return errors.New("request body is required")
	}
	body, err := io.ReadAll(io.LimitReader(request.Body, int64(maxBytes)+1))
	if err != nil {
		return fmt.Errorf("read request body: %w", err)
	}
	if len(body) > maxBytes {
		return errors.New("request body exceeds size limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode request body: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("request body must contain one JSON value")
		}
		return fmt.Errorf("decode trailing request body: %w", err)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeHTTPError(w http.ResponseWriter, status int, err *runner.Error) {
	writeJSON(w, status, err)
}

func writeRunnerError(w http.ResponseWriter, err error) {
	var protocolErr *runner.Error
	if errors.As(err, &protocolErr) {
		status := statusForCode(protocolErr.Code)
		writeHTTPError(w, status, protocolErr)
		return
	}
	writeHTTPError(w, http.StatusInternalServerError, protocolError(runner.ErrorUnavailable, true, err.Error(), nil))
}

func statusForCode(code string) int {
	switch code {
	case runner.ErrorUnauthorized:
		return http.StatusUnauthorized
	case runner.ErrorForbidden:
		return http.StatusForbidden
	case runner.ErrorNotFound:
		return http.StatusNotFound
	case runner.ErrorBusy:
		return http.StatusConflict
	case runner.ErrorStaleAttempt, runner.ErrorIdempotencyConflict:
		return http.StatusConflict
	case runner.ErrorCheckpointUnavailable:
		return http.StatusConflict
	case runner.ErrorCursorExpired:
		return http.StatusGone
	case runner.ErrorUnsupportedCapability, runner.ErrorUnsupportedVersion:
		return http.StatusBadRequest
	case runner.ErrorUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadRequest
	}
}
