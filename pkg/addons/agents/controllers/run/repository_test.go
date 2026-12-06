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
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	mcreconcile "sigs.k8s.io/multicluster-runtime/pkg/reconcile"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/agents/internal/fakes"
	"github.com/railgrid/railgrid/pkg/addons/agents/repository"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant"
	"github.com/railgrid/railgrid/pkg/addons/ai/assistant/runtime/harness"
)

type forgetting struct{ forgot []string }

func (f *forgetting) Prepare(context.Context, *rest.Config, *agentsv1alpha1.Run) (*harness.Repository, error) {
	return nil, nil
}

func (f *forgetting) Settle(context.Context, client.Client, string, *agentsv1alpha1.Run, assistant.Turn) (repository.Settlement, error) {
	return repository.Settlement{}, nil
}

func (f *forgetting) Forget(_ context.Context, _ string, run *agentsv1alpha1.Run) error {
	f.forgot = append(f.forgot, run.Name)
	return nil
}

func TestADeletedRunTakesItsArtifacts(t *testing.T) {
	r, c, run := setup(t, nil)
	repos := &forgetting{}
	r.Repositories = repos
	ctx := context.Background()
	controllerutil.AddFinalizer(run, agentsv1alpha1.RunArtifactsFinalizer)
	if err := c.Update(ctx, run); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, run); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Reconcile(ctx, mcreconcile.Request{ClusterName: fakes.Cluster, Request: reconcile.Request{NamespacedName: types.NamespacedName{Name: run.Name}}}); err != nil {
		t.Fatal(err)
	}
	if len(repos.forgot) != 1 || repos.forgot[0] != run.Name {
		t.Fatalf("forgot %v", repos.forgot)
	}
	if err := c.Get(ctx, types.NamespacedName{Name: run.Name}, &agentsv1alpha1.Run{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the run is still there: %v", err)
	}
}
