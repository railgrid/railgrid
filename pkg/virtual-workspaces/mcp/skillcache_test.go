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

package mcp

import (
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/skills"
)

// The cache of add-on skill files is bounded by the bytes it holds, not by
// how many callers it holds them for: tokens are free to mint.
func TestSkillCacheIsBoundedByBytes(t *testing.T) {
	now := time.Unix(1000, 0)
	cache := newSkillCache(10 << 10)
	cache.now = func() time.Time { return now }
	sources := []skills.Source{skills.NewAddonSource("a", nil, nil)}
	held := func(keys ...string) {
		t.Helper()
		for _, key := range []string{"one", "two", "three", "four", "huge"} {
			_, ok := cache.get(key)
			want := false
			for _, k := range keys {
				want = want || k == key
			}
			if ok != want {
				t.Errorf("%s held = %v, want %v (holding %d bytes)", key, ok, want, cache.size)
			}
		}
	}

	// Each entry takes its files and a kibibyte: two of 3 KiB fit in 10.
	cache.add("one", sources, 3<<10, time.Minute)
	now = now.Add(time.Second)
	cache.add("two", sources, 3<<10, time.Minute)
	held("one", "two")
	// A third makes room by dropping the oldest.
	now = now.Add(time.Second)
	cache.add("three", sources, 3<<10, time.Minute)
	held("two", "three")
	// One larger than the cache is not held, and costs nobody their entry.
	cache.add("huge", sources, 11<<10, time.Minute)
	held("two", "three")
	// What is past its time goes when the cache is next written, whether or
	// not anybody asks for it again.
	now = now.Add(2 * time.Minute)
	cache.add("four", sources, 1<<10, time.Minute)
	held("four")
	if cache.size != 2<<10 || len(cache.entries) != 1 {
		t.Errorf("the cache holds %d bytes in %d entries, want the one live entry", cache.size, len(cache.entries))
	}
	// Writing a key again replaces it.
	cache.add("four", sources, 2<<10, time.Minute)
	if cache.size != 3<<10 || len(cache.entries) != 1 {
		t.Errorf("after a rewrite the cache holds %d bytes in %d entries", cache.size, len(cache.entries))
	}
}
