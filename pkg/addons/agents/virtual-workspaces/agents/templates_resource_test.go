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

package agents

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/railgrid/railgrid/pkg/addons/agents/templates"
)

func TestAgentTemplatesResource(t *testing.T) {
	f := newFixture()
	w := f.call(t, http.MethodGet, ResourceAgentTemplates, "", "", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("agent-template-list: %d %s", w.Code, w.Body)
	}
	var got struct {
		Templates []templates.Template `json:"templates"`
		Note      string               `json:"note"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Templates) != len(templates.Builtin()) || got.Note == "" {
		t.Fatalf("got %d templates and note %q", len(got.Templates), got.Note)
	}
	for _, tmpl := range got.Templates {
		if tmpl.APIVersion != templates.APIVersion || tmpl.Kind != templates.Kind || tmpl.Metadata.Name == "" {
			t.Errorf("template is not a manifest: %+v", tmpl.Metadata)
		}
		// What the console reads is what it instantiates.
		if err := templates.Validate(tmpl); err != nil {
			t.Errorf("%s does not validate after the round trip: %v", tmpl.Metadata.Name, err)
		}
	}

	if w := f.call(t, http.MethodPost, ResourceAgentTemplates, "", "", "", "{}"); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", w.Code)
	}
}
