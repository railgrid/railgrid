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

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"time"

	"github.com/railgrid/railgrid/pkg/addons/quickstart-backend/shifts"
	"github.com/railgrid/railgrid/pkg/addons/sdk/addon"
	"github.com/railgrid/railgrid/pkg/addons/sdk/database"
)

// tools are the add-on's MCP tools: the backend's questions, for an
// assistant. They act as the add-on, which may read every row of the
// workspace: kcp let the caller reach the add-on's MCP endpoint and nothing
// more, so each first asks kcp whether the caller may read the Rotas.
func tools(db *database.DB) []addon.Tool {
	return []addon.Tool{
		{
			Name:        "who_is_on_call",
			Description: "Who is on call on each Rota of this workspace, now or at a given time, with the shift's start and end.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"at":   map[string]any{"type": "string", "description": "When, RFC 3339 (2026-12-07T09:00:00Z); now when unset."},
					"rota": map[string]any{"type": "string", "description": "Only this Rota (its object name)."},
				},
				"additionalProperties": false,
			},
			Handle: func(ctx context.Context, call addon.Call, arguments json.RawMessage) (any, error) {
				var in struct{ At, Rota string }
				if err := decode(arguments, &in); err != nil {
					return nil, err
				}
				at, err := timeValue(url.Values{"at": {in.At}}, "at", time.Now())
				if err != nil {
					return nil, err
				}
				if err := mayReadRotas(ctx, call, in.Rota); err != nil {
					return nil, err
				}
				found, err := shifts.OnCall(ctx, db.Workspace(call.Cluster), at, in.Rota)
				if err != nil {
					return nil, fmt.Errorf("reading the shifts failed: %w", err)
				}
				return map[string]any{"at": at.UTC(), "onCall": found}, nil
			},
		},
		{
			Name:        "list_shifts",
			Description: "List the planned shifts of this workspace's Rotas in a window of time (from now, a week, unless given), optionally of one Rota or one person.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"from":   map[string]any{"type": "string", "description": "Start of the window, RFC 3339; now when unset."},
					"to":     map[string]any{"type": "string", "description": "End of the window, RFC 3339; a week after from when unset, at most 92 days after it."},
					"rota":   map[string]any{"type": "string", "description": "Only this Rota (its object name)."},
					"person": map[string]any{"type": "string", "description": "Only this person's shifts."},
				},
				"additionalProperties": false,
			},
			Handle: func(ctx context.Context, call addon.Call, arguments json.RawMessage) (any, error) {
				var in struct{ From, To, Rota, Person string }
				if err := decode(arguments, &in); err != nil {
					return nil, err
				}
				filter, err := window(url.Values{"from": {in.From}, "to": {in.To}, "rota": {in.Rota}, "person": {in.Person}})
				if err != nil {
					return nil, err
				}
				if err := mayReadRotas(ctx, call, in.Rota); err != nil {
					return nil, err
				}
				found, err := shifts.Window(ctx, db.Workspace(call.Cluster), filter)
				if err != nil {
					return nil, fmt.Errorf("reading the shifts failed: %w", err)
				}
				return map[string]any{"from": filter.From, "to": filter.To, "shifts": found}, nil
			},
		},
	}
}

// decode reads a tool's arguments; none is no arguments.
func decode(arguments json.RawMessage, into any) error {
	if len(arguments) == 0 {
		return nil
	}
	if err := json.Unmarshal(arguments, into); err != nil {
		return fmt.Errorf("the arguments are not what the tool's input schema says: %w", err)
	}
	return nil
}
