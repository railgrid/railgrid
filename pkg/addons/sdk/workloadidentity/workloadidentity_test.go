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

package workloadidentity

import (
	"context"
	"fmt"
	"sync/atomic"

	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/cluster"
	"sigs.k8s.io/multicluster-runtime/pkg/multicluster"
)

// widget is the owner kind of these tests: cluster-scoped, with the
// ServiceAccount on its status.
type widget struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Status            widgetStatus `json:"status,omitempty"`
}

type widgetStatus struct {
	ServiceAccount *serviceAccountRef `json:"serviceAccount,omitempty"`
}

type serviceAccountRef struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

func (w *widget) ServiceAccount() (string, string) {
	if w.Status.ServiceAccount == nil {
		return "", ""
	}
	return w.Status.ServiceAccount.Namespace, w.Status.ServiceAccount.Name
}

func (w *widget) SetServiceAccount(namespace, name string) {
	w.Status.ServiceAccount = &serviceAccountRef{Namespace: namespace, Name: name}
}

func (w *widget) DeepCopyObject() runtime.Object {
	out := &widget{TypeMeta: w.TypeMeta}
	w.DeepCopyInto(&out.ObjectMeta)
	if w.Status.ServiceAccount != nil {
		ref := *w.Status.ServiceAccount
		out.Status.ServiceAccount = &ref
	}
	return out
}

type widgetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []widget `json:"items"`
}

func (l *widgetList) DeepCopyObject() runtime.Object {
	out := &widgetList{TypeMeta: l.TypeMeta}
	l.DeepCopyInto(&out.ListMeta)
	for _, item := range l.Items {
		out.Items = append(out.Items, *item.DeepCopyObject().(*widget))
	}
	return out
}

var widgetGV = schema.GroupVersion{Group: "widgets.railgrid.ai", Version: "v1alpha1"}

func newScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		panic(err)
	}
	scheme.AddKnownTypes(widgetGV, &widget{}, &widgetList{})
	metav1.AddToGroupVersion(scheme, widgetGV)
	return scheme
}

// workspace is one workspace that bound the add-on. Its token requests and
// access reviews are answered by the interceptor, which never calls the fake
// client back.
type workspace struct {
	name    string
	client  client.Client
	minted  atomic.Int32
	reviews chan authorizationv1.SubjectAccessReviewSpec
	// expires is when the next minted token expires.
	expires atomic.Pointer[metav1.Time]
	allow   func(authorizationv1.SubjectAccessReviewSpec) bool
}

func newWorkspace(name string, objects ...client.Object) *workspace {
	w := &workspace{name: name, reviews: make(chan authorizationv1.SubjectAccessReviewSpec, 16)}
	w.client = fake.NewClientBuilder().
		WithScheme(newScheme()).
		WithObjects(objects...).
		WithStatusSubresource(&widget{}).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				if review, ok := obj.(*authorizationv1.SubjectAccessReview); ok {
					select {
					case w.reviews <- review.Spec:
					default:
					}
					review.Status.Allowed = w.allow != nil && w.allow(review.Spec)
					return nil
				}
				return c.Create(ctx, obj, opts...)
			},
		}).
		Build()
	return w
}

func (w *workspace) GetCluster(_ context.Context, name multicluster.ClusterName) (cluster.Cluster, error) {
	if string(name) != w.name {
		return nil, fmt.Errorf("workspace %s has not bound the add-on", name)
	}
	return engaged{client: w.client}, nil
}

type engaged struct {
	cluster.Cluster
	client client.Client
}

func (e engaged) GetClient() client.Client    { return e.client }
func (e engaged) GetAPIReader() client.Reader { return e.client }
