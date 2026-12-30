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
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

func TestAllowedWorkdirsDynamicAndConcurrent(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	dirC := t.TempDir()
	realA, err := filepath.EvalSymlinks(dirA)
	if err != nil {
		t.Fatal(err)
	}
	realB, err := filepath.EvalSymlinks(dirB)
	if err != nil {
		t.Fatal(err)
	}
	realC, err := filepath.EvalSymlinks(dirC)
	if err != nil {
		t.Fatal(err)
	}

	fallback := []string{realA}
	var w AllowedWorkdirs

	// Before SetAllowedWorkdirs is called, EffectiveAllowedWorkdirs returns fallback.
	if got := w.EffectiveAllowedWorkdirs(fallback); !slices.Equal(got, fallback) {
		t.Fatalf("initial effective workdirs = %v, want %v", got, fallback)
	}
	if _, ok := MatchAllowedWorkdir(realA, w.EffectiveAllowedWorkdirs(fallback)); !ok {
		t.Fatalf("expected fallback dirA allowed")
	}
	if _, ok := MatchAllowedWorkdir(realB, w.EffectiveAllowedWorkdirs(fallback)); ok {
		t.Fatalf("expected dirB rejected initially")
	}

	// SetAllowedWorkdirs trims blanks and replaces fallback.
	w.SetAllowedWorkdirs([]string{"  ", realB, ""})
	if got := w.EffectiveAllowedWorkdirs(fallback); !slices.Equal(got, []string{realB}) {
		t.Fatalf("effective workdirs after replace = %v, want [%s]", got, realB)
	}
	if _, ok := MatchAllowedWorkdir(realB, w.EffectiveAllowedWorkdirs(fallback)); !ok {
		t.Fatalf("expected dirB allowed after SetAllowedWorkdirs")
	}
	if _, ok := MatchAllowedWorkdir(realA, w.EffectiveAllowedWorkdirs(fallback)); ok {
		t.Fatalf("expected dirA rejected after replacement")
	}

	// Caller mutation must not affect stored workdirs.
	src := []string{realC}
	w.SetAllowedWorkdirs(src)
	src[0] = "/should-not-matter"
	if _, ok := MatchAllowedWorkdir(realC, w.EffectiveAllowedWorkdirs(fallback)); !ok {
		t.Fatalf("expected dirC allowed despite caller slice mutation")
	}

	// Concurrent read/write safety under -race.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if j%2 == 0 {
					w.SetAllowedWorkdirs([]string{realA, realB})
				} else {
					w.SetAllowedWorkdirs([]string{realB, realC})
				}
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_, _ = MatchAllowedWorkdir(realB, w.EffectiveAllowedWorkdirs(fallback))
			}
		}()
	}
	wg.Wait()

	// Clearing to nil must keep the list empty rather than reverting to fallback.
	w.SetAllowedWorkdirs(nil)
	if got := w.EffectiveAllowedWorkdirs(fallback); len(got) != 0 {
		t.Fatalf("effective workdirs after clear = %v, want empty", got)
	}
	if _, ok := MatchAllowedWorkdir(realA, w.EffectiveAllowedWorkdirs(fallback)); ok {
		t.Fatalf("expected fallback dirA rejected after clear")
	}
}
