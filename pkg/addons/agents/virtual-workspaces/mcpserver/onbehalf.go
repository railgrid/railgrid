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

package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"k8s.io/apiserver/pkg/authentication/user"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

// PersonOfTurn is the person an agent acts for in turn: caller must be an
// Agent's ServiceAccount, turn one of that Agent's own turns, still running,
// and started by a person in a chat (not a schedule, trigger or channel).
// It is the turn's actor, by name: what that person may do is kcp's to
// decide when they are impersonated, never this function's.
//
// The Apps add-on uses it for one thing only: to ask for the development add-on
// of a project the agent has just created in that turn (apps/projects
// OnBehalf). The checks are the ones self-configuration makes of a turn
// (selfconfig.go agentOf, turnOf).
func (o SelfConfigOptions) PersonOfTurn(ctx context.Context, cluster string, caller user.Info, turnID string) (user.Info, error) {
	if o.Clusters == nil {
		return nil, errors.New("no workspaces")
	}
	if caller == nil {
		return nil, errNotAnAgent
	}
	ws, err := o.Clusters.GetCluster(ctx, multicluster.ClusterName(cluster))
	if err != nil {
		return nil, err
	}
	agent, err := agentOf(ctx, ws.GetClient(), caller.GetName())
	if err != nil {
		return nil, err
	}
	turn, err := o.turnOf(ctx, cluster, agent, strings.TrimSpace(turnID))
	if err != nil {
		return nil, err
	}
	if turn.Trigger != "" && turn.Trigger != "chat" {
		return nil, fmt.Errorf("turn %s was started by %q, not by a person in a chat", turn.ID, turn.Trigger)
	}
	actor := strings.TrimSpace(turn.Actor)
	if actor == "" || actor == "system" || strings.HasPrefix(actor, "system:") {
		return nil, fmt.Errorf("turn %s names no person", turn.ID)
	}
	return &user.DefaultInfo{Name: actor, Groups: slices.Clone(turn.ActorGroups)}, nil
}
