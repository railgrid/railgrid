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

// Package clustertest stands in, in tests, for the multicluster manager the
// add-on reaches workspaces through.
package clustertest

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
	edgescheme "github.com/railgrid/railgrid/pkg/addons/edges/scheme"
)

// Workspace is one workspace the add-on is bound in.
type Workspace struct {
	// Name is the workspace's logical cluster. Asking for another is an
	// error, as it is for a workspace that has not bound the add-on.
	Name string
	// Client is what the add-on reads and writes the workspace with.
	Client client.Client
	// Asked counts how often the workspace was asked for.
	Asked atomic.Int32

	mu    sync.Mutex
	extra []func(spec authorizationv1.SubjectAccessReviewSpec) bool
}

// Reviews says how the workspace answers the two reviews the add-on asks kcp
// for. A nil function answers no.
type Reviews struct {
	// Token is who a token is, and whether it is anyone.
	Token func(token string) (authenticationv1.UserInfo, bool)
	// Access is whether a subject may do what the review asks.
	Access func(spec authorizationv1.SubjectAccessReviewSpec) bool
}

// New is a workspace named name holding objects, answering reviews as given.
func New(name string, reviews Reviews, objects ...client.Object) *Workspace {
	w := &Workspace{Name: name}
	c := fake.NewClientBuilder().
		WithScheme(edgescheme.NewScheme()).
		WithObjects(objects...).
		WithStatusSubresource(&edgesv1alpha1.LinuxServer{}, &edgesv1alpha1.MacOSServer{}, &edgesv1alpha1.WindowsServer{}, &edgesv1alpha1.KubernetesCluster{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, object client.Object, opts ...client.CreateOption) error {
				switch review := object.(type) {
				case *authenticationv1.TokenReview:
					if reviews.Token != nil {
						review.Status.User, review.Status.Authenticated = reviews.Token(review.Spec.Token)
					}
					return nil
				case *authorizationv1.SubjectAccessReview:
					review.Status.Allowed = (reviews.Access != nil && reviews.Access(review.Spec)) || w.allowedAlso(review.Spec)
					return nil
				}
				// As kcp does, refuse an object in a namespace that is not
				// there. "default" is, in every logical cluster.
				if ns := object.GetNamespace(); ns != "" && ns != metav1.NamespaceDefault {
					if err := c.Get(ctx, client.ObjectKey{Name: ns}, &corev1.Namespace{}); err != nil {
						return err
					}
				}
				return c.Create(ctx, object, opts...)
			},
		}).
		Build()
	w.Client = c
	return w
}

// AllowAlso adds an answer to the access reviews: a subject the workspace's
// Reviews refuse is allowed when allow says so.
func (w *Workspace) AllowAlso(allow func(spec authorizationv1.SubjectAccessReviewSpec) bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.extra = append(w.extra, allow)
}

func (w *Workspace) allowedAlso(spec authorizationv1.SubjectAccessReviewSpec) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, allow := range w.extra {
		if allow(spec) {
			return true
		}
	}
	return false
}

// GetCluster is the manager's: the workspace, if it is the one asked for.
func (w *Workspace) GetCluster(_ context.Context, name multicluster.ClusterName) (cluster.Cluster, error) {
	w.Asked.Add(1)
	if string(name) != w.Name {
		return nil, fmt.Errorf("workspace %s has not bound the add-on: %w", name, multicluster.ErrClusterNotFound)
	}
	return engaged{client: w.Client}, nil
}

// engaged is the part of a cluster the add-on uses.
type engaged struct {
	cluster.Cluster
	client client.Client
}

func (e engaged) GetClient() client.Client    { return e.client }
func (e engaged) GetAPIReader() client.Reader { return e.client }
