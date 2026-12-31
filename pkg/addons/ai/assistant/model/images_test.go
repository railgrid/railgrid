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
		`{"type":"tool_result","tool_use_id":"c1","content":"a cat","cache_control":{"type":"ephemeral"}}`,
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

// A tool's call may show images with its answer. On the wire that has a
// place for them in a tool's answer they go there; on the others they follow
// the round's answers, named by the tool they are from.
func TestToolImagesOnTheWires(t *testing.T) {
	const data = "UE5H" // base64 of PNG
	req := Request{Messages: []runtime.Message{
		{Role: runtime.RoleUser, Content: "draw it"},
		{Role: runtime.RoleAssistant, ToolCalls: []runtime.ToolCall{{ID: "c1", Name: "render", Arguments: "{}"}, {ID: "c2", Name: "list", Arguments: "{}"}}},
		{Role: runtime.RoleTool, ToolCallID: "c1", Name: "render", Content: "slide 1", Images: []runtime.Image{{MediaType: "image/png", Data: []byte("PNG")}}},
		{Role: runtime.RoleTool, ToolCallID: "c2", Name: "list", Content: "two decks"},
		{Role: runtime.RoleAssistant, Content: "here"},
	}}

	body, _, err := messagesBody(anthropic("m", "http://x"), req)
	if err != nil {
		t.Fatal(err)
	}
	messages := encoded(t, body)
	for _, want := range []string{
		`{"type":"tool_result","tool_use_id":"c1","content":[{"type":"text","text":"slide 1"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + data + `"}}]}`,
		`{"type":"tool_result","tool_use_id":"c2","content":"two decks"}`,
	} {
		if !strings.Contains(messages, want) {
			t.Errorf("messages body lacks %s:\n%s", want, messages)
		}
	}

	chat := encoded(t, chatBody(settings("m", "http://x", aiv1alpha1.ModelWireChat), req))
	// Both answers first, as text, then the picture, then the conversation.
	want := `{"role":"tool","content":"slide 1","tool_call_id":"c1"},{"role":"tool","content":"two decks","tool_call_id":"c2"},` +
		`{"role":"user","content":[{"text":"Shown by the tool render (call c1) with its result above:","type":"text"},{"image_url":{"url":"data:image/png;base64,` + data + `"},"type":"image_url"}]},` +
		`{"role":"assistant","content":"here"}`
	if !strings.Contains(chat, want) {
		t.Errorf("chat body lacks %s:\n%s", want, chat)
	}

	responses := encoded(t, responsesBody(settings("m", "http://x", aiv1alpha1.ModelWireResponses), req))
	want = `{"type":"function_call_output","call_id":"c1","output":"slide 1"},{"type":"function_call_output","call_id":"c2","output":"two decks"},` +
		`{"type":"message","role":"user","content":[{"text":"Shown by the tool render (call c1) with its result above:","type":"input_text"},{"image_url":"data:image/png;base64,` + data + `","type":"input_image"}]}`
	if !strings.Contains(responses, want) {
		t.Errorf("responses body lacks %s:\n%s", want, responses)
	}

	// A round that ends the request still has its picture.
	req.Messages = req.Messages[:4]
	chat = encoded(t, chatBody(settings("m", "http://x", aiv1alpha1.ModelWireChat), req))
	if !strings.Contains(chat, `"tool_call_id":"c2"},{"role":"user","content":[{"text":"Shown by the tool render`) {
		t.Errorf("the last round's picture is missing:\n%s", chat)
	}
}
