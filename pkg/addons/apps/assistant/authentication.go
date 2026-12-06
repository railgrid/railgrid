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

// The Railgrid Auth tools the bundled railgrid-auth skill names:
// get_project_authentication and configure_project_authentication, v1's, on
// the authentication verb's code (virtual-workspaces/apps/sharing).

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/sharing"
	"github.com/railgrid/railgrid/pkg/addons/apps/virtual-workspaces/apps/verbs"
)

const (
	toolGetAuthentication       = "get_project_authentication"
	toolConfigureAuthentication = "configure_project_authentication"
)

// authenticationTools are get_project_authentication and, unless readOnly,
// configure_project_authentication.
func authenticationTools(call verbs.Call, project func(context.Context) (*appsv1alpha1.Project, error), readOnly bool) []tools.Tool {
	get := tools.Tool{
		Name:        toolGetAuthentication,
		Description: "Inspect Railgrid Auth configuration and runtime readiness. Does not change the app or prove application ownership checks.",
		Schema:      json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Effect:      assistant.ToolRead,
		Approval:    tools.ApprovalNever,
		Exec: func(ctx context.Context, _ json.RawMessage) (string, error) {
			p, err := project(ctx)
			if err != nil {
				return "", err
			}
			response, err := sharing.Authentication(ctx, call.Workspace.Client, p)
			if err != nil {
				return "", err
			}
			return sourceJSON(response)
		},
	}
	if readOnly {
		return []tools.Tool{get}
	}
	configure := tools.Tool{
		Name: toolConfigureAuthentication,
		Description: "Enable or disable Railgrid Auth for this Project after a user requests authentication. First inspect supportReason from get_project_authentication and enable only when supported is true. " +
			"For template_not_selected, choose an auth-supporting template for this project through the existing template selection flow. For template_missing, explain that the selected Template is unavailable and preserve the existing setting; disabling remains available. " +
			"For pending, explain that support is still being checked and retry after the template becomes Ready. For not_declared, invalid_contract, or unknown_version, do not switch or update this Project's template for auth; explain supportMessage and recommend a new project from a template that explicitly supports Railgrid Auth. " +
			"This does not alter sharing or add membership; integrate the supported SDK and test backend ownership checks separately.",
		Schema:   json.RawMessage(`{"type":"object","properties":{"enabled":{"type":"boolean"}},"required":["enabled"],"additionalProperties":false}`),
		Effect:   assistant.ToolWrite,
		Approval: tools.ApprovalOnRequest,
		Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args struct {
				Enabled *bool `json:"enabled"`
			}
			if err := decodeArgs(raw, &args); err != nil {
				return "", err
			}
			if args.Enabled == nil {
				return "", errors.New("enabled must be a boolean")
			}
			p, err := project(ctx)
			if err != nil {
				return "", err
			}
			if p, err = sharing.ConfigureAuthentication(ctx, call.Workspace.Client, p, *args.Enabled); err != nil {
				return "", err
			}
			response, err := sharing.Authentication(ctx, call.Workspace.Client, p)
			if err != nil {
				return "", err
			}
			return sourceJSON(response)
		},
	}
	return []tools.Tool{get, configure}
}
