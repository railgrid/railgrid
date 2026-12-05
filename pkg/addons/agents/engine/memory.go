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
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/agents/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

// The memory tools: an agent's notes to itself, kept in the add-on's store
// under the Agent's UID, so a recreated Agent starts with none.
const (
	memorySave   = "memory_save"
	memoryList   = "memory_list"
	memoryForget = "memory_forget"

	// maxMemoryBody bounds one note; maxMemoryList how many memory_list shows.
	maxMemoryBody = 8000
	maxMemoryList = 50
)

// memoryTools is a Source of the memory tools of one Agent.
func memoryTools(s store.Store, cluster, agentUID string) tools.Source {
	return tools.Static(
		tools.Tool{
			Name:        memorySave,
			Description: "Save a durable memory note (a short title and a body) you recall in later conversations and runs. Pass the id of a note to replace it.",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"title":{"type":"string","description":"short title"},` +
				`"body":{"type":"string","description":"the note, markdown"},` +
				`"id":{"type":"string","description":"the id of a note to replace; omit for a new one"}},"required":["title","body"]}`),
			Effect:   assistant.ToolWrite,
			Approval: tools.ApprovalNever,
			Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args struct{ Title, Body, ID string }
				if err := json.Unmarshal(raw, &args); err != nil {
					return "", fmt.Errorf("arguments: %w", err)
				}
				args.Title, args.Body = strings.TrimSpace(args.Title), strings.TrimSpace(args.Body)
				if args.Title == "" || args.Body == "" {
					return "", errors.New("title and body are required")
				}
				saved, err := s.PutMemory(ctx, cluster, agentUID, store.Memory{ID: strings.TrimSpace(args.ID), Title: clip(args.Title, 200), Body: clip(args.Body, maxMemoryBody)})
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("saved note %s: %s", saved.ID, saved.Title), nil
			},
		},
		tools.Tool{
			Name:        memoryList,
			Description: "List your memory notes, most recently updated first, with their ids.",
			Effect:      assistant.ToolRead,
			Approval:    tools.ApprovalNever,
			Exec: func(ctx context.Context, _ json.RawMessage) (string, error) {
				notes, err := s.ListMemories(ctx, cluster, agentUID, maxMemoryList)
				if err != nil {
					return "", err
				}
				if len(notes) == 0 {
					return "no notes saved yet", nil
				}
				var b strings.Builder
				for _, n := range notes {
					fmt.Fprintf(&b, "## %s (id %s)\n%s\n\n", n.Title, n.ID, clip(n.Body, 1500))
				}
				return strings.TrimSpace(b.String()), nil
			},
		},
		tools.Tool{
			Name:        memoryForget,
			Description: "Delete one of your memory notes, by its id.",
			Schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"the note's id"}},"required":["id"]}`),
			Effect:      assistant.ToolWrite,
			Approval:    tools.ApprovalNever,
			Exec: func(ctx context.Context, raw json.RawMessage) (string, error) {
				var args struct{ ID string }
				if err := json.Unmarshal(raw, &args); err != nil || strings.TrimSpace(args.ID) == "" {
					return "", errors.New("id is required")
				}
				err := s.DeleteMemory(ctx, cluster, agentUID, strings.TrimSpace(args.ID))
				if errors.Is(err, store.ErrNotFound) {
					return "", fmt.Errorf("there is no note %s", args.ID)
				}
				if err != nil {
					return "", err
				}
				return "deleted note " + args.ID, nil
			},
		},
	)
}
