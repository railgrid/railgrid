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
// the last event it saw. The writer is woken by the store's Watch, with a
// quiet-stream Poll safety net and a Keepalive heartbeat that also re-reads,
// so a lost wake costs latency, never an event.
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

// EphemeralSource is an optional Source extension that delivers live-only
// events (Seq 0) without advancing durable sequences or triggering ListEvents.
type EphemeralSource interface {
	WatchEphemeral(ctx context.Context, cluster, sessionID string) (<-chan assistant.Event, func(), error)
}

// Options tunes a stream. Zero is the default.
type Options struct {
	// Keepalive is how long a quiet stream goes without a byte: 15s.
	Keepalive time.Duration
	// Poll is the initial quiet-stream safety-net re-check interval against
	// missed cross-replica/pooled LISTEN/NOTIFY wakes: 2s, backing off
	// exponentially up to Keepalive while the stream stays quiet so idle tabs
	// add no steady-state query load. Unlike Keepalive, it writes nothing to
	// the SSE stream unless ListEvents returns new events.
	Poll time.Duration
	// Until, when set, ends the stream after the first event it accepts.
	Until func(assistant.Event) bool
}

// batch is how many events one read takes.
const batch = 500

// maxEphemeralDrain bounds how many queued live events are flushed per select tick.
const maxEphemeralDrain = 64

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

func writeEvent(w http.ResponseWriter, event assistant.Event) error {
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if event.Seq > 0 {
		_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", event.Seq, event.Type, data)
		return err
	}
	// Ephemeral events carry no SSE id so Last-Event-ID / afterSequence stay
	// anchored to the last durable journal event.
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.Type, data)
	return err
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
	if opts.Poll <= 0 {
		opts.Poll = 2 * time.Second
	}
	if opts.Poll > opts.Keepalive {
		opts.Poll = opts.Keepalive
	}
	ctx := r.Context()
	wake, release, err := src.Watch(ctx, cluster, sessionID)
	if err != nil {
		http.Error(w, "the session cannot be watched", http.StatusInternalServerError)
		return
	}
	defer release()

	var ephemeral <-chan assistant.Event
	if es, ok := src.(EphemeralSource); ok {
		var releaseEphemeral func()
		ephemeral, releaseEphemeral, err = es.WatchEphemeral(ctx, cluster, sessionID)
		if err != nil {
			http.Error(w, "the session cannot be watched", http.StatusInternalServerError)
			return
		}
		defer releaseEphemeral()
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	drainEphemeral := func(flush bool) (done bool) {
		if ephemeral == nil {
			return false
		}
		flushed := false
		for range maxEphemeralDrain {
			select {
			case next, ok := <-ephemeral:
				if !ok {
					ephemeral = nil
					break
				}
				next.Seq = 0
				if err := writeEvent(w, next); err != nil {
					return true
				}
				flushed = true
				if opts.Until != nil && opts.Until(next) {
					flusher.Flush()
					return true
				}
			default:
				if flush && flushed {
					flusher.Flush()
				}
				return false
			}
			if ephemeral == nil {
				break
			}
		}
		if flush && flushed {
			flusher.Flush()
		}
		return false
	}

	keepalive := time.NewTicker(opts.Keepalive)
	defer keepalive.Stop()
	pollDelay := opts.Poll
	poll := time.NewTicker(pollDelay)
	defer poll.Stop()
	needList := true
	for {
		if needList {
			needList = false
			// Flush already-queued live events before listing durable ones so
			// reasoning deltas emitted prior to turn.completed arrive first.
			if drainEphemeral(true) {
				return
			}
			events, err := src.ListEvents(ctx, cluster, sessionID, after, batch)
			if err != nil {
				return
			}
			for _, event := range events {
				if err := writeEvent(w, event); err != nil {
					return
				}
				if event.Seq > 0 {
					after = event.Seq
				}
				if opts.Until != nil && opts.Until(event) {
					flusher.Flush()
					return
				}
			}
			if len(events) > 0 {
				flusher.Flush()
				pollDelay = opts.Poll
				poll.Reset(pollDelay)
				if len(events) == batch {
					needList = true
					continue
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case event, ok := <-ephemeral:
			if !ok {
				ephemeral = nil
				continue
			}
			event.Seq = 0
			if err := writeEvent(w, event); err != nil {
				return
			}
			if opts.Until != nil && opts.Until(event) {
				flusher.Flush()
				return
			}
			if drainEphemeral(false) {
				return
			}
			flusher.Flush()
		case <-wake:
			needList = true
		case <-poll.C:
			needList = true
			pollDelay = min(pollDelay*2, opts.Keepalive)
			poll.Reset(pollDelay)
		case <-keepalive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
			poll.Reset(pollDelay)
			needList = true
		}
	}
}
