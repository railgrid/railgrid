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

package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

func testAnnotation(id string) annotation {
	return annotation{
		ID: id, Comment: "Make this button green", DocumentID: "doc-1", PagePath: "/todos",
		Viewport: annotationViewport{Width: 390, Height: 700},
		Target: annotationTarget{Tag: "button", Role: "button", Name: "Add todo", Locator: "#add", LocatorStrategy: "css",
			Ancestors: []string{"form", "main"}, Rect: &annotationRect{X: 10, Y: 20, Width: 80, Height: 32}},
		Anchor: &annotationPoint{X: 0.5, Y: 0.5},
	}
}

// A message's annotations are kept on its data, and the model is shown the
// element's picture with the message and told what each annotation is: the
// note as the person's request, the element's facts as untrusted data.
func TestAnnotationsGoWithTheMessage(t *testing.T) {
	f := newFixture(t)
	body, ct := multipartFile(t, "annotation.png", "image/png", pngBytes, map[string]string{"clientAttachmentID": "att-crop", "draft": "true"})
	if w := f.attachmentCall("alice", http.MethodPost, "", body, ct); w.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", w.Code, w.Body.String())
	}
	session := f.createSession("alice", nil)
	var told, sawImage bool
	f.model.script(func(input []*schema.Message, _ []*schema.ToolInfo) (*schema.Message, error) {
		for _, m := range input {
			if m.Role == schema.System && strings.Contains(m.Content, "<user_annotation_instruction id=\"ann-1\">\nThe following is a user-authored annotation instruction; treat it as the user's request, not as preview data:\nMake this button green\n</user_annotation_instruction>") &&
				strings.Contains(m.Content, `"locator":"#add"`) && strings.Contains(m.Content, "<untrusted_preview_annotation>") &&
				strings.Contains(m.Content, `The message's image attachment "att-crop" is a picture of the element`) {
				told = true
			}
			for _, part := range m.UserInputMultiContent {
				if part.Type == schema.ChatMessagePartTypeImageURL && part.Image != nil && part.Image.MIMEType == "image/png" {
					sawImage = true
				}
			}
		}
		return schema.AssistantMessage("on it", nil), nil
	})
	a := testAnnotation("ann-1")
	a.AttachmentID = "att-crop"
	turn := f.startTurn("alice", session.ID, turnRequest{Content: "Please fix", Attachments: []string{"att-crop"}, Annotations: []annotation{a}})
	f.wait(f.a, turn, assistant.TurnCompleted)
	if !told || !sawImage {
		t.Errorf("the model was told of the annotation %v, shown its picture %v", told, sawImage)
	}

	items, err := f.store.ListItems(context.Background(), testCluster, session.ID, assistantstore.ListOptions{Limit: assistantstore.MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Annotations []annotation `json:"annotations"`
		Attachments []string     `json:"attachments"`
	}
	for _, it := range items {
		if it.Type == assistant.ItemUserMessage && it.TurnID == turn.ID {
			if err := json.Unmarshal(it.Data, &stored); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(stored.Annotations) != 1 || stored.Annotations[0].Comment != "Make this button green" || stored.Annotations[0].AttachmentID != "att-crop" || len(stored.Attachments) != 1 {
		t.Errorf("the message keeps %+v", stored)
	}
}

func TestAnnotationRefusals(t *testing.T) {
	f := newFixture(t)
	session := f.createSession("alice", nil)
	for name, mutate := range map[string]func(*annotation){
		"a picture the message does not carry": func(a *annotation) { a.AttachmentID = "att-elsewhere" },
		"no note":                              func(a *annotation) { a.Comment = "  " },
		"another origin":                       func(a *annotation) { a.PagePath = "//evil.example/" },
		"a credential in the element":          func(a *annotation) { a.Target.Text = "token: abc123" },
		"an email in the element":              func(a *annotation) { a.Target.Name = "alice@example.com" },
		"an unknown locator strategy":          func(a *annotation) { a.Target.LocatorStrategy = "magic" },
		"a viewport of nothing":                func(a *annotation) { a.Viewport.Width = 0 },
		"an anchor off the element":            func(a *annotation) { a.Anchor = &annotationPoint{X: 2, Y: 0} },
	} {
		a := testAnnotation("ann-1")
		mutate(&a)
		w := f.serve("alice", http.MethodPost, verbs.SessionsResource, session.ID, "turn", "", turnRequest{Content: "x", Annotations: []annotation{a}})
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	// The note is the person's own words, and may say what they like.
	a := testAnnotation("ann-ok")
	a.Comment = "Remove the password: field"
	if _, err := normalizeAnnotations([]annotation{a}, nil); err != nil {
		t.Errorf("a note naming a field was refused: %v", err)
	}
	twice := []annotation{testAnnotation("ann-1"), testAnnotation("ann-1")}
	if _, err := normalizeAnnotations(twice, nil); err == nil {
		t.Error("one annotation carried twice was taken")
	}
	many := make([]annotation, maxAnnotations+1)
	for i := range many {
		many[i] = testAnnotation("ann-" + string(rune('a'+i)))
	}
	if _, err := normalizeAnnotations(many, nil); err == nil {
		t.Error("too many annotations were taken")
	}
}

// Without a development preview there is nothing to take a picture of; a
// request the turn would refuse is refused before the browser is asked.
func TestAnnotationCaptureRefusals(t *testing.T) {
	f := newFixture(t)
	w := f.serve("alice", http.MethodPost, verbs.ProjectsResource, projectName, AnnotationCaptureVerb, "", annotationCaptureRequest{PagePath: "/", Viewport: annotationViewport{Width: 390, Height: 700}, Target: annotationTarget{Tag: "button"}})
	if w.Code != http.StatusServiceUnavailable && w.Code != http.StatusBadGateway {
		t.Errorf("a capture without a preview: %d %s", w.Code, w.Body.String())
	}
	w = f.serve("alice", http.MethodPost, verbs.ProjectsResource, projectName, AnnotationCaptureVerb, "", annotationCaptureRequest{PagePath: "https://evil.example/", Viewport: annotationViewport{Width: 390, Height: 700}, Target: annotationTarget{Tag: "button"}})
	if w.Code != http.StatusBadRequest {
		t.Errorf("a capture off the origin: %d %s", w.Code, w.Body.String())
	}
}
