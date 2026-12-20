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
	"context"
	"testing"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	llm "github.com/railgrid/railgrid/pkg/addons/ai/assistant/model"
)

func TestSteerNotifiesSteeringReadyChannel(t *testing.T) {
	h := newHarness(t, DefaultPolicy(assistant.VisibilityPrivate))
	h.script.add(call("s", "slow", `{}`), func(_ context.Context, _ llm.Request, _ func(llm.Delta)) (llm.Response, error) {
		return llm.Response{Content: "done"}, nil
	})
	s := h.session(h.a, alice)
	turn := h.start(h.a, s, "start", "")
	waitFor(t, func() bool { return h.runs["slow"].Load() == 1 })

	r := h.a.runnerOf(h.scope.Cluster, turn.ID)
	if r == nil {
		t.Fatal("expected active runner on engine a")
	}
	ready := r.SteeringReady()
	if _, err := h.a.Steer(h.ctx(), h.scope, alice, s.ID, SteerRequest{Content: "wake up"}); err != nil {
		t.Fatalf("Steer: %v", err)
	}
	select {
	case <-ready:
	case <-time.After(time.Second):
		t.Fatal("SteeringReady() was not signaled by Engine.Steer")
	}
	close(h.gate)
	h.wait(turn, assistant.TurnCompleted)
}
