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

package model

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	llm "github.com/railgrid/railgrid/pkg/addons/ai/assistant/model"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

func TestAttachmentsAreReadForTheModelOnly(t *testing.T) {
	var runs, reads atomic.Int32
	ts := ledgered(t, tool("look", assistant.ToolRead, tools.ApprovalNever, &runs, nil))
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){
		calls(runtime.ToolCall{ID: "1", Name: "look", Arguments: "{}"}),
		say("a cat"),
	}}
	in := input(ts)
	in.Messages = []runtime.Message{{Role: runtime.RoleUser, Content: "what is this?", Attachments: []string{"att-1"}}}
	in.Hydrate = func(_ context.Context, ids []string) (runtime.Hydrated, error) {
		reads.Add(1)
		if len(ids) != 1 || ids[0] != "att-1" {
			return runtime.Hydrated{}, errors.New("unexpected attachments")
		}
		return runtime.Hydrated{Text: "User-provided image \"cat.png\".", Images: []runtime.Image{{MediaType: "image/png", Data: []byte("PNG")}}}, nil
	}
	s := &sink{}
	out, err := newRuntime(model).Start(context.Background(), turn, in, s)
	if err != nil || out.Status != runtime.StatusCompleted {
		t.Fatalf("outcome %+v, %v", out, err)
	}
	for i, req := range model.reqs {
		first := req.Messages[0]
		if len(first.Images) != 1 || !strings.Contains(first.Content, "cat.png") || !strings.HasPrefix(first.Content, "what is this?") {
			t.Errorf("request %d's message = %+v", i, first)
		}
	}
	if reads.Load() != 1 {
		t.Errorf("read %d times; the turn keeps what it read", reads.Load())
	}
	// What the turn checkpoints carries the pointer, never the bytes or the
	// text read from them.
	for _, ck := range s.checkpoints {
		if strings.Contains(string(ck), "cat.png") || strings.Contains(string(ck), "UE5H") {
			t.Errorf("a checkpoint holds the attachment: %s", ck)
		}
		if !strings.Contains(string(ck), `"attachments":["att-1"]`) {
			t.Errorf("a checkpoint lost the pointer: %s", ck)
		}
	}
}

func TestAnAttachmentThatCannotBeReadFailsTheTurn(t *testing.T) {
	model := &scripted{steps: []func(llm.Request) (llm.Response, error){say("never")}}
	in := input(nil)
	in.Messages[0].Attachments = []string{"gone"}
	in.Hydrate = func(context.Context, []string) (runtime.Hydrated, error) {
		return runtime.Hydrated{}, errors.New("not found")
	}
	out, err := newRuntime(model).Start(context.Background(), turn, in, &sink{})
	if err == nil || out.Status != runtime.StatusFailed || len(model.reqs) != 0 {
		t.Errorf("outcome %+v, %v, %d requests", out, err, len(model.reqs))
	}
}
