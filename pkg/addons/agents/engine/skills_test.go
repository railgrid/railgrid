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

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

func TestApproverExemptsLoadSkill(t *testing.T) {
	ctx := context.Background()
	for _, autonomy := range []string{agentsv1alpha1.AutonomyAsk, agentsv1alpha1.AutonomySuggest, agentsv1alpha1.AutonomyAuto} {
		approver := Approver(autonomy, []string{"*"})
		for _, toolName := range []string{"load_skill", "read_skill_resource"} {
			verdict, _ := approver.Approve(ctx, tools.Call{Name: toolName}, tools.Tool{Name: toolName, Effect: assistant.ToolRead})
			if verdict != tools.Allow {
				t.Errorf("autonomy=%q tool=%q: got verdict %v, want Allow", autonomy, toolName, verdict)
			}
		}
	}
}
