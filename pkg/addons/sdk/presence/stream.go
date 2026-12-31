// Copyright 2026 The Railgrid Authors.
// Licensed under the Apache License, Version 2.0.

package presence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	user "k8s.io/apiserver/pkg/authentication/user"
	genericapirequest "k8s.io/apiserver/pkg/endpoints/request"

	"github.com/railgrid/railgrid/pkg/addons/sdk/virtualworkspace"
)

const (
	streamHeartbeatInterval = 20 * time.Second
	streamAuthCheckEvery    = 3 // re-check read authorization every ~60s on heartbeat
	streamReauthTimeout     = 5 * time.Second
	maxStreamRequestBytes   = 16 << 10
)

type openRequestKey struct{}

// OpenRequest holds the parsed POST body (or unwrapped "input" object) for a
// presence-stream request.
type OpenRequest struct {
	PeerID    string          `json:"peerId,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Color     string          `json:"color,omitempty"`
	Focus     json.RawMessage `json:"focus,omitempty"`
}

// OpenRequestFrom returns the parsed OpenRequest attached to ctx by
// NewStreamHandler, if present.
func OpenRequestFrom(ctx context.Context) (OpenRequest, bool) {
	if ctx == nil {
		return OpenRequest{}, false
	}
	req, ok := ctx.Value(openRequestKey{}).(OpenRequest)
	return req, ok
}

// ResolveResult identifies an authorized resource and the verified caller display name.
type ResolveResult struct {
	UID         string
	DisplayName string
	Status      int
	Code        string
	Message     string
}

// StreamConfig configures a resource-specific presence SSE handler.
type StreamConfig struct {
	Hub               *Hub
	Kind              string
	Resource          string
	HeartbeatInterval time.Duration
	ShutdownCtx       context.Context
	// Resolve authorizes the request and returns the target resource UID and
	// optional display name. OpenRequestFrom(ctx) is populated before Resolve runs.
	Resolve       func(ctx context.Context, req virtualworkspace.Request, caller user.Info) (ResolveResult, error)
	Reauthorize   func(ctx context.Context, req virtualworkspace.Request, caller user.Info) error
	SanitizeFocus func(ctx context.Context, req virtualworkspace.Request, caller user.Info, uid string, raw json.RawMessage) json.RawMessage
}

// NewStreamHandler builds an HTTP POST handler serving `text/event-stream` for
// `{resource}/{name}/presence-stream`.
func NewStreamHandler(cfg StreamConfig) http.Handler {
	heartbeat := cfg.HeartbeatInterval
	if heartbeat <= 0 {
		heartbeat = streamHeartbeatInterval
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeStreamError(w, http.StatusMethodNotAllowed, "method_not_allowed", "presence-stream requires POST")
			return
		}
		req, ok := virtualworkspace.RequestFrom(r.Context())
		if !ok || req.Resource != cfg.Resource || req.Name == "" || req.Tail != "" {
			http.NotFound(w, r)
			return
		}
		caller, hasUser := genericapirequest.UserFrom(r.Context())
		if !hasUser || caller == nil || caller.GetName() == "" {
			writeStreamError(w, http.StatusUnauthorized, "unauthenticated", "authenticated caller required")
			return
		}
		if cfg.Hub == nil || cfg.Resolve == nil {
			writeStreamError(w, http.StatusServiceUnavailable, "presence_unavailable", "live presence is unavailable")
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeStreamError(w, http.StatusInternalServerError, "streaming_unsupported", "streaming is not supported by response writer")
			return
		}

		openReq, errStatus, errCode, errMsg := parseOpenRequest(w, r)
		if errStatus != 0 {
			writeStreamError(w, errStatus, errCode, errMsg)
			return
		}
		peerID := trimMax(openReq.PeerID, MaxPeerIDLen)
		if peerID == "" {
			writeStreamError(w, http.StatusBadRequest, "invalid_request", "peerId is required")
			return
		}
		ctx := context.WithValue(r.Context(), openRequestKey{}, openReq)

		resolved, err := cfg.Resolve(ctx, req, caller)
		if err != nil {
			status, code, msg := resolved.Status, resolved.Code, resolved.Message
			if status == 0 {
				status = http.StatusInternalServerError
				code = "internal_error"
				msg = "presence initialization failed"
			}
			writeStreamError(w, status, code, msg)
			return
		}
		if resolved.UID == "" {
			writeStreamError(w, http.StatusNotFound, "not_found", "resource not found")
			return
		}

		// Subscribe BEFORE registering and snapshotting so zero events are missed.
		streamID := uuid.NewString()
		eventsCh, cancelSub := cfg.Hub.SubscribeStream(req.Cluster, cfg.Kind, resolved.UID, caller.GetName(), peerID, streamID)
		defer cancelSub()

		var focus json.RawMessage
		if len(openReq.Focus) > 0 && cfg.SanitizeFocus != nil {
			focus = cfg.SanitizeFocus(ctx, req, caller, resolved.UID, openReq.Focus)
		} else {
			focus = openReq.Focus
		}
		displayName := resolved.DisplayName
		if displayName == "" {
			displayName = CallerDisplayName(caller)
		}
		if !cfg.Hub.SetStream(ctx, req.Cluster, cfg.Kind, resolved.UID, Peer{
			PeerID:      peerID,
			Actor:       caller.GetName(),
			DisplayName: displayName,
			Color:       openReq.Color,
			Focus:       focus,
		}, streamID) {
			if cfg.Hub.IsClosed() {
				writeStreamError(w, http.StatusServiceUnavailable, "presence_unavailable", "live presence is unavailable")
				return
			}
			writeStreamError(w, http.StatusConflict, "peer_id_conflict", "peerId is already in use by another caller")
			return
		}
		defer cfg.Hub.RemoveStream(context.Background(), req.Cluster, cfg.Kind, resolved.UID, peerID, caller.GetName(), streamID)

		selfRegisteredVersion := cfg.Hub.peerVersion(req.Cluster, cfg.Kind, resolved.UID, peerID)
		peers := cfg.Hub.Snapshot(req.Cluster, cfg.Kind, resolved.UID)
		if peers == nil {
			peers = []Peer{}
		}
		snapPayload, _ := json.Marshal(map[string]any{
			"resourceUid": resolved.UID,
			"selfActor":   caller.GetName(),
			"serverTime":  cfg.Hub.nowFn().UTC().Format(time.RFC3339Nano),
			"peers":       peers,
		})

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)

		if writeSSEEvent(w, "snapshot", snapPayload) != nil {
			return
		}
		flusher.Flush()

		ping := time.NewTicker(heartbeat)
		defer ping.Stop()
		pingCount := 0

		var shutdownDone <-chan struct{}
		if cfg.ShutdownCtx != nil {
			shutdownDone = cfg.ShutdownCtx.Done()
		}

		for {
			select {
			case <-ctx.Done():
				return
			case <-shutdownDone:
				return
			case <-ping.C:
				pingCount++
				if cfg.Reauthorize != nil && pingCount%streamAuthCheckEvery == 0 {
					reauthCtx, cancelTimeout := context.WithTimeout(ctx, streamReauthTimeout)
					var stopShutdown func() bool
					if cfg.ShutdownCtx != nil {
						stopShutdown = context.AfterFunc(cfg.ShutdownCtx, cancelTimeout)
					}
					err := cfg.Reauthorize(reauthCtx, req, caller)
					if stopShutdown != nil {
						stopShutdown()
					}
					cancelTimeout()
					if err != nil {
						return
					}
				}
				if _, wErr := io.WriteString(w, ": ping\n\n"); wErr != nil {
					return
				}
				flusher.Flush()
				if !cfg.Hub.TouchStream(ctx, req.Cluster, cfg.Kind, resolved.UID, peerID, caller.GetName(), streamID) {
					return
				}
			case ev, open := <-eventsCh:
				if !open {
					return
				}
				if ev.Action != ActionUpsert && ev.Action != ActionRemove {
					continue
				}
				if ev.PeerID == peerID {
					if selfRegisteredVersion > 0 && ev.Version > 0 && ev.Version < selfRegisteredVersion {
						continue
					}
					if ev.Action == ActionRemove {
						if ev.StreamID == "" || ev.StreamID == streamID {
							return
						}
						continue
					}
					if ev.Action == ActionUpsert {
						if ev.StreamID != "" && ev.StreamID != streamID {
							return
						}
						if selfRegisteredVersion > 0 && ev.Version > 0 && ev.Version <= selfRegisteredVersion {
							continue
						}
					}
				}
				payload, _ := json.Marshal(map[string]any{
					"action": ev.Action,
					"peerId": ev.PeerID,
					"peer":   ev.Peer,
				})
				if writeSSEEvent(w, "presence", payload) != nil {
					return
				}
				flusher.Flush()
			}
		}
	})
}

// UnwrapInputEnvelope unwraps a {"input": {...}} verb envelope when present
// and non-null, returning trimmed raw JSON otherwise.
func UnwrapInputEnvelope(raw []byte) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	var envelope struct {
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(trimmed, &envelope) == nil {
		if input := bytes.TrimSpace(envelope.Input); len(input) > 0 && !bytes.Equal(input, []byte("null")) {
			return append(json.RawMessage(nil), input...)
		}
	}
	return append(json.RawMessage(nil), trimmed...)
}

func parseOpenRequest(w http.ResponseWriter, r *http.Request) (OpenRequest, int, string, string) {
	var openReq OpenRequest
	if r.Body != nil {
		raw, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, maxStreamRequestBytes))
		if readErr != nil {
			var maxBytesErr *http.MaxBytesError
			if errors.As(readErr, &maxBytesErr) {
				return openReq, http.StatusRequestEntityTooLarge, "request_too_large", "the request body is too large"
			}
			return openReq, http.StatusBadRequest, "invalid_request", "the request body could not be read"
		}
		if body := UnwrapInputEnvelope(raw); len(body) > 0 {
			if err := json.Unmarshal(body, &openReq); err != nil {
				return openReq, http.StatusBadRequest, "invalid_request", "invalid JSON request body"
			}
		}
	}
	openReq.SessionID = strings.TrimSpace(openReq.SessionID)
	if openReq.SessionID == "" && r.URL != nil {
		q := r.URL.Query()
		if id := strings.TrimSpace(q.Get("sessionId")); id != "" {
			openReq.SessionID = id
		} else {
			openReq.SessionID = strings.TrimSpace(q.Get("sessionID"))
		}
	}
	return openReq, 0, "", ""
}

// CallerDisplayName returns the human-readable name from the authenticated
// user's verified canonical extras, falling back to legacy extras, email, and
// trimmed railgrid: principal usernames.
func CallerDisplayName(caller user.Info) string {
	if caller == nil {
		return ""
	}
	id := virtualworkspace.CallerIdentityFrom(caller)
	if id.DisplayName != "" {
		return id.DisplayName
	}
	if extra := caller.GetExtra(); len(extra) > 0 {
		for _, key := range []string{"displayName", "name", "email"} {
			if vals := extra[key]; len(vals) > 0 && strings.TrimSpace(vals[0]) != "" {
				return strings.TrimSpace(vals[0])
			}
		}
	}
	if id.Email != "" {
		return id.Email
	}
	name := strings.TrimSpace(caller.GetName())
	if trimmed := strings.TrimPrefix(name, "railgrid:"); trimmed != "" && trimmed != name {
		return trimmed
	}
	return name
}

// UpdateInput describes the request payload for `{resource}/{name}/presence`.
// Resource-specific fields (for example sessionId) coexist cleanly alongside
// the shared presence fields.
type UpdateInput struct {
	PeerID    string          `json:"peerId"`
	SessionID string          `json:"sessionId,omitempty"`
	Color     string          `json:"color,omitempty"`
	Focus     json.RawMessage `json:"focus,omitempty"`
	Remove    bool            `json:"remove,omitempty"`
}

// DecodeUpdateInput parses `{resource}/{name}/presence` JSON payloads (raw or
// wrapped in a {"input": ...} envelope) and validates that peerId is present.
// Unknown fields are ignored so add-ons may carry additional routing fields in
// the same object.
func DecodeUpdateInput(raw json.RawMessage) (UpdateInput, error) {
	return DecodeUpdatePayload(UnwrapInputEnvelope(raw))
}

// DecodeUpdatePayload parses an already-unwrapped `{resource}/{name}/presence`
// JSON object (without re-unwrapping any nested "input" field) and validates
// that peerId is present.
func DecodeUpdatePayload(raw json.RawMessage) (UpdateInput, error) {
	var in UpdateInput
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return in, errors.New("peerId is required")
	}
	if err := json.Unmarshal(trimmed, &in); err != nil {
		return in, err
	}
	in.PeerID = trimMax(in.PeerID, MaxPeerIDLen)
	if in.PeerID == "" {
		return in, errors.New("peerId is required")
	}
	in.SessionID = strings.TrimSpace(in.SessionID)
	return in, nil
}

func writeSSEEvent(w io.Writer, event string, data []byte) error {
	if _, err := io.WriteString(w, "event: "+event+"\ndata: "); err != nil {
		return err
	}
	if _, err := w.Write(data); err != nil {
		return err
	}
	_, err := io.WriteString(w, "\n\n")
	return err
}

func writeStreamError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	})
}
