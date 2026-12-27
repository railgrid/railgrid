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

package acp

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

const (
	// DefaultMetaCacheTTL bounds how long probed session metadata is reused.
	DefaultMetaCacheTTL = 5 * time.Minute
	// DefaultMetaCacheMaxEntries caps distinct workdirs held in memory.
	DefaultMetaCacheMaxEntries = 32
	// DefaultMetaCacheProbeTimeout bounds a single background metadata probe.
	DefaultMetaCacheProbeTimeout = 15 * time.Second
)

type metaCacheEntry struct {
	meta      harness.SessionMeta
	authSig   string
	fetchedAt time.Time
}

type metaCacheFlight struct {
	done chan struct{}
	meta harness.SessionMeta
	err  error
}

// MetaCache caches probed ACP session metadata per workdir with TTL expiry,
// max-entry eviction, auth-signature invalidation, per-key singleflight
// deduplication, probe timeouts, and safe Close semantics.
type MetaCache struct {
	ttl          time.Duration
	maxEntries   int
	probeTimeout time.Duration
	now          func() time.Time

	mu      sync.Mutex
	closed  bool
	entries map[string]metaCacheEntry
	flights map[string]*metaCacheFlight
}

// MetaCacheKey normalizes dir for cache lookups without turning "" into ".".
func MetaCacheKey(dir string) string {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return ""
	}
	return filepath.Clean(trimmed)
}

func cloneSessionMeta(m harness.SessionMeta) harness.SessionMeta {
	return harness.SessionMeta{
		ConfigOptions:     harness.CloneConfigOptions(m.ConfigOptions),
		AvailableCommands: harness.CloneAvailableCommands(m.AvailableCommands),
	}
}

func (c *MetaCache) initLocked() {
	if c.ttl <= 0 {
		c.ttl = DefaultMetaCacheTTL
	}
	if c.maxEntries <= 0 {
		c.maxEntries = DefaultMetaCacheMaxEntries
	}
	if c.probeTimeout <= 0 {
		c.probeTimeout = DefaultMetaCacheProbeTimeout
	}
	if c.now == nil {
		c.now = time.Now
	}
	if c.entries == nil {
		c.entries = map[string]metaCacheEntry{}
	}
	if c.flights == nil {
		c.flights = map[string]*metaCacheFlight{}
	}
}

// GetOrProbe returns cached metadata for dir when fresh and matching authSig,
// or deduplicates concurrent probes per key under a bounded timeout.
func (c *MetaCache) GetOrProbe(
	ctx context.Context,
	dir string,
	authSig string,
	probe func(context.Context) (harness.SessionMeta, error),
) (harness.SessionMeta, error) {
	key := MetaCacheKey(dir)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return harness.SessionMeta{}, ErrPoolClosed
	}
	c.initLocked()
	if entry, ok := c.entries[key]; ok {
		if entry.authSig == authSig && c.now().Sub(entry.fetchedAt) < c.ttl {
			out := cloneSessionMeta(entry.meta)
			c.mu.Unlock()
			return out, nil
		}
		delete(c.entries, key)
	}
	if flight, ok := c.flights[key]; ok {
		c.mu.Unlock()
		select {
		case <-flight.done:
			return cloneSessionMeta(flight.meta), flight.err
		case <-ctx.Done():
			return harness.SessionMeta{}, ctx.Err()
		}
	}
	flight := &metaCacheFlight{done: make(chan struct{})}
	c.flights[key] = flight
	timeout := c.probeTimeout
	c.mu.Unlock()

	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	meta, err := probe(probeCtx)
	cancel()

	c.mu.Lock()
	delete(c.flights, key)
	if err == nil && !c.closed && (len(meta.ConfigOptions) > 0 || len(meta.AvailableCommands) > 0) {
		c.putLocked(key, authSig, meta)
	}
	flight.meta = cloneSessionMeta(meta)
	flight.err = err
	close(flight.done)
	c.mu.Unlock()
	return cloneSessionMeta(meta), err
}

// Put stores meta for dir if the cache is open and meta is non-empty.
func (c *MetaCache) Put(dir, authSig string, meta harness.SessionMeta) {
	if len(meta.ConfigOptions) == 0 && len(meta.AvailableCommands) == 0 {
		return
	}
	key := MetaCacheKey(dir)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.initLocked()
	c.putLocked(key, authSig, meta)
}

func (c *MetaCache) putLocked(key, authSig string, meta harness.SessionMeta) {
	if _, exists := c.entries[key]; !exists && len(c.entries) >= c.maxEntries {
		var (
			oldestKey  string
			oldestTime time.Time
			hasOldest  bool
		)
		for k, e := range c.entries {
			if !hasOldest || e.fetchedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = e.fetchedAt
				hasOldest = true
			}
		}
		if hasOldest {
			delete(c.entries, oldestKey)
		}
	}
	c.entries[key] = metaCacheEntry{
		meta:      cloneSessionMeta(meta),
		authSig:   authSig,
		fetchedAt: c.now(),
	}
}

// Evict removes the cached entry for dir (preserving "" as the global key).
func (c *MetaCache) Evict(dir string) {
	key := MetaCacheKey(dir)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries != nil {
		delete(c.entries, key)
	}
}

// Len returns the number of cached entries.
func (c *MetaCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// Close marks the cache closed and clears stored entries.
func (c *MetaCache) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.entries = nil
}
