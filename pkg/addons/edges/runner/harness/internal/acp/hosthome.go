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
