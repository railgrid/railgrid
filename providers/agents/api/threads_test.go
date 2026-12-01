// Copyright 2026 The Railgrid Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0

package api

import (
	"context"
	"encoding/json"
	"testing"

	agentsv1alpha1 "github.com/railgrid/provider-agents/apis/v1alpha1"
	"github.com/railgrid/provider-agents/tools"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type fakeHandoffCR struct {
	tools.CRAccess
	agents map[string]*agentsv1alpha1.Agent
}

func (f fakeHandoffCR) GetAgent(_ context.Context, name string) (*agentsv1alpha1.Agent, error) {
	a, ok := f.agents[name]
	if !ok {
		return nil, context.DeadlineExceeded
	}
	return a, nil
}

func TestHandoffToolValidatesTargetAgent(t *testing.T) {
	tool := handoffTool(tools.Deps{
		AskInChat: true,
		CR: fakeHandoffCR{
			agents: map[string]*agentsv1alpha1.Agent{
				"pr-reviewer": {
					ObjectMeta: metav1.ObjectMeta{Name: "pr-reviewer"},
					Spec:       agentsv1alpha1.AgentSpec{DisplayName: "PR Reviewer", Description: "Reviews pull requests"},
				},
			},
		},
	})

	out, err := tool.Exec(context.Background(), `{"agent":"pr-reviewer","message":"Check PR #212"}`)
	if err != nil {
		t.Fatalf("handoff failed: %v", err)
	}
	var got handoffResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal handoff result: %v", err)
	}
	if got.Type != "railgrid_handoff" || got.Agent != "pr-reviewer" || got.Message != "Check PR #212" {
		t.Fatalf("unexpected handoff result: %+v", got)
	}

	if _, err := tool.Exec(context.Background(), `{"agent":"missing-agent","message":"hi"}`); err == nil {
		t.Fatal("expected error for missing agent")
	}
}
