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

package adk

import (
	"context"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/adk/middlewares/reduction"
	"github.com/cloudwego/eino/schema"
)

// Reduction clears old tool results out of the conversation before they
// force the costlier summarization: past MaxTokens, the results of every
// tool-call group but the newest RetainGroups are replaced by a placeholder.
// Zero fields are the defaults.
type Reduction struct {
	// MaxTokens is the conversation size clearing starts at; 12000.
	MaxTokens int64
	// RetainGroups is how many of the newest assistant tool-call groups keep
	// their results; 2.
	RetainGroups int
	// ExcludeTools are tools whose results are never cleared: a file read
	// whose content later edits rely on, say.
	ExcludeTools []string
	// Rewrite replaces a group before it is cleared, with messages of the
	// add-on's choosing: the evidence of a successful edit instead of its
	// payload. Mark a message it writes with SyntheticMessage so compaction
	// does not keep it as the user's.
	Rewrite func(ctx context.Context, call *schema.Message, results []*schema.Message) ([]*schema.Message, error)
}

// SyntheticMessage marks m as written by an add-on rather than the user.
func SyntheticMessage(m *schema.Message) *schema.Message {
	if m.Extra == nil {
		m.Extra = map[string]any{}
	}
	m.Extra[syntheticKey] = true
	return m
}

func newReduction(ctx context.Context, r Reduction) (adk.ChatModelAgentMiddleware, error) {
	if r.MaxTokens <= 0 {
		r.MaxTokens = 12000
	}
	if r.RetainGroups <= 0 {
		r.RetainGroups = 2
	}
	return reduction.New(ctx, &reduction.Config{
		SkipTruncation:            true,
		MaxTokensForClear:         r.MaxTokens,
		ClearRetentionSuffixLimit: r.RetainGroups,
		ClearAtLeastTokens:        1,
		ClearExcludeTools:         r.ExcludeTools,
		ClearMessageRewriter:      r.Rewrite,
		TokenCounter: func(_ context.Context, messages []*schema.Message, tools []*schema.ToolInfo) (int64, error) {
			return int64(messageTokens(messages) + toolTokens(tools)), nil
		},
	})
}
