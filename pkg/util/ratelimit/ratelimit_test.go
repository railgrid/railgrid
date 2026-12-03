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

package ratelimit

import (
	"fmt"
	"testing"
	"time"
)

func TestRateLimiterStaysWithinCap(t *testing.T) {
	rl := newRateLimiter(time.Minute, 10)
	for i := 0; i < 100_000; i++ {
		rl.isAllowed(fmt.Sprintf("key-%d", i))
	}
	if n := rl.tracked(); n > DefaultMaxLimiterEntries {
		t.Fatalf("tracked %d entries, cap is %d", n, DefaultMaxLimiterEntries)
	}
}

func TestRateLimiterForgetsIdleEntries(t *testing.T) {
	rl := newRateLimiter(time.Second, 5)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	rl.now = func() time.Time { return now }

	for i := 0; i < 100; i++ {
		rl.isAllowed(fmt.Sprintf("idle-%d", i))
	}
	if n := rl.tracked(); n != 100 {
		t.Fatalf("tracked %d, want 100", n)
	}
	// Past a full refill (interval*burst) every bucket is forgotten on the
	// next insert.
	now = now.Add(6 * time.Second)
	rl.isAllowed("fresh")
	if n := rl.tracked(); n != 1 {
		t.Fatalf("after idle sweep tracked %d, want 1", n)
	}
}
