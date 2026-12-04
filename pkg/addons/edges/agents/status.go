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

package agents

import (
	"context"
	"encoding/json"

	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	edgesvw "github.com/railgrid/railgrid/pkg/addons/edges/virtual-workspaces/edges"
)

// recordJoin records on the edge what only this endpoint sees when a tunnel
// opens: that the join token was used, the hostname the agent reported, and
// the path the edge is reached at.
//
// It does not write connected, phase, the last heartbeat or Registered. A
// tunnel being up is recorded in the registry's Lease, and the lifecycle
// reconciler is the single writer that derives those from it.
//
// clearJoinToken is set only when the agent was handed a credential: without
// one it needs the join token for its next attempt.
//
// It is one merge patch of the fields it owns. The agent's heartbeat and the
// reconcilers write the same status, and a merge patch cannot lose to them.
// Best-effort: a failure is logged, and the next join repeats it.
func (p *Server) recordJoin(ctx context.Context, kind edgesv1alpha1.ConnectableKind, cluster, name, hostname string, clearJoinToken bool) {
	status := map[string]any{}
	if clearJoinToken {
		status["joinToken"] = nil
	}
	if path := edgesvw.StatusPath(kind.GVR.Resource, cluster, name); path != "" {
		status["URL"] = path
	}
	if hostname != "" {
		status["hostname"] = hostname
	}
	patch, err := json.Marshal(map[string]any{"status": status})
	if err == nil {
		var workspace client.Client
		if _, workspace, err = p.workspace(ctx, cluster); err == nil {
			edge := kind.New()
			edge.SetName(name)
			err = workspace.Status().Patch(ctx, edge, client.RawPatch(types.MergePatchType, patch))
		}
	}
	if err != nil {
		p.logger.Error(err, "could not record the join on the edge", "cluster", cluster, "edge", name)
		return
	}
	p.logger.Info("Recorded the join on the edge", "cluster", cluster, "edge", name, "hostname", hostname, "joinTokenCleared", clearJoinToken)
}
