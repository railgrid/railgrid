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

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/tools"
)

// agentToolSet is what delegation and self-configuration add to a model
// turn's plan.
type agentToolSet struct {
	system   []string
	sources  []tools.Source
	approver func(tools.Approver) tools.Approver
}

// agentTools is a turn's delegation and self-configuration: where it sits
// in a chain of delegations, the tools it may hand tasks over with, and the
// tools it may change itself with, gated as spec.selfConfiguration says.
func (a *Adapter) agentTools(ctx context.Context, tp *TurnPlan, turn assistant.Turn) (agentToolSet, error) {
	var out agentToolSet
	agent := tp.Agent
	if len(agent.Spec.DelegateNames()) == 0 && !agent.Spec.SelfConfigEnabled() && turn.Trigger != agentsv1alpha1.RunTriggerDelegation {
		return out, nil
	}
	c, err := a.hooks.workspace(ctx, turn.Cluster)
	if err != nil {
		return out, err
	}
	review, _ := a.hooks.Identities.(AccessReviewer)
	run, _ := RunOf(turn)

	chain, err := chainOf(ctx, c, agent.Name, turn)
	if err != nil {
		return out, err
	}
	if chain.delegatedBy != "" {
		out.system = append(out.system, delegatedPreamble(chain.delegatedBy))
	}
	if len(agent.Spec.DelegateNames()) > 0 && chain.depth() < maxDelegationDepth {
		perRun, concurrent := limits(&agent.Spec)
		changes, err := a.hooks.runChanges(ctx, turn.Cluster)
		if err != nil {
			return out, err
		}
		out.sources = append(out.sources, &delegation{
			c: c, own: a.hooks.Store, turns: a.hooks.Turns, review: review, cluster: turn.Cluster, agent: agent,
			parent: agentsv1alpha1.RunParentRef{Name: run, AgentRef: agent.Name, SessionID: turn.SessionID, TurnID: turn.ID},
			chain:  chain.chain, maxPerRun: perRun, maxConcurrent: concurrent, changes: changes,
		})
	}
	if agent.Spec.SelfConfigEnabled() {
		sc := &SelfConfig{C: c, Review: review, Cluster: turn.Cluster, Agent: agent.Name, UID: agent.UID, By: SelfConfiguredBy(turn.SessionID, turn.ID, run)}
		out.sources = append(out.sources, sc.Source(&agent.Spec))
		out.approver = selfConfigApprover(SelfConfigGated(&agent.Spec, tp.Background))
	}
	return out, nil
}
