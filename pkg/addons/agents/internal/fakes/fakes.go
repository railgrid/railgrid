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

// Package fakes is what the agents add-on's tests stand in for kcp with: a
// multicluster manager whose every workspace is one fake client.
package fakes

import (
	"context"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	mcmanager "sigs.k8s.io/multicluster-runtime/pkg/manager"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	agentsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/agents/apis/v1alpha1"
	agentsscheme "github.com/railgrid/railgrid/pkg/addons/agents/scheme"
	aiv1alpha1 "github.com/railgrid/railgrid/pkg/addons/ai/apis/v1alpha1"
)

// Cluster is the workspace every test request is for.
const Cluster = "2r5kw1x3mqb7qz8p"

// Client is a fake client with the add-on's scheme and every kind's status
// subresource.
func Client(objects ...client.Object) client.WithWatch {
	return fake.NewClientBuilder().
		WithScheme(agentsscheme.NewScheme()).
		WithStatusSubresource(&agentsv1alpha1.Agent{}, &agentsv1alpha1.Run{}, &agentsv1alpha1.Schedule{},
			&agentsv1alpha1.Webhook{}, &agentsv1alpha1.Trigger{}, &agentsv1alpha1.Channel{}, &aiv1alpha1.Model{}).
		WithObjects(objects...).
		Build()
}

// Manager is a multicluster manager whose every workspace is C.
type Manager struct {
	mcmanager.Manager
	C client.Client
}

// GetCluster is C, whatever the name.
func (m Manager) GetCluster(context.Context, multicluster.ClusterName) (cluster.Cluster, error) {
	return clusterOf{c: m.C}, nil
}

type clusterOf struct {
	cluster.Cluster
	c client.Client
}

func (c clusterOf) GetClient() client.Client    { return c.c }
func (c clusterOf) GetAPIReader() client.Reader { return c.c }
