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

package antigravity

import (
	"path/filepath"
	"sync"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness"
)

func TestSetAllowedWorkdirsDynamicAndConcurrent(t *testing.T) {
	var _ harness.AllowedWorkdirsUpdater = (*Adapter)(nil)

	worktreeRoot := t.TempDir()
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

	a := New(Config{WorktreeRoot: worktreeRoot, AllowedWorkdirs: []string{realA}}).(*Adapter)
	if err := a.validateWorkdir(realA); err != nil {
		t.Fatalf("expected initial dirA allowed: %v", err)
	}
	if err := a.validateWorkdir(realB); err == nil {
		t.Fatal("expected dirB rejected initially")
	}

	// Add dirB and replace dirA.
	a.SetAllowedWorkdirs([]string{"  ", realB, ""})
	if err := a.validateWorkdir(realB); err != nil {
		t.Fatalf("expected dirB allowed after SetAllowedWorkdirs: %v", err)
	}
	if err := a.validateWorkdir(realA); err == nil {
		t.Fatal("expected dirA rejected after replacement")
	}

	// Verify caller slice mutation does not affect adapter state.
	src := []string{realC}
	a.SetAllowedWorkdirs(src)
	src[0] = "/should-not-matter"
	if err := a.validateWorkdir(realC); err != nil {
		t.Fatalf("expected dirC allowed despite caller mutation: %v", err)
	}

	// Concurrent read/write safety under -race.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if j%2 == 0 {
					a.SetAllowedWorkdirs([]string{realA, realB})
				} else {
					a.SetAllowedWorkdirs([]string{realB, realC})
				}
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = a.validateWorkdir(realB)
			}
		}()
	}
	wg.Wait()

	// Clearing to nil must remove all allowed workdirs (not fall back to cfg.AllowedWorkdirs).
	a.SetAllowedWorkdirs(nil)
	if err := a.validateWorkdir(realA); err == nil {
		t.Fatal("expected dirA rejected after clearing AllowedWorkdirs")
	}
	if err := a.validateWorkdir(realB); err == nil {
		t.Fatal("expected dirB rejected after clearing AllowedWorkdirs")
	}
}
