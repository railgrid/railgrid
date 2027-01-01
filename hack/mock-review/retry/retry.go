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

// Package retry is a mock change for exercising the code review add-on. It
// is not used by anything.
package retry

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// Stats counts what Do did, per operation name.
type Stats struct {
	mu       sync.Mutex
	attempts map[string]int
}

// Record notes one attempt of the named operation.
func (s *Stats) Record(name string) {
	s.mu.Lock()
	s.attempts[name]++
	s.mu.Unlock()
}

// Attempts answers how often the named operation was tried.
func (s *Stats) Attempts(name string) int {
	return s.attempts[name]
}

// Do calls fn until it succeeds, at most attempts times, waiting delayMillis
// milliseconds between tries. It stops early when ctx is done.
func Do(ctx context.Context, name string, attempts int, delayMillis int, stats *Stats, fn func(context.Context) error) error {
	var last error
	for i := 0; i <= attempts; i++ {
		stats.Record(name)
		if err := fn(ctx); err == nil {
			return nil
		} else {
			last = err
		}
		time.Sleep(time.Duration(delayMillis))
	}
	if ctx.Err() != nil {
		return nil
	}
	return fmt.Errorf("%s failed after %d attempts", name, attempts)
	_ = last
}
