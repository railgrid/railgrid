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

package engine_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/repository"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
	"github.com/railgrid/railgrid/pkg/addons/edges/runner"
)

// preparer hands out a clone source per dispatch, as the agent.
type preparer struct {
	mu      sync.Mutex
	bearers []string
}

func (p *preparer) Prepare(ctx context.Context, cfg *rest.Config, run *agentsv1alpha1.Run) (*harness.Repository, error) {
	bearer, err := extractBearer(ctx, cfg)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bearers = append(p.bearers, bearer)
	return &harness.Repository{RepositoryID: "code-uid", BaseCommit: run.Spec.Repository.BaseCommit,
		Source: &runner.RepositorySource{RemoteURL: "https://github.com/octo/app.git", Token: "clone-token"}}, nil
}

func (p *preparer) Settle(context.Context, client.Client, string, *agentsv1alpha1.Run, assistant.Turn) (repository.Settlement, error) {
	return repository.Settlement{}, nil
}

// A repository run of a Harness agent dispatches a repository attempt, its
// clone source prepared as the agent for that dispatch.
func TestAHarnessRepositoryRunGetsItsCloneSource(t *testing.T) {
	f := newFixture(t, agent(func(s *agentsv1alpha1.AgentSpec) {
		s.Runtime = agentsv1alpha1.AgentRuntime{Type: agentsv1alpha1.RuntimeHarness, Harness: &agentsv1alpha1.AgentHarnessRuntime{
			EdgeRef:     agentsv1alpha1.HarnessEdgeRef{Kind: "LinuxServer", Name: "box"},
			Harness:     agentsv1alpha1.HarnessClaude,
			ProviderRef: &agentsv1alpha1.LocalObjectReference{Name: "claude"},
		}}
	}))
	prep := &preparer{}
	f.hooks.Repositories = prep
	base := strings.Repeat("a", 40)
	run := createRun(t, f, "helper-repo-1", agentsv1alpha1.RunTriggerAPI, "fix the build", nil, func(r *agentsv1alpha1.Run) {
		r.Spec.Repository = &agentsv1alpha1.RunRepository{RepositoryRef: "app", BaseCommit: base}
	})
	f.reconcileRun(run.Name)
	f.waitRun(run.Name, agentsv1alpha1.RunPhaseFailed) // the fake runner is not there
	var cfg harness.Config
	select {
	case cfg = <-f.harnessConfigs:
	default:
		t.Fatal("the harness runtime was never asked for the edge's runner")
	}
	if cfg.Repository == nil || cfg.Repository.BaseCommit != base || cfg.Repository.Source == nil || cfg.Repository.Source.Token != "clone-token" {
		t.Fatalf("repository = %+v", cfg.Repository)
	}
	if len(prep.bearers) != 1 || prep.bearers[0] != agentToken {
		t.Fatalf("prepared as %v, not the agent", prep.bearers)
	}
	if cfg.PermissionMode != "" {
		t.Fatalf("repository run set PermissionMode = %q, want empty", cfg.PermissionMode)
	}
}
