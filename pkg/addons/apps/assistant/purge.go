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

import (
	"context"
	"errors"
	"fmt"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/attachments"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

// Purger deletes what the assistant keeps outside kcp for one incarnation
// of a deleted Project: the Project reconciler's teardown calls it before it
// lets the Project go.
type Purger func(ctx context.Context, cluster, name, uid string) error

// PurgeProject is the Purger on the assistant store and the attachments:
// every session of the Project, archived or not, with its turns,
// transcript and journal, then its drafts, receipt and bytes. The uploads
// its sessions took lose their session with it; they are collected at once.
// Each step is idempotent, so a teardown that failed runs it again whole.
// Nil uploads purges the sessions only.
func PurgeProject(turns assistantstore.Store, uploads *attachments.Service) Purger {
	return func(ctx context.Context, cluster, name, uid string) error {
		scope := assistant.Scope{Cluster: cluster, OwnerKind: OwnerKind, Owner: name, OwnerUID: uid}
		system := assistant.Viewer{System: true}
		for _, archived := range []bool{false, true} {
			for {
				// Every page is the first: what was listed is deleted.
				page, err := turns.ListSessions(ctx, scope, system, assistantstore.ListSessionsOptions{Archived: archived, Limit: assistantstore.MaxLimit})
				if err != nil {
					return fmt.Errorf("listing the project's sessions: %w", err)
				}
				for _, session := range page.Sessions {
					if err := turns.DeleteSession(ctx, scope, session.ID); err != nil && !errors.Is(err, assistantstore.ErrNotFound) {
						return fmt.Errorf("deleting session %s: %w", session.ID, err)
					}
				}
				if len(page.Sessions) == 0 || page.Continue == "" {
					break
				}
			}
		}
		if uploads == nil {
			return nil
		}
		drafts, err := turns.ListAttachments(ctx, scope, assistantstore.AttachmentFilter{Drafts: true})
		if err != nil {
			return fmt.Errorf("listing the project's attachments: %w", err)
		}
		for _, draft := range drafts {
			if err := uploads.Delete(ctx, scope, draft.CreatedBy, draft.ID); err != nil && !errors.Is(err, assistantstore.ErrNotFound) {
				return fmt.Errorf("deleting attachment %s: %w", draft.ID, err)
			}
		}
		if _, err := uploads.SweepOnce(ctx); err != nil {
			return fmt.Errorf("collecting the project's attachments: %w", err)
		}
		return nil
	}
}
