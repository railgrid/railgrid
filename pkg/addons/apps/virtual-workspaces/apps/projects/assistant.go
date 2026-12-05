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

package projects

// What the project assistant (pkg/addons/apps/assistant) reads the way these
// verbs do: a Template's sign-in support, the workspace's Templates, and the
// state of a Project's Repository.

import (
	"context"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	"github.com/railgrid/railgrid/pkg/addons/apps/utils/templateinfo"
)

// AuthSupport reports whether a Template's Railgrid sign-in capability is
// verified, and why it is or is not.
func AuthSupport(template *unstructured.Unstructured) (bool, string) {
	support := authSupportOf(template)
	return support.Supported, support.Reason
}

// Templates lists the workspace's infrastructure Templates.
func Templates(ctx context.Context, reader client.Reader) ([]unstructured.Unstructured, error) {
	list := &unstructured.UnstructuredList{}
	list.SetAPIVersion(templateinfo.InstanceAPIVersion)
	list.SetKind(templateKind + "List")
	if err := reader.List(ctx, list); err != nil {
		return nil, err
	}
	return list.Items, nil
}

// RepositoryStatus is p's Repository as view shows it: its resource, name
// and status ("ready" once it can take commits). ok is false when p names
// none.
func RepositoryStatus(ctx context.Context, reader client.Reader, p *appsv1alpha1.Project) (ref, name, status string, ok bool) {
	view := projectRepository(ctx, reader, p)
	if view == nil {
		return "", "", "", false
	}
	return view.Ref, view.Name, view.Status, true
}
