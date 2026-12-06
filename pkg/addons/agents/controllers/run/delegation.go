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

package run

import (
	"context"
	"errors"
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/engine"
	"github.com/railgrid/railgrid/pkg/addons/agents/runs"
	assistantstore "github.com/railgrid/railgrid/pkg/addons/ai/assistant/store"
)

// parentEnded asks a delegated Run whose parent turn was interrupted or
// failed to stop (RunCancelAnnotation), and reports whether it did; the
// cancel itself is the next reconcile's. A parent turn that is gone from the
// assistant store counts as ended.
func (r *Reconciler) parentEnded(ctx context.Context, c client.Client, cluster string, run *agentsv1alpha1.Run) (bool, error) {
	parent := run.Spec.ParentRunRef
	if parent == nil || parent.TurnID == "" || r.Turns == nil || agentsv1alpha1.RunFinished(run.Status.Phase) {
		return false, nil
	}
	turn, err := r.Turns.GetTurn(ctx, cluster, parent.TurnID)
	why := ""
	switch {
	case errors.Is(err, assistantstore.ErrNotFound):
		why = fmt.Sprintf("the turn of agent %s that handed it over is gone", parent.AgentRef)
	case err != nil:
		return false, err
	case engine.ParentEnded(turn.Status):
		why = fmt.Sprintf("the turn of agent %s that handed it over ended %s", parent.AgentRef, turn.Status)
	default:
		return false, nil
	}
	return true, client.IgnoreNotFound(runs.RequestCancel(ctx, c, run, "because "+why, r.Key))
}
