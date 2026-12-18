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

package engine

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	llm "github.com/railgrid/railgrid/pkg/addons/ai/assistant/model"
)

// retryAfter is how a reader of a Run finds when its provider takes requests
// again: the last "; retry after <RFC 3339>" of status.message.
var retryAfter = regexp.MustCompile(`; retry after (\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z)`)

// When a provider refuses a run for a spent allowance and says when it is
// back, the failed Run says so too: status.message is the turn's error, and
// the time is where 2048 bytes still hold it, on the last attempt as well.
func TestFailedRunSaysWhenToRetry(t *testing.T) {
	reset := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	for _, said := range []string{"quota exhausted", strings.Repeat("the allowance is spent ", 400)} {
		// The error as the model client returns it: the model's name, then
		// the provider's refusal.
		failure := fmt.Errorf("gpt-5: %w", &llm.APIError{Status: 429, Code: "insufficient_quota", Message: said, RetryAt: reset})
		message, _ := json.Marshal(map[string]string{"message": failure.Error()})
		turn := assistant.Turn{ID: "t1", SessionID: "s1", Status: assistant.TurnFailed, Error: message}

		run := &agentsv1alpha1.Run{}
		Project(run, turn)
		settle(run, turn, nil, nil, true, 3)

		if run.Status.Phase != agentsv1alpha1.RunPhaseFailed || len(run.Status.Message) > 2048 {
			t.Fatalf("run is %s with %d bytes of message", run.Status.Phase, len(run.Status.Message))
		}
		if !strings.HasPrefix(run.Status.Message, "failed on all 3 attempts: gpt-5: model API HTTP 429 insufficient_quota: ") {
			t.Fatalf("message = %q", run.Status.Message)
		}
		found := retryAfter.FindAllStringSubmatch(run.Status.Message, -1)
		if len(found) != 1 || found[0][1] != "2026-12-19T00:00:00Z" || !strings.HasSuffix(run.Status.Message, llm.RetryAfterPhrase+found[0][1]) {
			t.Fatalf("message does not end with when to retry: %q", run.Status.Message)
		}
	}
}
