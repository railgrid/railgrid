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
	"fmt"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
)

// MaxAttachments bounds the uploads one message carries.
const MaxAttachments = 8

// attachmentsKey is the member of a user message's Data that names its
// attachments: the engine's, beside whatever else the add-on passed.
const attachmentsKey = "attachments"

// withAttachments is data with the ids under "attachments". Data has to be
// a JSON object, or nothing.
func withAttachments(data json.RawMessage, ids []string) (json.RawMessage, error) {
	if len(ids) > MaxAttachments {
		return nil, fmt.Errorf("%w: a message carries at most %d attachments", ErrInvalid, MaxAttachments)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if strings.TrimSpace(id) == "" || seen[id] {
			return nil, fmt.Errorf("%w: attachment ids must be set and distinct", ErrInvalid)
		}
		seen[id] = true
	}
	fields := map[string]json.RawMessage{}
	if trimmed := strings.TrimSpace(string(data)); trimmed != "" && trimmed != "null" {
		if err := json.Unmarshal(data, &fields); err != nil {
			return nil, fmt.Errorf("%w: a message with attachments takes data that is a JSON object", ErrInvalid)
		}
	}
	fields[attachmentsKey] = mustJSON(ids)
	return json.Marshal(fields)
}

// attachmentsOf is the attachments a user message's Data names.
func attachmentsOf(data json.RawMessage) []string {
	if len(data) == 0 {
		return nil
	}
	var d struct {
		Attachments []string `json:"attachments"`
	}
	if json.Unmarshal(data, &d) != nil {
		return nil
	}
	return d.Attachments
}

// checkAttachments refuses attachments a turn of actor may not carry into
// the session: one of another scope or uploader, or one already bound to
// another session.
func (e *Engine) checkAttachments(ctx context.Context, scope assistant.Scope, actor, sessionID string, ids []string) error {
	for _, id := range ids {
		a, err := e.cfg.Store.GetAttachment(ctx, scope, id)
		if err != nil {
			return fmt.Errorf("attachment %s: %w", id, err)
		}
		if a.CreatedBy != actor {
			return fmt.Errorf("%w: attachment %s was uploaded by someone else", ErrInvalid, id)
		}
		if a.SessionID != "" && a.SessionID != sessionID {
			return fmt.Errorf("%w: attachment %s belongs to another session", ErrInvalid, id)
		}
	}
	return nil
}
