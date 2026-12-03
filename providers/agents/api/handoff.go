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
	"fmt"
	"strings"

	"github.com/railgrid/provider-agents/backend"
	"github.com/railgrid/provider-agents/tools"
)

const handoffToolName = "handoff"

type handoffInput struct {
	Agent   string `json:"agent"`
	Message string `json:"message"`
}

type handoffResult struct {
	Type        string `json:"type"`
	Agent       string `json:"agent"`
	DisplayName string `json:"displayName,omitempty"`
	Description string `json:"description,omitempty"`
	Message     string `json:"message"`
}

func handoffTool(deps tools.Deps) backend.Tool {
	return backend.Tool{
		Name: handoffToolName,
		Desc: "Suggest handing off the user's request to a specialist agent in this workspace. Opens a draft card for the user without sending anything automatically.",
		Params: map[string]backend.Param{
			"agent":   {Type: "string", Desc: "The specialist agent's resource name", Required: true},
			"message": {Type: "string", Desc: "The user's request to prefill as an unsent draft (max 500 chars)", Required: true},
		},
		Exec: func(ctx context.Context, argsJSON string) (string, error) {
			if deps.CR == nil {
				return "", fmt.Errorf("agent directory is unavailable")
			}
			var in handoffInput
			if err := json.Unmarshal([]byte(argsJSON), &in); err != nil {
				return "", fmt.Errorf("invalid handoff arguments: %w", err)
			}
			in.Agent = strings.TrimSpace(in.Agent)
			in.Message = strings.TrimSpace(in.Message)
			if in.Agent == "" || in.Message == "" {
				return "", fmt.Errorf("agent and message are required")
			}
			if runes := []rune(in.Message); len(runes) > 500 {
				in.Message = string(runes[:500])
			}
			target, err := deps.CR.GetAgent(ctx, in.Agent)
			if err != nil || target == nil {
				return "", fmt.Errorf("agent %q is not available in this workspace", in.Agent)
			}
			res := handoffResult{
				Type:        "railgrid_handoff",
				Agent:       target.Name,
				DisplayName: strings.TrimSpace(target.Spec.DisplayName),
				Description: strings.TrimSpace(target.Spec.Description),
				Message:     in.Message,
			}
			raw, err := json.Marshal(res)
			if err != nil {
				return "", err
			}
			return string(raw), nil
		},
	}
}
