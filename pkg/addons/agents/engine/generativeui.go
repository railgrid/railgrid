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
	return tools.GenerativeUI(a.uiLookupFunc(tc))
}

func (a *Adapter) readUITools(tc assistantengine.TurnContext) tools.Source {
	return tools.ReadUI(a.uiLookupFunc(tc))
}

func (a *Adapter) uiLookupFunc(tc assistantengine.TurnContext) tools.UILookup {
	return func(ctx context.Context, id string) (*tools.UIReceipt, error) {
		if a.engine == nil || strings.TrimSpace(tc.Session.ID) == "" {
			return nil, nil
		}
		actor := strings.TrimSpace(tc.Turn.Actor)
		if actor == "" {
			return nil, nil
		}
		// Never escalate to System: private conversations stay visible only to viewers who may see them.
		viewer := assistant.Viewer{User: actor}
		findIn := func(scope assistant.Scope, sessionID string, maxSeq int64) (*tools.UIReceipt, error) {
			before := int64(math.MaxInt64)
			if maxSeq > 0 && maxSeq < math.MaxInt64 {
				before = maxSeq + 1
			}
			for page := 0; page < maxGenerativeUILookupPages; page++ {
				items, err := a.engine.Items(ctx, scope, viewer, sessionID, assistantstore.ListOptions{
					Before: before,
					Limit:  generativeUILookupPageSize,
				})
				if err != nil {
					return nil, err
				}
				for i := len(items) - 1; i >= 0; i-- {
					it := items[i]
					if maxSeq > 0 && it.Seq > maxSeq {
						continue
					}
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
		}
		if receipt, err := findIn(tc.Session.Scope, tc.Session.ID, 0); err != nil || receipt != nil {
			return receipt, err
		}
		if sub, ok := ParseSubagentSettings(tc.Session.Settings); ok && sub.ParentSessionID != "" && sub.ParentItemSeq > 0 && subagentAllowsParentUI(tc.Session.Settings) {
			if parentScope, found := a.parentScopeFor(ctx, tc.Session.Scope, sub.ParentAgentRef); found {
				parent, perr := a.engine.Session(ctx, parentScope, viewer, sub.ParentSessionID)
				if perr != nil || (tc.Session.Visibility == assistant.VisibilityShared && parent.Visibility == assistant.VisibilityPrivate) {
					return nil, nil
				}
				return findIn(parentScope, sub.ParentSessionID, sub.ParentItemSeq)
			}
		}
		return nil, nil
	}
}
