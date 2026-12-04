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

package jointoken

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	edgesv1alpha1 "github.com/railgrid/railgrid/pkg/addons/edges/apis/v1alpha1"
)

const testEdge = "build-01"

// newClient is a workspace holding objs.
func newClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := edgesv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objs...).
		WithStatusSubresource(&edgesv1alpha1.LinuxServer{}).
		Build()
}

func linuxServer(mutate ...func(*edgesv1alpha1.LinuxServer)) *edgesv1alpha1.LinuxServer {
	ls := &edgesv1alpha1.LinuxServer{ObjectMeta: metav1.ObjectMeta{Name: testEdge}}
	for _, m := range mutate {
		m(ls)
	}
	return ls
}

func getLinuxServer(t *testing.T, c client.Client) *edgesv1alpha1.LinuxServer {
	t.Helper()
	ls := &edgesv1alpha1.LinuxServer{}
	if err := c.Get(context.Background(), client.ObjectKey{Name: testEdge}, ls); err != nil {
		t.Fatal(err)
	}
	return ls
}
