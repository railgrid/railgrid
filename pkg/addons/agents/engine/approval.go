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
	"regexp"
	"strings"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	"github.com/railgrid/railgrid/pkg/addons/ai/skills"
)

// exempt are the tools no posture gates: they talk to the person or to the
// agent's own memory and skills, and gating them (autonomy suggest gates
// everything else) would leave the agent unable even to ask.
var exempt = map[string]bool{
	tools.AskUserName: true, skills.SearchToolName: true, skills.ReadToolName: true,
	tools.RenderUIName: true, tools.ReadUIName: true,
	memorySave: true, memoryList: true, memoryForget: true,
	attachments.ReadToolName: true,
	// join only waits for tasks already handed over, and the reads of the
	// agent's own configuration change nothing.
	JoinToolName: true, SelfConfigGetTool: true,
	// Live turn focus indicator updates only UI status text.
	UpdateFocusToolName: true,
	// Plan mode control tools present the approval card or exit plan mode.
	PresentPlanToolName: true, ExitPlanModeToolName: true,
}

// Approver is an Agent's approval posture over its turn's tools:
//
//	suggest  every call waits for a person
//	ask      a call waits when the grant's requireApproval names its tool
//	auto     nothing waits
//
// The exempt tools never wait, and a tool that says it always asks
// (tools.ApprovalAlways) always does. An unattended turn is held to the
// same: its call waits in the inbox, and the run's channel is told.
//
// A requireApproval entry is a tool name ("github__merge_pull_request"),
// a prefix ending in "*" ("github__*"), "*" for every tool, or
// "<connection or add-on>:<tool>" with ":*" for all of one's tools.
func Approver(autonomy string, requireApproval []string) tools.Approver {
	patterns := requireApproval
	switch autonomy {
	case agentsv1alpha1.AutonomySuggest:
		patterns = []string{"*"}
	case agentsv1alpha1.AutonomyAuto:
		patterns = nil
	}
	return tools.ApproverFunc(func(_ context.Context, _ tools.Call, tool tools.Tool) (tools.Verdict, string) {
		switch {
		case exempt[tool.Name]:
			return tools.Allow, ""
		case tool.Approval == tools.ApprovalAlways:
			return tools.Ask, ""
		case NeedsApproval(tool.Name, patterns):
			return tools.Ask, ""
		}
		return tools.Allow, ""
	})
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// NeedsApproval reports whether a requireApproval list names the tool.
func NeedsApproval(name string, patterns []string) bool {
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if source, tool, ok := strings.Cut(p, ":"); ok {
			// A source's tools are named after it as tools.MCP names them.
			p = unsafeName.ReplaceAllString(source, "_") + "__" + tool
		}
		switch {
		case p == "":
		case p == "*", p == name:
			return true
		case strings.HasSuffix(p, "*") && strings.HasPrefix(name, strings.TrimSuffix(p, "*")):
			return true
		}
	}
	return false
}
