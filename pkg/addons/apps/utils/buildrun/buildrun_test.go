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

package buildrun

import (
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1alpha1 "github.com/railgrid/railgrid/pkg/addons/apps/apis/v1alpha1"
	appsscheme "github.com/railgrid/railgrid/pkg/addons/apps/scheme"
)

func TestWorkflowCandidatesWithSubPath(t *testing.T) {
	tmpl := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "infrastructure.railgrid.ai/v1alpha1",
		"kind":       "Template",
		"metadata":   map[string]any{"name": "addon"},
		"spec": map[string]any{"development": map[string]any{
			"build": map[string]any{"workflowPath": ".github/workflows/build.yaml"},
		}},
	}}
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(schema.GroupVersionKind{Group: "infrastructure.railgrid.ai", Version: "v1alpha1", Kind: "Template"}, meta.RESTScopeRoot)
	c := fake.NewClientBuilder().WithScheme(appsscheme.NewScheme()).WithRESTMapper(mapper).WithObjects(tmpl).Build()

	rootProj := &appsv1alpha1.Project{Spec: appsv1alpha1.ProjectSpec{
		Template:   &appsv1alpha1.ProjectTemplateSpec{Name: "addon"},
		Repository: &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono"},
	}}
	got, err := WorkflowCandidates(t.Context(), c, rootProj)
	if err != nil {
		t.Fatalf("root WorkflowCandidates: %v", err)
	}
	if !slices.Equal(got, []string{"build.yaml"}) {
		t.Errorf("root candidates = %v, want [build.yaml]", got)
	}

	subProj := &appsv1alpha1.Project{Spec: appsv1alpha1.ProjectSpec{
		Template:   &appsv1alpha1.ProjectTemplateSpec{Name: "addon"},
		Repository: &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", SubPath: "addons/billing"},
	}}
	got, err = WorkflowCandidates(t.Context(), c, subProj)
	if err != nil {
		t.Fatalf("subPath WorkflowCandidates: %v", err)
	}
	if !slices.Equal(got, []string{"build-addons-billing.yaml", "build.yaml"}) {
		t.Errorf("subPath candidates = %v, want [build-addons-billing.yaml build.yaml]", got)
	}

	badProj := &appsv1alpha1.Project{Spec: appsv1alpha1.ProjectSpec{
		Template:   &appsv1alpha1.ProjectTemplateSpec{Name: "addon"},
		Repository: &appsv1alpha1.ProjectRepositoryBinding{RepositoryRef: "mono", SubPath: "../escape"},
	}}
	if _, err := WorkflowCandidates(t.Context(), c, badProj); err == nil {
		t.Error("invalid subPath succeeded, want error")
	}
}
