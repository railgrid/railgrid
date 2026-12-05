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
	"encoding/json"
	"strings"
	"testing"

	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime"
)

// imageRequest is a conversation whose user message shows an image, after a
// tool round whose result stays text.
func imageRequest() Request {
	return Request{Messages: []runtime.Message{
		{Role: runtime.RoleUser, Content: "what is this?", Images: []runtime.Image{{MediaType: "image/png", Data: []byte("PNG")}}},
		{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "c1", Name: "look", Arguments: "{}"}}},
		{Role: runtime.RoleTool, ToolCallID: "c1", Name: "look", Content: "a cat"},
	}}
}

func encoded(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestImagesOnTheWires(t *testing.T) {
	const data = "UE5H" // base64 of PNG
	chat := encoded(t, chatBody(settings("m", "http://x", aiv1alpha1.ModelWireChat), imageRequest()))
	for _, want := range []string{
		`{"role":"user","content":[{"text":"what is this?","type":"text"},{"image_url":{"url":"data:image/png;base64,` + data + `"},"type":"image_url"}]}`,
		`{"role":"tool","content":"a cat","tool_call_id":"c1"}`,
	} {
		if !strings.Contains(chat, want) {
			t.Errorf("chat body lacks %s:\n%s", want, chat)
		}
	}

	responses := encoded(t, responsesBody(settings("m", "http://x", aiv1alpha1.ModelWireResponses), imageRequest()))
	for _, want := range []string{
		`"content":[{"text":"what is this?","type":"input_text"},{"image_url":"data:image/png;base64,` + data + `","type":"input_image"}]`,
		`{"type":"function_call_output","call_id":"c1","output":"a cat"}`,
	} {
		if !strings.Contains(responses, want) {
			t.Errorf("responses body lacks %s:\n%s", want, responses)
		}
	}

	body, _, err := messagesBody(anthropic("m", "http://x"), imageRequest())
	if err != nil {
		t.Fatal(err)
	}
	messages := encoded(t, body)
	for _, want := range []string{
		`{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + data + `"}},{"type":"text","text":"what is this?"}]}`,
		`{"type":"tool_result","tool_use_id":"c1","content":"a cat"}`,
	} {
		if !strings.Contains(messages, want) {
			t.Errorf("messages body lacks %s:\n%s", want, messages)
		}
	}

	// A message without images is sent as it always was.
	plain := encoded(t, chatBody(settings("m", "http://x", aiv1alpha1.ModelWireChat), Request{Messages: []runtime.Message{{Role: runtime.RoleUser, Content: "hi"}}}))
	if !strings.Contains(plain, `{"role":"user","content":"hi"}`) {
		t.Errorf("a plain chat message: %s", plain)
	}
}
