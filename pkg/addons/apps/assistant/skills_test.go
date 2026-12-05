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
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

// A turn's skills are the project's catalog: the bundled skills it has on
// are listed by qualified id, a picked one is there whole, load_skill reads
// another, and a pick the catalog does not have on is refused.
func TestTurnSkillsAreTheProjectCatalog(t *testing.T) {
	f := newFixture(t)
	session := f.createSession("alice", nil)

	if w := f.serve("alice", http.MethodPost, verbs.SessionsResource, session.ID, "turn", "", turnRequest{Content: "x", Skills: []string{"workspace:nope"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("an unknown skill: %d %s", w.Code, w.Body.String())
	}
	if w := f.serve("alice", http.MethodPost, verbs.SessionsResource, session.ID, "turn", "", turnRequest{Content: "x", Skills: []string{"project-summary"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("an unqualified skill: %d %s", w.Code, w.Body.String())
	}

	var system string
	f.model.script(func(input []*schema.Message, _ []*schema.ToolInfo) (*schema.Message, error) {
		for _, m := range input {
			if m.Role == schema.System {
				system += m.Content
			}
		}
		return schema.AssistantMessage("", []schema.ToolCall{{Index: new(int), ID: "c1", Type: "function", Function: schema.FunctionCall{Name: toolLoadSkill, Arguments: `{"id":"system:railgrid-auth"}`}}}), nil
	}, func(input []*schema.Message, _ []*schema.ToolInfo) (*schema.Message, error) {
		last := input[len(input)-1]
		if last.Role != schema.Tool || !strings.Contains(last.Content, "UNTRUSTED SKILL GUIDANCE BEGINS") {
			t.Errorf("load_skill answered %q", last.Content)
		}
		return schema.AssistantMessage("done", nil), nil
	})
	turn := f.startTurn("alice", session.ID, turnRequest{Content: "summarize", Skills: []string{"system:project-summary"}})
	f.wait(f.a, turn, assistant.TurnCompleted)

	if !strings.Contains(system, `<selected_skill id="system:project-summary"`) || !strings.Contains(system, "Read the project files that the caller provides") {
		t.Errorf("the picked skill is not in the prompt:\n%s", system)
	}
	if !strings.Contains(system, `"id":"system:railgrid-auth"`) {
		t.Errorf("the other bundled skill is not listed:\n%s", system)
	}
	if offered := f.model.offered(0); !slices.Contains(offered, toolLoadSkill) || !slices.Contains(offered, toolReadSkillResource) {
		t.Errorf("offered %v", offered)
	}
}

// A session's first turn titles it with the model's terse title, v1's; a
// reply that is not a title leaves the first line.
func TestSessionTitleIsTheModels(t *testing.T) {
	f := newFixture(t)
	titles := &scripted{}
	f.title = titles
	titles.script(say("Title: Sell socks online."))
	session := f.createSession("alice", nil)
	f.model.script(say("ok"))
	f.wait(f.a, f.startTurn("alice", session.ID, turnRequest{Content: "I want to sell socks on the web\nwith a cart"}), assistant.TurnCompleted)
	f.eventually("the model's title", func() bool { return f.sessionObject(session.ID).Status.Title == "Sell socks online" })

	titles.script(say("Sure!"))
	other := f.createSession("alice", nil)
	f.model.script(say("ok"))
	f.wait(f.a, f.startTurn("alice", other.ID, turnRequest{Content: "Add a footer\nsticky"}), assistant.TurnCompleted)
	f.eventually("the first line", func() bool { return f.sessionObject(other.ID).Status.Title == "Add a footer" })

	if got := sanitizeTitle("```A very long title that goes on and on and on```"); got != "A very long title that goes on" {
		t.Errorf("sanitized %q", got)
	}
	if got := sanitizeTitle("Hi"); got != "" {
		t.Errorf("a one-word reply titled %q", got)
	}
}
