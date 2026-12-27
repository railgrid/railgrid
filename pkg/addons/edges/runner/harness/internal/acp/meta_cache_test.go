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
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

func TestMetaCacheTTLMaxEntriesAuthSigSingleflightAndClose(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	c := MetaCache{
		ttl:        10 * time.Second,
		maxEntries: 2,
		now:        func() time.Time { return now },
	}
	metaA := harness.SessionMeta{AvailableCommands: []harness.AvailableCommand{{Name: "a"}}}
	metaB := harness.SessionMeta{AvailableCommands: []harness.AvailableCommand{{Name: "b"}}}
	metaC := harness.SessionMeta{AvailableCommands: []harness.AvailableCommand{{Name: "c"}}}

	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]harness.SessionMeta, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = c.GetOrProbe(context.Background(), "", "sig-1", func(context.Context) (harness.SessionMeta, error) {
				if calls.Add(1) == 1 {
					close(started)
				}
				<-release
				return metaA, nil
			})
		}(i)
	}
	<-started
	time.Sleep(15 * time.Millisecond)
	close(release)
	wg.Wait()
	if calls.Load() != 1 || errs[0] != nil || errs[1] != nil || len(results[0].AvailableCommands) != 1 || len(results[1].AvailableCommands) != 1 {
		t.Fatalf("singleflight failed: calls=%d errs=%v results=%+v", calls.Load(), errs, results)
	}

	// Evict("") clears global key instead of ".".
	c.Put(".", "sig-1", metaB)
	c.Evict("")
	if c.Len() != 1 {
		t.Fatalf("expected Evict(\"\") to remove only global key, len=%d", c.Len())
	}

	// Auth signature change invalidates cache.
	if _, err := c.GetOrProbe(context.Background(), ".", "sig-2", func(context.Context) (harness.SessionMeta, error) {
		calls.Add(1)
		return metaB, nil
	}); err != nil || calls.Load() != 2 {
		t.Fatalf("authSig mismatch should re-probe: calls=%d err=%v", calls.Load(), err)
	}

	// TTL expiry re-probes.
	now = now.Add(11 * time.Second)
	if _, err := c.GetOrProbe(context.Background(), ".", "sig-2", func(context.Context) (harness.SessionMeta, error) {
		calls.Add(1)
		return metaB, nil
	}); err != nil || calls.Load() != 3 {
		t.Fatalf("TTL expiry should re-probe: calls=%d err=%v", calls.Load(), err)
	}

	// Max-entry eviction drops oldest entry.
	c.Put("/one", "s", metaA)
	now = now.Add(time.Second)
	c.Put("/two", "s", metaB)
	now = now.Add(time.Second)
	c.Put("/three", "s", metaC)
	if c.Len() != 2 {
		t.Fatalf("maxEntries=2 violated: len=%d", c.Len())
	}

	// Close blocks subsequent probes.
	c.Close()
	if _, err := c.GetOrProbe(context.Background(), "/x", "s", func(context.Context) (harness.SessionMeta, error) {
		return metaA, nil
	}); !errors.Is(err, ErrPoolClosed) {
		t.Fatalf("post-close err = %v, want ErrPoolClosed", err)
	}
}
