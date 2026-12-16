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
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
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
	// Runs is the watch on Runs a wait is woken by (runs.InformerChanges);
	// nil is one that never fires.
	Runs *RunEvents
}

// GetCluster is C, whatever the name.
func (m Manager) GetCluster(context.Context, multicluster.ClusterName) (cluster.Cluster, error) {
	return clusterOf{c: m.C, runs: m.Runs}, nil
}

type clusterOf struct {
	cluster.Cluster
	c    client.Client
	runs *RunEvents
}

func (c clusterOf) GetClient() client.Client    { return c.c }
func (c clusterOf) GetAPIReader() client.Reader { return c.c }

// GetConfig addresses nothing: the fake workspace has no Studio services.
func (c clusterOf) GetConfig() *rest.Config {
	return &rest.Config{Host: "https://fake.invalid/clusters/fake"}
}

// GetCache is the watch on Runs, as far as a wait uses it: its informer's
// handlers, fired by RunEvents.
func (c clusterOf) GetCache() cache.Cache {
	if c.runs == nil {
		return eventsCache{events: &RunEvents{}}
	}
	return eventsCache{events: c.runs}
}

// RunEvents stands in for the add-on's watch on Runs: Changed fires every
// handler a wait registered, as an informer does when a Run changes.
// ClientWithRunEvents fires it on every write of a Run.
type RunEvents struct {
	mu       sync.Mutex
	handlers map[*registration]toolscache.ResourceEventHandler
}

// Changed tells every registered handler a Run changed.
func (e *RunEvents) Changed() {
	e.mu.Lock()
	handlers := make([]toolscache.ResourceEventHandler, 0, len(e.handlers))
	for _, h := range e.handlers {
		handlers = append(handlers, h)
	}
	e.mu.Unlock()
	for _, h := range handlers {
		h.OnUpdate(nil, nil)
	}
}

// ClientWithRunEvents is Client whose writes of Runs fire events.
func ClientWithRunEvents(events *RunEvents, objects ...client.Object) client.WithWatch {
	fire := func(obj client.Object, err error) error {
		if _, ok := obj.(*agentsv1alpha1.Run); ok && err == nil {
			events.Changed()
		}
		return err
	}
	return fake.NewClientBuilder().
		WithScheme(agentsscheme.NewScheme()).
		WithStatusSubresource(&agentsv1alpha1.Agent{}, &agentsv1alpha1.Run{}, &agentsv1alpha1.Schedule{},
			&agentsv1alpha1.Webhook{}, &agentsv1alpha1.Trigger{}, &agentsv1alpha1.Channel{}, &aiv1alpha1.Model{}).
		WithObjects(objects...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if ts := obj.GetCreationTimestamp(); ts.IsZero() {
					obj.SetCreationTimestamp(metav1.Now())
				}
				return fire(obj, c.Create(ctx, obj, opts...))
			},
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				return fire(obj, c.Update(ctx, obj, opts...))
			},
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				return fire(obj, c.Patch(ctx, obj, patch, opts...))
			},
			Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
				return fire(obj, c.Delete(ctx, obj, opts...))
			},
			SubResourceUpdate: func(ctx context.Context, c client.Client, sub string, obj client.Object, opts ...client.SubResourceUpdateOption) error {
				return fire(obj, c.SubResource(sub).Update(ctx, obj, opts...))
			},
			SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				return fire(obj, c.SubResource(sub).Patch(ctx, obj, patch, opts...))
			},
		}).
		Build()
}

// registration is not zero-sized: distinct ones must be distinct pointers.
type registration struct{ _ byte }

func (*registration) HasSynced() bool                          { return true }
func (*registration) HasSyncedChecker() toolscache.DoneChecker { return nil }

type eventsCache struct {
	cache.Cache
	events *RunEvents
}

func (c eventsCache) GetInformer(context.Context, client.Object, ...cache.InformerGetOption) (cache.Informer, error) {
	return eventsInformer{events: c.events}, nil
}

type eventsInformer struct {
	cache.Informer
	events *RunEvents
}

func (i eventsInformer) AddEventHandler(h toolscache.ResourceEventHandler) (toolscache.ResourceEventHandlerRegistration, error) {
	reg := &registration{}
	i.events.mu.Lock()
	defer i.events.mu.Unlock()
	if i.events.handlers == nil {
		i.events.handlers = map[*registration]toolscache.ResourceEventHandler{}
	}
	i.events.handlers[reg] = h
	return reg, nil
}

func (i eventsInformer) RemoveEventHandler(reg toolscache.ResourceEventHandlerRegistration) error {
	r, _ := reg.(*registration)
	i.events.mu.Lock()
	defer i.events.mu.Unlock()
	delete(i.events.handlers, r)
	return nil
}
