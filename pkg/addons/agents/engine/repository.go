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

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/repository"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
)

// Repositories is what a repository run (a Run with spec.repository, of a
// Harness agent) needs besides its turn: the clone source for every start
// and resume, and, once the turn completed, its result made a commit
// (pkg/addons/agents/repository.Results).
type Repositories interface {
	// Prepare is the runtime's Repository for a dispatch of run's turn, as
	// the Agent whose token cfg carries.
	Prepare(ctx context.Context, cfg *rest.Config, run *agentsv1alpha1.Run) (*harness.Repository, error)
	// Settle brings a completed turn's result to its commit, branch and
	// pull request. An error is tried again.
	Settle(ctx context.Context, c client.Client, cluster string, run *agentsv1alpha1.Run, turn assistant.Turn) (repository.Settlement, error)
}

// settlement is how a repository run's completed turn was settled: not at
// all (not one, or not completed), or what Settle said.
type settlement struct {
	applies bool
	s       repository.Settlement
	err     error
}

// settleRepository settles a repository run whose turn completed, before
// the projection writes its end.
func (p *Projector) settleRepository(ctx context.Context, c client.Client, run *agentsv1alpha1.Run, turn assistant.Turn) settlement {
	if run.Spec.Repository == nil || turn.Status != assistant.TurnCompleted || agentsv1alpha1.RunFinished(run.Status.Phase) {
		return settlement{}
	}
	if p.Repositories == nil {
		return settlement{applies: true, s: repository.Settlement{Unusable: "this add-on runs without the code add-on's verbs: the result cannot be published"}}
	}
	s, err := p.Repositories.Settle(ctx, c, turn.Cluster, run, turn)
	return settlement{applies: true, s: s, err: err}
}

// apply is a settlement on the Run, after Project wrote the turn's end: a
// run whose result is not published yet stays Running and says why; one
// whose result is not a result fails.
func (st settlement) apply(run *agentsv1alpha1.Run) {
	if !st.applies {
		return
	}
	cond := metav1.Condition{Type: agentsv1alpha1.ConditionResultPublished, ObservedGeneration: run.Generation}
	switch {
	case st.err != nil:
		run.Status.Phase, run.Status.FinishedAt = agentsv1alpha1.RunPhaseRunning, nil
		run.Status.Message = clip("the turn completed; publishing its result: "+st.err.Error(), 2048)
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, agentsv1alpha1.ReasonPublishing, clip(st.err.Error(), 1024)
	case st.s.Unusable != "":
		run.Status.Phase = agentsv1alpha1.RunPhaseFailed
		run.Status.Message = clip(st.s.Unusable, 2048)
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, agentsv1alpha1.ReasonResultUnusable, clip(st.s.Unusable, 1024)
	default:
		run.Status.Result = st.s.Result.DeepCopy()
		run.Status.Artifacts = append([]agentsv1alpha1.RunArtifact(nil), st.s.Artifacts...)
		cond.Status = metav1.ConditionTrue
		switch r := st.s.Result; {
		case r == nil:
			cond.Reason, cond.Message = agentsv1alpha1.ReasonPublished, ""
		case r.NoChanges:
			cond.Reason, cond.Message = agentsv1alpha1.ReasonNoChanges, "the attempt changed nothing"
		case r.PullRequest != nil:
			cond.Reason, cond.Message = agentsv1alpha1.ReasonPublished, fmt.Sprintf("%s on %s, pull request #%d", r.Commit, r.Branch, r.PullRequest.Number)
		default:
			cond.Reason, cond.Message = agentsv1alpha1.ReasonPublished, fmt.Sprintf("%s on %s", r.Commit, r.Branch)
		}
	}
	apimeta.SetStatusCondition(&run.Status.Conditions, cond)
}
