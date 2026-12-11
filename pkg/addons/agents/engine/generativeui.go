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
	"math"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantengine "github.com/railgrid/railgrid/pkg/addons/ai/assistant/engine"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

const (
	generativeUILookupPageSize = 200
	maxGenerativeUILookupPages = 20
)

func (a *Adapter) generativeUITools(tc assistantengine.TurnContext) tools.Source {
	return tools.GenerativeUI(func(ctx context.Context, id string) (*tools.UIReceipt, error) {
		if a.engine == nil || strings.TrimSpace(tc.Session.ID) == "" {
			return nil, nil
		}
		actor := strings.TrimSpace(tc.Turn.Actor)
		if actor == "" {
			actor = strings.TrimSpace(tc.Session.CreatedBy)
		}
		// Never escalate to System: private conversations stay visible only to viewers who may see them.
		viewer := assistant.Viewer{User: actor}
		before := int64(math.MaxInt64)
		for page := 0; page < maxGenerativeUILookupPages; page++ {
			items, err := a.engine.Items(ctx, tc.Session.Scope, viewer, tc.Session.ID, assistantstore.ListOptions{
				Before: before,
				Limit:  generativeUILookupPageSize,
			})
			if err != nil {
				return nil, err
			}
			for i := len(items) - 1; i >= 0; i-- {
				it := items[i]
				if it.Type != assistant.ItemToolCall || it.Status != assistant.ItemCompleted || len(it.Data) == 0 {
					continue
				}
				var td struct {
					Error bool             `json:"error"`
					UI    *tools.UIReceipt `json:"ui"`
				}
				if err := json.Unmarshal(it.Data, &td); err != nil || td.Error || td.UI == nil {
					continue
				}
				if strings.EqualFold(strings.TrimSpace(td.UI.ID), id) {
					return td.UI, nil
				}
			}
			if len(items) < generativeUILookupPageSize || items[0].Seq <= 1 || items[0].Seq >= before {
				break
			}
			before = items[0].Seq
		}
		return nil, nil
	})
}
