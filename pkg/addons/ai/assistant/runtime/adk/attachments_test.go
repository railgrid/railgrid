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

package adk

import (
	"context"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
)

// A marked user message is sent with its attachments read in, on a copy;
// the conversation keeps the ids only, and a second request reads nothing
// again.
func TestHydratingModel(t *testing.T) {
	reads := 0
	m := &hydratingModel{hydrate: func(_ context.Context, ids []string) (runtime.Hydrated, error) {
		reads++
		if len(ids) != 2 || ids[0] != "a" || ids[1] != "b" {
			t.Errorf("ids %v", ids)
		}
		return runtime.Hydrated{Text: "the note", Images: []runtime.Image{{MediaType: "image/png", Data: []byte{1, 2}}}}, nil
	}}
	messages, err := toSchema([]runtime.Message{
		{Role: runtime.RoleUser, Content: "look", Attachments: []string{"a", "b"}},
		{Role: runtime.RoleAssistant, Content: "ok"},
		{Role: runtime.RoleUser, Content: "plain"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		out, err := m.messages(context.Background(), messages)
		if err != nil {
			t.Fatal(err)
		}
		got := out[0]
		if got.Content != "" || len(got.UserInputMultiContent) != 2 || got.UserInputMultiContent[0].Text != "look\nthe note" ||
			got.UserInputMultiContent[1].Image == nil || *got.UserInputMultiContent[1].Image.Base64Data != "AQI=" {
			t.Fatalf("hydrated %+v", got)
		}
		if out[2] != messages[2] {
			t.Error("an unmarked message was copied")
		}
	}
	if reads != 1 {
		t.Errorf("read %d times", reads)
	}
	if messages[0].Content != "look" || len(messages[0].UserInputMultiContent) != 0 {
		t.Errorf("the conversation itself changed: %+v", messages[0])
	}
}
