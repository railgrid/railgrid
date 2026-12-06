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
	"fmt"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

// ToolItem is the transcript item at seq of a session viewer can see: the
// session is looked up as the viewer, so a session they may not see is not
// found, like one that is not there.
func (a *Adapter) ToolItem(ctx context.Context, scope assistant.Scope, viewer assistant.Viewer, sessionID string, seq int64) (assistant.Item, error) {
	if seq < 1 {
		return assistant.Item{}, assistantstore.ErrNotFound
	}
	items, err := a.engine.Items(ctx, scope, viewer, sessionID, assistantstore.ListOptions{After: seq - 1, Limit: 1})
	if err != nil {
		return assistant.Item{}, err
	}
	if len(items) != 1 || items[0].Seq != seq {
		return assistant.Item{}, fmt.Errorf("item %d: %w", seq, assistantstore.ErrNotFound)
	}
	return items[0], nil
}

// ReadApp reads an MCP App's HTML from a ToolConnection now, as the agent's
// identity: only while the agent may use the connection, as a turn would
// (tools.ReadMCPApp).
func (a *Adapter) ReadApp(ctx context.Context, cluster string, agent *agentsv1alpha1.Agent, connection, resourceURI string) (tools.MCPApp, error) {
	c, err := a.hooks.workspace(ctx, cluster)
	if err != nil {
		return tools.MCPApp{}, err
	}
	ws := tools.Workspace{Cluster: cluster, Owner: agent, Reader: c, Authorizer: a.hooks.Identities}
	return tools.ReadMCPApp(ctx, ws, connection, resourceURI, nil)
}
