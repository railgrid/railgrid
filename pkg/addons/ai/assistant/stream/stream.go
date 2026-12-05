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

// Package stream serves a session's journal as server-sent events. Each
// event is written with its sequence as the SSE id, so a client that
// reconnects with Last-Event-ID, or ?afterSequence=, resumes exactly after
// the last event it saw. The writer is woken by the store's Watch, not a
// timer; the keepalive is the safety net that also re-reads, so a lost wake
// costs latency, never an event.
package stream

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

// Source is the journal of sessions: store.Store is one.
type Source interface {
	ListEvents(ctx context.Context, cluster, sessionID string, after int64, limit int) ([]assistant.Event, error)
	Watch(ctx context.Context, cluster, sessionID string) (<-chan struct{}, func(), error)
}

// Options tunes a stream. Zero is the default.
type Options struct {
	// Keepalive is how long a quiet stream goes without a byte: 15s.
	Keepalive time.Duration
	// Until, when set, ends the stream after the first event it accepts.
	Until func(assistant.Event) bool
}

// batch is how many events one read takes.
const batch = 500

// AfterSequence is where a client resumes: ?afterSequence=, else the
// Last-Event-ID header, else the start.
func AfterSequence(r *http.Request) int64 {
	raw := strings.TrimSpace(r.URL.Query().Get("afterSequence"))
	if raw == "" {
		raw = strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	}
	after, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || after < 0 {
		return 0
	}
	return after
}

// Serve writes the session's events after the sequence until the client
// goes away, or Until accepts one. The caller has already decided the
// client may read the session.
func Serve(w http.ResponseWriter, r *http.Request, src Source, cluster, sessionID string, after int64, opts Options) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is not supported", http.StatusInternalServerError)
		return
	}
	if opts.Keepalive <= 0 {
		opts.Keepalive = 15 * time.Second
	}
	ctx := r.Context()
	wake, release, err := src.Watch(ctx, cluster, sessionID)
	if err != nil {
		http.Error(w, "the session cannot be watched", http.StatusInternalServerError)
		return
	}
	defer release()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	keepalive := time.NewTicker(opts.Keepalive)
	defer keepalive.Stop()
	for {
		events, err := src.ListEvents(ctx, cluster, sessionID, after, batch)
		if err != nil {
			return
		}
		for _, event := range events {
			data, err := json.Marshal(event)
			if err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", event.Seq, event.Type, data); err != nil {
				return
			}
			after = event.Seq
			if opts.Until != nil && opts.Until(event) {
				flusher.Flush()
				return
			}
		}
		if len(events) > 0 {
			flusher.Flush()
			if len(events) == batch {
				continue
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
