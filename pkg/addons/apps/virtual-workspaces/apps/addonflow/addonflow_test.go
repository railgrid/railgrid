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

package addonflow

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apiserver/pkg/authentication/user"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/addonrequests"
)

func TestDevelopmentAddon(t *testing.T) {
	scheme := runtime.NewScheme()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		addonrequests.GVR: "AddonRequestList",
	})
	dyn.PrependReactor("create", "addonrequests", func(action clienttesting.Action) (bool, runtime.Object, error) {
		obj := action.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured)
		_ = unstructured.SetNestedField(obj.Object, "addon-"+obj.GetName(), "status", "addon")
		return false, nil, nil
	})
	var gotCluster, gotCaller string
	srv := New(func(cluster string, caller user.Info) (dynamic.Interface, error) {
		gotCluster = cluster
		gotCaller = caller.GetName()
		return dyn, nil
	})
	p := &appsv1alpha1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "notes", UID: "p-uid"},
		Spec:       appsv1alpha1.ProjectSpec{DisplayName: "Notes"},
	}
	ar, err := srv.DevelopmentAddon(context.Background(), "teamcluster", &user.DefaultInfo{Name: "railgrid:alice"}, p)
	if err != nil {
		t.Fatalf("DevelopmentAddon: %v", err)
	}
	if gotCluster != "teamcluster" || gotCaller != "railgrid:alice" {
		t.Fatalf("caller args = (%q, %q)", gotCluster, gotCaller)
	}
	if ar.Name != "notes-dev" || ar.Status.Addon != "addon-notes-dev" {
		t.Fatalf("unexpected AddonRequest: %+v", ar)
	}
}
