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

package codex

import (
	"context"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/edges/runner/harness/internal/acp"
)

func TestStopAfterWaitClosedStdin(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		wantErr      bool
	}{
		{"successful exit", "exit 0", false},
		{"failed exit", "exit 7", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := acp.StartProcess(context.Background(), acp.ProcessSpec{
				Label:     "codex ACP",
				Binary:    "sh",
				Args:      []string{"-c", tc.script},
				KillGroup: killProcessGroup,
			})
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(50 * time.Millisecond)
			got := p.Stop()
			if !tc.wantErr && got != nil {
				t.Fatalf("stop after successful exit: %v", got)
			}
			if tc.wantErr && got == nil {
				t.Fatalf("stop after failed exit returned nil, want error")
			}
			if err := p.Stop(); err != nil {
				t.Fatalf("repeated stop: %v", err)
			}
		})
	}
}
