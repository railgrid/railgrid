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
	"errors"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/repository"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
)

// settler settles with what it is told, counting.
type settler struct {
	s     repository.Settlement
	err   error
	calls int
}

func (s *settler) Prepare(context.Context, *rest.Config, *agentsv1alpha1.Run) (*harness.Repository, error) {
	return nil, nil
}

func (s *settler) Settle(context.Context, client.Client, string, *agentsv1alpha1.Run, assistant.Turn) (repository.Settlement, error) {
	s.calls++
	return s.s, s.err
}

func repositoryRun(t *testing.T) (client.Client, assistant.Turn) {
	t.Helper()
	run := &agentsv1alpha1.Run{
		ObjectMeta: metav1.ObjectMeta{Name: "coder-1", UID: "run-uid"},
		Spec: agentsv1alpha1.RunSpec{AgentRef: "coder", Trigger: agentsv1alpha1.RunTriggerAPI,
			Repository: &agentsv1alpha1.RunRepository{RepositoryRef: "app", BaseCommit: "1111111111111111111111111111111111111111"}},
		Status: agentsv1alpha1.RunStatus{Phase: agentsv1alpha1.RunPhaseRunning},
	}
	now := time.Now()
	turn := assistant.Turn{Cluster: fakes.Cluster, ID: "t1", SessionID: "s1", ClientRequestID: RunRequestID("coder-1"),
		Status: assistant.TurnCompleted, StartedAt: now.Add(-time.Minute), FinishedAt: now, Result: []byte(`{"attemptID":"a","final":"made the change"}`)}
	return fakes.Client(run), turn
}

func get(t *testing.T, c client.Client) *agentsv1alpha1.Run {
	t.Helper()
	var run agentsv1alpha1.Run
	if err := c.Get(context.Background(), types.NamespacedName{Name: "coder-1"}, &run); err != nil {
		t.Fatal(err)
	}
	return &run
}

func TestProjectRepositoryRun(t *testing.T) {
	ctx := context.Background()
	commit := "2222222222222222222222222222222222222222"

	// A result not published yet keeps the run Running, says why, and is
	// asked again.
	c, turn := repositoryRun(t)
	s := &settler{err: errors.New("the code add-on is unavailable")}
	p := &Projector{Repositories: s}
	if err := p.ProjectRun(ctx, c, "coder-1", turn); err == nil {
		t.Fatal("a result not published yet was not tried again")
	}
	run := get(t, c)
	cond := apimeta.FindStatusCondition(run.Status.Conditions, agentsv1alpha1.ConditionResultPublished)
	if run.Status.Phase != agentsv1alpha1.RunPhaseRunning || cond == nil || cond.Reason != agentsv1alpha1.ReasonPublishing || run.Status.FinishedAt != nil {
		t.Fatalf("status %+v", run.Status)
	}
	if _, ok := Deadline(run, time.Second); ok {
		t.Fatal("a run publishing its result is held to the turn's deadline")
	}

	// Published: Succeeded, with the result.
	s.err = nil
	s.s = repository.Settlement{Result: &agentsv1alpha1.RunResult{BaseCommit: run.Spec.Repository.BaseCommit, Commit: commit, Branch: "agents/coder-1"},
		Artifacts: []agentsv1alpha1.RunArtifact{{Name: agentsv1alpha1.ArtifactGitResult, Digest: "ab", Size: 2}}}
	if err := p.ProjectRun(ctx, c, "coder-1", turn); err != nil {
		t.Fatal(err)
	}
	run = get(t, c)
	cond = apimeta.FindStatusCondition(run.Status.Conditions, agentsv1alpha1.ConditionResultPublished)
	if run.Status.Phase != agentsv1alpha1.RunPhaseSucceeded || run.Status.Result == nil || run.Status.Result.Commit != commit || len(run.Status.Artifacts) != 1 ||
		cond == nil || cond.Status != metav1.ConditionTrue || run.Status.Output != "made the change" {
		t.Fatalf("status %+v", run.Status)
	}
	// Ended: never settled again.
	calls := s.calls
	if err := p.ProjectRun(ctx, c, "coder-1", turn); err != nil || s.calls != calls {
		t.Fatalf("an ended run was settled again: %v, %d calls", err, s.calls-calls)
	}

	// Unusable: Failed, saying why.
	c, turn = repositoryRun(t)
	p = &Projector{Repositories: &settler{s: repository.Settlement{Unusable: "git result unusable: the bundle hashes to x"}}}
	if err := p.ProjectRun(ctx, c, "coder-1", turn); err != nil {
		t.Fatal(err)
	}
	run = get(t, c)
	if run.Status.Phase != agentsv1alpha1.RunPhaseFailed || run.Status.Message != "git result unusable: the bundle hashes to x" || run.Status.Result != nil {
		t.Fatalf("status %+v", run.Status)
	}
}
