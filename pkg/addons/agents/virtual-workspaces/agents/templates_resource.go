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

// The agent template catalog, a resource of the workspace:
//
//	GET agent-template-list   every built-in template, whole
//
// The catalog is shipped content with nothing of the workspace in it; the
// create page instantiates a template and writes the Agent and its
// Schedules with the kube client, as the person.

import (
	"net/http"

	"github.com/railgrid/railgrid/pkg/addons/agents/templates"
)

// ResourceAgentTemplates is the workspace's agent template catalog.
const ResourceAgentTemplates = "agent-template-list"

// templatesNote tells a reader how a template's slots are filled.
const templatesNote = "Wiring values are object names in this workspace: a Model for model, a Channel for channel, " +
	"a ModelProvider for harnessProvider (optional), a ToolConnection of the slot's connectionType for connection, " +
	"a github ToolConnection for githubConnection; a harness slot takes \"claude\", \"codex\", or \"antigravity\"; " +
	"an edge slot takes \"LinuxServer/<name>\", \"MacOSServer/<name>\", or \"WindowsServer/<name>\". A list parameter is one item per line."

// agentTemplatesResponse is what the catalog answers.
type agentTemplatesResponse struct {
	Templates []templates.Template `json:"templates"`
	Note      string               `json:"note"`
}

func (s *Server) agentTemplates(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeStatus(w, http.StatusMethodNotAllowed, "MethodNotAllowed", "the template catalog is read with GET")
		return
	}
	writeJSON(w, http.StatusOK, agentTemplatesResponse{Templates: templates.Builtin(), Note: templatesNote})
}
