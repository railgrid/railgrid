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

func TestGateAIWriteTools(t *testing.T) {
	base := tools.SourceFunc(func(context.Context, tools.TurnInfo) (tools.Set, error) {
		return tools.Set{
			Tools: []tools.Tool{
				{Name: "ai__validate_skill", Effect: assistant.ToolRead, Approval: tools.ApprovalOnRequest},
				{Name: "ai__create_skill", Effect: assistant.ToolWrite, Approval: tools.ApprovalOnRequest},
				{Name: "ai__update_skill", Effect: assistant.ToolWrite, Approval: tools.ApprovalOnRequest},
				// Non-default APIBinding name/prefix must still be gated.
				{Name: "custom_ai__validate_skill", Effect: assistant.ToolRead, Approval: tools.ApprovalOnRequest},
				{Name: "custom_ai__create_skill", Effect: assistant.ToolWrite, Approval: tools.ApprovalOnRequest},
				{Name: "custom_ai__update_skill", Effect: assistant.ToolWrite, Approval: tools.ApprovalOnRequest},
			},
		}, nil
	})

	gatedSet, err := gateAIWriteTools(base).Open(context.Background(), tools.TurnInfo{})
	if err != nil {
		t.Fatalf("gateAIWriteTools.Open: %v", err)
	}
	byName := map[string]tools.Tool{}
	for _, tool := range gatedSet.Tools {
		byName[tool.Name] = tool
	}

	ungatedSet, err := base.Open(context.Background(), tools.TurnInfo{})
	if err != nil {
		t.Fatalf("base.Open: %v", err)
	}
	ungatedByName := map[string]tools.Tool{}
	for _, tool := range ungatedSet.Tools {
		ungatedByName[tool.Name] = tool
	}

	cases := []struct {
		name            string
		gated           bool
		autonomy        string
		requireApproval []string
		tool            string
		want            tools.Verdict
	}{
		// Unattended/background turns gate all non-read-only ai tools regardless of binding prefix.
		{name: "bg auto ai create", gated: true, autonomy: agentsv1alpha1.AutonomyAuto, tool: "ai__create_skill", want: tools.Ask},
		{name: "bg auto ai update", gated: true, autonomy: agentsv1alpha1.AutonomyAuto, tool: "ai__update_skill", want: tools.Ask},
		{name: "bg auto custom_ai create", gated: true, autonomy: agentsv1alpha1.AutonomyAuto, tool: "custom_ai__create_skill", want: tools.Ask},
		{name: "bg ask custom_ai update", gated: true, autonomy: agentsv1alpha1.AutonomyAsk, tool: "custom_ai__update_skill", want: tools.Ask},
		{name: "bg suggest custom_ai create", gated: true, autonomy: agentsv1alpha1.AutonomySuggest, tool: "custom_ai__create_skill", want: tools.Ask},
		// Read-only validate_skill stays unblocked under ask/auto.
		{name: "bg auto ai validate", gated: true, autonomy: agentsv1alpha1.AutonomyAuto, tool: "ai__validate_skill", want: tools.Allow},
		{name: "bg ask custom_ai validate", gated: true, autonomy: agentsv1alpha1.AutonomyAsk, tool: "custom_ai__validate_skill", want: tools.Allow},
		{name: "bg suggest custom_ai validate", gated: true, autonomy: agentsv1alpha1.AutonomySuggest, tool: "custom_ai__validate_skill", want: tools.Ask},
		// Interactive chat turns follow normal autonomy and requireApproval rules.
		{name: "fg suggest ai create", gated: false, autonomy: agentsv1alpha1.AutonomySuggest, tool: "ai__create_skill", want: tools.Ask},
		{name: "fg ask ai create default", gated: false, autonomy: agentsv1alpha1.AutonomyAsk, tool: "ai__create_skill", want: tools.Allow},
		{name: "fg ask custom_ai create pattern", gated: false, autonomy: agentsv1alpha1.AutonomyAsk, requireApproval: []string{"custom_ai:create_skill"}, tool: "custom_ai__create_skill", want: tools.Ask},
		{name: "fg ask ai update wildcard", gated: false, autonomy: agentsv1alpha1.AutonomyAsk, requireApproval: []string{"ai:*"}, tool: "ai__update_skill", want: tools.Ask},
		{name: "fg auto custom_ai create", gated: false, autonomy: agentsv1alpha1.AutonomyAuto, tool: "custom_ai__create_skill", want: tools.Allow},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool := ungatedByName
			if tc.gated {
				pool = byName
			}
			tool := pool[tc.tool]
			got, _ := Approver(tc.autonomy, tc.requireApproval).Approve(context.Background(), tools.Call{Name: tc.tool}, tool)
			if got != tc.want {
				t.Fatalf("got verdict %v, want %v", got, tc.want)
			}
		})
	}
}
