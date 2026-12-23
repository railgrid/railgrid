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
	"sync"
)

// HostHomeLock serializes operations that touch a harness adapter's shared
// host-auth home directory (Probe, ProbeHostAuth, ProbeModels, and the
// initialize/OpenSession startup phase of host-auth Run calls).
//
// It is context-aware so callers waiting for the lock stop promptly when their
// context is canceled instead of blocking indefinitely.
type HostHomeLock struct {
	once sync.Once
	ch   chan struct{}
}

func (l *HostHomeLock) init() {
	l.once.Do(func() {
		l.ch = make(chan struct{}, 1)
	})
}

// Acquire takes the host-home lock or returns ctx.Err() if ctx is canceled
// first. The returned release function is safe to call multiple times.
func (l *HostHomeLock) Acquire(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.init()
	select {
	case l.ch <- struct{}{}:
		var relOnce sync.Once
		return func() {
			relOnce.Do(func() { <-l.ch })
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type homeLockEntry struct {
	lock HostHomeLock
	refs int
}

// HomeLocks serializes operations per harness home directory path so distinct
// homes (such as per-task codex-auth homes) proceed in parallel while shared
// homes avoid concurrent startup or credential races. Entries are reference-
// counted and removed once no goroutine holds or waits on them.
type HomeLocks struct {
	mu    sync.Mutex
	locks map[string]*homeLockEntry
}

// Acquire takes the lock for home or returns ctx.Err() if ctx is canceled
// first. The returned release function is safe to call multiple times.
func (m *HomeLocks) Acquire(ctx context.Context, home string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := filepath.Clean(home)
	m.mu.Lock()
	if m.locks == nil {
		m.locks = map[string]*homeLockEntry{}
	}
	entry := m.locks[key]
	if entry == nil {
		entry = &homeLockEntry{}
		m.locks[key] = entry
	}
	entry.refs++
	m.mu.Unlock()

	releaseLock, err := entry.lock.Acquire(ctx)
	if err != nil {
		m.releaseEntry(key, entry)
		return nil, err
	}
	var relOnce sync.Once
	return func() {
		relOnce.Do(func() {
			releaseLock()
			m.releaseEntry(key, entry)
		})
	}, nil
}

func (m *HomeLocks) releaseEntry(key string, entry *homeLockEntry) {
	m.mu.Lock()
	entry.refs--
	if entry.refs == 0 && m.locks[key] == entry {
		delete(m.locks, key)
	}
	m.mu.Unlock()
}

// TryAcquire takes the lock for home immediately if no goroutine holds or
// waits on it, returning (nil, false) otherwise. The returned release function
// is safe to call multiple times.
func (m *HomeLocks) TryAcquire(home string) (func(), bool) {
	key := filepath.Clean(home)
	m.mu.Lock()
	if m.locks == nil {
		m.locks = map[string]*homeLockEntry{}
	}
	if _, exists := m.locks[key]; exists {
		m.mu.Unlock()
		return nil, false
	}
	entry := &homeLockEntry{refs: 1}
	entry.lock.init()
	entry.lock.ch <- struct{}{}
	m.locks[key] = entry
	m.mu.Unlock()

	var relOnce sync.Once
	return func() {
		relOnce.Do(func() {
			<-entry.lock.ch
			m.releaseEntry(key, entry)
		})
	}, true
}
